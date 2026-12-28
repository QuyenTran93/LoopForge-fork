package engine

import (
	"agentflow/internal/apperr"
	"agentflow/internal/domain"
	"agentflow/internal/locale"
	"agentflow/internal/repo"
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"
)

func (e *Engine) persistControlDecision(runID string, r domain.Run, guardRevision bool) error {
	if r.Status == "running" {
		r.CancelRequested = false
		r.PauseRequested = false
	}
	// pause_requested/cancel_requested are not part of PutRun's snapshot write.
	// PutRunAtRevision clears them atomically inside the revision-guarded
	// transaction. Only an unguarded PutRun needs an explicit ClearRunControl.
	if !guardRevision && !r.PauseRequested && !r.CancelRequested {
		if err := e.repo.ClearRunControl(runID); err != nil {
			return err
		}
	}
	var err error
	if guardRevision {
		err = e.repo.PutRunAtRevision(r, r.Revision)
	} else {
		err = e.repo.PutRun(r)
	}
	if err != nil {
		return err
	}
	e.publish(runID)
	if current, ok := e.repo.RunState(runID); ok && current.Status == "queued" {
		e.PromoteQueuedRunsAsync()
		return nil
	}
	if e.executes() {
		e.resume(runID)
		return nil
	}
	if r.OwnerInstanceID != "" {
		_ = e.repo.ReleaseRunLease(runID, r.OwnerInstanceID, r.Generation)
	}
	return nil
}

func (e *Engine) Cancel(runID string) error {
	return e.cancel(nil, runID)
}

func (e *Engine) cancel(actor *domain.RunActor, runID string) error {
	cancelled, err := e.repo.CancelQueuedRun(runID)
	if err != nil {
		return err
	}
	if cancelled {
		e.publish(runID)
		e.PromoteQueuedRunsAsync()
		return nil
	}
	r, ok := e.repo.RunState(runID)
	if !ok {
		return fmt.Errorf("run not found")
	}
	lang := locale.Language(r.ExecutionContext.Language)
	if !isLiveStatus(r.Status) {
		if domain.TerminalRunStatus(r.Status) && r.HasActiveNode() {
			e.forceTerminateBy(actor, runID, "cancelled", lang.Text("流水线已取消", "Pipeline cancelled"))
			return nil
		}
		return fmt.Errorf("run is not active")
	}
	r, err = e.repo.RequestRunCancelBy(runID, actor)
	if err != nil {
		return err
	}
	full, _ := e.repo.RunState(runID)
	for _, childID := range childRunIDs(full) {
		if child, ok := e.repo.RunState(childID); ok && isLiveStatus(child.Status) {
			_ = e.cancel(actor, childID)
		}
	}
	if err := e.cancelRunnerTasksForRun(runID); err != nil {
		return fmt.Errorf("cancel runner tasks: %w", err)
	}
	e.publish(runID)
	// A waiting Run has no active process to acknowledge the request. Settle it
	// synchronously so approval/pause records can always be cancelled from the
	// control-plane-only API process.
	if r.Status == "waiting" {
		e.forceTerminateBy(actor, runID, "cancelled", lang.Text("流水线已取消", "Pipeline cancelled"))
		return nil
	}
	if e.Interrupt(runID) {
		return nil
	}
	e.notifyRunControl(runID)
	// No scheduler goroutine owns this process. A live foreign lease means the
	// owning worker was notified (and will also see the flag on lease renew).
	if r.OwnerInstanceID != "" && r.LeaseUntil.After(time.Now().UTC()) && !e.ownsRun(r) {
		return nil
	}
	r, err = e.acquireLease(r)
	if err != nil {
		return nil
	}
	e.settleOrphanBy(actor, runID, "cancelled", lang.Text("运行已被手动终止（调度协程不存在，可能由服务重启导致）", "Run was stopped manually (no active scheduler goroutine, likely after a service restart)."))
	_ = e.repo.ReleaseRunLease(runID, e.instanceID, r.Generation)
	return nil
}

// Pause interrupts the active node without finalising the Run or destroying
// its workspace. The worker settles at a human decision point where an
// operator can add context and continue the interrupted node.
func (e *Engine) Pause(runID string) error {
	return e.pause(nil, runID)
}

func (e *Engine) pause(actor *domain.RunActor, runID string) error {
	// A pause that lands after the run settled at an ordinary human gate has
	// nothing to interrupt: the gate already stops the run at a human decision.
	// Rejecting it keeps the stale flag from blocking the decision itself.
	if current, ok := e.repo.RunState(runID); ok && current.Status == "waiting" && parkedAtOrdinaryGate(current) {
		return fmt.Errorf("%s", locale.Language(current.ExecutionContext.Language).Text("运行正在等待人工确认，无需暂停", "The run is already waiting for human approval and does not need to be paused."))
	}
	r, err := e.repo.RequestRunPauseBy(runID, actor)
	if err != nil {
		return err
	}
	lang := locale.Language(r.ExecutionContext.Language)
	full, _ := e.repo.RunState(runID)
	for _, childID := range childRunIDs(full) {
		if child, ok := e.repo.RunState(childID); ok && child.Status == "running" {
			_ = e.pause(actor, childID)
		}
	}
	if err := e.cancelRunnerTasksForRun(runID); err != nil {
		return fmt.Errorf("pause runner tasks: %w", err)
	}
	e.publish(runID)
	if e.Interrupt(runID) {
		return nil
	}
	e.notifyRunControl(runID)
	if r.OwnerInstanceID != "" && r.LeaseUntil.After(time.Now().UTC()) && !e.ownsRun(r) {
		return nil
	}
	r, err = e.acquireLease(r)
	if err != nil {
		return nil
	}
	e.pauseAtBy(actor, runID, r.Generation, lang.Text("运行已由用户暂停", "Run paused by user"))
	_ = e.repo.ReleaseRunLease(runID, e.instanceID, r.Generation)
	return nil
}

func (e *Engine) Approve(runID, nodeID, humanContext string, expected ...NodeExpectation) error {
	return e.approve(nil, runID, nodeID, humanContext, expected...)
}

func (e *Engine) approve(actor *domain.RunActor, runID, nodeID, humanContext string, expected ...NodeExpectation) error {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	r, ok := e.repo.RunState(runID)
	if !ok {
		return fmt.Errorf("run not found")
	}
	lang := locale.Language(r.ExecutionContext.Language)
	if e.executes() && e.workspaceBlocked(r) {
		return fmt.Errorf(lang.Text("run %s 的工作区绑定在 %s:%s，请在绑定实例上审批（或清理该 run 的 workspace 绑定后重试）", "Run %s has its workspace bound to %s:%s. Approve it on that instance, or clear its workspace binding and retry."), runID, r.WorkspaceHost, r.WorkspaceRoot)
	}
	if e.executes() {
		var err error
		r, err = e.acquireLease(r)
		if err != nil {
			return err
		}
	}
	if err := checkNodeExpectation(r, expected); err != nil {
		return err
	}
	if err := forbidClosedGongfengIssue(e.repo, r); err != nil {
		return err
	}
	n := r.Nodes[nodeID]
	if n == nil || n.Status != "waiting_approval" || (!r.AcceptsApproval() && !stalePauseAtGate(r, n)) {
		return fmt.Errorf("node is not waiting for approval")
	}
	if n.RecoveryKind() != "" || n.AwaitingRetryDecision() {
		return fmt.Errorf("%s", lang.Text("节点执行失败，请先恢复执行", "This step failed; recover the run before approving."))
	}
	wf := workflowForRun(e.repo, r)
	if wf.LoopBackStep(nodeID) {
		return errLoopBackApproval(lang)
	}
	if err := hardFailureApprovalBlocker(r, wf, e, nodeID); err != nil {
		return err
	}
	var routeDecision *domain.RouteDecision
	if n.GateResult != nil {
		if n.RouteDecision != nil {
			routeDecision = n.RouteDecision
		} else {
			var definition *domain.WorkflowNode
			for i := range wf.Nodes {
				if wf.Nodes[i].ID == nodeID {
					definition = &wf.Nodes[i]
					break
				}
			}
			if definition == nil {
				return fmt.Errorf("approval node definition not found")
			}
			var err error
			routeDecision, err = e.decideNodeRoute(context.Background(), r.ID, wf, *definition, n.GateResult.Route, routingArtifactsForNode(r, nodeID))
			if err != nil {
				return err
			}
		}
	}
	// A node parked here after failing (hard failure, failed verification,
	// gate verdict fail/rework, exhausted rework budget) still carries its
	// error. An agent's own "human" question and a clean manual gate do not
	// count as failures.
	overriddenFailure := ""
	if failure := strings.TrimSpace(n.Error); failure != "" && n.Question() == "" {
		overriddenFailure = failure
	}
	n.Status = "succeeded"
	n.RouteDecision = routeDecision
	n.FinishedAt = time.Now().UTC()
	if overriddenFailure != "" {
		n.HumanOverride = &domain.HumanOverride{Kind: domain.HumanOverrideApprove, Reason: overriddenFailure, At: n.FinishedAt}
	}
	note := recordHumanContext(&r, nodeID, lang.Text("人工批准继续", "Approved to continue"), humanContext)
	decision := "# Approval\n\nApproved by a human gate.\n"
	if note != "" {
		decision += "\n" + note + "\n"
	}
	appendArtifact(&r, nodeID, n.Attempt, "decision", "decision.md", "text/markdown", []byte(decision))
	approvedMsg := lang.Text("人工门禁已通过", "Human approval passed")
	e.decisionEvent(&r, actor, nodeID, "gate.approved", approvedMsg)
	appendControlTelemetry(&r, nodeID, "gate.approved", approvedMsg)
	if routeDecision != nil {
		e.event(&r, nodeID, "route.decided", fmt.Sprintf(lang.Text("人工批准路由：%v", "Approved route: %v"), routeDecision.Values))
	}
	r.Status = "running"
	// Older clients can omit the node expectation. The run revision still
	// protects a pause or cancellation that arrived after this approval read.
	return e.persistControlDecision(runID, r, true)
}

// Pass marks a failed (or paused) node as succeeded so downstream can
// continue without re-executing it. Operators use this after onFailure=fail,
// when reject reworks are exhausted, or when a hard script is paused
// mid-execution and retrying from scratch won't help (e.g. an environment
// problem) — hard scripts can otherwise stall a run forever.
// errLoopBackApproval refuses approving or passing a step that only sends
// work back (WorkflowDefinition.LoopBackStep): its branch has nothing to
// continue to, so "continue" would end the branch and skip the real end.
func errLoopBackApproval(lang locale.Language) error {
	return fmt.Errorf("%s", lang.Text("该步骤只用于退回上游，通过后没有可继续的步骤；请重试此步骤或退回上游。", "This step only sends work back upstream and has no next step to continue to. Retry it or send the work back instead."))
}

func (e *Engine) Pass(runID, nodeID, humanContext string, expected ...NodeExpectation) error {
	return e.passAndResumeParent(nil, runID, nodeID, humanContext, expected...)
}

func (e *Engine) passAndResumeParent(actor *domain.RunActor, runID, nodeID, humanContext string, expected ...NodeExpectation) error {
	if err := e.pass(actor, runID, nodeID, humanContext, expected...); err != nil {
		return err
	}
	e.resumeParentAfterChildRecovery(runID)
	return nil
}

func (e *Engine) pass(actor *domain.RunActor, runID, nodeID, humanContext string, expected ...NodeExpectation) error {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	r, ok := e.repo.RunState(runID)
	if !ok {
		return fmt.Errorf("run not found")
	}
	lang := locale.Language(r.ExecutionContext.Language)
	if e.executes() && e.workspaceBlocked(r) {
		return fmt.Errorf(lang.Text("run %s 的工作区绑定在 %s:%s，请在绑定实例上通过该节点（或清理该 run 的 workspace 绑定后重试）", "Run %s has its workspace bound to %s:%s. Pass the step on that instance, or clear its workspace binding and retry."), runID, r.WorkspaceHost, r.WorkspaceRoot)
	}
	if e.executes() {
		var err error
		r, err = e.acquireLease(r)
		if err != nil {
			return err
		}
	}
	if err := checkNodeExpectation(r, expected); err != nil {
		return err
	}
	if err := forbidClosedGongfengIssue(e.repo, r); err != nil {
		return err
	}
	if nodeID == "" {
		nodeID = resumeNodeID(r)
	}
	n := r.Nodes[nodeID]
	if n == nil {
		return fmt.Errorf("pass node not found")
	}
	// A hard script parked at waiting_approval because a human paused the
	// run mid-execution (see nodeCancelled/pauseAt) can also be passed
	// manually: resuming would just re-run the script from scratch, which
	// doesn't help when it's stuck on something a retry can't fix.
	pausedScript := r.Status == "waiting" && r.PauseRequested && n.Status == "waiting_approval"
	if !pausedScript {
		if isLiveStatus(r.Status) {
			return fmt.Errorf("run is still active")
		}
		if r.Status != "failed" || n.Status != "failed" {
			return fmt.Errorf("only a failed node on a failed run can be passed")
		}
	}
	wf := workflowForRun(e.repo, r)
	if wf.LoopBackStep(nodeID) {
		return errLoopBackApproval(lang)
	}
	var def domain.WorkflowNode
	found := false
	for _, node := range wf.Nodes {
		if node.ID == nodeID {
			def, found = node, true
			break
		}
	}
	if !found || !isScriptNode(def) {
		return fmt.Errorf("only a failed script node can be passed")
	}
	for _, edge := range wf.Edges {
		if edge.Source == nodeID && edge.Condition != nil && n.RouteDecision == nil {
			return fmt.Errorf(lang.Text("节点 %s 尚无有效路由决策，请重试节点而不是手动通过", "Step %s has no valid routing decision yet. Retry the step instead of passing it manually."), nodeID)
		}
	}
	n.Status = "succeeded"
	n.FinishedAt = time.Now().UTC()
	if !pausedScript {
		n.HumanOverride = &domain.HumanOverride{Kind: domain.HumanOverridePass, Reason: strings.TrimSpace(n.Error), At: n.FinishedAt}
	}
	passedMsg := lang.Text("人工跳过脚本，继续下游", "Manually passed script to continue downstream")
	n.Activity = passedMsg
	note := recordHumanContext(&r, nodeID, passedMsg, humanContext)
	decisionReason := "after the node failed"
	if pausedScript {
		decisionReason = "while the run was paused mid-execution"
	}
	decision := fmt.Sprintf("# Pass\n\nManually passed by a human %s.\n", decisionReason)
	if note != "" {
		decision += "\n" + note + "\n"
	}
	appendArtifact(&r, nodeID, n.Attempt, "decision", "decision.md", "text/markdown", []byte(decision))
	e.decisionEvent(&r, actor, nodeID, "node.passed", passedMsg)
	appendControlTelemetry(&r, nodeID, "node.passed", passedMsg)
	r.CancelRequested = false
	r.PauseRequested = false
	r.Status = "running"
	markRunRelationsRunning(e.repo, r)
	return e.persistControlDecision(runID, r, len(expected) > 0)
}

// Reject is an operator's decision. On a gate parked because its agent asked
// for rework after spending the gate's MaxReworks budget, the operator may
// send the work back once more: the budget only stops agents from looping
// with nobody watching, and that parked gate offers this very action. The
// rework still counts against the gate, so the next agent verdict asking for
// rework parks on a human again. Every other gate keeps its budget, so a
// failed step cannot be sent upstream without limit.
func (e *Engine) Reject(runID string, req domain.RejectRequest, expected ...NodeExpectation) error {
	return e.reject(runID, req, false, nil, expected...)
}

// rejectWithinBudget is the agent-driven path and stays within the gate's
// MaxReworks.
func (e *Engine) rejectWithinBudget(runID string, req domain.RejectRequest, expected ...NodeExpectation) error {
	return e.reject(runID, req, true, nil, expected...)
}

// gateReworks is how often gate has sent target back in this run. Runs
// recorded before per-gate counting start every gate at zero.
func gateReworks(r domain.Run, target, gate string) int {
	if nr := r.Nodes[target]; nr != nil {
		return nr.ReworksBy[gate]
	}
	return 0
}

func (e *Engine) reject(runID string, req domain.RejectRequest, enforceBudget bool, actor *domain.RunActor, expected ...NodeExpectation) error {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	r, ok := e.repo.RunState(runID)
	if !ok {
		return fmt.Errorf("run not found")
	}
	if e.executes() && e.workspaceBlocked(r) {
		return fmt.Errorf("run %s workspace is bound to %s:%s; reject on the bound instance (or clear this run's workspace binding and retry)", runID, r.WorkspaceHost, r.WorkspaceRoot)
	}
	if e.executes() {
		var err error
		r, err = e.acquireLease(r)
		if err != nil {
			return err
		}
	}
	if err := checkNodeExpectation(r, expected); err != nil {
		return err
	}
	if err := forbidClosedGongfengIssue(e.repo, r); err != nil {
		return err
	}
	wf := workflowForRun(e.repo, r)
	target := req.TargetID
	if target == "" {
		for _, n := range wf.Nodes {
			if n.ID == req.NodeID {
				target = n.RejectTo
			}
		}
	}
	if target == "" {
		return fmt.Errorf("reject target is required")
	}
	if r.Nodes[target] == nil {
		return fmt.Errorf("reject target not found")
	}
	override := !enforceBudget && r.Nodes[req.NodeID] != nil && r.Nodes[req.NodeID].Status == "waiting_approval" && r.Nodes[req.NodeID].Activity == reworkLimitActivity
	for _, n := range wf.Nodes {
		if !override && n.ID == req.NodeID && n.MaxReworks > 0 && gateReworks(r, target, n.ID) >= n.MaxReworks {
			return fmt.Errorf("rework limit reached")
		}
	}
	if err := e.guardRoutingRoleDrift(r, target); err != nil {
		return err
	}
	reset := descendants(wf, target)
	reset[target] = true
	if req.NodeID != "" && req.NodeID != target {
		if descendants(wf, req.NodeID)[target] {
			return fmt.Errorf("reject target %s is downstream of %s", target, req.NodeID)
		}
		reset[req.NodeID] = true
	}
	if !workflowUpstreamSucceeded(wf, r, target) {
		return fmt.Errorf("reject target %s has unfinished upstream nodes", target)
	}
	markLegacyRoutingReplays(&r, reset)
	overlayLatestNodeBindings(e.repo, &r, reset)
	feedback := recordHumanContext(&r, req.NodeID, req.Reason, req.Context)
	stale, interrupted := resetNodesForRework(&r, reset, target, req.NodeID, feedback)
	e.decisionEvent(&r, actor, req.NodeID, "gate.rejected", fmt.Sprintf("Rejected back to %s: %s", target, req.Reason))
	appendControlTelemetry(&r, req.NodeID, "gate.rejected", fmt.Sprintf("Rejected back to %s: %s", target, req.Reason))
	r.Status = "running"
	e.cancelLiveChildRuns(stale)
	if err := e.persistControlDecision(runID, r, len(expected) > 0); err != nil {
		return err
	}
	e.cancelNodeExecutions(runID, interrupted)
	return nil
}

// resetNodesForRework returns every node in reset to pending so it runs again,
// counting one rework on target and handing it feedback. It reports the child
// LOOP runs the reset abandons and the nodes whose live attempt it interrupts.
// When gate is set, the rework is also charged to that gate's own budget
// (ReworksBy). Reject and the rewind before a LOOP refresh share it so a
// reset means the same thing on both paths.
func resetNodesForRework(r *domain.Run, reset map[string]bool, target, gate, feedback string) (stale []string, interrupted map[string]bool) {
	interrupted = map[string]bool{}
	for id := range reset {
		nr := r.Nodes[id]
		if nr == nil {
			continue
		}
		stale = append(stale, nr.ChildRunID)
		if nr.Status == "running" || nr.Status == "pending_input" {
			// A parallel sibling still running inside the reset range: its
			// attempt is abandoned, and the rerun must count as a new attempt
			// rather than continue the interrupted one.
			interrupted[id] = true
		}
		nr.Status = "pending"
		nr.Activity = ""
		nr.ResumeSessionID = ""
		nr.HumanOverride = nil
		nr.GateResult = nil
		nr.RouteDecision, nr.SkipReason = nil, ""
		nr.Error = ""
		nr.Output = ""
		nr.ChildRunID = ""
		nr.FinishedAt = time.Time{}
		if id == target {
			nr.ReworkCount++
			if gate != "" {
				// Copy before writing: run snapshots share node maps.
				by := make(map[string]int, len(nr.ReworksBy)+1)
				for g, n := range nr.ReworksBy {
					by[g] = n
				}
				by[gate]++
				nr.ReworksBy = by
			}
			nr.Feedback = feedback
		} else {
			nr.Feedback = ""
		}
	}
	return stale, interrupted
}

// Retry reopens a stopped workflow from a selected
// node while preserving the original run, succeeded upstream nodes, and their
// frozen artifacts. Succeeded runs may already have a cleaned workspace; those
// are revived so the operator can adjust context and replay from a node.
// A manual retry grants exactly one extra attempt when the node has exhausted
// its configured automatic attempts. Empty nodeID resumes from the interrupted node.
func (e *Engine) Retry(runID, nodeID, reason, humanContext string, expected ...NodeExpectation) error {
	return e.RetryContext(context.Background(), runID, nodeID, reason, humanContext, expected...)
}

// RetryContext reuses the caller's workspace lease while restoring a reclaimed run.
func (e *Engine) RetryContext(ctx context.Context, runID, nodeID, reason, humanContext string, expected ...NodeExpectation) error {
	if err := e.retryContext(ctx, runID, nodeID, reason, humanContext, "", expected...); err != nil {
		return err
	}
	e.resumeParentAfterChildRecoveryContext(ctx, runID)
	return nil
}

// reviveCleanedWorkspace brings a reclaimed run's workspace back before a
// control decision resets any node: it restores the saved checkpoint, clears
// the cleanup marker and drops the stale sandbox handle. A run that would only
// queue defers the restore to execution (deferred is true), which rechecks the
// marker after admission. On error nothing about the run has changed yet. The
// caller holds stateMu; the returned run is reloaded after a restore.
func (e *Engine) reviveCleanedWorkspace(ctx context.Context, r domain.Run) (domain.Run, bool, error) {
	if r.WorkspaceCleanedAt.IsZero() {
		return r, false, nil
	}
	if e.ShouldDeferRestoreUntilAdmitted(r) {
		return r, true, nil
	}
	r, err := e.reviveCleanedWorkspaceNow(ctx, r)
	return r, false, err
}

// reviveCleanedWorkspaceNow is reviveCleanedWorkspace without the admission
// deferral: the checkpoint is restored synchronously even when the run would
// queue. Decisions that must not change the run unless the restore succeeded
// (rewind+refresh) use it so a late restore failure can never strike after
// nodes or the LOOP snapshot were already rewritten.
func (e *Engine) reviveCleanedWorkspaceNow(ctx context.Context, r domain.Run) (domain.Run, error) {
	if r.WorkspaceCleanedAt.IsZero() {
		return r, nil
	}
	if err := e.restoreCheckpointBeforeExecution(ctx, r); err != nil {
		return r, err
	}
	return e.finishReviveCleanedWorkspace(r)
}

// finishReviveCleanedWorkspace is the quick tail of reviveCleanedWorkspaceNow
// once the checkpoint is back on disk: it clears the cleanup marker and drops
// the stale sandbox handle. The caller holds stateMu.
func (e *Engine) finishReviveCleanedWorkspace(r domain.Run) (domain.Run, error) {
	if current, ok := e.repo.RunState(r.ID); ok {
		r = current
	}
	if err := e.repo.ResetRunWorkspaceCleanup(r.ID); err != nil {
		return r, err
	}
	r.WorkspaceCleanedAt = time.Time{}
	if e.executes() {
		if err := e.releaseRunEnvironment(r.ID, false); err != nil {
			log.Printf("discard run sandbox %s: %v", r.ID, err)
		}
		e.sandboxes.DiscardRunContainer(context.Background(), r.ID)
	}
	return r, nil
}

// ShouldDeferRestoreUntilAdmitted avoids opening a reclaimed checkout for a
// run likely to queue. Execution rechecks the cleanup marker after admission.
func (e *Engine) ShouldDeferRestoreUntilAdmitted(run domain.Run) bool {
	if run.WorkspaceCleanedAt.IsZero() {
		return false
	}
	queued, err := e.repo.RunWouldQueueOnAdmission(run)
	return err == nil && queued
}

// cancelLiveChildRuns stops child LOOP runs whose parent node was reset and no
// longer references them, so they neither keep working nor hold a workspace.
// Callers hold stateMu and Cancel settles through updateRun, which takes it
// too, so the cancellation runs once the caller has released the lock.
func (e *Engine) cancelLiveChildRuns(ids []string) {
	live := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "" {
			live = append(live, id)
		}
	}
	if len(live) == 0 {
		return
	}
	go func() {
		for _, id := range live {
			if child, ok := e.repo.RunState(id); ok && isLiveStatus(child.Status) {
				_ = e.Cancel(id)
			}
		}
	}()
}

// resumeParentAfterChildRecovery lets a parent that failed because of this
// child LOOP run continue once the child is retried or passed: the parent
// replays its LOOP node and follows the recovered child instead of starting a
// new one.
func (e *Engine) resumeParentAfterChildRecovery(childID string) {
	e.resumeParentAfterChildRecoveryContext(context.Background(), childID)
}

func (e *Engine) resumeParentAfterChildRecoveryContext(ctx context.Context, childID string) {
	child, ok := e.repo.RunState(childID)
	if !ok {
		return
	}
	parentID := strings.TrimSpace(child.ExecutionContext.ParentRunID)
	nodeID := strings.TrimSpace(child.ExecutionContext.ParentNodeID)
	if parentID == "" || nodeID == "" {
		return
	}
	parent, ok := e.repo.RunState(parentID)
	if !ok || parent.Status != "failed" {
		return
	}
	nr := parent.Nodes[nodeID]
	if nr == nil || nr.ChildRunID != childID || nr.Status != "failed" {
		return
	}
	pointsAtChild := false
	for _, node := range parent.WorkflowSnapshot.Nodes {
		if node.ID == nodeID {
			pointsAtChild = strings.TrimSpace(node.SOPWorkflowID) == child.WorkflowID
		}
	}
	if !pointsAtChild {
		return
	}
	if err := e.retryContext(ctx, parentID, nodeID, "Child LOOP "+childID+" recovered; parent flow reattached", "", childID); err != nil {
		log.Printf("resume parent %s after child %s recovery: %v", parentID, childID, err)
		return
	}
	e.resumeParentAfterChildRecoveryContext(ctx, parentID)
}

func (e *Engine) retryContext(ctx context.Context, runID, nodeID, reason, humanContext, keepChildRunID string, expected ...NodeExpectation) error {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	r, ok := e.repo.RunState(runID)
	if !ok {
		return fmt.Errorf("run not found")
	}
	if e.executes() && e.workspaceBlocked(r) {
		return fmt.Errorf("run %s workspace is bound to %s:%s; retry on the bound instance (or clear this run's workspace binding and retry)", runID, r.WorkspaceHost, r.WorkspaceRoot)
	}
	if e.executes() {
		var err error
		r, err = e.acquireLease(r)
		if err != nil {
			return err
		}
	}
	if err := checkNodeExpectation(r, expected); err != nil {
		return err
	}
	if err := forbidClosedGongfengIssue(e.repo, r); err != nil {
		return err
	}
	explicitNode := nodeID != ""
	if nodeID == "" {
		nodeID = resumeNodeID(r)
	}
	if nodeID == "" {
		if allSinksSkippedJoin(r) {
			return fmt.Errorf("No node can be retried: the last step was skipped by a conditional join rule; check the join rule or rerun from the node that produced the routing decision")
		}
		return fmt.Errorf("No node can be retried; check why the run failed, or rerun a specified node")
	}
	if r.Nodes[nodeID] == nil {
		return fmt.Errorf("retry node not found")
	}
	if len(r.WorkflowSnapshot.Nodes) > 0 {
		found := false
		for _, node := range r.WorkflowSnapshot.Nodes {
			if node.ID == nodeID {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("retry node is not in the current LOOP")
		}
	}
	nodeStatus := r.Nodes[nodeID].Status
	waitingRetry := r.Status == "waiting" && nodeStatus == "waiting_approval"
	replaySucceeded := r.Status == "succeeded"
	if r.Status == "running" || r.HasActiveNode() {
		return fmt.Errorf("run is still active")
	}
	if r.Status != "waiting" && r.Status != "failed" && r.Status != "cancelled" && !replaySucceeded {
		return fmt.Errorf("only failed, cancelled, waiting, or succeeded replay decisions can be resumed")
	}
	if explicitNode && !replayUpstreamSucceeded(r, nodeID) {
		return fmt.Errorf("cannot replay node %s: an upstream node has not succeeded", nodeID)
	}
	cleaned := !r.WorkspaceCleanedAt.IsZero()
	if !explicitNode && !replaySucceeded && (r.Status == "cancelled" || cleaned && !e.hasSavedWorkspaceCheckpoint(runID)) {
		return fmt.Errorf("run workspace has been cleaned or scheduled for cleanup; this run can no longer be retried")
	}
	reset := descendants(r.WorkflowSnapshot, nodeID)
	reset[nodeID] = true
	wholeWorkflow := len(reset) >= len(r.WorkflowSnapshot.Nodes)
	// Revive parallel branches interrupted by cancellation, without treating
	// them as part of the whole-workflow checkout reset.
	var revived []string
	for _, node := range r.WorkflowSnapshot.Nodes {
		if !reset[node.ID] && r.Nodes[node.ID] != nil && r.Nodes[node.ID].Status == "cancelled" {
			revived = append(revived, node.Name)
			reset[node.ID] = true
			for id := range descendants(r.WorkflowSnapshot, node.ID) {
				reset[id] = true
			}
		}
	}
	if err := e.guardRoutingRoleDrift(r, nodeID); err != nil {
		return err
	}
	if err := e.validateExecutionReconnect(r, nodeID); err != nil {
		return err
	}
	r, deferRestore, err := e.reviveCleanedWorkspace(ctx, r)
	if err != nil {
		return err
	}
	for i := range r.WorkflowSnapshot.Nodes {
		n := &r.WorkflowSnapshot.Nodes[i]
		if n.ID == nodeID && n.MaxAttempts <= r.Nodes[nodeID].Attempt {
			n.MaxAttempts = r.Nodes[nodeID].Attempt + 1
		}
	}
	if strings.TrimSpace(reason) == "" {
		if waitingRetry {
			reason = "Retry after human confirmation when conversation turns were exhausted"
		} else if replaySucceeded || explicitNode {
			// The chatbot's retry card names the failed node without a
			// reason; falling back to "Continue from interruption" there would
			// label the event "Rerun from the specified node: Continue from
			// interruption".
			reason = "Rerun from the specified node"
		} else {
			reason = "Continue from interruption"
		}
	}
	if e.executes() && !deferRestore && wholeWorkflow {
		// Replaying the whole LOOP against the previous attempt's container
		// inherits whatever that attempt broke or filled up, and the container
		// would otherwise survive until the run finally succeeds. Dropping the
		// handle first releases the workspace flock so the removal is safe;
		// ensureStarted rebuilds a clean container on the next exec.
		if err := e.releaseRunEnvironment(runID, false); err != nil {
			log.Printf("discard run sandbox %s: %v", runID, err)
		}
		e.sandboxes.DiscardRunContainer(context.Background(), runID)
	}
	markLegacyRoutingReplays(&r, reset)
	overlayLatestNodeBindings(e.repo, &r, reset)
	for _, node := range r.WorkflowSnapshot.Nodes {
		if node.ID == nodeID && isScriptNode(node) {
			humanContext = ""
			break
		}
	}
	note := recordHumanContext(&r, nodeID, reason, humanContext)
	var stale []string
	for id := range reset {
		if nr := r.Nodes[id]; nr != nil {
			if nr.ChildRunID != keepChildRunID {
				stale = append(stale, nr.ChildRunID)
			}
			nr.Status = "pending"
			nr.RouteDecision, nr.SkipReason = nil, ""
			nr.HumanOverride = nil
			nr.Error = ""
			nr.Output = ""
			nr.ChildRunID = ""
			if id == nodeID {
				nr.ChildRunID = keepChildRunID
			}
			nr.FinishedAt = time.Time{}
			if id == nodeID {
				nr.Feedback = note
			} else {
				nr.Feedback = ""
			}
		}
	}
	retryLabel := "Continue from interruption"
	if explicitNode {
		retryLabel = "Rerun from the specified node"
	}
	actor := actorOf(ctx)
	e.decisionEvent(&r, actor, nodeID, "node.retry_requested", labelRetryMessage(retryLabel, note))
	if len(revived) > 0 {
		e.decisionEvent(&r, actor, "", "node.retry_requested", "Also restoring cancelled parallel branches: "+strings.Join(revived, ", "))
	}
	appendControlTelemetry(&r, nodeID, "node.retry_requested", labelRetryMessage(retryLabel, reason))
	r.CancelRequested = false
	r.PauseRequested = false
	r.Status = "running"
	if issueID := r.ExecutionContext.IssueID; issueID != "" {
		if issue, found := e.repo.Issue(issueID); found && issue.Status != "done" && issue.Status != "closed" {
			issue.Status = "in_progress"
			issue.UpdatedAt = time.Now().UTC()
			_ = e.repo.PutIssue(issue)
		}
	}
	if taskID := r.ExecutionContext.TaskID; taskID != "" {
		if task, found := e.repo.Task(taskID); found {
			task.Status = "running"
			task.UpdatedAt = time.Now().UTC()
			_ = e.repo.PutTask(task)
		}
	}
	e.cancelLiveChildRuns(stale)
	return e.persistControlDecision(runID, r, len(expected) > 0)
}

func allSinksSkippedJoin(r domain.Run) bool {
	if r.Status != "failed" || len(r.WorkflowSnapshot.Nodes) == 0 {
		return false
	}
	wf := workflowForRun(nil, r)
	return allRoutingFinished(wf, r) && !allSucceeded(wf, r)
}

// labelRetryMessage prefixes a retry note with how the run was resumed. The
// web and chatbot send that same wording as the reason, and Retry falls back
// to it when none is given, so a note that already opens with the label is
// kept as is rather than reading "Continue from interruption: Continue from interruption".
func labelRetryMessage(label, note string) string {
	note = strings.TrimSpace(legacyRetryText.Replace(note))
	if note == label || strings.HasPrefix(note, label+"\n") {
		return note
	}
	return label + ": " + note
}

// ResumePaused continues every node interrupted by an operator pause. It is a
// separate operation from Retry so ordinary approval gates remain untouched.
// Child LOOP runs paused together with the parent are resumed with it.
// Children resume immediately when the parent still holds its slot. After
// idle reclaim, the parent resumes them once it is admitted again.
func (e *Engine) ResumePaused(runID, humanContext string, expected ...NodeExpectation) error {
	return e.ResumePausedContext(context.Background(), runID, humanContext, expected...)
}

// ResumePausedContext retains workspace ownership while restoring a paused LOOP.
func (e *Engine) ResumePausedContext(ctx context.Context, runID, humanContext string, expected ...NodeExpectation) error {
	r, ok := e.repo.RunState(runID)
	if !ok {
		return fmt.Errorf("run not found")
	}
	if err := checkNodeExpectation(r, expected); err != nil {
		return err
	}
	if r.Status == "waiting" && r.PauseRequested {
		for _, nr := range r.Nodes {
			if !isUserPausedNode(nr) || nr.ChildRunID == "" {
				continue
			}
			child, ok := e.repo.RunState(nr.ChildRunID)
			if !ok || !child.PauseRequested {
				continue
			}
			switch child.Status {
			case "running":
				return fmt.Errorf("Child LOOP %s is still stopping its current task; try continuing later", child.ID)
			case "waiting":
				if !resumeChildrenAfterAdmission(r) {
					if err := e.ResumePausedContext(ctx, child.ID, humanContext); err != nil {
						return fmt.Errorf("continue child LOOP %s: %w", child.ID, err)
					}
				}
			}
		}
	}
	if !e.ShouldDeferRestoreUntilAdmitted(r) {
		if err := e.RestoreConversationWorkspaceIfNeeded(ctx, runID); err != nil {
			return err
		}
	}
	return e.resumePaused(actorOf(ctx), runID, humanContext, expected...)
}

func resumeChildrenAfterAdmission(run domain.Run) bool {
	return run.AdmissionState == "released" || run.AdmissionState == "unstarted" || !run.WorkspaceCleanedAt.IsZero()
}

const resumePausedChildActivity = "Waiting to continue child LOOP"

// legacyResumePausedChildActivity is the same marker stored before the LOOP
// rename. A parent paused on that build still resumes its child.
const legacyResumePausedChildActivity = "Waiting to continue child SOP"

func isResumePausedChildActivity(activity string) bool {
	return activity == resumePausedChildActivity || activity == legacyResumePausedChildActivity
}

// childRunIDs lists the child LOOP runs referenced by the run's LOOP nodes.
func childRunIDs(r domain.Run) []string {
	ids := make([]string, 0)
	for _, nr := range r.Nodes {
		if nr != nil && nr.ChildRunID != "" {
			ids = append(ids, nr.ChildRunID)
		}
	}
	sort.Strings(ids)
	return ids
}

func (e *Engine) resumePaused(actor *domain.RunActor, runID, humanContext string, expected ...NodeExpectation) error {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	r, ok := e.repo.RunState(runID)
	if !ok {
		return fmt.Errorf("run not found")
	}
	if err := checkNodeExpectation(r, expected); err != nil {
		return err
	}
	if r.Status != "waiting" || !r.PauseRequested {
		return fmt.Errorf("run is not paused")
	}
	if e.executes() && e.workspaceBlocked(r) {
		return fmt.Errorf("run %s workspace is bound to %s:%s; continue on the bound instance", runID, r.WorkspaceHost, r.WorkspaceRoot)
	}
	activeRunnerTasks, err := e.repo.ActiveRunnerTasksForRun(runID)
	if err != nil {
		return fmt.Errorf("check runner tasks: %w", err)
	}
	if len(activeRunnerTasks) > 0 {
		return fmt.Errorf("The executor machine is still stopping the current task; wait for the remote process to exit before continuing")
	}
	paused := pauseCheckpoints(r)
	if len(paused) == 0 {
		// A pause flag left on a run parked at an ordinary human gate is stale:
		// the pause raced with the gate (or outlived a crash window), and the
		// gate already stops the run at a human decision. Drop the flag so the
		// decision becomes available again — resume must not approve the gate.
		if !r.CancelRequested && parkedAtOrdinaryGate(r) {
			r.PauseRequested = false
			e.decisionEvent(&r, actor, "", "run.resumed", "已解除暂停：运行仍在等待人工确认")
			appendControlTelemetry(&r, "", "run.resumed", "已解除暂停：运行仍在等待人工确认")
			if err := e.repo.PutRunAtRevision(r, r.Revision); err != nil {
				return err
			}
			e.publish(runID)
			return nil
		}
		// Pause can land after the active step has already finished: the last
		// node succeeded and the scheduler exited, or group collaboration was
		// already idle. The pause flag is set, but no node is parked at
		// waiting_approval. Continue that graph instead of failing. Ordinary
		// human gates stay blocked — they are not a pause checkpoint.
		resumed, err := resumeUnpausedGraph(&r)
		if err != nil {
			return err
		}
		if !resumed {
			return fmt.Errorf("paused node not found")
		}
		if e.executes() && r.Status == "running" {
			r, err = e.acquireLease(r)
			if err != nil {
				return err
			}
		}
		message := "Human confirmed; continuing the run"
		if r.IsWorkspace() && r.Status == "waiting" {
			message = "Continue free collaboration"
		}
		e.decisionEvent(&r, actor, "", "run.resumed", message)
		appendControlTelemetry(&r, "", "run.resumed", message)
		if r.Status == "running" {
			markRunRelationsRunning(e.repo, r)
		}
		return e.persistControlDecision(runID, r, len(expected) > 0)
	}
	if e.executes() {
		var err error
		r, err = e.acquireLease(r)
		if err != nil {
			return err
		}
	}
	sort.Strings(paused)
	nodes := make(map[string]domain.WorkflowNode, len(r.WorkflowSnapshot.Nodes))
	for _, node := range r.WorkflowSnapshot.Nodes {
		nodes[node.ID] = node
	}
	firstAgent := ""
	for _, id := range paused {
		if !isScriptNode(nodes[id]) {
			firstAgent = id
			break
		}
	}
	note := ""
	if firstAgent != "" && strings.TrimSpace(humanContext) != "" {
		note = recordHumanContext(&r, firstAgent, "", humanContext)
	}
	for _, id := range paused {
		nr := r.Nodes[id]
		restoredFeedback := ""
		if nr.Status == "pending" && isRestoredSOPActivity(nr.Activity) {
			restoredFeedback = nr.Feedback
		}
		nr.Status = "pending"
		nr.Error = ""
		nr.Activity = ""
		if nr.ChildRunID != "" && resumeChildrenAfterAdmission(r) {
			nr.Activity = resumePausedChildActivity
		}
		nr.FinishedAt = time.Time{}
		nr.Feedback = ""
		nr.ResumeSessionID = ""
		if !isScriptNode(nodes[id]) {
			nr.Feedback = strings.TrimSpace(restoredFeedback + "\n" + note)
			nr.ResumeSessionID = strings.TrimSpace(nr.SessionID)
		}
	}
	r.CancelRequested = false
	r.PauseRequested = false
	r.Status = "running"
	message := "Human confirmed; continuing the run"
	if note != "" {
		message = "Continuing the run after human-provided information"
	}
	e.decisionEvent(&r, actor, paused[0], "run.resumed", message)
	appendControlTelemetry(&r, paused[0], "run.resumed", message)
	markRunRelationsRunning(e.repo, r)
	return e.persistControlDecision(runID, r, len(expected) > 0)
}

// RefreshRunSOP replaces a stopped Run's frozen graph with the latest
// published LOOP. Completed nodes with the same ID keep their outcomes, new
// nodes start pending, and the already materialised sandbox stays frozen.
func (e *Engine) RefreshRunSOP(runID string) error {
	return e.RefreshRunSOPWith(runID, RefreshSOPOptions{})
}

// RefreshRunSOPWith is RefreshRunSOP with options. With RewindTo set, the
// target node and its descendants are reset for rework first (clearing the
// routing decisions that block a refresh), the graph is swapped, and the run
// continues — under one stateMu hold and lease so the scheduler can never
// start the target on the old graph. Only restoring a reclaimed workspace
// happens before, outside stateMu (see RefreshRunSOPWithContext). Any failure
// leaves the run's nodes and LOOP untouched.
func (e *Engine) RefreshRunSOPWith(runID string, opts RefreshSOPOptions) error {
	return e.RefreshRunSOPWithContext(context.Background(), runID, opts)
}

// refreshRewindRestoreTimeout bounds restoring a reclaimed workspace for a
// rewind+refresh. The restore no longer follows the caller's connection, so a
// client that gives up (the MCP client stops waiting after 60s) does not abort
// a multi-repository restore half way; this is its own upper bound instead.
const refreshRewindRestoreTimeout = 15 * time.Minute

// RefreshRunSOPWithContext is RefreshRunSOPWith with the caller's context. A
// rewind on a reclaimed run restores the saved workspace checkpoint (reusing
// the caller's workspace lease, like RetryContext) once the rewind target is
// validated and before any node is reset; a run without a saved checkpoint is
// refused with workspace_reclaimed.
//
// The restore can take minutes, so it runs in three phases: the request is
// validated under stateMu, the checkpoint is restored without stateMu on a
// context detached from the caller's cancellation, and then stateMu is taken
// again, the run is reloaded and every check is repeated before nodes are
// reset and the LOOP is swapped. Other runs are never blocked by the restore,
// and a client that disconnects does not abort it.
func (e *Engine) RefreshRunSOPWithContext(ctx context.Context, runID string, opts RefreshSOPOptions) error {
	var restored time.Time
	if rewindTo := strings.TrimSpace(opts.RewindTo); rewindTo != "" {
		var err error
		if restored, err = e.restoreForRefreshRewind(ctx, runID, rewindTo); err != nil {
			return err
		}
	}
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	return e.refreshRunSOPLocked(ctx, runID, opts, restored)
}

// refreshRewindPreflight runs the checks of a rewind+refresh before its
// restore, in the same order and with the same errors as the locked phase,
// and takes the run lease so only the owning instance restores. It changes no
// node or snapshot. The caller holds stateMu.
func (e *Engine) refreshRewindPreflight(r domain.Run, rewindTo string) (domain.Run, error) {
	if err := refreshStoppedError(r); err != nil {
		return r, err
	}
	if e.reclaimedWithoutCheckpoint(r) {
		return r, errWorkspaceReclaimedNoCheckpoint()
	}
	if e.executes() {
		if e.workspaceBlocked(r) {
			return r, fmt.Errorf("run %s workspace is bound to %s:%s; update the LOOP on the bound instance (or clear this run's workspace binding and retry)", r.ID, r.WorkspaceHost, r.WorkspaceRoot)
		}
		var err error
		if r, err = e.acquireLease(r); err != nil {
			return r, err
		}
	}
	if err := forbidClosedGongfengIssue(e.repo, r); err != nil {
		return r, err
	}
	latest, ok := latestWorkflowDefinition(e.repo, r.WorkflowID)
	if !ok {
		return r, fmt.Errorf("workflow not found")
	}
	if r.WorkflowSnapshot.Version == latest.Version && r.WorkflowSnapshot.Revision == latest.Revision {
		return r, errRefreshUpToDate()
	}
	_, err := e.checkRewindCandidate(r, latest, rewindTo)
	return r, err
}

func errWorkspaceReclaimedNoCheckpoint() error {
	return apperr.New(apperr.Conflict, "The run workspace has been reclaimed and has no saved checkpoint, so it cannot rewind before updating its LOOP; rerun from a node first to restore the workspace").With("code", "workspace_reclaimed")
}

func errRefreshUpToDate() error {
	return apperr.New(apperr.Conflict, "The run already uses the latest LOOP; rerun from a node instead").With("code", "up_to_date")
}

// restoreForRefreshRewind is the unlocked restore phase of a rewind+refresh.
// It validates the rewind under stateMu, then restores a reclaimed run's
// checkpoint with stateMu released and on a context that ignores the caller's
// cancellation (keeping its values, such as the actor), unless the caller
// lends its own workspace lease (see DetachedWorkspaceRestoreContext).
// It returns the cleanup marker the restore answered, or zero when the run
// was not reclaimed. A busy workspace is a retryable workspace_busy conflict
// and is not recorded; any other failed restore is recorded on the run and
// returned as a workspace_restore_failed conflict. Either way nodes and the
// LOOP stay unchanged.
func (e *Engine) restoreForRefreshRewind(ctx context.Context, runID, rewindTo string) (time.Time, error) {
	e.stateMu.Lock()
	r, ok := e.repo.RunState(runID)
	if !ok {
		e.stateMu.Unlock()
		return time.Time{}, fmt.Errorf("run not found")
	}
	r, err := e.refreshRewindPreflight(r, rewindTo)
	if err != nil {
		e.stateMu.Unlock()
		return time.Time{}, err
	}
	e.stateMu.Unlock()
	cleaned := r.WorkspaceCleanedAt
	if cleaned.IsZero() {
		return time.Time{}, nil
	}
	// A borrowed caller lease keeps the restore on the caller's context (see
	// DetachedWorkspaceRestoreContext); otherwise the restore takes its own
	// lease and only its own bound stops it.
	restoreCtx, cancel := e.DetachedWorkspaceRestoreContext(ctx, runID, refreshRewindRestoreTimeout)
	defer cancel()
	restore := e.restoreCheckpointBeforeExecution
	if e.refreshRestoreHook != nil {
		restore = e.refreshRestoreHook
	}
	if err := restore(restoreCtx, r); err != nil {
		if errors.Is(err, repo.ErrWorkspaceInUse) {
			// Another operation holds the workspace for now: a transient
			// condition the client retries, not a failed restore, so nothing
			// is recorded on the run.
			return time.Time{}, apperr.Newf(apperr.Conflict, "The run workspace is in use, so it could not be restored before rewinding to %s; the LOOP was not updated, retry shortly: %v", rewindTo, err).With("code", domain.WorkspaceErrorBusy).With("retryAfterMs", 2000)
		}
		e.recordRefreshRestoreFailure(ctx, runID, rewindTo, err)
		return time.Time{}, apperr.Newf(apperr.Conflict, "Could not restore the reclaimed run workspace before rewinding to %s, so the LOOP was not updated: %v", rewindTo, err).With("code", "workspace_restore_failed")
	}
	return cleaned, nil
}

// recordRefreshRestoreFailure leaves a visible trace of a failed rewind
// restore on the run without touching its nodes, LOOP or cleanup marker.
func (e *Engine) recordRefreshRestoreFailure(ctx context.Context, runID, rewindTo string, cause error) {
	log.Printf("refresh-sop rewind restore failed for run %s: %v", runID, cause)
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	r, ok := e.repo.RunState(runID)
	if !ok {
		return
	}
	message := fmt.Sprintf("Could not restore the reclaimed workspace before rewinding to %s to update the LOOP: %v", rewindTo, cause)
	e.decisionEvent(&r, actorOf(ctx), rewindTo, "run.refresh_restore_failed", message)
	appendControlTelemetry(&r, rewindTo, "run.refresh_restore_failed", message)
	if err := e.repo.PutRun(r); err != nil {
		log.Printf("record refresh-sop restore failure for run %s: %v", runID, err)
		return
	}
	e.publish(runID)
}

// refreshRunSOPLocked is the locked phase of RefreshRunSOPWithContext.
// restored is the cleanup marker the unlocked phase already restored the
// workspace for (zero: nothing was restored). The caller holds stateMu.
func (e *Engine) refreshRunSOPLocked(ctx context.Context, runID string, opts RefreshSOPOptions, restored time.Time) error {
	r, ok := e.repo.RunState(runID)
	if !ok {
		return fmt.Errorf("run not found")
	}
	if err := refreshStoppedError(r); err != nil {
		return err
	}
	rewindTo := strings.TrimSpace(opts.RewindTo)
	if rewindTo != "" {
		if e.reclaimedWithoutCheckpoint(r) {
			return errWorkspaceReclaimedNoCheckpoint()
		}
		if e.executes() && e.workspaceBlocked(r) {
			return fmt.Errorf("run %s workspace is bound to %s:%s; update the LOOP on the bound instance (or clear this run's workspace binding and retry)", runID, r.WorkspaceHost, r.WorkspaceRoot)
		}
	}
	if e.executes() {
		var err error
		r, err = e.acquireLease(r)
		if err != nil {
			return err
		}
	}
	if rewindTo != "" {
		if err := forbidClosedGongfengIssue(e.repo, r); err != nil {
			return err
		}
	}
	latest, ok := latestWorkflowDefinition(e.repo, r.WorkflowID)
	if !ok {
		return fmt.Errorf("workflow not found")
	}
	previousVersion, previousRevision := r.WorkflowSnapshot.Version, r.WorkflowSnapshot.Revision
	if previousVersion == latest.Version && previousRevision == latest.Revision {
		if rewindTo != "" {
			return errRefreshUpToDate()
		}
		return nil
	}
	var (
		rewind *RewindCandidate
		stale  []string
	)
	if rewindTo != "" {
		candidate, err := e.checkRewindCandidate(r, latest, rewindTo)
		if err != nil {
			return err
		}
		rewind = &candidate
		// The checkpoint was restored before any node is reset, even when the
		// run would queue, so a failed restore leaves the run exactly as it
		// was instead of failing later at admission after the rewind was saved.
		// A run reclaimed again since then (or not seen as reclaimed by that
		// phase) is refused rather than restored while stateMu is held; no
		// restore failed, so it has its own code.
		if !r.WorkspaceCleanedAt.IsZero() && (restored.IsZero() || !r.WorkspaceCleanedAt.Equal(restored)) {
			return apperr.New(apperr.Conflict, "The run workspace was reclaimed again while the LOOP update was being prepared; retry the update").With("code", "workspace_reclaimed_during_refresh")
		}
		// After a restore, clear the cleanup marker and drop the stale sandbox
		// handle even when the marker was already cleared meanwhile, exactly
		// as the restore used to do under one stateMu hold.
		if !restored.IsZero() {
			if r, err = e.finishReviveCleanedWorkspace(r); err != nil {
				return err
			}
		}
		reset := map[string]bool{}
		for _, id := range candidate.Resets {
			reset[id] = true
		}
		reason := strings.TrimSpace(opts.Reason)
		if reason == "" {
			reason = "Rewound to update the LOOP"
		}
		markLegacyRoutingReplays(&r, reset)
		stale, _ = resetNodesForRework(&r, reset, rewindTo, candidate.gate, recordHumanContext(&r, rewindTo, reason, ""))
	}
	// Routing decisions refer to edges of the frozen snapshot; see
	// refreshBlockers. After a rewind they must all be gone, which the server
	// checks again here rather than trusting the candidate list.
	if blocker := refreshBlockers(r, latest); blocker != nil {
		if rewind != nil {
			return apperr.Newf(apperr.Invalid, "Rewinding to %s does not clear what blocks the LOOP update: %s", rewindTo, blocker.message).With("code", "rewind_insufficient")
		}
		return e.refreshBlockedError(r, latest, blocker)
	}
	// A graph/role update must not silently replace the environment underneath
	// an existing workspace. A new Run will pick up the latest sandbox asset.
	latest.SandboxProfileID = r.WorkflowSnapshot.SandboxProfileID
	latest.AutoSelectSandbox = r.WorkflowSnapshot.AutoSelectSandbox
	latest.SandboxSnapshot = r.WorkflowSnapshot.SandboxSnapshot
	latest, err := configureBaselineAlignCLI(latest)
	if err != nil {
		return err
	}
	latest, err = domain.AttachPreviewBuild(latest)
	if err != nil {
		return err
	}
	// The refreshed graph keeps the run's checkout, so it may not bind elsewhere.
	bound := r.ExecutionContext
	bound.WorkflowRunnerPinned = true
	if err := e.applyWorkflowRunnerBinding(latest, &bound); err != nil {
		return err
	}
	if nodeID := missingRouteDecision(latest, r); nodeID != "" {
		return fmt.Errorf("Cannot refresh the SOP: completed node %q needs a routing decision in the new SOP; create a new Run or adjust the SOP", nodeID)
	}
	if rewind != nil && !workflowUpstreamSucceeded(latest, r, rewindTo) {
		return apperr.Newf(apperr.Invalid, "Node %s has unfinished upstream nodes in the latest LOOP, so the run cannot rewind to it", rewindTo).With("code", "rewind_invalid")
	}
	// Every remaining decision passed refreshBlockers, so its node and edges
	// are unchanged; rewrite its edge keys onto latest before the swap.
	kept := remapRouteDecisions(&r, latest)
	for _, node := range latest.Nodes {
		if r.Nodes[node.ID] == nil {
			r.Nodes[node.ID] = &domain.NodeRun{NodeID: node.ID, Status: "pending"}
		}
	}
	latest.RoutingRoleFingerprints = captureRoutingRoleFingerprints(e.repo, latest)
	r.WorkflowSnapshot = latest
	message := fmt.Sprintf("Updated to the latest LOOP: v%d #%d → v%d #%d (keeping the current run environment)", previousVersion, previousRevision, latest.Version, latest.Revision)
	if rewind != nil {
		rewound := fmt.Sprintf("Rewound to %s before updating the LOOP; reset: %s", rewindTo, strings.Join(rewind.Resets, ", "))
		e.decisionEvent(&r, actorOf(ctx), rewindTo, "run.rewound_for_refresh", rewound)
		appendControlTelemetry(&r, rewindTo, "run.rewound_for_refresh", rewound)
		message += "; rewound to " + rewindTo
	}
	if len(kept) > 0 {
		message += "; kept routing decisions of " + strings.Join(kept, ", ")
	}
	e.event(&r, "", "run.workflow_refreshed", message)
	appendControlTelemetry(&r, "", "run.workflow_refreshed", message)
	if rewind == nil {
		if err := e.repo.PutRun(r); err != nil {
			return err
		}
		e.publish(runID)
		return nil
	}
	r.Status = "running"
	// Like Reject, stop the reset gates' child LOOPs before the run resumes so
	// the replayed node never races a stale child that is still working.
	e.cancelLiveChildRuns(stale)
	return e.persistControlDecision(runID, r, false)
}

func isUserPausedNode(nr *domain.NodeRun) bool {
	if nr == nil || nr.Status != "waiting_approval" {
		return false
	}
	activity := strings.ToLower(nr.Activity)
	return strings.Contains(nr.Activity, "用户暂停") || strings.Contains(activity, "paused by user") || strings.Contains(activity, "paused by the user")
}

// isRestoredSOPActivity recognizes the pending checkpoint left when a run
// switches back from group mode to its SOP, in either recorded language.
func isRestoredSOPActivity(activity string) bool {
	return activity == "切回 SOP，等待继续" || activity == "Switched back to SOP; waiting to continue"
}

// pauseCheckpoints lists the nodes the resume flow treats as pause landing
// points: nodes parked by a user pause, plus a pending restored-SOP
// checkpoint. Ordinary human gates are deliberately absent — a gate is a
// decision point, not a pause checkpoint.
func pauseCheckpoints(r domain.Run) []string {
	paused := make([]string, 0)
	for id, nr := range r.Nodes {
		if isUserPausedNode(nr) {
			paused = append(paused, id)
		}
	}
	// Returning from group mode deliberately leaves a pending LOOP node,
	// rather than an interrupted worker. Recognize that explicit checkpoint,
	// including records created before this fix, without treating ordinary
	// human gates as checkpoints.
	if len(paused) == 0 && !r.IsWorkspace() {
		for i := len(r.Events) - 1; i >= 0; i-- {
			ev := r.Events[i]
			if ev.Type == "group.sop_restored" {
				if nr := r.Nodes[ev.NodeID]; nr != nil && nr.Status == "pending" && isRestoredSOPActivity(nr.Activity) && replayUpstreamSucceeded(r, ev.NodeID) {
					paused = append(paused, ev.NodeID)
				}
				break
			}
		}
	}
	return paused
}

// parkedAtOrdinaryGate reports whether the run is stopped at a waiting human
// decision that is not a pause checkpoint: an ordinary gate (or a similar
// waiting_approval node) with nothing a pause could still interrupt. A pause
// landing in that state is superseded by the gate — keeping the flag set would
// block the very decision the gate is waiting for.
func parkedAtOrdinaryGate(r domain.Run) bool {
	return !r.HasActiveNode() && hasWaiting(r.WorkflowSnapshot, r) && len(pauseCheckpoints(r)) == 0
}

// stalePauseAtGate reports whether a pending pause flag must not block
// approving node n. A pause that parked a checkpoint anywhere keeps the gate
// closed: resume (or Pass for scripts) is that checkpoint's designated
// continuation. A flag with no checkpoint left behind only raced with the
// gate; the approval must go through and clear it, mirroring Reject.
func stalePauseAtGate(r domain.Run, n *domain.NodeRun) bool {
	if !r.PauseRequested || r.CancelRequested {
		return false
	}
	if r.Status != "running" && r.Status != "waiting" {
		return false
	}
	return !isUserPausedNode(n) && parkedAtOrdinaryGate(r)
}

// resumeUnpausedGraph clears a pause that did not interrupt a node.
// A human gate still blocks: resume must not approve it. Otherwise a finished
// LOOP goes back to the scheduler so it can settle, pending work continues,
// and an idle group returns to waiting for the next task.
func resumeUnpausedGraph(r *domain.Run) (bool, error) {
	if r == nil {
		return false, fmt.Errorf("run not found")
	}
	wf := r.WorkflowSnapshot
	if hasWaiting(wf, *r) {
		return false, nil
	}
	for _, n := range wf.Nodes {
		if r.Nodes[n.ID] == nil {
			return false, nil
		}
	}
	ready := readyNodes(wf, *r)
	r.CancelRequested = false
	r.PauseRequested = false
	if r.IsWorkspace() && len(ready) == 0 {
		r.Status = "waiting"
		return true, nil
	}
	if len(ready) > 0 || allSucceeded(wf, *r) || hasFailed(wf, *r) {
		r.Status = "running"
		return true, nil
	}
	return false, nil
}

func isScriptNode(node domain.WorkflowNode) bool {
	return node.Type == "script" || node.Type == "command"
}

func markRunRelationsRunning(st *repo.Store, r domain.Run) {
	if issueID := r.ExecutionContext.IssueID; issueID != "" {
		if issue, found := st.Issue(issueID); found && issue.Status != "done" && issue.Status != "closed" {
			issue.Status = "in_progress"
			issue.UpdatedAt = time.Now().UTC()
			_ = st.PutIssue(issue)
		}
	}
	if taskID := r.ExecutionContext.TaskID; taskID != "" {
		if task, found := st.Task(taskID); found {
			task.Status = "running"
			task.UpdatedAt = time.Now().UTC()
			_ = st.PutTask(task)
		}
	}
}

func (e *Engine) DeclineRetry(runID, nodeID string, expected ...NodeExpectation) error {
	return e.declineRetry(nil, runID, nodeID, expected...)
}

func (e *Engine) declineRetry(actor *domain.RunActor, runID, nodeID string, expected ...NodeExpectation) error {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	r, ok := e.repo.RunState(runID)
	if !ok {
		return fmt.Errorf("run not found")
	}
	if err := checkNodeExpectation(r, expected); err != nil {
		return err
	}
	n := r.Nodes[nodeID]
	if n == nil || n.Status != "waiting_approval" {
		return fmt.Errorf("node is not waiting for approval")
	}
	n.Status = "failed"
	if strings.TrimSpace(n.Error) == "" {
		n.Error = "Conversation turns exhausted; human chose not to retry"
	}
	n.Activity = "Human chose not to retry"
	n.FinishedAt = time.Now().UTC()
	e.decisionEvent(&r, actor, nodeID, "agent.turns.declined", "Human chose not to retry this node")
	appendControlTelemetry(&r, nodeID, "agent.turns.declined", "Human chose not to retry this node")
	r.Status = "failed"
	var err error
	if len(expected) > 0 {
		err = e.repo.PutRunAtRevision(r, r.Revision)
	} else {
		err = e.repo.PutRun(r)
	}
	if err != nil {
		return err
	}
	e.publish(runID)
	return nil
}

func overlayLatestNodeBindings(st *repo.Store, r *domain.Run, nodeIDs map[string]bool) {
	if st == nil || r == nil || len(nodeIDs) == 0 {
		return
	}
	// A frozen artifact condition resolves a contract by name, so pair this node
	// with a newer role and the agent may write the renamed artifact while the
	// edge still looks for the old one and quietly takes the default branch. The
	// whole binding stays frozen for such a node: role, executor, prompt and
	// contract have to move together to stay coherent. Other nodes in the same
	// conditional workflow keep refreshing, and a workflow without artifact
	// conditions keeps the historical overlay.
	frozenNodes := frozenArtifactContractSources(r.WorkflowSnapshot)
	latest, ok := latestWorkflowDefinition(st, r.WorkflowID)
	if !ok {
		return
	}
	byID := map[string]domain.WorkflowNode{}
	for _, n := range latest.Nodes {
		byID[n.ID] = n
	}
	for i := range r.WorkflowSnapshot.Nodes {
		n := &r.WorkflowSnapshot.Nodes[i]
		if !nodeIDs[n.ID] || frozenNodes[n.ID] {
			continue
		}
		src, ok := byID[n.ID]
		if !ok {
			continue
		}
		if n.AgentID != src.AgentID || n.ExecutorID != src.ExecutorID {
			delete(r.WorkflowSnapshot.ExecutorDefaults, n.ID)
		}
		n.AgentID, n.ExecutorID = src.AgentID, src.ExecutorID
		n.NodePrompt = src.NodePrompt
		n.ArtifactOutputs = src.ArtifactOutputs
		n.OnFailure, n.RejectTo = src.OnFailure, src.RejectTo
		n.RetryStrategy, n.CarryOver = src.RetryStrategy, src.CarryOver
		if src.MaxAttempts > n.MaxAttempts {
			n.MaxAttempts = src.MaxAttempts
		}
		if src.MaxReworks > n.MaxReworks {
			n.MaxReworks = src.MaxReworks
		}
	}
	// A frozen binding keeps part of the snapshot on its old revision, so the
	// version stamp must not claim the graph is fully up to date: RefreshRunSOP
	// treats an equal version as "nothing to do" and would leave the frozen
	// binding behind for good.
	if len(frozenNodes) == 0 && latest.Version > r.WorkflowSnapshot.Version {
		r.WorkflowSnapshot.Version = latest.Version
	}
}

// frozenArtifactContractSources lists the nodes whose artifact contracts an
// edge condition resolves by name at run time. Their whole binding is frozen so
// the contract cannot drift away from the role that produces it.
func frozenArtifactContractSources(wf domain.WorkflowDefinition) map[string]bool {
	frozen := map[string]bool{}
	for _, edge := range wf.Edges {
		if edge.Condition != nil && edge.Condition.Type == "artifact" {
			frozen[edge.Source] = true
		}
	}
	return frozen
}

func resumeNodeID(r domain.Run) string {
	wf := r.WorkflowSnapshot
	order := make([]string, 0, len(wf.Nodes))
	for _, n := range wf.Nodes {
		order = append(order, n.ID)
	}
	if len(order) == 0 {
		for id := range r.Nodes {
			order = append(order, id)
		}
	}
	for _, id := range order {
		if nr := r.Nodes[id]; nr != nil && (nr.Status == "cancelled" || nr.Status == "failed") {
			return id
		}
	}
	ready := readyNodes(wf, r)
	if len(ready) > 0 {
		return ready[0].ID
	}
	// Fallback: pick the first node that has neither succeeded nor been skipped (e.g. a node
	// still running after cancel/interrupt). Skipped is a terminal state of conditional routing
	// or join rules; retrying it does not change the upstream routing decision and only yields
	// skipped again, so it cannot serve as a retry starting point.
	for _, id := range order {
		if nr := r.Nodes[id]; nr != nil && nr.Status != "succeeded" && nr.Status != "skipped" {
			return id
		}
	}
	return ""
}

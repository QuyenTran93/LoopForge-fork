package engine

import (
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/locale"
)

// workBranchRemoteTipCommand prints the work branch tip on origin, or an empty
// line when the branch was never pushed. It uses the same ls-remote probe as
// mrPendingCommand, in the node's execution target.
const workBranchRemoteTipCommand = `refs="$(git ls-remote origin "refs/heads/$AGENTFLOW_WORK_BRANCH")" || exit 2
printf '%s\n' "$refs" | cut -f1`

// gateDeferProbe reports whether a repository's work branch already exists on
// its remote. An error means the check could not run.
type gateDeferProbe func(domain.RepositoryContext) (bool, error)

// gateDeferRunEligible reports whether a run may end itself with "defer": only
// a top-level LOOP attached to a requirement records a dependency and is
// rerun later. Child LOOPs, evolution replays and chat workspaces cannot.
func gateDeferRunEligible(run domain.Run) bool {
	return strings.TrimSpace(run.ExecutionContext.IssueID) != "" &&
		strings.TrimSpace(run.ExecutionContext.ParentRunID) == "" &&
		!run.ExecutionContext.IsEvolutionReplay() &&
		!run.IsWorkspace()
}

// gateDeferOffered reports whether the gate instruction lists "defer" for a
// node of run: the run must be eligible and the machine executing the agent
// must ship a gate MCP server that accepts defer. Local execution uses this
// build's gate server, which always does.
func (e *Engine) gateDeferOffered(run domain.Run) bool {
	if !gateDeferRunEligible(run) {
		return false
	}
	runnerID := e.defaultExecutionRunner(run)
	if runnerID == "" {
		return true
	}
	runner, ok := e.repo.Runner(runnerID)
	return ok && runner.SupportsGateDefer()
}

// gateDeferRejection is a defer request the platform refuses; the node then
// waits for a person instead.
type gateDeferRejection struct{ reason string }

func (r gateDeferRejection) Error() string { return r.reason }

func rejectDefer(format string, args ...any) error {
	return gateDeferRejection{reason: fmt.Sprintf(format, args...)}
}

// applyGateDefer handles a node's "defer" decision. When the request is valid
// it records the prerequisites on the requirement, ends the run cancelled with
// a Run.Deferral and returns stop=true. When the node outcome is stale (another
// attempt or instance owns it) it also returns stop=true without side effects.
// Otherwise it returns the human decision that replaces the refused defer, with
// actionRequired explaining why.
func (e *Engine) applyGateDefer(runID string, node domain.WorkflowNode, generation, attempt int, result *domain.GateResult, probe gateDeferProbe) (bool, *domain.GateResult) {
	run, ok := e.repo.RunState(runID)
	if !ok {
		return true, nil
	}
	lang := locale.Language(run.ExecutionContext.Language)
	if !shouldCommitNodeOutcome(run, run.Nodes[node.ID], generation, attempt, false) {
		return true, nil
	}
	if !gateDeferRunEligible(run) {
		return false, downgradeGateDefer(lang, result, lang.Text("defer 只能用于关联需求的顶层 LOOP；本次运行未关联需求，请人工决定如何处理缺少的前置需求。", "defer is only available for a top-level LOOP attached to an issue; this run is not, so a person must decide how to handle the missing prerequisite."))
	}
	issueID := strings.TrimSpace(run.ExecutionContext.IssueID)
	issue, ok := e.repo.Issue(issueID)
	if !ok {
		return false, downgradeGateDefer(lang, result, lang.Text("找不到本次运行关联的需求 "+issueID+"，无法记录前置需求。", "The issue "+issueID+" this run is attached to was not found, so the prerequisite cannot be recorded."))
	}
	if count := e.consecutiveIssueDeferrals(issueID, runID); count >= domain.MaxIssueDeferrals-1 {
		return false, downgradeGateDefer(lang, result, fmt.Sprintf(lang.Text("该需求已连续推迟 %d 次，第 %d 次推迟需要人工确认前置需求是否真的缺失。", "This issue was already deferred %d times in a row; deferral %d needs a person to confirm the prerequisite is really missing."), count, count+1))
	}
	// Validate against the current graph before probing remotes, then again
	// inside the patch so a concurrent edit cannot slip a cycle through.
	if _, _, err := planGateDefer(issue, e.repo.ProjectIssues(issue.ProjectID), result.WaitFor, lang); err != nil {
		return false, downgradeGateDefer(lang, result, err.Error())
	}
	workBranches := deferWorkBranches(run.RepositoryContexts(), probe)
	now := time.Now().UTC()
	// The dependency and the run's end are one decision. The issue is patched
	// first, outside the run write so no other store write happens while the
	// run state is being mutated; the run write then re-checks that this node
	// still owns its outcome. When it does not, or the run write fails, the
	// patch is undone, so neither is kept without the other.
	patch, waited, patchErr := e.recordGateDefer(issueID, result, now, lang)
	if patchErr != nil {
		var rejection gateDeferRejection
		if !errors.As(patchErr, &rejection) {
			patchErr = fmt.Errorf(lang.Text("记录前置需求失败：%v", "Could not record the prerequisites: %v"), patchErr)
		}
		return false, downgradeGateDefer(lang, result, patchErr.Error())
	}
	waitIDs := make([]string, 0, len(waited))
	for _, dep := range waited {
		waitIDs = append(waitIDs, dep.ID)
	}
	message := "Deferred: waiting for " + issueNumberLabels(waited)
	var (
		committed bool
		others    map[string]bool
		children  []string
	)
	updated, writeErr := e.updateRunAtErr(runID, false, func(r *domain.Run) {
		committed = false
		nr := r.Nodes[node.ID]
		if !shouldCommitNodeOutcome(*r, nr, generation, attempt, false) {
			return
		}
		committed = true
		copy := *result
		nr.GateResult = &copy
		nr.Status, nr.Error, nr.Activity, nr.FinishedAt = "cancelled", "", message, now
		nr.RecoveryState = domain.RunRecoveryNone
		r.Deferral = &domain.RunDeferral{NodeID: node.ID, Reason: result.Reason, At: now, WaitFor: waitIDs, WorkBranches: workBranches}
		others = map[string]bool{}
		for id, other := range r.Nodes {
			if id != node.ID && other != nil && (other.Status == "running" || other.Status == "pending_input") {
				others[id] = true
			}
		}
		children = childRunIDs(*r)
		e.event(r, node.ID, "run.deferred", message)
	})
	if writeErr != nil {
		if err := e.revertGateDefer(issueID, patch); err != nil {
			log.Printf("defer run %s: run write failed (%v) and the dependency recorded on %s could not be removed: %v", runID, writeErr, issueID, err)
		}
		return false, downgradeGateDefer(lang, result, fmt.Sprintf(lang.Text("无法结束本次运行，已撤销记录的前置需求：%v", "The run could not be ended, so the recorded prerequisites were removed again: %v"), writeErr))
	}
	if !committed || !updated {
		// Another attempt or instance owns the node outcome; take the
		// dependency back out so nothing of this defer is kept.
		if err := e.revertGateDefer(issueID, patch); err != nil {
			log.Printf("defer run %s: node outcome is stale and the dependency recorded on %s could not be removed: %v", runID, issueID, err)
		}
		return true, nil
	}
	e.observe(runID, node.ID, domain.TelemetryEvent{Category: "verification", Name: "gate.defer.accepted", Phase: "finish", Message: message, Attributes: map[string]any{"waitFor": waitIDs, "reason": result.Reason}})
	e.cancelNodeExecutions(runID, others)
	if err := e.cancelRunnerTasksForRun(runID); err != nil {
		log.Printf("defer run %s: cancel runner tasks: %v", runID, err)
	}
	e.cancelLiveChildRuns(children)
	e.finishAt(runID, generation, "cancelled", message)
	return true, nil
}

// gateDeferPatch is what recordGateDefer added to an issue, so a failed run
// write can take exactly that back out again.
type gateDeferPatch struct {
	added     []string
	operation domain.IssueOperation
}

// recordGateDefer merges the resolved waitFor into the issue's DependsOn and
// appends the defer operation, revalidating against the current graph. It
// returns what it added and the requirements still to be delivered.
func (e *Engine) recordGateDefer(issueID string, result *domain.GateResult, now time.Time, lang locale.Language) (gateDeferPatch, []domain.Issue, error) {
	var patch gateDeferPatch
	var waited []domain.Issue
	_, err := e.repo.PatchIssue(issueID, func(stored *domain.Issue) error {
		dependsOn, unmet, err := planGateDefer(*stored, e.repo.ProjectIssues(stored.ProjectID), result.WaitFor, lang)
		if err != nil {
			return err
		}
		prior := map[string]bool{}
		for _, id := range stored.DependsOn {
			prior[strings.TrimSpace(id)] = true
		}
		patch.added = nil
		for _, id := range dependsOn {
			if !prior[id] {
				patch.added = append(patch.added, id)
			}
		}
		patch.operation = domain.IssueOperation{At: now, Actor: "LoopForge", Action: "defer", Detail: fmt.Sprintf(lang.Text("推迟，等待 %s：%s", "Deferred, waiting for %s: %s"), issueNumberLabels(unmet), result.Reason)}
		stored.DependsOn, waited = dependsOn, unmet
		stored.AppendOperation(patch.operation)
		return nil
	})
	if err != nil {
		return gateDeferPatch{}, nil, err
	}
	return patch, waited, nil
}

// revertGateDefer removes what recordGateDefer added: the new DependsOn
// entries and the defer operation. Edits made since then are kept.
func (e *Engine) revertGateDefer(issueID string, patch gateDeferPatch) error {
	if len(patch.added) == 0 && patch.operation.Action == "" {
		return nil
	}
	_, err := e.repo.PatchIssue(issueID, func(stored *domain.Issue) error {
		revertGateDeferPatch(stored, patch)
		return nil
	})
	return err
}

func revertGateDeferPatch(issue *domain.Issue, patch gateDeferPatch) {
	added := map[string]bool{}
	for _, id := range patch.added {
		added[id] = true
	}
	kept := issue.DependsOn[:0:0]
	for _, id := range issue.DependsOn {
		if !added[strings.TrimSpace(id)] {
			kept = append(kept, id)
		}
	}
	issue.DependsOn = kept
	for i := len(issue.Operations) - 1; i >= 0; i-- {
		op := issue.Operations[i]
		if op.Actor == patch.operation.Actor && op.Action == patch.operation.Action && op.Detail == patch.operation.Detail && op.At.Equal(patch.operation.At) {
			issue.Operations = append(issue.Operations[:i:i], issue.Operations[i+1:]...)
			break
		}
	}
	if len(issue.Operations) == 0 {
		// The store keeps the previous history when a write carries none, which
		// would bring the defer operation back; record the undo instead.
		issue.AppendOperation(domain.IssueOperation{Actor: patch.operation.Actor, Action: "defer_reverted", Detail: patch.operation.Detail})
	}
}

// planGateDefer resolves waitFor against the requirement's project and returns
// the merged DependsOn plus the resolved requirements that are not delivered.
// Every refusal is a gateDeferRejection with a specific reason.
func planGateDefer(issue domain.Issue, projectIssues []domain.Issue, waitFor []string, lang locale.Language) ([]string, []domain.Issue, error) {
	byID := map[string]domain.Issue{}
	byNumber := map[int]domain.Issue{}
	for _, other := range projectIssues {
		if other.ProjectID != issue.ProjectID {
			continue
		}
		byID[other.ID] = other
		if other.Number > 0 {
			byNumber[other.Number] = other
		}
	}
	seen := map[string]bool{}
	var resolved, unmet []domain.Issue
	for _, entry := range waitFor {
		ref := strings.TrimSpace(entry)
		var found domain.Issue
		var ok bool
		if n, isNumber := parseIssueNumberRef(ref); isNumber {
			found, ok = byNumber[n]
		} else {
			found, ok = byID[ref]
		}
		if !ok {
			return nil, nil, rejectDefer(lang.Text("waitFor 中的 %q 不是本项目的需求（需要 issue-… ID 或 #编号）。", "waitFor entry %q is not an issue of this project (expected an issue-… id or #number)."), ref)
		}
		if seen[found.ID] {
			continue
		}
		seen[found.ID] = true
		resolved = append(resolved, found)
		if !found.Completed() {
			unmet = append(unmet, found)
		}
	}
	if len(unmet) == 0 {
		return nil, nil, rejectDefer(lang.Text("waitFor 中的需求 %s 都已完成，没有可等待的前置需求；请人工确认真正缺少什么。", "Every issue in waitFor (%s) is already delivered, so there is nothing to wait for; a person must confirm what is really missing."), issueNumberLabels(resolved))
	}
	updated := issue
	updated.DependsOn = append([]string(nil), issue.DependsOn...)
	for _, dep := range resolved {
		updated.DependsOn = append(updated.DependsOn, dep.ID)
	}
	domain.NormalizeIssueRelations(&updated)
	if err := domain.ValidateIssueRelations(updated, projectIssues, lang); err != nil {
		return nil, nil, rejectDefer(lang.Text("无法把 %s 记为前置需求：%v", "Cannot record %s as prerequisites: %v"), issueNumberLabels(resolved), err)
	}
	return updated.DependsOn, unmet, nil
}

// parseIssueNumberRef accepts "#12" or "12".
func parseIssueNumberRef(ref string) (int, bool) {
	digits := strings.TrimPrefix(ref, "#")
	if digits == "" {
		return 0, false
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n <= 0 || strconv.Itoa(n) != digits {
		return 0, strings.HasPrefix(ref, "#")
	}
	return n, true
}

func issueNumberLabels(issues []domain.Issue) string {
	labels := make([]string, 0, len(issues))
	for _, issue := range issues {
		if issue.Number > 0 {
			labels = append(labels, "#"+strconv.Itoa(issue.Number))
		} else {
			labels = append(labels, issue.ID)
		}
	}
	return strings.Join(labels, ", ")
}

// consecutiveIssueDeferrals counts the issue's most recent tasks, newest first,
// that ended deferred, ignoring the task of the run deferring now.
func (e *Engine) consecutiveIssueDeferrals(issueID, currentRunID string) int {
	count := 0
	for _, task := range e.repo.IssueTasks(issueID) {
		if task.RunID != "" && task.RunID == currentRunID {
			continue
		}
		if task.Status == domain.TaskStatusDeferred {
			count++
			continue
		}
		if task.RunID != "" {
			if run, ok := e.repo.RunState(task.RunID); ok && run.Status == "cancelled" && run.Deferral != nil {
				count++
				continue
			}
		}
		break
	}
	return count
}

// deferWorkBranches maps repository id to work branch for every writable
// repository whose work branch exists on its remote. A failed check leaves the
// repository out: the rerun then prepares its branch like a new dispatch.
func deferWorkBranches(repositories []domain.RepositoryContext, probe gateDeferProbe) map[string]string {
	if probe == nil {
		return nil
	}
	var out map[string]string
	for _, rc := range repositories {
		branch := writableWorkBranch(rc)
		if branch == "" || strings.TrimSpace(rc.RepositoryID) == "" {
			continue
		}
		exists, err := probe(rc)
		if err != nil || !exists {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[rc.RepositoryID] = branch
	}
	return out
}

// downgradeGateDefer turns a refused defer into a human decision that keeps
// the agent's reasoning and states why the platform refused it.
func downgradeGateDefer(lang locale.Language, result *domain.GateResult, why string) *domain.GateResult {
	action := why + lang.Text("\nAgent 请求推迟，等待：", "\nThe agent asked to defer, waiting for: ") + strings.Join(result.WaitFor, ", ") +
		lang.Text("。理由：", ". Reason: ") + result.Reason
	if len(action) > 4000 {
		action = strings.ToValidUTF8(action[:4000], "")
	}
	return &domain.GateResult{
		Decision:       "human",
		Reason:         result.Reason,
		ActionRequired: action,
		Summary:        result.Summary,
		Findings:       result.Findings,
	}
}

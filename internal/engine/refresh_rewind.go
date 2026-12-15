package engine

import (
	"agentflow/internal/apperr"
	"agentflow/internal/domain"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Refresh preview / rejection codes shared by the API and the web client.
const (
	RefreshCodeRoutingDecision      = "routing_decision"
	RefreshCodePendingRoute         = "pending_route"
	RefreshCodePendingConditional   = "pending_conditional_approval"
	RefreshCodeMissingRouteDecision = "missing_route_decision"
	RefreshCodeNotStopped           = "not_stopped"
	RefreshCodeWorkspaceReclaimed   = "workspace_reclaimed"
	RefreshCodeIssueClosed          = "issue_closed"
	RefreshCodeUpToDate             = "up_to_date"
	RefreshCodeRewindRejected       = "rewind_rejected"
	RefreshCodeLOOPIncompatible     = "loop_incompatible"
)

// RefreshSOPOptions extends a LOOP refresh. RewindTo first resets that node
// and its descendants (counted as one rework) so routing decisions taken on
// the frozen graph are cleared before the graph is swapped.
type RefreshSOPOptions struct {
	RewindTo string
	Reason   string
	Context  string
}

// RewindCandidate is a node the run may rewind to before refreshing.
type RewindCandidate struct {
	NodeID string   `json:"nodeId"`
	Name   string   `json:"name"`
	Resets []string `json:"resets"`
}

// RefreshSOPPreview describes, without changing the run, whether a LOOP
// refresh can proceed and which nodes a blocked refresh may rewind to.
type RefreshSOPPreview struct {
	UpToDate         bool              `json:"upToDate"`
	Blocked          bool              `json:"blocked"`
	Code             string            `json:"code"`
	Message          string            `json:"message"`
	RoutedNodes      []string          `json:"routedNodes"`
	RewindCandidates []RewindCandidate `json:"rewindCandidates"`
	DefaultRewindTo  string            `json:"defaultRewindTo"`
}

func refreshError(kind apperr.Kind, code, message string) *apperr.Error {
	return apperr.New(kind, message).With("code", code)
}

func runStopped(r domain.Run) bool {
	return r.Status != "running" && !r.HasActiveNode() && (r.Status == "waiting" || domain.TerminalRunStatus(r.Status))
}

// rewindableBlocker reports whether resetting part of the graph can clear the
// refresh blocker identified by code.
func rewindableBlocker(code string) bool {
	switch code {
	case RefreshCodeRoutingDecision, RefreshCodePendingRoute, RefreshCodePendingConditional, RefreshCodeMissingRouteDecision:
		return true
	}
	return false
}

// refreshBlocker holds the routing checks that make swapping the frozen graph
// for latest unsafe. It is pure so preview, candidate validation and apply
// share exactly the same rules. It reports the first blocker.
func refreshBlocker(r domain.Run, latest domain.WorkflowDefinition) *apperr.Error {
	if blockers := refreshBlockers(r, latest, true); len(blockers) > 0 {
		return blockers[0]
	}
	return nil
}

// refreshBlockers lists every node-level blocker in the order refreshBlocker
// reports them. Each blocker carries the node it is attached to ("nodeId"), so
// a rewind is valid exactly when its reset covers all of those nodes: a reset
// node is pending with no gate result or route decision, so it can no longer
// block, while every other node keeps its state. firstOnly stops early.
func refreshBlockers(r domain.Run, latest domain.WorkflowDefinition, firstOnly bool) []*apperr.Error {
	var out []*apperr.Error
	add := func(err *apperr.Error) bool {
		out = append(out, err)
		return firstOnly
	}
	// A route decision refers to edges in the frozen snapshot. Replacing that
	// graph while preserving completed nodes could activate the wrong branch.
	inSnapshot := make(map[string]bool, len(r.WorkflowSnapshot.Nodes))
	for _, node := range r.WorkflowSnapshot.Nodes {
		inSnapshot[node.ID] = true
		if nr := r.Nodes[node.ID]; nr != nil && nr.RouteDecision != nil {
			if add(routingDecisionRefreshError(node.ID)) {
				return out
			}
		}
	}
	// A decision on a node the snapshot no longer lists can never be reset.
	var orphaned []string
	for id, nr := range r.Nodes {
		if nr != nil && nr.RouteDecision != nil && !inSnapshot[id] {
			orphaned = append(orphaned, id)
		}
	}
	sort.Strings(orphaned)
	for _, id := range orphaned {
		if add(routingDecisionRefreshError(id)) {
			return out
		}
	}
	// An Agent can be waiting for approval after it has submitted a route value
	// but before the decision is materialised. Treat that pending value exactly
	// like a committed decision: refreshing the graph would otherwise let the
	// old value select a different target in the new SOP. An approval without a
	// route value only has to stay refreshable while the new SOP asks it for no
	// decision — that is the escape hatch for a wrong conditional edge found
	// while the gate waits. If the new SOP does expect a decision there, the
	// attempt never produced one and approving it could only fail, so the
	// refresh must not hand the gate an unanswerable question. A waiting node
	// reaches this state either through an Agent human decision or through a
	// required manual role gate after pass, and both rebuild the decision the
	// same way, so neither outcome is filtered out here.
	//
	// `waiting_approval` also records an operator pause, which is a different
	// thing: resuming that node re-executes it from scratch, so it produces a
	// fresh route against whatever graph is frozen by then and has no stale
	// intent to protect. Skipping those nodes keeps a paused routing script
	// refreshable after a SOP update instead of forcing a new run.
	conditionalSources := map[string]bool{}
	for _, edge := range r.WorkflowSnapshot.Edges {
		if edge.Condition != nil {
			conditionalSources[edge.Source] = true
		}
	}
	latestConditionalSources := map[string]bool{}
	for _, edge := range latest.Edges {
		if edge.Condition != nil {
			latestConditionalSources[edge.Source] = true
		}
	}
	for _, node := range r.WorkflowSnapshot.Nodes {
		nr := r.Nodes[node.ID]
		if nr == nil || nr.Status != "waiting_approval" || nr.RouteDecision != nil || isUserPausedNode(nr) {
			continue
		}
		var pending domain.RouteValues
		if nr.GateResult != nil {
			pending = nr.GateResult.Route
		}
		if len(pending) > 0 {
			// A submitted value refers to the graph that was frozen when it was
			// produced. Either graph carrying conditions means the swap could keep
			// a stale intent or silently select a branch in the new one, so both
			// sides are checked here.
			if conditionalSources[node.ID] || latestConditionalSources[node.ID] {
				if add(refreshError(apperr.Invalid, RefreshCodePendingRoute, fmt.Sprintf("Node %s has a pending routing decision, so the SOP cannot be refreshed; approve under the original SOP first or restart the run", node.ID)).With("nodeId", node.ID)) {
					return out
				}
			}
			continue
		}
		if latestConditionalSources[node.ID] {
			if add(refreshError(apperr.Invalid, RefreshCodePendingConditional, fmt.Sprintf("Node %s is awaiting human confirmation, but the new SOP adds conditional branches to it; approve under the original SOP first or restart the run", node.ID)).With("nodeId", node.ID)) {
				return out
			}
		}
	}
	// Same rule as missingRouteDecision, collecting every source in edge order.
	missing := map[string]bool{}
	for _, edge := range latest.Edges {
		if edge.Condition == nil || missing[edge.Source] {
			continue
		}
		if node := r.Nodes[edge.Source]; node != nil && node.Status == "succeeded" && node.RouteDecision == nil {
			missing[edge.Source] = true
			if add(missingRouteDecisionRefreshError(edge.Source)) {
				return out
			}
		}
	}
	return out
}

func routingDecisionRefreshError(nodeID string) *apperr.Error {
	return refreshError(apperr.Conflict, RefreshCodeRoutingDecision, "cannot refresh SOP after a routing decision; start a new run").With("nodeId", nodeID)
}

func missingRouteDecisionRefreshError(nodeID string) *apperr.Error {
	return refreshError(apperr.Invalid, RefreshCodeMissingRouteDecision, fmt.Sprintf("Cannot refresh the SOP: completed node %q needs a routing decision in the new SOP; create a new Run or adjust the SOP", nodeID)).With("nodeId", nodeID)
}

func routedNodes(r domain.Run) []string {
	out := []string{}
	for _, node := range r.WorkflowSnapshot.Nodes {
		if nr := r.Nodes[node.ID]; nr != nil && nr.RouteDecision != nil {
			out = append(out, node.ID)
		}
	}
	return out
}

func cloneRunNodes(r domain.Run) domain.Run {
	c := r
	c.Nodes = make(map[string]*domain.NodeRun, len(r.Nodes))
	for id, nr := range r.Nodes {
		if nr != nil {
			cp := *nr
			c.Nodes[id] = &cp
		}
	}
	return c
}

func workflowHasNode(wf domain.WorkflowDefinition, id string) (domain.WorkflowNode, bool) {
	for _, node := range wf.Nodes {
		if node.ID == id {
			return node, true
		}
	}
	return domain.WorkflowNode{}, false
}

// rewindReset is the node set a rewind to target resets, in graph order.
func rewindReset(wf domain.WorkflowDefinition, target string) (map[string]bool, []string) {
	reset := descendants(wf, target)
	reset[target] = true
	ordered := make([]string, 0, len(reset))
	for _, node := range wf.Nodes {
		if reset[node.ID] {
			ordered = append(ordered, node.ID)
		}
	}
	return reset, ordered
}

func rewindRejected(format string, args ...any) *apperr.Error {
	return refreshError(apperr.Invalid, RefreshCodeRewindRejected, fmt.Sprintf(format, args...))
}

// checkRewindTarget validates target as a rewind-then-refresh entry point and
// returns the nodes it resets. It never mutates r.
func (e *Engine) checkRewindTarget(r domain.Run, latest domain.WorkflowDefinition, target string) (map[string]bool, []string, *apperr.Error) {
	wf := r.WorkflowSnapshot
	def, ok := workflowHasNode(wf, target)
	nr := r.Nodes[target]
	if !ok || nr == nil {
		return nil, nil, rewindRejected("Rewind node %s is not in the run's current LOOP", target)
	}
	if nr.Status == "pending" {
		return nil, nil, rewindRejected("Rewind node %s has not run yet", target)
	}
	if _, ok := workflowHasNode(latest, target); !ok {
		return nil, nil, rewindRejected("Rewind node %s does not exist in the latest LOOP", target)
	}
	if !workflowUpstreamSucceeded(wf, r, target) {
		return nil, nil, rewindRejected("Rewind node %s has unfinished upstream nodes", target)
	}
	if err := e.guardRoutingRoleDrift(r, target); err != nil {
		return nil, nil, rewindRejected("%s", err.Error())
	}
	// A rewind counts as one rework: honour the waiting gate's limit like
	// Reject does, plus the target's own limit.
	for _, node := range wf.Nodes {
		waiting := r.Nodes[node.ID]
		if waiting != nil && waiting.Status == "waiting_approval" && node.MaxReworks > 0 && nr.ReworkCount >= node.MaxReworks {
			return nil, nil, rewindRejected("Rework limit of %s reached; cannot rewind to %s", node.ID, target)
		}
	}
	if def.MaxReworks > 0 && nr.ReworkCount >= def.MaxReworks {
		return nil, nil, rewindRejected("Rework limit of %s reached", target)
	}
	reset, ordered := rewindReset(wf, target)
	trial := cloneRunNodes(r)
	resetNodesForRework(&trial, reset, target, "")
	if blocker := refreshBlocker(trial, latest); blocker != nil {
		blocked, _ := blocker.Fields["nodeId"].(string)
		return nil, nil, rewindRejected("Rewinding to %s does not clear the routing state of node %s; choose a node further upstream", target, blocked)
	}
	if !workflowUpstreamSucceeded(latest, trial, target) {
		return nil, nil, rewindRejected("Rewind node %s has unfinished upstream nodes in the latest LOOP", target)
	}
	return reset, ordered, nil
}

// rewindIndex holds what candidate listing needs, computed once per call so
// that validating every node does not repeat whole-graph passes (descendant
// fixpoints, edge scans per BFS step, run clones, blocker scans) for each.
type rewindIndex struct {
	children      map[string][]string
	parents       map[string][]string
	latestNodes   map[string]domain.WorkflowNode
	latestParents map[string][]string
	waitingLimit  int
	covering      map[string]bool
}

func newRewindIndex(r domain.Run, latest domain.WorkflowDefinition) rewindIndex {
	wf := r.WorkflowSnapshot
	ix := rewindIndex{children: map[string][]string{}, parents: map[string][]string{}, latestNodes: make(map[string]domain.WorkflowNode, len(latest.Nodes)), latestParents: map[string][]string{}}
	for _, edge := range wf.Edges {
		ix.children[edge.Source] = append(ix.children[edge.Source], edge.Target)
		ix.parents[edge.Target] = append(ix.parents[edge.Target], edge.Source)
	}
	for _, node := range latest.Nodes {
		ix.latestNodes[node.ID] = node
	}
	for _, edge := range latest.Edges {
		ix.latestParents[edge.Target] = append(ix.latestParents[edge.Target], edge.Source)
	}
	// Reject and checkRewindTarget refuse when any waiting gate's limit is
	// reached; the smallest limit decides that for every target.
	for _, node := range wf.Nodes {
		if nr := r.Nodes[node.ID]; nr != nil && nr.Status == "waiting_approval" && node.MaxReworks > 0 && (ix.waitingLimit == 0 || node.MaxReworks < ix.waitingLimit) {
			ix.waitingLimit = node.MaxReworks
		}
	}
	// A rewind clears the blockers exactly when its reset covers every blocked
	// node (see refreshBlockers), i.e. the target is each such node or one of
	// its ancestors. Intersect those ancestor-or-self sets once.
	inSnapshot := make(map[string]bool, len(wf.Nodes))
	for _, node := range wf.Nodes {
		inSnapshot[node.ID] = true
	}
	var cover map[string]bool
	for _, blocker := range refreshBlockers(r, latest, false) {
		id, _ := blocker.Fields["nodeId"].(string)
		if !inSnapshot[id] {
			return ix // nothing can reset it
		}
		reach := reachable(ix.parents, id)
		reach[id] = true
		if cover == nil {
			cover = reach
			continue
		}
		for node := range cover {
			if !reach[node] {
				delete(cover, node)
			}
		}
	}
	ix.covering = cover
	return ix
}

// reachable returns the nodes reachable from start through adj, excluding
// start itself, in one breadth-first walk.
func reachable(adj map[string][]string, start string) map[string]bool {
	seen := map[string]bool{start: true}
	queue := []string{start}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for _, next := range adj[id] {
			if !seen[next] {
				seen[next] = true
				queue = append(queue, next)
			}
		}
	}
	delete(seen, start)
	return seen
}

func doneStatus(nr *domain.NodeRun) bool {
	return nr != nil && (nr.Status == "succeeded" || nr.Status == "skipped")
}

// indexedCandidate applies checkRewindTarget's rules to node using the index.
// Each graph pass is a single O(nodes+edges) walk, and nodes that cannot
// cover every blocker are dropped before any walk.
func (e *Engine) indexedCandidate(r domain.Run, latest domain.WorkflowDefinition, ix rewindIndex, node domain.WorkflowNode) ([]string, bool) {
	nr := r.Nodes[node.ID]
	if !ix.covering[node.ID] || nr == nil || nr.Status == "pending" {
		return nil, false
	}
	latestNode, ok := ix.latestNodes[node.ID]
	if !ok {
		return nil, false
	}
	if (ix.waitingLimit > 0 && nr.ReworkCount >= ix.waitingLimit) || (node.MaxReworks > 0 && nr.ReworkCount >= node.MaxReworks) {
		return nil, false
	}
	// workflowUpstreamSucceeded on the frozen graph.
	if ready, _, _ := nodeReadiness(r.WorkflowSnapshot, r, node); !ready {
		return nil, false
	}
	for id := range reachable(ix.parents, node.ID) {
		if !doneStatus(r.Nodes[id]) {
			return nil, false
		}
	}
	reset := reachable(ix.children, node.ID)
	reset[node.ID] = true
	// workflowUpstreamSucceeded on the latest graph after the reset: reset
	// nodes are pending, so no latest ancestor may lie in the reset range.
	for id := range reachable(ix.latestParents, node.ID) {
		if reset[id] || !doneStatus(r.Nodes[id]) {
			return nil, false
		}
	}
	// No latest parent is reset, so readiness on the reset run equals
	// readiness on r.
	if ready, _, _ := nodeReadiness(latest, r, latestNode); !ready {
		return nil, false
	}
	if e.guardRoutingRoleDrift(r, node.ID) != nil {
		return nil, false
	}
	ordered := make([]string, 0, len(reset))
	for _, n := range r.WorkflowSnapshot.Nodes {
		if reset[n.ID] {
			ordered = append(ordered, n.ID)
		}
	}
	return ordered, true
}

// rewindCandidates lists every node a rewind-then-refresh may target, in
// graph order, plus the default: the smallest reset (closest to where the run
// stopped), ties broken by the most recent routing decision. Only nodes that
// cover every blocker are examined, each with linear work, so the cost stays
// proportional to the reset lists returned.
func (e *Engine) rewindCandidates(r domain.Run, latest domain.WorkflowDefinition) ([]RewindCandidate, string) {
	candidates := []RewindCandidate{}
	ix := newRewindIndex(r, latest)
	if len(ix.covering) == 0 {
		return candidates, ""
	}
	for _, node := range r.WorkflowSnapshot.Nodes {
		if ordered, ok := e.indexedCandidate(r, latest, ix, node); ok {
			name := strings.TrimSpace(node.Name)
			if name == "" {
				name = node.ID
			}
			candidates = append(candidates, RewindCandidate{NodeID: node.ID, Name: name, Resets: ordered})
		}
	}
	if len(candidates) == 0 {
		return candidates, ""
	}
	routedAt := func(id string) time.Time {
		if nr := r.Nodes[id]; nr != nil && nr.RouteDecision != nil {
			return nr.FinishedAt
		}
		return time.Time{}
	}
	ranked := append([]RewindCandidate(nil), candidates...)
	sort.SliceStable(ranked, func(i, j int) bool {
		if len(ranked[i].Resets) != len(ranked[j].Resets) {
			return len(ranked[i].Resets) < len(ranked[j].Resets)
		}
		return routedAt(ranked[i].NodeID).After(routedAt(ranked[j].NodeID))
	})
	return candidates, ranked[0].NodeID
}

// withRewindChoices decorates a routing blocker with the rewind options so a
// client can offer rewind-then-refresh straight from the failed request.
func (e *Engine) withRewindChoices(blocker *apperr.Error, r domain.Run, latest domain.WorkflowDefinition) *apperr.Error {
	code, _ := blocker.Fields["code"].(string)
	candidates, def := []RewindCandidate{}, ""
	if rewindableBlocker(code) {
		// A rewind cannot get past a LOOP the run's environment refuses, so
		// report that blocker, as the preview does, instead of a routing
		// blocker with candidates the apply step would reject.
		if _, err := e.prepareRefreshedWorkflow(r, latest); err != nil {
			blocker = loopIncompatibleError(err)
		} else if r.WorkspaceCleanedAt.IsZero() {
			candidates, def = e.rewindCandidates(r, latest)
		}
	}
	return blocker.With("rewindCandidates", candidates).With("defaultRewindTo", def).With("routedNodes", routedNodes(r))
}

// loopIncompatibleError reports that the latest LOOP does not fit the run's
// environment, with the same code the preview uses. It keeps the kind of a
// classified error and treats any other failure as invalid input.
func loopIncompatibleError(err error) *apperr.Error {
	kind := apperr.Invalid
	if ae, ok := apperr.As(err); ok {
		kind = ae.Kind
	}
	return refreshError(kind, RefreshCodeLOOPIncompatible, err.Error())
}

// RefreshSOPPreview reports whether RefreshRunSOP would succeed and, when a
// routing decision blocks it, which nodes the run may rewind to. Read-only.
func (e *Engine) RefreshSOPPreview(runID string) (RefreshSOPPreview, error) {
	r, ok := e.repo.RunState(runID)
	if !ok {
		return RefreshSOPPreview{}, apperr.New(apperr.NotFound, "run not found")
	}
	latest, ok := latestWorkflowDefinition(e.repo, r.WorkflowID)
	if !ok {
		return RefreshSOPPreview{}, apperr.New(apperr.NotFound, "workflow not found")
	}
	p := RefreshSOPPreview{RoutedNodes: routedNodes(r), RewindCandidates: []RewindCandidate{}}
	if r.WorkflowSnapshot.Version == latest.Version && r.WorkflowSnapshot.Revision == latest.Revision {
		p.UpToDate = true
		return p, nil
	}
	block := func(code, message string) (RefreshSOPPreview, error) {
		p.Blocked, p.Code, p.Message = true, code, message
		return p, nil
	}
	if !runStopped(r) {
		return block(RefreshCodeNotStopped, "only a stopped run can update its LOOP")
	}
	blocker := refreshBlocker(r, latest)
	code := ""
	if blocker != nil {
		code, _ = blocker.Fields["code"].(string)
	}
	if blocker == nil || rewindableBlocker(code) {
		// Apply also checks the latest LOOP against the run's environment
		// (baseline CLI, preview build, runner binding); a preview that skipped
		// them could promise a refresh or rewind the POST then rejects.
		if _, err := e.prepareRefreshedWorkflow(r, latest); err != nil {
			return block(RefreshCodeLOOPIncompatible, err.Error())
		}
	}
	if blocker == nil {
		return p, nil
	}
	if !rewindableBlocker(code) {
		return block(code, blocker.Message)
	}
	if err := forbidClosedGongfengIssue(e.repo, r); err != nil {
		return block(RefreshCodeIssueClosed, err.Error())
	}
	if !r.WorkspaceCleanedAt.IsZero() {
		return block(RefreshCodeWorkspaceReclaimed, "The run workspace has been reclaimed; rerun from a node to restore it before rewinding")
	}
	p.RewindCandidates, p.DefaultRewindTo = e.rewindCandidates(r, latest)
	return block(code, blocker.Message)
}

// prepareRefreshedWorkflow carries the run's environment into latest and runs
// the binding checks a refresh needs. It reads r and never mutates it, so the
// preview and the apply path share it.
func (e *Engine) prepareRefreshedWorkflow(r domain.Run, latest domain.WorkflowDefinition) (domain.WorkflowDefinition, error) {
	// A graph/role update must not silently replace the environment underneath
	// an existing workspace. A new Run will pick up the latest sandbox asset.
	latest.SandboxProfileID = r.WorkflowSnapshot.SandboxProfileID
	latest.AutoSelectSandbox = r.WorkflowSnapshot.AutoSelectSandbox
	latest.SandboxSnapshot = r.WorkflowSnapshot.SandboxSnapshot
	latest, err := configureBaselineAlignCLI(latest)
	if err != nil {
		return latest, err
	}
	latest, err = domain.AttachPreviewBuild(latest)
	if err != nil {
		return latest, err
	}
	// The refreshed graph keeps the run's checkout, so it may not bind elsewhere.
	bound := r.ExecutionContext
	bound.WorkflowRunnerPinned = true
	if err := e.applyWorkflowRunnerBinding(latest, &bound); err != nil {
		return latest, err
	}
	return latest, nil
}

// requestStaleChildCancel durably flags the live child runs a rewind orphaned
// for cancellation before the parent is persisted as running, so any worker
// still driving an old child stops at its next control check instead of
// running beside the new attempt. The caller holds stateMu; Cancel (via
// cancelLiveChildRuns) settles the flagged children once it is released. It
// returns the flagged ids so a failed persist can withdraw the request.
func (e *Engine) requestStaleChildCancel(ids []string) ([]flaggedChild, error) {
	var flagged []flaggedChild
	for _, id := range ids {
		if id == "" {
			continue
		}
		child, ok := e.repo.RunState(id)
		if !ok || !isLiveStatus(child.Status) || child.CancelRequested {
			continue
		}
		if _, err := e.repo.RequestRunCancel(id); err != nil {
			e.withdrawChildCancel(flagged)
			return nil, fmt.Errorf("cancel child run %s before rewinding: %w", id, err)
		}
		flagged = append(flagged, flaggedChild{id: id, pauseRequested: child.PauseRequested})
	}
	return flagged, nil
}

// flaggedChild records a child run requestStaleChildCancel flagged and the
// pause request the cancel request displaced, so a withdrawal restores it.
type flaggedChild struct {
	id             string
	pauseRequested bool
}

// withdrawChildCancel undoes requestStaleChildCancel when the rewind did not
// persist. It restores only the control bits the request changed; workspace
// edit locks and other state stay untouched.
func (e *Engine) withdrawChildCancel(flagged []flaggedChild) {
	for _, child := range flagged {
		_ = e.repo.WithdrawRunCancel(child.id, child.pauseRequested)
	}
}

// resetNodesForRework returns the reset nodes to pending for another attempt.
// The target counts one rework and receives feedback; other nodes lose theirs.
// It returns the child runs the reset orphaned and the nodes whose running
// attempt it abandoned. Shared by Reject and rewind-then-refresh.
func resetNodesForRework(r *domain.Run, reset map[string]bool, target, feedback string) ([]string, map[string]bool) {
	var stale []string
	interrupted := map[string]bool{}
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
			nr.Feedback = feedback
		} else {
			nr.Feedback = ""
		}
	}
	return stale, interrupted
}

// RewindResetNodes returns the nodes a rewind to target resets in the run's
// frozen graph (target and its descendants), in graph order. Callers use it to
// scope authorisation to what the rewind actually discards.
func RewindResetNodes(r domain.Run, target string) []string {
	if _, ok := workflowHasNode(r.WorkflowSnapshot, target); !ok {
		return nil
	}
	_, ordered := rewindReset(r.WorkflowSnapshot, target)
	return ordered
}

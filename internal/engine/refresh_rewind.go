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
// share exactly the same rules.
func refreshBlocker(r domain.Run, latest domain.WorkflowDefinition) *apperr.Error {
	// A route decision refers to edges in the frozen snapshot. Replacing that
	// graph while preserving completed nodes could activate the wrong branch.
	for _, node := range r.WorkflowSnapshot.Nodes {
		if nr := r.Nodes[node.ID]; nr != nil && nr.RouteDecision != nil {
			return refreshError(apperr.Conflict, RefreshCodeRoutingDecision, "cannot refresh SOP after a routing decision; start a new run").With("nodeId", node.ID)
		}
	}
	for id, nr := range r.Nodes {
		if nr != nil && nr.RouteDecision != nil {
			return refreshError(apperr.Conflict, RefreshCodeRoutingDecision, "cannot refresh SOP after a routing decision; start a new run").With("nodeId", id)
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
				return refreshError(apperr.Invalid, RefreshCodePendingRoute, fmt.Sprintf("Node %s has a pending routing decision, so the SOP cannot be refreshed; approve under the original SOP first or restart the run", node.ID)).With("nodeId", node.ID)
			}
			continue
		}
		if latestConditionalSources[node.ID] {
			return refreshError(apperr.Invalid, RefreshCodePendingConditional, fmt.Sprintf("Node %s is awaiting human confirmation, but the new SOP adds conditional branches to it; approve under the original SOP first or restart the run", node.ID)).With("nodeId", node.ID)
		}
	}
	if nodeID := missingRouteDecision(latest, r); nodeID != "" {
		return missingRouteDecisionRefreshError(nodeID)
	}
	return nil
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

// rewindCandidates lists every node a rewind-then-refresh may target, in
// graph order, plus the default: the smallest reset (closest to where the run
// stopped), ties broken by the most recent routing decision.
func (e *Engine) rewindCandidates(r domain.Run, latest domain.WorkflowDefinition) ([]RewindCandidate, string) {
	candidates := []RewindCandidate{}
	for _, node := range r.WorkflowSnapshot.Nodes {
		if _, ordered, err := e.checkRewindTarget(r, latest, node.ID); err == nil {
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
	if rewindableBlocker(code) && r.WorkspaceCleanedAt.IsZero() {
		candidates, def = e.rewindCandidates(r, latest)
	}
	return blocker.With("rewindCandidates", candidates).With("defaultRewindTo", def).With("routedNodes", routedNodes(r))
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
	if blocker == nil {
		return p, nil
	}
	code, _ := blocker.Fields["code"].(string)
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

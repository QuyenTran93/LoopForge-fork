package engine

import (
	"agentflow/internal/apperr"
	"agentflow/internal/domain"
	"fmt"
	"sort"
	"strings"
)

// RefreshSOPOptions tunes a LOOP refresh. RewindTo names a node of the frozen
// graph that is reset, together with its descendants, before the graph swap;
// Reason becomes that node's rework feedback.
type RefreshSOPOptions struct {
	RewindTo string `json:"rewindTo,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// RewindCandidate is a node the run may rewind to before a LOOP refresh, and
// the nodes that rewind would reset (the node first, then its descendants).
type RewindCandidate struct {
	NodeID string   `json:"nodeId"`
	Name   string   `json:"name"`
	Resets []string `json:"resets"`
	// gate is the node waiting for approval inside the reset range that sends
	// the run back, charged one rework like a Reject from that gate.
	gate string
}

// RefreshSOPPreview describes, without changing the run, what a LOOP refresh
// would do: whether the run is already current, what blocks the refresh, and
// which nodes a rewind could start from to unblock it.
type RefreshSOPPreview struct {
	UpToDate         bool              `json:"upToDate"`
	Blocked          bool              `json:"blocked"`
	Code             string            `json:"code"`
	Message          string            `json:"message"`
	RoutedNodes      []string          `json:"routedNodes"`
	RewindCandidates []RewindCandidate `json:"rewindCandidates"`
	DefaultRewindTo  string            `json:"defaultRewindTo"`
	// RewindUnavailable explains why no rewind is offered for a run that is
	// blocked by a routing decision (for example a reclaimed workspace with
	// no saved checkpoint).
	RewindUnavailable string `json:"rewindUnavailable,omitempty"`
	// RemappedNodes lists the routed nodes whose decision is carried over to
	// the latest LOOP because the node and its edges are unchanged; they never
	// need a rewind.
	RemappedNodes []string `json:"remappedNodes"`
}

const (
	refreshCodeNotStopped           = "not_stopped"
	refreshCodeRoutingDecision      = "routing_decision"
	refreshCodePendingRoute         = "pending_route"
	refreshCodeConditionalApproval  = "conditional_approval"
	refreshCodeMissingRouteDecision = "missing_route_decision"
	// refreshCodeRouteDecisionRemapped is not a blocker: the refresh proceeds
	// and keeps the listed routing decisions.
	refreshCodeRouteDecisionRemapped = "route_decision_remapped"
)

// refreshBlocker is a reason the frozen graph cannot be swapped for latest.
type refreshBlocker struct {
	code, message, nodeID string
}

// rewindable reports whether resetting a node can clear the blocker: only
// stale routing intent is cleared by a rework reset.
func (b *refreshBlocker) rewindable() bool {
	return b != nil && (b.code == refreshCodeRoutingDecision || b.code == refreshCodePendingRoute)
}

func refreshStoppedError(r domain.Run) error {
	if r.Status == "running" || r.HasActiveNode() || (r.Status != "waiting" && !domain.TerminalRunStatus(r.Status)) {
		return fmt.Errorf("only a stopped run can update its LOOP")
	}
	return nil
}

// refreshBlockers returns the first reason r's frozen graph cannot be replaced
// by latest, or nil. It neither reads nor writes storage, so the preview and
// the apply path judge a run the same way.
func refreshBlockers(r domain.Run, latest domain.WorkflowDefinition) *refreshBlocker {
	// A route decision refers to edges in the frozen snapshot. Replacing that
	// graph while preserving completed nodes could activate the wrong branch,
	// unless the routing node and every edge leaving it are unchanged, in which
	// case the decision is remapped onto latest instead.
	if stale := staleRoutedNodes(r, latest); len(stale) > 0 {
		return &refreshBlocker{code: refreshCodeRoutingDecision, nodeID: stale[0], message: fmt.Sprintf("cannot refresh SOP after a routing decision (%s); start a new run", strings.Join(stale, ", "))}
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
				return &refreshBlocker{code: refreshCodePendingRoute, nodeID: node.ID, message: fmt.Sprintf("Node %s has a pending routing decision, so the SOP cannot be refreshed; approve under the original SOP first or restart the run", node.ID)}
			}
			continue
		}
		if latestConditionalSources[node.ID] {
			return &refreshBlocker{code: refreshCodeConditionalApproval, nodeID: node.ID, message: fmt.Sprintf("Node %s is awaiting human confirmation, but the new SOP adds conditional branches to it; approve under the original SOP first or restart the run", node.ID)}
		}
	}
	if nodeID := missingRouteDecision(latest, r); nodeID != "" {
		return &refreshBlocker{code: refreshCodeMissingRouteDecision, nodeID: nodeID, message: fmt.Sprintf("Cannot refresh the SOP: completed node %q needs a routing decision in the new SOP; create a new Run or adjust the SOP", nodeID)}
	}
	return nil
}

// routedNodes lists the nodes holding a committed routing decision, in the
// frozen graph's order.
func routedNodes(r domain.Run) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, node := range r.WorkflowSnapshot.Nodes {
		if nr := r.Nodes[node.ID]; nr != nil && nr.RouteDecision != nil {
			out = append(out, node.ID)
			seen[node.ID] = true
		}
	}
	var extra []string
	for id, nr := range r.Nodes {
		if nr != nil && nr.RouteDecision != nil && !seen[id] {
			extra = append(extra, id)
		}
	}
	sort.Strings(extra)
	return append(out, extra...)
}

// staleRoutedNodes lists the routed nodes whose decision cannot be carried
// over to latest, in routedNodes order.
func staleRoutedNodes(r domain.Run, latest domain.WorkflowDefinition) []string {
	out := []string{}
	for _, id := range routedNodes(r) {
		if remapRouteDecision(r.WorkflowSnapshot, latest, id, r.Nodes[id].RouteDecision) == nil {
			out = append(out, id)
		}
	}
	return out
}

// remappedRoutedNodes lists the routed nodes whose decision survives the
// refresh to latest.
func remappedRoutedNodes(r domain.Run, latest domain.WorkflowDefinition) []string {
	out := []string{}
	for _, id := range routedNodes(r) {
		if remapRouteDecision(r.WorkflowSnapshot, latest, id, r.Nodes[id].RouteDecision) != nil {
			out = append(out, id)
		}
	}
	return out
}

// remapRouteDecisions rewrites every routing decision of r onto latest's
// edges. Callers must have checked refreshBlockers first, so each decision
// is remappable; it reports the nodes it kept.
func remapRouteDecisions(r *domain.Run, latest domain.WorkflowDefinition) []string {
	kept := []string{}
	for _, id := range routedNodes(*r) {
		nr := r.Nodes[id]
		if remapped := remapRouteDecision(r.WorkflowSnapshot, latest, id, nr.RouteDecision); remapped != nil {
			nr.RouteDecision = remapped
			kept = append(kept, id)
		}
	}
	return kept
}

func routingRewindMessage(r domain.Run, latest domain.WorkflowDefinition) string {
	return fmt.Sprintf("cannot refresh SOP after a routing decision (%s); rewind to an earlier node or start a new run", strings.Join(staleRoutedNodes(r, latest), ", "))
}

// refreshBlockedError turns a blocker into the error a plain refresh returns.
// Routing blockers become a 409 carrying the rewind choices, so a client can
// offer the rewind instead of a dead end.
func (e *Engine) refreshBlockedError(r domain.Run, latest domain.WorkflowDefinition, b *refreshBlocker) error {
	if !b.rewindable() {
		return fmt.Errorf("%s", b.message)
	}
	// Offer exactly what the GET preview offers: a reclaimed workspace without
	// a saved checkpoint makes every rewind fail with workspace_reclaimed, so
	// no candidate is listed. A saved checkpoint is restored by the rewind.
	candidates, def, unavailable := []RewindCandidate{}, "", ""
	if e.reclaimedWithoutCheckpoint(r) {
		unavailable = rewindUnavailableReclaimed
	} else {
		candidates, def = e.rewindCandidates(r, latest)
	}
	message := b.message
	if len(candidates) > 0 && b.code == refreshCodeRoutingDecision {
		message = routingRewindMessage(r, latest)
	}
	err := apperr.New(apperr.Conflict, message).
		With("code", b.code).
		With("routedNodes", routedNodes(r)).
		With("remappedNodes", remappedRoutedNodes(r, latest)).
		With("rewindCandidates", candidates).
		With("defaultRewindTo", def)
	if unavailable != "" {
		err = err.With("rewindUnavailable", unavailable)
	}
	return err
}

const rewindUnavailableReclaimed = "The run workspace has been reclaimed and has no saved checkpoint; rerun from a node first to restore it, then update the LOOP"

// reclaimedWithoutCheckpoint applies RetryContext's rule for a reclaimed run:
// only a saved workspace checkpoint can bring the workspace back, so a rewind
// is offered and allowed only when one exists.
func (e *Engine) reclaimedWithoutCheckpoint(r domain.Run) bool {
	return !r.WorkspaceCleanedAt.IsZero() && !e.hasSavedWorkspaceCheckpoint(r.ID)
}

// RefreshSOPPreview reports what RefreshRunSOP would do for the run without
// taking a lease or writing anything.
func (e *Engine) RefreshSOPPreview(runID string) (RefreshSOPPreview, error) {
	r, ok := e.repo.RunState(runID)
	if !ok {
		return RefreshSOPPreview{}, apperr.New(apperr.NotFound, "run not found")
	}
	latest, ok := latestWorkflowDefinition(e.repo, r.WorkflowID)
	if !ok {
		return RefreshSOPPreview{}, apperr.New(apperr.NotFound, "workflow not found")
	}
	p := RefreshSOPPreview{RoutedNodes: routedNodes(r), RewindCandidates: []RewindCandidate{}, RemappedNodes: []string{}}
	if r.WorkflowSnapshot.Version == latest.Version && r.WorkflowSnapshot.Revision == latest.Revision {
		p.UpToDate = true
		return p, nil
	}
	if err := refreshStoppedError(r); err != nil {
		p.Blocked, p.Code, p.Message = true, refreshCodeNotStopped, err.Error()
		return p, nil
	}
	p.RemappedNodes = remappedRoutedNodes(r, latest)
	b := refreshBlockers(r, latest)
	if b == nil {
		if len(p.RemappedNodes) > 0 {
			p.Code = refreshCodeRouteDecisionRemapped
			p.Message = fmt.Sprintf("Routing decisions of %s are kept: the node and its branches are unchanged in the latest LOOP", strings.Join(p.RemappedNodes, ", "))
		}
		return p, nil
	}
	p.Blocked, p.Code, p.Message = true, b.code, b.message
	if !b.rewindable() {
		return p, nil
	}
	if e.reclaimedWithoutCheckpoint(r) {
		p.RewindUnavailable = rewindUnavailableReclaimed
		return p, nil
	}
	p.RewindCandidates, p.DefaultRewindTo = e.rewindCandidates(r, latest)
	if len(p.RewindCandidates) > 0 && b.code == refreshCodeRoutingDecision {
		p.Message = routingRewindMessage(r, latest)
	}
	return p, nil
}

// rewindCandidates lists, in topological order of the frozen graph, every node
// the run could rewind to so that the refresh to latest becomes valid, plus
// the default choice: the smallest reset, ties going to the node that finished
// last (the routing node closest to where the run stopped).
func (e *Engine) rewindCandidates(r domain.Run, latest domain.WorkflowDefinition) ([]RewindCandidate, string) {
	out := []RewindCandidate{}
	def, defSize := "", 0
	var defFinished int64
	for _, id := range topologicalNodeIDs(r.WorkflowSnapshot) {
		candidate, err := e.checkRewindCandidate(r, latest, id)
		if err != nil {
			continue
		}
		out = append(out, candidate)
		finished := r.Nodes[id].FinishedAt.UnixNano()
		if def == "" || len(candidate.Resets) < defSize || (len(candidate.Resets) == defSize && finished > defFinished) {
			def, defSize, defFinished = id, len(candidate.Resets), finished
		}
	}
	return out, def
}

// checkRewindCandidate validates rewinding r to nodeID ahead of a refresh to
// latest and returns the nodes it resets. It works on a copy of the run, so r
// is never changed.
func (e *Engine) checkRewindCandidate(r domain.Run, latest domain.WorkflowDefinition, nodeID string) (RewindCandidate, error) {
	invalid := func(format string, args ...any) error {
		return apperr.Newf(apperr.Invalid, format, args...).With("code", "rewind_invalid")
	}
	wf := r.WorkflowSnapshot
	def, ok := workflowNodeByID(wf, nodeID)
	if !ok {
		return RewindCandidate{}, invalid("Node %s is not part of this run's LOOP", nodeID)
	}
	nr := r.Nodes[nodeID]
	if nr == nil || nr.Status == "pending" {
		return RewindCandidate{}, invalid("Node %s has not run yet, so the run cannot rewind to it", nodeID)
	}
	if _, ok := workflowNodeByID(latest, nodeID); !ok {
		return RewindCandidate{}, invalid("Node %s no longer exists in the latest LOOP, so the run cannot rewind to it", nodeID)
	}
	if !workflowUpstreamSucceeded(wf, r, nodeID) {
		return RewindCandidate{}, invalid("Node %s has unfinished upstream nodes, so the run cannot rewind to it", nodeID)
	}
	if err := e.guardRoutingRoleDrift(r, nodeID); err != nil {
		return RewindCandidate{}, apperr.New(apperr.Invalid, err.Error()).With("code", "rewind_invalid")
	}
	reset := descendants(wf, nodeID)
	reset[nodeID] = true
	if def.MaxReworks > 0 && nr.ReworkCount >= def.MaxReworks {
		return RewindCandidate{}, invalid("rework limit reached: node %s has been reworked %d times", nodeID, nr.ReworkCount)
	}
	// The node waiting for approval is the one sending the run back, exactly as
	// with Reject, so its rework limit applies too.
	// Like Reject, only the gate's own reworks of the target (ReworksBy) count.
	gate := ""
	for _, node := range wf.Nodes {
		waiting := r.Nodes[node.ID]
		if !reset[node.ID] || waiting == nil || waiting.Status != "waiting_approval" {
			continue
		}
		if gate == "" {
			gate = node.ID
		}
		if node.MaxReworks > 0 && gateReworks(r, nodeID, node.ID) >= node.MaxReworks {
			return RewindCandidate{}, invalid("rework limit reached: %s allows %d reworks", node.ID, node.MaxReworks)
		}
	}
	trial := r
	trial.Nodes = make(map[string]*domain.NodeRun, len(r.Nodes))
	for id, n := range r.Nodes {
		if n != nil {
			cp := *n
			trial.Nodes[id] = &cp
		}
	}
	resetNodesForRework(&trial, reset, nodeID, gate, "")
	if b := refreshBlockers(trial, latest); b != nil {
		return RewindCandidate{}, invalid("Rewinding to %s does not clear what blocks the LOOP update: %s", nodeID, b.message)
	}
	if !workflowUpstreamSucceeded(latest, trial, nodeID) {
		return RewindCandidate{}, invalid("Node %s has unfinished upstream nodes in the latest LOOP, so the run cannot rewind to it", nodeID)
	}
	resets := []string{nodeID}
	for _, id := range topologicalNodeIDs(wf) {
		if id != nodeID && reset[id] {
			resets = append(resets, id)
		}
	}
	name := strings.TrimSpace(def.Name)
	if node, ok := workflowNodeByID(latest, nodeID); ok && strings.TrimSpace(node.Name) != "" {
		name = strings.TrimSpace(node.Name)
	}
	if name == "" {
		name = nodeID
	}
	return RewindCandidate{NodeID: nodeID, Name: name, Resets: resets, gate: gate}, nil
}

func workflowNodeByID(wf domain.WorkflowDefinition, id string) (domain.WorkflowNode, bool) {
	for _, node := range wf.Nodes {
		if node.ID == id {
			return node, true
		}
	}
	return domain.WorkflowNode{}, false
}

// topologicalNodeIDs orders the graph's nodes so every node follows its
// upstream nodes, keeping definition order among peers. Nodes left on a cycle
// are appended in definition order.
func topologicalNodeIDs(wf domain.WorkflowDefinition) []string {
	known := map[string]bool{}
	for _, node := range wf.Nodes {
		known[node.ID] = true
	}
	indegree := map[string]int{}
	for _, edge := range wf.Edges {
		if known[edge.Source] && known[edge.Target] {
			indegree[edge.Target]++
		}
	}
	placed := map[string]bool{}
	out := make([]string, 0, len(wf.Nodes))
	for len(out) < len(wf.Nodes) {
		progressed := false
		for _, node := range wf.Nodes {
			if placed[node.ID] || indegree[node.ID] > 0 {
				continue
			}
			placed[node.ID] = true
			out = append(out, node.ID)
			progressed = true
			for _, edge := range wf.Edges {
				if edge.Source == node.ID && known[edge.Target] {
					indegree[edge.Target]--
				}
			}
			break
		}
		if !progressed {
			for _, node := range wf.Nodes {
				if !placed[node.ID] {
					placed[node.ID] = true
					out = append(out, node.ID)
				}
			}
		}
	}
	return out
}

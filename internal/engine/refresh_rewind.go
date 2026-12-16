package engine

import (
	"cmp"
	"errors"
	"fmt"
	"strings"
	"time"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
)

// RefreshSOPOptions tunes RefreshRunSOPWith. RewindTo names a node of the
// run's frozen graph to reset (with its downstream) before the graph is
// swapped, so a routing decision that would otherwise block the update is
// recomputed on the new LOOP. Reason is recorded as the rewound node's
// feedback.
type RefreshSOPOptions struct {
	RewindTo string `json:"rewindTo,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// RewindCandidate is a node the run can be rewound to before a LOOP update.
// Resets lists the node and every downstream node the rewind returns to
// pending, the node itself first.
type RewindCandidate struct {
	NodeID string   `json:"nodeId"`
	Name   string   `json:"name"`
	Resets []string `json:"resets"`
}

// RefreshSOPPreview describes, without changing the run, whether a LOOP
// update can be applied and which nodes the run can be rewound to when a
// routing decision blocks it.
type RefreshSOPPreview struct {
	UpToDate            bool              `json:"upToDate"`
	Blocked             bool              `json:"blocked"`
	Code                string            `json:"code"`
	Message             string            `json:"message"`
	RoutedNodes         []string          `json:"routedNodes"`
	RewindCandidates    []RewindCandidate `json:"rewindCandidates"`
	DefaultRewindTo     string            `json:"defaultRewindTo"`
	RewindBlockedReason string            `json:"rewindBlockedReason,omitempty"`
}

// Codes reported by RefreshSOPPreview and by the conflict returned when a
// refresh is blocked.
const (
	RefreshCodeRoutingDecision      = "routing_decision"
	RefreshCodePendingRoute         = "pending_route"
	RefreshCodePendingConfirmation  = "pending_confirmation"
	RefreshCodeMissingRouteDecision = "missing_route_decision"
	RefreshCodeNotStopped           = "not_stopped"
	RefreshCodeWorkflowNotFound     = "workflow_not_found"
)

const errNotStoppedRefresh = "only a stopped run can update its LOOP"

// refreshBlock is a routing reason that keeps the frozen graph from being
// swapped. Each one can be cleared by rewinding the nodes it names.
type refreshBlock struct {
	Code        string
	Message     string
	RoutedNodes []string
}

func runStoppedForRefresh(r domain.Run) bool {
	return !(r.Status == "running" || r.HasActiveNode() || (r.Status != "waiting" && !domain.TerminalRunStatus(r.Status)))
}

// refreshBlockers reports the first routing state of r that would make
// swapping its graph for latest unsafe, or nil. It has no side effects, so the
// preview, the dry run of a rewind and the refresh itself share it.
func refreshBlockers(r domain.Run, latest domain.WorkflowDefinition) *refreshBlock {
	// A route decision refers to edges in the frozen snapshot. Replacing that
	// graph while preserving completed nodes could activate the wrong branch.
	var routed []string
	for _, node := range orderedRunNodes(r) {
		if nr := r.Nodes[node]; nr != nil && nr.RouteDecision != nil {
			routed = append(routed, node)
		}
	}
	if len(routed) > 0 {
		return &refreshBlock{Code: RefreshCodeRoutingDecision, Message: "cannot refresh SOP after a routing decision; start a new run", RoutedNodes: routed}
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
				return &refreshBlock{Code: RefreshCodePendingRoute, Message: fmt.Sprintf("Node %s has a pending routing decision, so the SOP cannot be refreshed; approve under the original SOP first or restart the run", node.ID), RoutedNodes: []string{node.ID}}
			}
			continue
		}
		if latestConditionalSources[node.ID] {
			return &refreshBlock{Code: RefreshCodePendingConfirmation, Message: fmt.Sprintf("Node %s is awaiting human confirmation, but the new SOP adds conditional branches to it; approve under the original SOP first or restart the run", node.ID), RoutedNodes: []string{node.ID}}
		}
	}
	if nodeID := missingRouteDecision(latest, r); nodeID != "" {
		return missingRouteDecisionBlock(nodeID)
	}
	return nil
}

func missingRouteDecisionBlock(nodeID string) *refreshBlock {
	return &refreshBlock{Code: RefreshCodeMissingRouteDecision, Message: fmt.Sprintf("Cannot refresh the SOP: completed node %q needs a routing decision in the new SOP; create a new Run or adjust the SOP", nodeID), RoutedNodes: []string{nodeID}}
}

// orderedRunNodes lists the snapshot's node ids in topological order, keeping
// the declared order among nodes that do not depend on each other.
func orderedRunNodes(r domain.Run) []string {
	return topoOrder(r.WorkflowSnapshot)
}

func topoOrder(wf domain.WorkflowDefinition) []string {
	known := map[string]bool{}
	for _, n := range wf.Nodes {
		known[n.ID] = true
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
		for _, n := range wf.Nodes {
			if placed[n.ID] || indegree[n.ID] > 0 {
				continue
			}
			placed[n.ID] = true
			out = append(out, n.ID)
			progressed = true
			for _, edge := range wf.Edges {
				if edge.Source == n.ID && known[edge.Target] {
					indegree[edge.Target]--
				}
			}
			break
		}
		if !progressed {
			// A cycle: keep the remaining nodes in declared order.
			for _, n := range wf.Nodes {
				if !placed[n.ID] {
					placed[n.ID] = true
					out = append(out, n.ID)
				}
			}
		}
	}
	return out
}

// cloneRunNodes copies r with its own node runs, so a dry run can reset them
// without touching the stored state RunState may share.
func cloneRunNodes(r domain.Run) domain.Run {
	clone := r
	clone.Nodes = make(map[string]*domain.NodeRun, len(r.Nodes))
	for id, nr := range r.Nodes {
		if nr == nil {
			continue
		}
		cp := *nr
		clone.Nodes[id] = &cp
	}
	return clone
}

func workflowHasNode(wf domain.WorkflowDefinition, id string) (domain.WorkflowNode, bool) {
	for _, n := range wf.Nodes {
		if n.ID == id {
			return n, true
		}
	}
	return domain.WorkflowNode{}, false
}

// rewindReset validates target as a rewind point for refreshing r to latest
// and returns the nodes the rewind resets. It never changes r.
func (e *Engine) rewindReset(r domain.Run, latest domain.WorkflowDefinition, target string) (map[string]bool, error) {
	wf := r.WorkflowSnapshot
	def, ok := workflowHasNode(wf, target)
	if !ok || r.Nodes[target] == nil {
		return nil, apperr.Newf(apperr.Invalid, "rewind target %s is not a node of this run", target)
	}
	if _, ok := workflowHasNode(latest, target); !ok {
		return nil, apperr.Newf(apperr.Invalid, "rewind target %s no longer exists in the latest LOOP", target)
	}
	if !workflowUpstreamSucceeded(wf, r, target) {
		return nil, apperr.Newf(apperr.Invalid, "rewind target %s has unfinished upstream nodes", target)
	}
	if err := e.guardRoutingRoleDrift(r, target); err != nil {
		return nil, apperr.New(apperr.Invalid, err.Error())
	}
	reset := descendants(wf, target)
	reset[target] = true
	reworks := r.Nodes[target].ReworkCount
	if def.MaxReworks > 0 && reworks >= def.MaxReworks {
		return nil, apperr.Newf(apperr.Invalid, "rework limit reached for rewind target %s", target)
	}
	// A rewind sends the waiting gate back the way a reject would, so the
	// gate's own rework budget applies too.
	for _, node := range wf.Nodes {
		nr := r.Nodes[node.ID]
		if !reset[node.ID] || nr == nil || nr.Status != "waiting_approval" {
			continue
		}
		if node.MaxReworks > 0 && reworks >= node.MaxReworks {
			return nil, apperr.Newf(apperr.Invalid, "rework limit reached for %s", node.ID)
		}
	}
	trial := cloneRunNodes(r)
	resetNodesForRework(&trial, reset, target, "")
	if block := refreshBlockers(trial, latest); block != nil {
		return nil, apperr.Newf(apperr.Invalid, "rewinding to %s does not clear what blocks the LOOP update: %s", target, block.Message)
	}
	for _, node := range latest.Nodes {
		if trial.Nodes[node.ID] == nil {
			trial.Nodes[node.ID] = &domain.NodeRun{NodeID: node.ID, Status: "pending"}
		}
	}
	if !workflowUpstreamSucceeded(latest, trial, target) {
		return nil, apperr.Newf(apperr.Invalid, "rewind target %s has unfinished upstream nodes in the latest LOOP", target)
	}
	return reset, nil
}

// rewindCandidates lists, in topological order, every node r can be rewound to
// so that refreshing to latest is no longer blocked.
func (e *Engine) rewindCandidates(r domain.Run, latest domain.WorkflowDefinition) []RewindCandidate {
	order := orderedRunNodes(r)
	out := []RewindCandidate{}
	for _, id := range order {
		reset, err := e.rewindReset(r, latest, id)
		if err != nil {
			continue
		}
		def, _ := workflowHasNode(r.WorkflowSnapshot, id)
		resets := make([]string, 0, len(reset))
		resets = append(resets, id)
		for _, other := range order {
			if other != id && reset[other] {
				resets = append(resets, other)
			}
		}
		out = append(out, RewindCandidate{NodeID: id, Name: cmp.Or(strings.TrimSpace(def.Name), id), Resets: resets})
	}
	return out
}

// defaultRewindTarget picks the candidate that resets the fewest nodes, i.e.
// the one closest to where the run stopped. Ties go to the node whose routing
// decision is the most recent, then to the later node.
func defaultRewindTarget(r domain.Run, candidates []RewindCandidate) string {
	best := -1
	for i, c := range candidates {
		if best < 0 {
			best = i
			continue
		}
		b := candidates[best]
		switch {
		case len(c.Resets) < len(b.Resets):
			best = i
		case len(c.Resets) == len(b.Resets) && !routedAt(r, c.NodeID).Before(routedAt(r, b.NodeID)):
			best = i
		}
	}
	if best < 0 {
		return ""
	}
	return candidates[best].NodeID
}

func routedAt(r domain.Run, id string) time.Time {
	if nr := r.Nodes[id]; nr != nil && nr.RouteDecision != nil {
		return nr.FinishedAt
	}
	return time.Time{}
}

// refreshRewindUnavailable explains why r cannot be rewound at all before a
// refresh, or returns "".
func (e *Engine) refreshRewindUnavailable(r domain.Run) string {
	if !r.WorkspaceCleanedAt.IsZero() {
		return "the run's workspace was reclaimed; use \"Rerun from here\" to restore it before rewinding"
	}
	if err := forbidClosedGongfengIssue(e.repo, r); err != nil {
		return err.Error()
	}
	return ""
}

func (e *Engine) blockedRefreshError(r domain.Run, latest domain.WorkflowDefinition, block *refreshBlock) error {
	candidates := []RewindCandidate{}
	if e.refreshRewindUnavailable(r) == "" {
		candidates = e.rewindCandidates(r, latest)
	}
	routed := block.RoutedNodes
	if routed == nil {
		routed = []string{}
	}
	return apperr.New(apperr.Conflict, block.Message).
		With("code", block.Code).
		With("routedNodes", routed).
		With("rewindCandidates", candidates).
		With("defaultRewindTo", defaultRewindTarget(r, candidates))
}

// RefreshSOPPreview reports what RefreshRunSOPWith would do for runID without
// changing the run: whether it is up to date, whether a routing decision
// blocks the update and which nodes the run can be rewound to.
func (e *Engine) RefreshSOPPreview(runID string) (RefreshSOPPreview, error) {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	preview := RefreshSOPPreview{RoutedNodes: []string{}, RewindCandidates: []RewindCandidate{}}
	r, ok := e.repo.RunState(runID)
	if !ok {
		return preview, apperr.New(apperr.NotFound, "run not found")
	}
	latest, ok := latestWorkflowDefinition(e.repo, r.WorkflowID)
	if !ok {
		preview.Blocked, preview.Code, preview.Message = true, RefreshCodeWorkflowNotFound, "workflow not found"
		return preview, nil
	}
	if r.WorkflowSnapshot.Version == latest.Version && r.WorkflowSnapshot.Revision == latest.Revision {
		preview.UpToDate = true
		return preview, nil
	}
	if !runStoppedForRefresh(r) {
		preview.Blocked, preview.Code, preview.Message = true, RefreshCodeNotStopped, errNotStoppedRefresh
		return preview, nil
	}
	block := refreshBlockers(r, latest)
	if block == nil {
		return preview, nil
	}
	preview.Blocked, preview.Code, preview.Message = true, block.Code, block.Message
	if block.RoutedNodes != nil {
		preview.RoutedNodes = block.RoutedNodes
	}
	if reason := e.refreshRewindUnavailable(r); reason != "" {
		preview.RewindBlockedReason = reason
		return preview, nil
	}
	preview.RewindCandidates = e.rewindCandidates(r, latest)
	preview.DefaultRewindTo = defaultRewindTarget(r, preview.RewindCandidates)
	return preview, nil
}

// RefreshRewindApprovalNode names the node whose approvers may rewind runID to
// target: the waiting gate the rewind sends back, or target itself.
func (e *Engine) RefreshRewindApprovalNode(runID, target string) string {
	r, ok := e.repo.RunState(runID)
	if !ok {
		return target
	}
	reset := descendants(r.WorkflowSnapshot, target)
	reset[target] = true
	for _, id := range orderedRunNodes(r) {
		if nr := r.Nodes[id]; reset[id] && nr != nil && nr.Status == "waiting_approval" {
			return id
		}
	}
	return target
}

// RefreshRunSOPWith replaces a stopped Run's frozen graph with the latest
// LOOP. With opts.RewindTo it first resets that node and its downstream, as a
// reject would, so routing decisions taken on the old graph are made again on
// the new one, and the run continues. The whole update happens under one lock
// and lease; any failure leaves the stored run untouched.
func (e *Engine) RefreshRunSOPWith(runID string, opts RefreshSOPOptions) error {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	target := strings.TrimSpace(opts.RewindTo)
	r, ok := e.repo.RunState(runID)
	if !ok {
		return fmt.Errorf("run not found")
	}
	if !runStoppedForRefresh(r) {
		return errors.New(errNotStoppedRefresh)
	}
	if target != "" {
		if e.executes() && e.workspaceBlocked(r) {
			return fmt.Errorf("run %s workspace is bound to %s:%s; update the LOOP on the bound instance (or clear this run's workspace binding and retry)", runID, r.WorkspaceHost, r.WorkspaceRoot)
		}
		if reason := e.refreshRewindUnavailable(r); reason != "" {
			return apperr.New(apperr.Conflict, "cannot rewind before updating the LOOP: "+reason)
		}
	}
	if e.executes() {
		var err error
		r, err = e.acquireLease(r)
		if err != nil {
			return err
		}
	}
	latest, ok := latestWorkflowDefinition(e.repo, r.WorkflowID)
	if !ok {
		return fmt.Errorf("workflow not found")
	}
	previousVersion, previousRevision := r.WorkflowSnapshot.Version, r.WorkflowSnapshot.Revision
	if previousVersion == latest.Version && previousRevision == latest.Revision {
		return nil
	}
	var stale []string
	if target != "" {
		reset, err := e.rewindReset(r, latest, target)
		if err != nil {
			return err
		}
		// Work on private node copies until every check has passed, so a late
		// failure cannot leak a half-applied reset into shared state.
		r = cloneRunNodes(r)
		markLegacyRoutingReplays(&r, reset)
		reason := strings.TrimSpace(opts.Reason)
		if reason == "" {
			reason = "Rewound to update the LOOP"
		}
		feedback := recordHumanContext(&r, target, reason, "")
		stale, _ = resetNodesForRework(&r, reset, target, feedback)
	}
	if block := refreshBlockers(r, latest); block != nil {
		if target != "" {
			return apperr.Newf(apperr.Invalid, "rewinding to %s does not clear what blocks the LOOP update: %s", target, block.Message)
		}
		return e.blockedRefreshError(r, latest, block)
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
		return fmt.Errorf("%s", missingRouteDecisionBlock(nodeID).Message)
	}
	for _, node := range latest.Nodes {
		if r.Nodes[node.ID] == nil {
			r.Nodes[node.ID] = &domain.NodeRun{NodeID: node.ID, Status: "pending"}
		}
	}
	if target != "" && !workflowUpstreamSucceeded(latest, r, target) {
		return apperr.Newf(apperr.Invalid, "rewind target %s has unfinished upstream nodes in the latest LOOP", target)
	}
	latest.RoutingRoleFingerprints = captureRoutingRoleFingerprints(e.repo, latest)
	r.WorkflowSnapshot = latest
	message := fmt.Sprintf("Updated to the latest LOOP: v%d #%d → v%d #%d (keeping the current run environment)", previousVersion, previousRevision, latest.Version, latest.Revision)
	if target == "" {
		e.event(&r, "", "run.workflow_refreshed", message)
		appendControlTelemetry(&r, "", "run.workflow_refreshed", message)
		if err := e.repo.PutRun(r); err != nil {
			return err
		}
		e.publish(runID)
		return nil
	}
	message += fmt.Sprintf("; rewound to %s", target)
	rewound := fmt.Sprintf("Rewound to %s before updating the LOOP", target)
	if reason := strings.TrimSpace(opts.Reason); reason != "" {
		rewound += ": " + reason
	}
	e.event(&r, target, "run.rewound_for_refresh", rewound)
	appendControlTelemetry(&r, target, "run.rewound_for_refresh", rewound)
	e.event(&r, target, "run.workflow_refreshed", message)
	appendControlTelemetry(&r, target, "run.workflow_refreshed", message)
	r.Status = "running"
	if err := e.persistControlDecision(runID, r, false); err != nil {
		return err
	}
	markRunRelationsRunning(e.repo, r)
	e.cancelLiveChildRuns(stale)
	return nil
}

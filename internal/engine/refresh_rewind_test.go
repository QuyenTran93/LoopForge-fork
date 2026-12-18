package engine

import (
	"agentflow/internal/apperr"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"slices"
	"strings"
	"testing"
	"time"
)

func routeEdgeTo(id, source, target, value string) domain.WorkflowEdge {
	return domain.WorkflowEdge{ID: id, Source: source, Target: target, Condition: &domain.WorkflowCondition{Type: "route", Values: []string{value}}}
}

// incidentWorkflow mirrors the original report: vote-route has chosen "skip",
// the CI gate it selected waits for approval, and the LOOP gained a step.
func incidentWorkflow(id string) domain.WorkflowDefinition {
	return domain.WorkflowDefinition{ID: id, Name: id, Version: 1, Revision: 1, Nodes: []domain.WorkflowNode{
		{ID: "spec", Name: "Spec", Type: "script"},
		{ID: "implement", Name: "Implement", Type: "script"},
		{ID: "vote-route", Name: "Vote route", Type: "script"},
		{ID: "ci-gate", Name: "CI gate", Type: "approval"},
		{ID: "ci-run", Name: "CI run", Type: "script"},
	}, Edges: []domain.WorkflowEdge{
		{ID: "e1", Source: "spec", Target: "implement"},
		{ID: "e2", Source: "implement", Target: "vote-route"},
		routeEdgeTo("skip", "vote-route", "ci-gate", "skip"),
		routeEdgeTo("run", "vote-route", "ci-run", "run"),
	}}
}

func incidentRun(id string, wf domain.WorkflowDefinition) domain.Run {
	finished := time.Now().UTC().Add(-time.Minute)
	return domain.Run{ID: id, WorkflowID: wf.ID, WorkflowSnapshot: wf, Status: "waiting",
		Nodes: map[string]*domain.NodeRun{
			"spec":       {NodeID: "spec", Status: "succeeded", Output: "spec output", Attempt: 1, FinishedAt: finished.Add(-2 * time.Minute)},
			"implement":  {NodeID: "implement", Status: "succeeded", Output: "implement output", Attempt: 1, FinishedAt: finished.Add(-time.Minute)},
			"vote-route": {NodeID: "vote-route", Status: "succeeded", Output: "skip", Attempt: 1, FinishedAt: finished, RouteDecision: &domain.RouteDecision{Values: domain.RouteValues{"skip"}, SelectedEdges: map[string]bool{"id:skip": true}, EdgeKeyVersion: 1}},
			"ci-gate":    {NodeID: "ci-gate", Status: "waiting_approval", Attempt: 1, Activity: "Waiting for CI"},
			"ci-run":     {NodeID: "ci-run", Status: "skipped"},
		},
		Artifacts: []domain.Artifact{{ID: "spec-1", NodeID: "spec", Attempt: 1, Name: "spec.md", MediaType: "text/markdown", Content: "# spec"}},
	}
}

func newRewindFixture(t *testing.T, wf domain.WorkflowDefinition, run domain.Run, latest domain.WorkflowDefinition) (*Engine, *repo.Store) {
	t.Helper()
	e, s := newRecoveryEngine(t)
	e.executeRuns = false
	if err := s.PutWorkflow(latest); err != nil {
		t.Fatal(err)
	}
	if err := s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	return e, s
}

// incidentLatest adds a step after the CI gate, as the edited LOOP did, and
// widens vote-route's "skip" branch, so the committed decision no longer maps
// onto an identical edge and the refresh still needs a rewind.
func incidentLatest(wf domain.WorkflowDefinition) domain.WorkflowDefinition {
	latest := wf
	latest.Version, latest.Revision = 2, 1
	latest.Nodes = append(append([]domain.WorkflowNode(nil), wf.Nodes...), domain.WorkflowNode{ID: "ci-other", Name: "Other CI", Type: "script"})
	latest.Edges = append(append([]domain.WorkflowEdge(nil), wf.Edges...), domain.WorkflowEdge{ID: "e9", Source: "ci-gate", Target: "ci-other"})
	for i, edge := range latest.Edges {
		if edge.ID == "skip" && edge.Source == "vote-route" {
			widened := routeEdgeTo(edge.ID, edge.Source, edge.Target, "skip")
			widened.Condition.Values = append(widened.Condition.Values, "skip-ci")
			latest.Edges[i] = widened
		}
	}
	return latest
}

func candidateIDs(candidates []RewindCandidate) []string {
	out := []string{}
	for _, c := range candidates {
		out = append(out, c.NodeID)
	}
	return out
}

func TestRefreshSOPPreviewOffersRewindForRoutingDecision(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("rewind-preview")
	e, s := newRewindFixture(t, wf, incidentRun("run-rewind-preview", wf), incidentLatest(wf))
	before, _ := s.Run("run-rewind-preview")
	p, err := e.RefreshSOPPreview("run-rewind-preview")
	if err != nil {
		t.Fatal(err)
	}
	if p.UpToDate || !p.Blocked || p.Code != "routing_decision" || p.DefaultRewindTo != "vote-route" || !strings.Contains(p.Message, "routing decision") {
		t.Fatalf("preview = %+v", p)
	}
	if got := candidateIDs(p.RewindCandidates); !slices.Equal(got, []string{"spec", "implement", "vote-route"}) {
		t.Fatalf("candidates = %v", got)
	}
	if !slices.Equal(p.RoutedNodes, []string{"vote-route"}) {
		t.Fatalf("routed nodes = %v", p.RoutedNodes)
	}
	vote := p.RewindCandidates[2]
	if vote.Name != "Vote route" || !slices.Equal(vote.Resets, []string{"vote-route", "ci-gate", "ci-run"}) {
		t.Fatalf("vote-route candidate = %+v", vote)
	}
	after, _ := s.Run("run-rewind-preview")
	if after.Revision != before.Revision || after.WorkflowSnapshot.Version != 1 || after.Nodes["vote-route"].RouteDecision == nil {
		t.Fatalf("preview changed the run: revision %d -> %d", before.Revision, after.Revision)
	}
}

func TestRefreshSOPWithRewindToRoutingNode(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("rewind-apply")
	e, s := newRewindFixture(t, wf, incidentRun("run-rewind-apply", wf), incidentLatest(wf))
	if err := e.RefreshRunSOPWith("run-rewind-apply", RefreshSOPOptions{RewindTo: "vote-route", Reason: "CI moved to a new runner"}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Run("run-rewind-apply")
	if got.Status != "running" || got.WorkflowSnapshot.Version != 2 {
		t.Fatalf("run status=%s version=%d", got.Status, got.WorkflowSnapshot.Version)
	}
	for _, id := range []string{"vote-route", "ci-gate", "ci-run", "ci-other"} {
		if nr := got.Nodes[id]; nr == nil || nr.Status != "pending" || nr.RouteDecision != nil || nr.Output != "" {
			t.Fatalf("%s = %+v, want clean pending", id, nr)
		}
	}
	if got.Nodes["vote-route"].ReworkCount != 1 || got.Nodes["vote-route"].ReworksBy["ci-gate"] != 1 || !strings.Contains(got.Nodes["vote-route"].Feedback, "CI moved") {
		t.Fatalf("vote-route = %+v", got.Nodes["vote-route"])
	}
	if got.Nodes["spec"].Status != "succeeded" || got.Nodes["spec"].Output != "spec output" || got.Nodes["implement"].Status != "succeeded" || got.Nodes["implement"].Output != "implement output" {
		t.Fatalf("upstream changed: spec=%+v implement=%+v", got.Nodes["spec"], got.Nodes["implement"])
	}
	if len(got.Artifacts) == 0 || got.Artifacts[0].NodeID != "spec" {
		t.Fatalf("upstream artifacts lost: %+v", got.Artifacts)
	}
	refreshed, rewound := false, false
	for _, ev := range got.Events {
		if ev.Type == "run.workflow_refreshed" && strings.Contains(ev.Message, "vote-route") {
			refreshed = true
		}
		if ev.Type == "run.rewound_for_refresh" && ev.NodeID == "vote-route" {
			rewound = true
		}
	}
	if !refreshed || !rewound {
		t.Fatalf("events = %+v", got.Events)
	}
}

// A reset gate's child LOOP is stale once the rewind replays the gate, so it
// must be stopped, as Reject does, rather than keep working beside the replay.
func TestRefreshSOPRewindCancelsStaleChildRun(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("rewind-child")
	run := incidentRun("run-rewind-child", wf)
	run.Nodes["vote-route"].ChildRunID = "run-rewind-child-sub"
	e, s := newRewindFixture(t, wf, run, incidentLatest(wf))
	child := domain.Run{ID: "run-rewind-child-sub", WorkflowID: wf.ID, WorkflowSnapshot: wf, Status: "waiting",
		ExecutionContext: domain.TelemetryContext{ParentRunID: run.ID},
		Nodes:            map[string]*domain.NodeRun{"spec": {NodeID: "spec", Status: "waiting_approval"}}}
	if err := s.PutRun(child); err != nil {
		t.Fatal(err)
	}
	if err := e.RefreshRunSOPWith(run.ID, RefreshSOPOptions{RewindTo: "vote-route"}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Run(run.ID)
	if got.Nodes["vote-route"].ChildRunID != "" {
		t.Fatalf("vote-route still references child %q", got.Nodes["vote-route"].ChildRunID)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		sub, _ := s.RunState(child.ID)
		if !isLiveStatus(sub.Status) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("stale child run still %s", sub.Status)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRefreshSOPWithRewindToEarlierNode(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("rewind-earlier")
	e, s := newRewindFixture(t, wf, incidentRun("run-rewind-earlier", wf), incidentLatest(wf))
	if err := e.RefreshRunSOPWith("run-rewind-earlier", RefreshSOPOptions{RewindTo: "implement"}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Run("run-rewind-earlier")
	if got.Status != "running" || got.Nodes["implement"].Status != "pending" || got.Nodes["implement"].ReworkCount != 1 || got.Nodes["vote-route"].Status != "pending" || got.Nodes["vote-route"].ReworkCount != 0 || got.Nodes["spec"].Status != "succeeded" {
		t.Fatalf("nodes = implement %+v vote-route %+v spec %+v", got.Nodes["implement"], got.Nodes["vote-route"], got.Nodes["spec"])
	}
}

func assertRewindRejected(t *testing.T, e *Engine, s *repo.Store, runID, target, want string) {
	t.Helper()
	before, _ := s.Run(runID)
	err := e.RefreshRunSOPWith(runID, RefreshSOPOptions{RewindTo: target})
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("rewind to %s error = %v, want %q", target, err, want)
	}
	if ae, ok := apperr.As(err); !ok || (ae.Kind != apperr.Invalid && ae.Kind != apperr.Conflict) {
		t.Fatalf("rewind to %s error kind = %#v", target, err)
	}
	after, _ := s.Run(runID)
	if after.Revision != before.Revision || after.Status != before.Status || after.WorkflowSnapshot.Version != before.WorkflowSnapshot.Version {
		t.Fatalf("rejected rewind changed run: %+v", after)
	}
	for id, nr := range before.Nodes {
		if after.Nodes[id] == nil || after.Nodes[id].Status != nr.Status || after.Nodes[id].ReworkCount != nr.ReworkCount {
			t.Fatalf("rejected rewind changed node %s: %+v", id, after.Nodes[id])
		}
	}
}

func TestRefreshSOPRewindMustCoverEveryRoutingDecision(t *testing.T) {
	t.Parallel()
	wf := domain.WorkflowDefinition{ID: "rewind-two-routes", Name: "two routes", Version: 1, Revision: 1, Nodes: []domain.WorkflowNode{
		{ID: "start", Type: "script"}, {ID: "route-a", Type: "script"}, {ID: "route-b", Type: "script"},
		{ID: "a-yes", Type: "script"}, {ID: "b-yes", Type: "approval"},
	}, Edges: []domain.WorkflowEdge{
		{ID: "s-a", Source: "start", Target: "route-a"}, {ID: "s-b", Source: "start", Target: "route-b"},
		routeEdgeTo("ay", "route-a", "a-yes", "yes"), routeEdgeTo("by", "route-b", "b-yes", "yes"),
	}}
	decision := func(edge string) *domain.RouteDecision {
		return &domain.RouteDecision{Values: domain.RouteValues{"yes"}, SelectedEdges: map[string]bool{"id:" + edge: true}, EdgeKeyVersion: 1}
	}
	run := domain.Run{ID: "run-rewind-two-routes", WorkflowID: wf.ID, WorkflowSnapshot: wf, Status: "waiting", Nodes: map[string]*domain.NodeRun{
		"start":   {NodeID: "start", Status: "succeeded"},
		"route-a": {NodeID: "route-a", Status: "succeeded", RouteDecision: decision("ay")},
		"route-b": {NodeID: "route-b", Status: "succeeded", RouteDecision: decision("by")},
		"a-yes":   {NodeID: "a-yes", Status: "succeeded"},
		"b-yes":   {NodeID: "b-yes", Status: "waiting_approval"},
	}}
	latest := wf
	latest.Version = 2
	// Both routing nodes gain a "no" branch, so neither decision is kept.
	latest.Nodes = append(slices.Clone(wf.Nodes), domain.WorkflowNode{ID: "no", Type: "script"})
	latest.Edges = append(slices.Clone(wf.Edges), routeEdgeTo("an", "route-a", "no", "no"), routeEdgeTo("bn", "route-b", "no", "no"))
	e, s := newRewindFixture(t, wf, run, latest)
	p, err := e.RefreshSOPPreview(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := candidateIDs(p.RewindCandidates); !slices.Equal(got, []string{"start"}) || p.DefaultRewindTo != "start" {
		t.Fatalf("candidates = %v default %q", got, p.DefaultRewindTo)
	}
	assertRewindRejected(t, e, s, run.ID, "route-b", "route-a")
	assertRewindRejected(t, e, s, run.ID, "b-yes", "does not clear")
}

func TestRefreshSOPRewindRejectsUnfinishedUpstream(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("rewind-upstream")
	run := incidentRun("run-rewind-upstream", wf)
	run.Nodes["implement"].Status = "failed"
	e, s := newRewindFixture(t, wf, run, incidentLatest(wf))
	assertRewindRejected(t, e, s, run.ID, "vote-route", "unfinished upstream")

	// A node inserted upstream in the new LOOP has not run either.
	wf2 := incidentWorkflow("rewind-upstream-latest")
	latest := incidentLatest(wf2)
	latest.Nodes = append(latest.Nodes, domain.WorkflowNode{ID: "pre-vote", Type: "script"})
	latest.Edges = append(latest.Edges, domain.WorkflowEdge{ID: "pv", Source: "pre-vote", Target: "vote-route"})
	e2, s2 := newRewindFixture(t, wf2, incidentRun("run-rewind-upstream-latest", wf2), latest)
	p, err := e2.RefreshSOPPreview("run-rewind-upstream-latest")
	if err != nil {
		t.Fatal(err)
	}
	if got := candidateIDs(p.RewindCandidates); slices.Contains(got, "vote-route") || !slices.Contains(got, "implement") {
		t.Fatalf("candidates = %v", got)
	}
	assertRewindRejected(t, e2, s2, "run-rewind-upstream-latest", "vote-route", "latest LOOP")
}

func TestRefreshSOPRewindRespectsReworkLimits(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("rewind-limit")
	wf.Nodes[3].MaxReworks = 1 // ci-gate is the waiting node sending the run back
	run := incidentRun("run-rewind-limit", wf)
	// Only ci-gate's own sends count against ci-gate's budget.
	run.Nodes["vote-route"].ReworkCount = 1
	run.Nodes["vote-route"].ReworksBy = map[string]int{"ci-gate": 1}
	e, s := newRewindFixture(t, wf, run, incidentLatest(wf))
	assertRewindRejected(t, e, s, run.ID, "vote-route", "rework limit")
	p, err := e.RefreshSOPPreview(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := candidateIDs(p.RewindCandidates); slices.Contains(got, "vote-route") || p.DefaultRewindTo != "implement" {
		t.Fatalf("candidates = %v default %q", got, p.DefaultRewindTo)
	}

	own := incidentWorkflow("rewind-own-limit")
	own.Nodes[1].MaxReworks = 2 // implement's own budget
	ownRun := incidentRun("run-rewind-own-limit", own)
	ownRun.Nodes["implement"].ReworkCount = 2
	e2, s2 := newRewindFixture(t, own, ownRun, incidentLatest(own))
	assertRewindRejected(t, e2, s2, ownRun.ID, "implement", "rework limit")

	// Reworks another gate asked for do not spend ci-gate's budget.
	other := incidentWorkflow("rewind-other-gate")
	other.Nodes[3].MaxReworks = 1
	otherRun := incidentRun("run-rewind-other-gate", other)
	otherRun.Nodes["vote-route"].ReworkCount = 1
	otherRun.Nodes["vote-route"].ReworksBy = map[string]int{"review-auto": 1}
	e3, _ := newRewindFixture(t, other, otherRun, incidentLatest(other))
	if err := e3.RefreshRunSOPWith(otherRun.ID, RefreshSOPOptions{RewindTo: "vote-route"}); err != nil {
		t.Fatal(err)
	}
}

func TestRefreshSOPRewindRejectsTargetMissingFromLatest(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("rewind-missing")
	latest := incidentLatest(wf)
	latest.Nodes = slices.DeleteFunc(slices.Clone(latest.Nodes), func(n domain.WorkflowNode) bool { return n.ID == "vote-route" })
	latest.Nodes = append(latest.Nodes, domain.WorkflowNode{ID: "vote-route-2", Type: "script"})
	latest.Edges = []domain.WorkflowEdge{{ID: "e1", Source: "spec", Target: "implement"}, {ID: "e2", Source: "implement", Target: "vote-route-2"}, routeEdgeTo("skip", "vote-route-2", "ci-gate", "skip")}
	missing := incidentRun("run-rewind-missing", wf)
	missing.Nodes["ci-run"].Status = "pending"
	e, s := newRewindFixture(t, wf, missing, latest)
	assertRewindRejected(t, e, s, "run-rewind-missing", "vote-route", "no longer exists")
	assertRewindRejected(t, e, s, "run-rewind-missing", "nope", "not part of")
	assertRewindRejected(t, e, s, "run-rewind-missing", "ci-run", "has not run")
	if err := e.RefreshRunSOPWith("run-rewind-missing", RefreshSOPOptions{RewindTo: "implement"}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Run("run-rewind-missing")
	if got.Status != "running" || got.Nodes["vote-route-2"].Status != "pending" || got.Nodes["vote-route"].RouteDecision != nil {
		t.Fatalf("refreshed run = %+v", got.Nodes)
	}
}

func TestRefreshSOPWithoutRewindKeepsRoutingBlock(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("rewind-none")
	e, s := newRewindFixture(t, wf, incidentRun("run-rewind-none", wf), incidentLatest(wf))
	before, _ := s.Run("run-rewind-none")
	err := e.RefreshRunSOP("run-rewind-none")
	ae, ok := apperr.As(err)
	if !ok || ae.Kind != apperr.Conflict || !strings.Contains(ae.Message, "routing decision") || ae.Fields["code"] != "routing_decision" || ae.Fields["defaultRewindTo"] != "vote-route" {
		t.Fatalf("refresh error = %#v", err)
	}
	if got := candidateIDs(ae.Fields["rewindCandidates"].([]RewindCandidate)); !slices.Contains(got, "vote-route") {
		t.Fatalf("candidates = %v", got)
	}
	after, _ := s.Run("run-rewind-none")
	if after.Revision != before.Revision || after.Status != "waiting" || after.WorkflowSnapshot.Version != 1 {
		t.Fatalf("blocked refresh changed run: %+v", after)
	}
}

func TestRefreshSOPRewindStateGuards(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("rewind-guards")
	latest := incidentLatest(wf)

	running := incidentRun("run-rewind-running", wf)
	running.Status = "running"
	e, s := newRewindFixture(t, wf, running, latest)
	if err := e.RefreshRunSOPWith(running.ID, RefreshSOPOptions{RewindTo: "vote-route"}); err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Fatalf("running rewind error = %v", err)
	}
	if p, err := e.RefreshSOPPreview(running.ID); err != nil || !p.Blocked || p.Code != "not_stopped" || len(p.RewindCandidates) != 0 {
		t.Fatalf("running preview = %+v, %v", p, err)
	}

	cleaned := incidentRun("run-rewind-cleaned", wf)
	cleaned.WorkspaceCleanedAt = time.Now().UTC()
	if err := s.PutRun(cleaned); err != nil {
		t.Fatal(err)
	}
	assertRewindRejected(t, e, s, cleaned.ID, "vote-route", "reclaimed")
	if p, err := e.RefreshSOPPreview(cleaned.ID); err != nil || p.Code != "routing_decision" || len(p.RewindCandidates) != 0 || p.RewindUnavailable == "" {
		t.Fatalf("reclaimed preview = %+v, %v", p, err)
	}
	// A plain refresh must offer the same (empty) rewind choices as the preview.
	plain := e.RefreshRunSOP(cleaned.ID)
	ae, ok := apperr.As(plain)
	if !ok || ae.Kind != apperr.Conflict || ae.Fields["code"] != "routing_decision" || ae.Fields["defaultRewindTo"] != "" || ae.Fields["rewindUnavailable"] == "" {
		t.Fatalf("reclaimed plain refresh error = %#v", plain)
	}
	if got := ae.Fields["rewindCandidates"].([]RewindCandidate); len(got) != 0 {
		t.Fatalf("reclaimed plain refresh candidates = %v", got)
	}

	current := incidentRun("run-rewind-current", latest)
	if err := s.PutRun(current); err != nil {
		t.Fatal(err)
	}
	assertRewindRejected(t, e, s, current.ID, "vote-route", "latest LOOP")
	if p, err := e.RefreshSOPPreview(current.ID); err != nil || !p.UpToDate || p.Blocked {
		t.Fatalf("current preview = %+v, %v", p, err)
	}
	if _, err := e.RefreshSOPPreview("missing"); err == nil {
		t.Fatal("missing run preview succeeded")
	}
}

func TestRefreshSOPPreviewReportsUnblockedRefresh(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("rewind-unblocked")
	run := incidentRun("run-rewind-unblocked", wf)
	run.Nodes["implement"].Status = "waiting_approval"
	run.Nodes["vote-route"] = &domain.NodeRun{NodeID: "vote-route", Status: "pending"}
	run.Nodes["ci-gate"] = &domain.NodeRun{NodeID: "ci-gate", Status: "pending"}
	run.Nodes["ci-run"] = &domain.NodeRun{NodeID: "ci-run", Status: "pending"}
	e, _ := newRewindFixture(t, wf, run, incidentLatest(wf))
	p, err := e.RefreshSOPPreview(run.ID)
	if err != nil || p.UpToDate || p.Blocked || p.Code != "" || len(p.RewindCandidates) != 0 {
		t.Fatalf("preview = %+v, %v", p, err)
	}
}

func TestRefreshSOPPendingRouteOffersRewind(t *testing.T) {
	t.Parallel()
	wf := incidentWorkflow("rewind-pending-route")
	run := incidentRun("run-rewind-pending-route", wf)
	run.Nodes["vote-route"] = &domain.NodeRun{NodeID: "vote-route", Status: "waiting_approval", Attempt: 1, GateResult: &domain.GateResult{Decision: "human", Route: domain.RouteValues{"skip"}}}
	run.Nodes["ci-gate"] = &domain.NodeRun{NodeID: "ci-gate", Status: "pending"}
	run.Nodes["ci-run"] = &domain.NodeRun{NodeID: "ci-run", Status: "pending"}
	e, s := newRewindFixture(t, wf, run, incidentLatest(wf))
	err := e.RefreshRunSOP(run.ID)
	ae, ok := apperr.As(err)
	if !ok || ae.Fields["code"] != "pending_route" || ae.Fields["defaultRewindTo"] != "vote-route" {
		t.Fatalf("pending route refresh error = %#v", err)
	}
	if err := e.RefreshRunSOPWith(run.ID, RefreshSOPOptions{RewindTo: "vote-route"}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Run(run.ID)
	if got.Nodes["vote-route"].Status != "pending" || got.Nodes["vote-route"].GateResult != nil || got.WorkflowSnapshot.Version != 2 {
		t.Fatalf("vote-route = %+v", got.Nodes["vote-route"])
	}
}

func TestTopologicalNodeIDsKeepsUpstreamFirst(t *testing.T) {
	t.Parallel()
	wf := domain.WorkflowDefinition{Nodes: []domain.WorkflowNode{{ID: "c"}, {ID: "b"}, {ID: "a"}, {ID: "loop1"}, {ID: "loop2"}}, Edges: []domain.WorkflowEdge{
		{Source: "a", Target: "b"}, {Source: "b", Target: "c"}, {Source: "loop1", Target: "loop2"}, {Source: "loop2", Target: "loop1"},
	}}
	if got := topologicalNodeIDs(wf); !slices.Equal(got, []string{"a", "b", "c", "loop1", "loop2"}) {
		t.Fatalf("order = %v", got)
	}
}

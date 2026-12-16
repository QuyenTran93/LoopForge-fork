package engine

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

// rewindWorkflow mirrors the incident: spec → implement → vote-route, which
// routes either to ci-gate (then done) or straight to done.
func rewindWorkflow(id string) domain.WorkflowDefinition {
	return domain.WorkflowDefinition{ID: id, Name: "rewind", Version: 1, SandboxProfileID: repo.TestNativeSandboxID, Nodes: []domain.WorkflowNode{
		{ID: "spec", Name: "Spec", Type: "script", Script: "echo spec", MaxAttempts: 1},
		{ID: "implement", Name: "Implement", Type: "script", Script: "echo implement", MaxAttempts: 1},
		{ID: "vote-route", Name: "Vote route", Type: "script", Script: "echo route", MaxAttempts: 1},
		{ID: "ci-gate", Name: "CI gate", Type: "approval", MaxAttempts: 1},
		{ID: "done", Name: "Done", Type: "script", Script: "echo done", MaxAttempts: 1, JoinRule: "none_failed_min_one_success"},
	}, Edges: []domain.WorkflowEdge{
		{ID: "e1", Source: "spec", Target: "implement"},
		{ID: "e2", Source: "implement", Target: "vote-route"},
		{ID: "ci", Source: "vote-route", Target: "ci-gate", Condition: &domain.WorkflowCondition{Type: "route", Values: []string{"ci"}}},
		{ID: "skip", Source: "vote-route", Target: "done", Condition: &domain.WorkflowCondition{Type: "route", Values: []string{"skip"}}},
		{ID: "e3", Source: "ci-gate", Target: "done"},
	}}
}

type rewindFixture struct {
	s   *repo.Store
	e   *Engine
	run domain.Run
}

// newRewindFixture stores a run parked at ci-gate after vote-route chose "ci",
// and a newer LOOP version that appends an extra step after done.
func newRewindFixture(t *testing.T, id string, mutate func(wf *domain.WorkflowDefinition, r *domain.Run)) rewindFixture {
	t.Helper()
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	wf := rewindWorkflow(id)
	if err := s.PutWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	stored, _ := s.Workflow(wf.ID)
	e := New(s, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces")))
	// Keep the scheduler away so the test sees the state the refresh wrote.
	e.executeRuns = false
	finished := time.Now().Add(-time.Minute)
	r := domain.Run{ID: id + "-run", WorkflowID: wf.ID, WorkflowSnapshot: stored, Status: "waiting", Nodes: map[string]*domain.NodeRun{
		"spec":       {NodeID: "spec", Status: "succeeded", Attempt: 1, Output: "spec output", FinishedAt: finished},
		"implement":  {NodeID: "implement", Status: "succeeded", Attempt: 1, Output: "implement output", FinishedAt: finished},
		"vote-route": {NodeID: "vote-route", Status: "succeeded", Attempt: 1, Output: "route", FinishedAt: finished, RouteDecision: &domain.RouteDecision{Values: domain.RouteValues{"ci"}, SelectedEdges: map[string]bool{"id:ci": true}, EdgeKeyVersion: 1}},
		"ci-gate":    {NodeID: "ci-gate", Status: "waiting_approval", Attempt: 1, Activity: "Awaiting human confirmation"},
		"done":       {NodeID: "done", Status: "pending"},
	}}
	appendArtifact(&r, "implement", 1, "output", "implement.md", "text/markdown", []byte("implemented"))
	if mutate != nil {
		mutate(&r.WorkflowSnapshot, &r)
	}
	if err := s.PutRun(r); err != nil {
		t.Fatal(err)
	}
	latest, _ := s.Workflow(wf.ID)
	latest.Version++
	latest.Nodes = append(latest.Nodes, domain.WorkflowNode{ID: "extra", Name: "Extra", Type: "script", Script: "echo extra", MaxAttempts: 1})
	latest.Edges = append(latest.Edges, domain.WorkflowEdge{ID: "e4", Source: "done", Target: "extra"})
	if err := s.PutWorkflow(latest); err != nil {
		t.Fatal(err)
	}
	saved, _ := s.RunState(r.ID)
	return rewindFixture{s: s, e: e, run: saved}
}

func candidateIDs(cs []RewindCandidate) []string {
	out := []string{}
	for _, c := range cs {
		out = append(out, c.NodeID)
	}
	return out
}

func assertRunUnchanged(t *testing.T, f rewindFixture) {
	t.Helper()
	got, _ := f.s.RunState(f.run.ID)
	if got.Revision != f.run.Revision || got.Status != f.run.Status || got.WorkflowSnapshot.Version != f.run.WorkflowSnapshot.Version {
		t.Fatalf("run changed: revision %d→%d status %s→%s version %d→%d", f.run.Revision, got.Revision, f.run.Status, got.Status, f.run.WorkflowSnapshot.Version, got.WorkflowSnapshot.Version)
	}
	for id, nr := range f.run.Nodes {
		g := got.Nodes[id]
		if g == nil || g.Status != nr.Status || (g.RouteDecision == nil) != (nr.RouteDecision == nil) || g.ReworkCount != nr.ReworkCount {
			t.Fatalf("node %s changed: %+v → %+v", id, nr, g)
		}
	}
}

func TestRefreshSOPPreviewListsRewindCandidatesWithoutChangingRun(t *testing.T) {
	f := newRewindFixture(t, "rewind-preview", nil)
	preview, err := f.e.RefreshSOPPreview(f.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if preview.UpToDate || !preview.Blocked || preview.Code != RefreshCodeRoutingDecision || !strings.Contains(preview.Message, "routing decision") {
		t.Fatalf("preview = %+v", preview)
	}
	if !reflect.DeepEqual(preview.RoutedNodes, []string{"vote-route"}) {
		t.Fatalf("routed nodes = %v", preview.RoutedNodes)
	}
	if got := candidateIDs(preview.RewindCandidates); !reflect.DeepEqual(got, []string{"spec", "implement", "vote-route"}) {
		t.Fatalf("candidates = %v", got)
	}
	if preview.DefaultRewindTo != "vote-route" {
		t.Fatalf("default = %q", preview.DefaultRewindTo)
	}
	last := preview.RewindCandidates[2]
	if last.Name != "Vote route" || !reflect.DeepEqual(last.Resets, []string{"vote-route", "ci-gate", "done"}) {
		t.Fatalf("vote-route candidate = %+v", last)
	}
	assertRunUnchanged(t, f)
}

func TestRefreshSOPPreviewUpToDateAndActive(t *testing.T) {
	f := newRewindFixture(t, "rewind-preview-state", nil)
	latest, _ := f.s.Workflow(f.run.WorkflowID)
	r := f.run
	r.WorkflowSnapshot.Version, r.WorkflowSnapshot.Revision = latest.Version, latest.Revision
	if err := f.s.PutRun(r); err != nil {
		t.Fatal(err)
	}
	preview, err := f.e.RefreshSOPPreview(r.ID)
	if err != nil || !preview.UpToDate || preview.Blocked {
		t.Fatalf("up-to-date preview = %+v, %v", preview, err)
	}
	r, _ = f.s.RunState(r.ID)
	r.WorkflowSnapshot.Version = 1
	r.Status = "running"
	if err := f.s.PutRun(r); err != nil {
		t.Fatal(err)
	}
	preview, err = f.e.RefreshSOPPreview(r.ID)
	if err != nil || !preview.Blocked || preview.Code != RefreshCodeNotStopped || len(preview.RewindCandidates) != 0 {
		t.Fatalf("active preview = %+v, %v", preview, err)
	}
	if _, err := f.e.RefreshSOPPreview("missing"); err == nil {
		t.Fatal("missing run should fail")
	}
}

func TestRefreshRunSOPRewindToRoutingNode(t *testing.T) {
	f := newRewindFixture(t, "rewind-route", nil)
	if err := f.e.RefreshRunSOPWith(f.run.ID, RefreshSOPOptions{RewindTo: "vote-route", Reason: "CI step changed"}); err != nil {
		t.Fatal(err)
	}
	got, _ := f.s.RunState(f.run.ID)
	latest, _ := f.s.Workflow(f.run.WorkflowID)
	if got.Status != "running" || got.WorkflowSnapshot.Version != latest.Version {
		t.Fatalf("run status=%s version=%d want running v%d", got.Status, got.WorkflowSnapshot.Version, latest.Version)
	}
	for _, id := range []string{"vote-route", "ci-gate", "done", "extra"} {
		if nr := got.Nodes[id]; nr == nil || nr.Status != "pending" || nr.RouteDecision != nil {
			t.Fatalf("node %s = %+v, want pending without route", id, nr)
		}
	}
	if got.Nodes["vote-route"].ReworkCount != 1 || !strings.Contains(got.Nodes["vote-route"].Feedback, "CI step changed") {
		t.Fatalf("vote-route = %+v", got.Nodes["vote-route"])
	}
	for _, id := range []string{"spec", "implement"} {
		if nr := got.Nodes[id]; nr.Status != "succeeded" || nr.Output == "" || nr.ReworkCount != 0 {
			t.Fatalf("upstream %s = %+v", id, nr)
		}
	}
	full, _ := f.s.Run(f.run.ID)
	kept := false
	for _, a := range full.Artifacts {
		if a.NodeID == "implement" && a.Path == "implement.md" {
			kept = true
		}
	}
	if !kept {
		t.Fatal("upstream artifact was dropped")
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
		t.Fatalf("missing refresh/rewind events: %+v", got.Events)
	}
}

func TestRefreshRunSOPRewindToUpstreamNode(t *testing.T) {
	f := newRewindFixture(t, "rewind-upstream", nil)
	if err := f.e.RefreshRunSOPWith(f.run.ID, RefreshSOPOptions{RewindTo: "implement"}); err != nil {
		t.Fatal(err)
	}
	got, _ := f.s.RunState(f.run.ID)
	if got.Status != "running" || got.Nodes["spec"].Status != "succeeded" || got.Nodes["implement"].Status != "pending" || got.Nodes["implement"].ReworkCount != 1 || got.Nodes["vote-route"].RouteDecision != nil {
		t.Fatalf("rewind to implement produced %+v", got.Nodes)
	}
	if got.Nodes["vote-route"].ReworkCount != 0 {
		t.Fatal("only the rewind target counts a rework")
	}
}

func TestRefreshRunSOPRewindRejectsTargetThatLeavesAnotherRoute(t *testing.T) {
	// classify routes earlier in the graph; rewinding vote-route keeps its decision.
	f := newRewindFixture(t, "rewind-two-routes", func(wf *domain.WorkflowDefinition, r *domain.Run) {
		wf.Edges[0].Condition = &domain.WorkflowCondition{Type: "route", Values: []string{"go"}}
		r.Nodes["spec"].RouteDecision = &domain.RouteDecision{Values: domain.RouteValues{"go"}, SelectedEdges: map[string]bool{"id:e1": true}, EdgeKeyVersion: 1}
	})
	preview, err := f.e.RefreshSOPPreview(f.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := candidateIDs(preview.RewindCandidates); !reflect.DeepEqual(got, []string{"spec"}) || preview.DefaultRewindTo != "spec" {
		t.Fatalf("candidates = %v default %q", got, preview.DefaultRewindTo)
	}
	err = f.e.RefreshRunSOPWith(f.run.ID, RefreshSOPOptions{RewindTo: "vote-route"})
	if ae, ok := apperr.As(err); !ok || ae.Kind != apperr.Invalid || !strings.Contains(err.Error(), "routing decision") {
		t.Fatalf("expected invalid rewind, got %v", err)
	}
	assertRunUnchanged(t, f)
}

func TestRefreshRunSOPRewindRejectsInvalidTargets(t *testing.T) {
	cases := []struct {
		name   string
		target string
		mutate func(wf *domain.WorkflowDefinition, r *domain.Run)
		want   string
	}{
		{name: "downstream", target: "ci-gate", want: "routing decision"},
		{name: "unknown", target: "nope", want: "not a node"},
		{name: "unfinished upstream", target: "vote-route", want: "unfinished upstream", mutate: func(_ *domain.WorkflowDefinition, r *domain.Run) {
			r.Nodes["implement"].Status = "failed"
		}},
		{name: "target rework limit", target: "vote-route", want: "rework limit", mutate: func(wf *domain.WorkflowDefinition, r *domain.Run) {
			wf.Nodes[2].MaxReworks = 1
			r.Nodes["vote-route"].ReworkCount = 1
		}},
		{name: "waiting gate rework limit", target: "vote-route", want: "rework limit", mutate: func(wf *domain.WorkflowDefinition, r *domain.Run) {
			wf.Nodes[3].MaxReworks = 2
			r.Nodes["vote-route"].ReworkCount = 2
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRewindFixture(t, "rewind-invalid-"+strings.ReplaceAll(tc.name, " ", "-"), tc.mutate)
			err := f.e.RefreshRunSOPWith(f.run.ID, RefreshSOPOptions{RewindTo: tc.target})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
			preview, _ := f.e.RefreshSOPPreview(f.run.ID)
			for _, c := range preview.RewindCandidates {
				if c.NodeID == tc.target {
					t.Fatalf("%s should not be a candidate: %+v", tc.target, preview.RewindCandidates)
				}
			}
			assertRunUnchanged(t, f)
		})
	}
}

func TestRefreshRunSOPRewindRejectsTargetMissingFromLatest(t *testing.T) {
	f := newRewindFixture(t, "rewind-missing-latest", nil)
	latest, _ := f.s.Workflow(f.run.WorkflowID)
	latest.Version++
	var nodes []domain.WorkflowNode
	for _, n := range latest.Nodes {
		if n.ID != "implement" {
			nodes = append(nodes, n)
		}
	}
	latest.Nodes = nodes
	latest.Edges = []domain.WorkflowEdge{{ID: "e2", Source: "spec", Target: "vote-route"}, latest.Edges[2], latest.Edges[3], latest.Edges[4], latest.Edges[5]}
	if err := f.s.PutWorkflow(latest); err != nil {
		t.Fatal(err)
	}
	err := f.e.RefreshRunSOPWith(f.run.ID, RefreshSOPOptions{RewindTo: "implement"})
	if err == nil || !strings.Contains(err.Error(), "latest LOOP") {
		t.Fatalf("expected missing-in-latest error, got %v", err)
	}
	preview, _ := f.e.RefreshSOPPreview(f.run.ID)
	if got := candidateIDs(preview.RewindCandidates); !reflect.DeepEqual(got, []string{"spec", "vote-route"}) {
		t.Fatalf("candidates = %v", got)
	}
	assertRunUnchanged(t, f)
}

func TestRefreshRunSOPRewindRejectsNewUpstreamInLatest(t *testing.T) {
	f := newRewindFixture(t, "rewind-new-upstream", nil)
	latest, _ := f.s.Workflow(f.run.WorkflowID)
	latest.Version++
	latest.Nodes = append(latest.Nodes, domain.WorkflowNode{ID: "lint", Type: "script", Script: "echo lint", MaxAttempts: 1})
	latest.Edges = append(latest.Edges, domain.WorkflowEdge{ID: "e5", Source: "implement", Target: "lint"}, domain.WorkflowEdge{ID: "e6", Source: "lint", Target: "vote-route"})
	if err := f.s.PutWorkflow(latest); err != nil {
		t.Fatal(err)
	}
	err := f.e.RefreshRunSOPWith(f.run.ID, RefreshSOPOptions{RewindTo: "vote-route"})
	if err == nil || !strings.Contains(err.Error(), "latest LOOP") {
		t.Fatalf("expected unfinished upstream in latest, got %v", err)
	}
	assertRunUnchanged(t, f)
}

func TestRefreshRunSOPRewindRejectsStateGuards(t *testing.T) {
	t.Run("active run", func(t *testing.T) {
		f := newRewindFixture(t, "rewind-active", func(_ *domain.WorkflowDefinition, r *domain.Run) { r.Status = "running" })
		if err := f.e.RefreshRunSOPWith(f.run.ID, RefreshSOPOptions{RewindTo: "vote-route"}); err == nil || !strings.Contains(err.Error(), "stopped run") {
			t.Fatalf("got %v", err)
		}
		assertRunUnchanged(t, f)
	})
	t.Run("reclaimed workspace", func(t *testing.T) {
		f := newRewindFixture(t, "rewind-reclaimed", func(_ *domain.WorkflowDefinition, r *domain.Run) { r.WorkspaceCleanedAt = time.Now() })
		if err := f.e.RefreshRunSOPWith(f.run.ID, RefreshSOPOptions{RewindTo: "vote-route"}); err == nil || !strings.Contains(err.Error(), "reclaimed") {
			t.Fatalf("got %v", err)
		}
		preview, _ := f.e.RefreshSOPPreview(f.run.ID)
		if len(preview.RewindCandidates) != 0 || !strings.Contains(preview.RewindBlockedReason, "reclaimed") {
			t.Fatalf("preview = %+v", preview)
		}
		assertRunUnchanged(t, f)
	})
}

func TestRefreshRunSOPWithoutRewindKeepsRoutingConflict(t *testing.T) {
	f := newRewindFixture(t, "rewind-plain", nil)
	err := f.e.RefreshRunSOP(f.run.ID)
	ae, ok := apperr.As(err)
	if !ok || ae.Kind != apperr.Conflict || !strings.Contains(err.Error(), "routing decision") {
		t.Fatalf("expected routing conflict, got %v", err)
	}
	if ae.Fields["code"] != RefreshCodeRoutingDecision || ae.Fields["defaultRewindTo"] != "vote-route" {
		t.Fatalf("fields = %+v", ae.Fields)
	}
	if got := candidateIDs(ae.Fields["rewindCandidates"].([]RewindCandidate)); !reflect.DeepEqual(got, []string{"spec", "implement", "vote-route"}) {
		t.Fatalf("candidates = %v", got)
	}
	assertRunUnchanged(t, f)
}

func TestRefreshRunSOPRewindIsNoopWhenUpToDate(t *testing.T) {
	f := newRewindFixture(t, "rewind-uptodate", nil)
	latest, _ := f.s.Workflow(f.run.WorkflowID)
	r := f.run
	r.WorkflowSnapshot.Version, r.WorkflowSnapshot.Revision = latest.Version, latest.Revision
	if err := f.s.PutRun(r); err != nil {
		t.Fatal(err)
	}
	f.run, _ = f.s.RunState(r.ID)
	if err := f.e.RefreshRunSOPWith(r.ID, RefreshSOPOptions{RewindTo: "vote-route"}); err != nil {
		t.Fatal(err)
	}
	assertRunUnchanged(t, f)
}

func TestRejectStillResetsTargetAfterHelperExtraction(t *testing.T) {
	f := newRewindFixture(t, "rewind-reject", nil)
	if err := f.e.Reject(f.run.ID, domain.RejectRequest{NodeID: "ci-gate", TargetID: "implement", Reason: "redo"}); err != nil {
		t.Fatal(err)
	}
	got, _ := f.s.RunState(f.run.ID)
	if got.Status != "running" || got.Nodes["extra"] != nil {
		t.Fatalf("reject swapped the graph or kept status: %s %+v", got.Status, got.Nodes)
	}
	if nr := got.Nodes["implement"]; nr.Status != "pending" || nr.ReworkCount != 1 || nr.Feedback != "redo" || nr.Output != "" {
		t.Fatalf("implement = %+v", nr)
	}
	if nr := got.Nodes["vote-route"]; nr.Status != "pending" || nr.RouteDecision != nil || nr.ReworkCount != 0 {
		t.Fatalf("vote-route = %+v", nr)
	}
	if got.Nodes["spec"].Status != "succeeded" {
		t.Fatal("reject touched upstream")
	}
}

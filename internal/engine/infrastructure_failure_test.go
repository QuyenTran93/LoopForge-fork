package engine

import (
	"errors"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestIsInfrastructureFailure(t *testing.T) {
	t.Parallel()
	for msg, want := range map[string]bool{
		"runner workspace unavailable":                                            true,
		"Executor runner-x (ubuntu24) is offline; cannot route claude-code tasks": true,
		"lease expired": true,
		"workspace checkpoint request failed (HTTP 409): too many checkpoint transfers": true,
		"Run: exit status 1":                        false,
		"verification failed: go test ./... failed": false,
	} {
		if got := isInfrastructureFailure(errors.New(msg)); got != want {
			t.Fatalf("%q: got %v want %v", msg, got, want)
		}
	}
	if isInfrastructureFailure(nil) {
		t.Fatal("nil error is not a failure")
	}
}

// A script with onFailure=reject that fails because the runner is gone must
// not send correct work back upstream: the rerun would hit the same runner.
func TestInfrastructureFailureDoesNotRejectUpstream(t *testing.T) {
	for name, tc := range map[string]struct {
		err        error
		wantStatus string
	}{
		"infrastructure": {errors.New("runner workspace unavailable"), "pending"},
		"code":           {errors.New("Run: exit status 1"), "pending"},
	} {
		t.Run(name, func(t *testing.T) {
			store, err := repo.OpenTest()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(store.Close)
			e := New(store, nil)
			e.executeRuns = false
			wf := domain.WorkflowDefinition{ID: "wf-infra", Name: "wf", Nodes: []domain.WorkflowNode{
				{ID: "implement", Name: "implement", Type: "script"},
				{ID: "guard", Name: "guard", Type: "script", MaxAttempts: 1, MaxReworks: 3, OnFailure: "reject", RejectTo: "implement"},
			}, Edges: []domain.WorkflowEdge{{ID: "e1", Source: "implement", Target: "guard"}}}
			run := domain.Run{ID: "run-infra-" + name, Status: "running", WorkflowID: wf.ID, WorkflowSnapshot: wf, Nodes: map[string]*domain.NodeRun{
				"implement": {NodeID: "implement", Status: "succeeded", Attempt: 1},
				"guard":     {NodeID: "guard", Status: "running", Attempt: 1},
			}}
			if err := store.PutRun(run); err != nil {
				t.Fatal(err)
			}
			e.nodeFailedAt(run.ID, wf.Nodes[1], 1, run.Generation, tc.err, true)
			got, _ := store.RunState(run.ID)
			impl := got.Nodes["implement"]
			infra := name == "infrastructure"
			if infra && (impl.Status != "succeeded" || impl.ReworkCount != 0 || got.Nodes["guard"].Status != "failed") {
				t.Fatalf("infrastructure failure sent work upstream: implement=%+v guard=%+v", impl, got.Nodes["guard"])
			}
			if !infra && (impl.Status != tc.wantStatus || impl.ReworksBy["guard"] != 1) {
				t.Fatalf("code failure must still send work upstream: implement=%+v", impl)
			}
		})
	}
}

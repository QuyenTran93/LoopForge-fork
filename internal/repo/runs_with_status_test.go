package repo

import (
	"sort"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestRunsWithStatusFiltersInSQLAndHydratesNodes(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	at := time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC)
	for i, status := range []string{"running", "waiting", "succeeded", "failed"} {
		if err := s.PutRun(domain.Run{
			ID: "run-" + status, Status: status, WorkflowID: "flow",
			CreatedAt: at.Add(time.Duration(i) * time.Minute), UpdatedAt: at,
			WorkflowSnapshot: domain.WorkflowDefinition{Nodes: []domain.WorkflowNode{{ID: "n1", Name: "Step"}}},
			Nodes:            map[string]*domain.NodeRun{"n1": {NodeID: "n1", Status: "running", Attempt: 1}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	got := s.RunsWithStatus("running", "waiting")
	ids := []string{}
	for _, run := range got {
		ids = append(ids, run.ID)
		if run.Nodes["n1"] == nil {
			t.Fatalf("run %s: nodes not hydrated", run.ID)
		}
	}
	sort.Strings(ids)
	if len(ids) != 2 || ids[0] != "run-running" || ids[1] != "run-waiting" {
		t.Fatalf("RunsWithStatus = %v", ids)
	}
	if len(got) == 2 && !got[0].CreatedAt.After(got[1].CreatedAt) {
		t.Fatalf("expected newest first, got %v then %v", got[0].CreatedAt, got[1].CreatedAt)
	}
	if runs := s.RunsWithStatus(); len(runs) != 0 {
		t.Fatalf("no statuses should return nothing, got %d", len(runs))
	}
}

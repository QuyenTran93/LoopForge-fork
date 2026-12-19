package httpapi

import (
	"net/http"
	"testing"
	"time"

	"agentflow/internal/domain"
)

// Saving a new priority moves the issue's live runs in the queues at once.
func TestIssueSaveAppliesPriorityToLiveRuns(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	issue := domain.Issue{ID: "issue-prio", ProjectID: "platform", Title: "Checkout", Status: "todo", Priority: "low"}
	if err := f.s.PutIssue(issue); err != nil {
		t.Fatal(err)
	}
	run := domain.Run{ID: "run-prio", Status: "running", CreatedAt: time.Now().UTC(),
		ExecutionContext: domain.TelemetryContext{ProjectID: "platform", IssueID: issue.ID}, Nodes: map[string]*domain.NodeRun{}}
	if err := f.s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.s.RunState(run.ID); got.PriorityRank != domain.PriorityRankNone {
		t.Fatalf("initial rank = %d", got.PriorityRank)
	}
	issue.Priority = "urgent"
	rec := cvBRequest(t, f, http.MethodPost, "/api/issues", issue, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("save: %d %s", rec.Code, rec.Body.String())
	}
	if got, _ := f.s.RunState(run.ID); got.PriorityRank != domain.PriorityRankUrgent {
		t.Fatalf("rank after save = %d", got.PriorityRank)
	}
}

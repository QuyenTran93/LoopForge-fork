package repo

import (
	"testing"
	"time"

	"agentflow/internal/domain"
)

func TestRunDeferralPersistsAndIssueTasksNewestFirst(t *testing.T) {
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	deferral := &domain.RunDeferral{NodeID: "implement", Reason: "needs #2", At: time.Now().UTC().Truncate(time.Millisecond), WaitFor: []string{"issue-b"}, WorkBranches: map[string]string{"repo": "feature/x"}}
	if err := s.PutRun(domain.Run{ID: "run-deferred", Status: "cancelled", Nodes: map[string]*domain.NodeRun{}, Deferral: deferral}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutRun(domain.Run{ID: "run-plain", Status: "cancelled", Nodes: map[string]*domain.NodeRun{}}); err != nil {
		t.Fatal(err)
	}
	got, ok := s.RunState("run-deferred")
	if !ok || got.Deferral == nil || got.Deferral.NodeID != "implement" || got.Deferral.WaitFor[0] != "issue-b" || got.Deferral.WorkBranches["repo"] != "feature/x" {
		t.Fatalf("deferral = %+v", got.Deferral)
	}
	if plain, _ := s.RunState("run-plain"); plain.Deferral != nil {
		t.Fatalf("plain run has deferral %+v", plain.Deferral)
	}
	for _, id := range []string{"t1", "t2"} {
		if err := s.PutTask(domain.Task{ID: id, IssueID: "issue-a", Status: "cancelled"}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := s.PutTask(domain.Task{ID: "other", IssueID: "issue-z", Status: "cancelled"}); err != nil {
		t.Fatal(err)
	}
	tasks := s.IssueTasks("issue-a")
	if len(tasks) != 2 || tasks[0].ID != "t2" || tasks[1].ID != "t1" {
		t.Fatalf("issue tasks = %+v", tasks)
	}
}

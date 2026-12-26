package schedule

import (
	"errors"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/tracker"
)

// An epic child the dispatcher refuses (parent without an epic branch, a shared
// or finished parent, a work branch equal to the epic branch) is skipped; the
// job keeps dispatching the other issues instead of failing.
func TestRunJobSkipsEpicDispatchRefusals(t *testing.T) {
	refusals := map[string]string{
		"no-epic":  "Parent issue #7 has no epic branch for repository app; save the parent issue with repositories bound first",
		"shared":   "Parent issue #7 uses the shared branch main as its epic branch for repository app; set a dedicated feature branch on the parent issue",
		"finished": "Parent issue #7 is done; its epic branch no longer receives child merge requests. Reopen the parent issue or detach this issue from it",
		"on-epic":  "Repository app: work branch feature/epic-7 is the parent's epic branch, which is shared by its child issues; choose another work branch",
	}
	for id, message := range refusals {
		if !skippableDispatchError(errors.New(message)) {
			t.Fatalf("%s refusal is not skippable: %q", id, message)
		}
	}
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	for i, id := range []string{"no-epic", "shared", "finished", "on-epic", "plain"} {
		if err := st.PutIssue(domain.Issue{ID: id, ProjectID: "platform", Status: "todo", Number: 100 - i}); err != nil {
			t.Fatal(err)
		}
	}
	job := domain.ScheduleJob{ID: "job", ProjectID: "platform", WorkflowID: "wf", MaxDispatch: 5}
	if err := st.PutScheduleJob(job); err != nil {
		t.Fatal(err)
	}
	var dispatched []string
	svc := New(st, tracker.NewService(), func(_ domain.ScheduleJob, issue domain.Issue, _ string) error {
		if message, ok := refusals[issue.ID]; ok {
			return errors.New(message)
		}
		dispatched = append(dispatched, issue.ID)
		return nil
	})
	result, err := svc.RunJob(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(dispatched, ",") != "plain" || result.LastDispatched != 1 || result.LastStatus == "failed" {
		t.Fatalf("dispatched=%v result=%+v", dispatched, result)
	}
}

// A baseline blocker on a repository does not hold back an issue the exempt
// hook marks (an epic child runs on its parent's epic branch).
func TestRunJobBaselineExemptIssueIgnoresBlocker(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	for i, id := range []string{"child", "plain"} {
		if err := st.PutIssue(domain.Issue{ID: id, ProjectID: "platform", Status: "todo", RepositoryID: "repo", Number: 10 - i}); err != nil {
			t.Fatal(err)
		}
	}
	job := domain.ScheduleJob{ID: "job", ProjectID: "platform", WorkflowID: "wf", MaxDispatch: 5}
	if err := st.PutScheduleJob(job); err != nil {
		t.Fatal(err)
	}
	var dispatched []string
	svc := New(st, tracker.NewService(), func(_ domain.ScheduleJob, issue domain.Issue, _ string) error {
		dispatched = append(dispatched, issue.ID)
		return nil
	})
	svc.SetBaselineGuard(func(domain.ScheduleJob, []domain.Issue) (map[string]domain.ScheduleJobBlocker, error) {
		return map[string]domain.ScheduleJobBlocker{"repo": {RepositoryID: "repo", Reason: "integration conflict"}}, nil
	})
	svc.SetBaselineExempt(func(issue domain.Issue) bool { return issue.ID == "child" })
	if _, err := svc.RunJob(job.ID); err != nil {
		t.Fatal(err)
	}
	if strings.Join(dispatched, ",") != "child" {
		t.Fatalf("dispatched=%v, want only the exempt child", dispatched)
	}
}

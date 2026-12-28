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
		"no-epic":         "Parent issue #7 has no epic branch for repository app; save the parent issue with repositories bound first",
		"shared":          "Parent issue #7 uses the shared branch main as its epic branch for repository app; set a dedicated feature branch on the parent issue",
		"finished":        "Parent issue #7 is done; its epic branch no longer receives child merge requests. Reopen the parent issue or detach this issue from it",
		"on-epic":         "Repository app: work branch feature/epic-7 is the parent's epic branch, which is shared by its child issues; choose another work branch",
		"middle-finished": "Parent issue #7 is done; its epic branch no longer receives merge requests from this nested epic. Reopen parent issue #7. To detach or move this epic instead, merge its epic branch into parent issue #7's epic branch if needed and delete it on the remote, then save it with the new parent and clearEpicBranches: true to cut a new one from the new base",
		"middle-no-epic":  "Nested epic issue #96 records no epic branch of its own for repository app (parent epic branch feature/epic-7); a run would start a new branch from parent issue #7's epic branch instead of the nested epic branch its children merge into. Save issue #96 to create its epic branch (if the save warns that an old branch still exists on the remote, merge it if needed and delete it first), then dispatch again",
		"middle-orphan":   "The parent issue of #95 no longer exists, but #95 keeps the epic branch feature/epic-95 (repository app), cut from the former parent's epic branch; a run would target the default branch with the former parent's work. Save the issue without a parent to keep that branch, or merge it if needed, delete it on the remote and save without a parent and with clearEpicBranches: true to cut a new one from the default branch",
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
	if err := st.PutIssue(domain.Issue{ID: "epic", ProjectID: "platform", Status: "done", Number: 7}); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"no-epic", "shared", "finished", "on-epic", "middle-finished", "middle-orphan", "middle-no-epic", "plain"} {
		parentID := "epic"
		if id == "plain" {
			parentID = ""
		}
		if err := st.PutIssue(domain.Issue{ID: id, ProjectID: "platform", Status: "todo", Number: 100 - i, ParentID: parentID}); err != nil {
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
	// Every skipped epic child is reported with the refusal, its parent stuck.
	if result.DependencyWaitingTotal != len(refusals) {
		t.Fatalf("dependency waiting total = %d, want %d", result.DependencyWaitingTotal, len(refusals))
	}
	reported := map[string]domain.ScheduleJobBlocker{}
	for _, b := range result.Blockers {
		if b.IsDependency() {
			reported[b.IssueID] = b
		}
	}
	for id, message := range refusals {
		b, ok := reported[id]
		if !ok || b.Reason != message || len(b.Stuck) != 1 || b.Stuck[0].IssueID != "epic" || b.Stuck[0].IssueNumber != 7 || b.Stuck[0].Reason != message || b.Since.IsZero() {
			t.Fatalf("epic child %s not reported: %+v", id, b)
		}
	}
	if _, ok := reported["plain"]; ok {
		t.Fatal("dispatched issue reported as skipped")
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
	calls := 0
	svc.SetBaselineExempt(func(issues []domain.Issue) map[string]bool {
		calls++
		return map[string]bool{"child": true}
	})
	if _, err := svc.RunJob(job.ID); err != nil {
		t.Fatal(err)
	}
	if strings.Join(dispatched, ",") != "child" {
		t.Fatalf("dispatched=%v, want only the exempt child", dispatched)
	}
	if calls != 1 {
		t.Fatalf("exempt hook called %d times, want once per execution", calls)
	}
}

// An epic child is exempt from the baseline guard, which used to turn a missing
// responsible user into a blocker. Such a child is skipped and reported; the
// job keeps dispatching its other issues instead of failing on the child's
// dispatch error.
func TestRunJobSkipsEpicChildWithoutResponsibleUser(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.PutProject(domain.Project{ID: "ownerless", Name: "Ownerless"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutUser(domain.User{ID: 42, LoginName: "dev"}); err != nil {
		t.Fatal(err)
	}
	for _, issue := range []domain.Issue{
		{ID: "child", ProjectID: "ownerless", Status: "todo", Number: 10, ParentID: "epic"},
		{ID: "plain", ProjectID: "ownerless", Status: "todo", Number: 9, AssigneeUserID: 42},
	} {
		if err := st.PutIssue(issue); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.ResponsibleUser(domain.Issue{ID: "child", ProjectID: "ownerless"}); err == nil {
		t.Fatal("test setup: child unexpectedly has a responsible user")
	}
	job := domain.ScheduleJob{ID: "job", ProjectID: "ownerless", WorkflowID: "wf", MaxDispatch: 5}
	if err := st.PutScheduleJob(job); err != nil {
		t.Fatal(err)
	}
	var dispatched []string
	svc := New(st, tracker.NewService(), func(_ domain.ScheduleJob, issue domain.Issue, _ string) error {
		if _, err := st.ResponsibleUser(issue); err != nil {
			return err // the real dispatcher fails the same way
		}
		dispatched = append(dispatched, issue.ID)
		return nil
	})
	svc.SetBaselineExempt(func([]domain.Issue) map[string]bool { return map[string]bool{"child": true} })
	result, err := svc.RunJob(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(dispatched, ",") != "plain" || result.LastStatus == "failed" {
		t.Fatalf("dispatched=%v result=%+v", dispatched, result)
	}
	found := false
	for _, b := range result.Blockers {
		if b.IsDependency() && b.IssueID == "child" && strings.Contains(b.Reason, "no Owner") {
			found = true
		}
	}
	if !found || result.DependencyWaitingTotal != 1 {
		t.Fatalf("child without responsible user not reported: total=%d blockers=%+v", result.DependencyWaitingTotal, result.Blockers)
	}
}

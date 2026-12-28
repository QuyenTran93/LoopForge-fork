package schedule

import (
	"errors"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/tracker"
)

// The baseline guard skips a repository the issue selected an MR target
// branch for, so it no longer turns a missing responsible user into a
// blocker. Such an issue is skipped and reported instead of failing the job,
// and a deferred rerun whose work branch is the issue's MR target branch is
// skipped the same way; the other issues still dispatch.
func TestRunJobSkipsTargetBranchIssuesItCannotDispatch(t *testing.T) {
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
	targets := map[string]string{"api": "release/1.2"}
	for _, issue := range []domain.Issue{
		{ID: "targeted", ProjectID: "ownerless", Status: "todo", Number: 11, RepositoryID: "api", RepositoryIDs: []string{"api"}, TargetBranches: targets},
		{ID: "conflict", ProjectID: "ownerless", Status: "todo", Number: 10, AssigneeUserID: 42, RepositoryID: "api", RepositoryIDs: []string{"api"}, TargetBranches: targets},
		{ID: "plain", ProjectID: "ownerless", Status: "todo", Number: 9, AssigneeUserID: 42},
	} {
		if err := st.PutIssue(issue); err != nil {
			t.Fatal(err)
		}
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
		if issue.ID == "conflict" {
			// internal/httpapi issueTargetBranchWorkConflict
			return errors.New("Repository api: the work branch release/1.2 is the issue's MR target branch; an MR cannot target its own source branch. Change the MR target branch or the existing work branch")
		}
		dispatched = append(dispatched, issue.ID)
		return nil
	})
	result, err := svc.RunJob(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(dispatched, ",") != "plain" || result.LastStatus == "failed" {
		t.Fatalf("dispatched=%v result=%+v", dispatched, result)
	}
	found, conflict := false, false
	for _, b := range result.Blockers {
		if b.IsDependency() && b.IssueID == "targeted" && strings.Contains(b.Reason, "no Owner") {
			found = true
		}
		// Review-auto F4: the target/work-branch conflict is reported too.
		if b.IsDependency() && b.IssueID == "conflict" && b.IssueNumber == 10 && strings.Contains(b.Reason, "is the issue's MR target branch") {
			conflict = true
		}
	}
	if !found {
		t.Fatalf("targeted issue without responsible user not reported: blockers=%+v", result.Blockers)
	}
	if !conflict {
		t.Fatalf("target/work-branch conflict not reported: blockers=%+v", result.Blockers)
	}
}

package schedule

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/tracker"
)

type dependencyFixture struct {
	t          *testing.T
	st         *repo.Store
	svc        *Service
	dispatched []string
}

func newDependencyFixture(t *testing.T, maxDispatch int, issues ...domain.Issue) *dependencyFixture {
	t.Helper()
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	for _, issue := range issues {
		issue.ProjectID = "platform"
		if issue.Status == "" {
			issue.Status = "todo"
		}
		if err := st.PutIssue(issue); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.PutScheduleJob(domain.ScheduleJob{ID: "job", ProjectID: "platform", WorkflowID: "wf", MaxDispatch: maxDispatch, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	f := &dependencyFixture{t: t, st: st}
	f.svc = New(st, tracker.NewService(), func(_ domain.ScheduleJob, issue domain.Issue, _ string) error {
		f.dispatched = append(f.dispatched, issue.ID)
		return st.PutTask(domain.Task{ID: "task-" + issue.ID, IssueID: issue.ID, WorkflowID: "wf", Status: "queued"})
	})
	return f
}

// busy gives an issue a task so the job neither dispatches it nor treats it as done.
func (f *dependencyFixture) busy(issueID string) {
	f.t.Helper()
	if err := f.st.PutTask(domain.Task{ID: "busy-" + issueID, IssueID: issueID, WorkflowID: "wf", Status: "running"}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *dependencyFixture) setStatus(issueID, status string) {
	f.t.Helper()
	issue, ok := f.st.Issue(issueID)
	if !ok {
		f.t.Fatalf("issue %s missing", issueID)
	}
	issue.Status = status
	if err := f.st.PutIssue(issue); err != nil {
		f.t.Fatal(err)
	}
}

func (f *dependencyFixture) run() domain.ScheduleJob {
	f.t.Helper()
	f.dispatched = nil
	result, err := f.svc.RunJob("job")
	if err != nil {
		f.t.Fatal(err)
	}
	return result
}

func (f *dependencyFixture) execution(traceID string) domain.ScheduleJobExecution {
	f.t.Helper()
	got := f.st.ScheduleJobExecutions(repo.ScheduleJobExecutionQuery{TraceID: traceID})
	if len(got) != 1 {
		f.t.Fatalf("executions for %s = %+v", traceID, got)
	}
	return got[0]
}

func dependencyOnly(blockers []domain.ScheduleJobBlocker) []domain.ScheduleJobBlocker {
	var out []domain.ScheduleJobBlocker
	for _, b := range blockers {
		if b.IsDependency() {
			out = append(out, b)
		}
	}
	return out
}

// (a) B waits for A: B is not dispatched, the blocker names A, the job succeeds.
// (b) A done: the next run dispatches B and the blocker disappears.
func TestDependencyBlockerRecordedThenCleared(t *testing.T) {
	f := newDependencyFixture(t, 0,
		domain.Issue{ID: "a", Number: 1, Title: "A"},
		domain.Issue{ID: "b", Number: 2, Title: "B", DependsOn: []string{"a"}},
	)
	f.busy("a")
	result := f.run()
	if len(f.dispatched) != 0 || result.LastStatus != "success" || result.LastError != "" || result.DependencyWaitingTotal != 1 {
		t.Fatalf("dispatched=%v result=%+v", f.dispatched, result)
	}
	if len(result.Blockers) != 1 {
		t.Fatalf("blockers = %+v", result.Blockers)
	}
	b := result.Blockers[0]
	if b.Kind != domain.ScheduleBlockerDependency || b.IssueID != "b" || b.IssueNumber != 2 || b.IssueTitle != "B" || b.Since.IsZero() || b.Reason == "" {
		t.Fatalf("blocker = %+v", b)
	}
	if len(b.Prerequisites) != 1 || b.Prerequisites[0].ID != "a" || b.Prerequisites[0].Relation != domain.IssuePrerequisiteDependency {
		t.Fatalf("prerequisites = %+v", b.Prerequisites)
	}
	exec := f.execution(result.LastTraceID)
	if exec.Status != "success" || exec.DependencyWaitingTotal != 1 || len(exec.Blockers) != 1 || exec.Blockers[0].IssueID != "b" {
		t.Fatalf("execution = %+v", exec)
	}

	// A second run while A is still open keeps the original Since.
	since := b.Since
	time.Sleep(2 * time.Millisecond)
	again := f.run()
	if len(again.Blockers) != 1 || !again.Blockers[0].Since.Equal(since) {
		t.Fatalf("since not kept: %+v want %v", again.Blockers, since)
	}

	f.setStatus("a", "done")
	result = f.run()
	if !slices.Equal(f.dispatched, []string{"b"}) || result.LastStatus != "success" || result.Blockers != nil || result.DependencyWaitingTotal != 0 {
		t.Fatalf("after A done: dispatched=%v result=%+v", f.dispatched, result)
	}
	if exec := f.execution(result.LastTraceID); exec.Blockers != nil || exec.DependencyWaitingTotal != 0 {
		t.Fatalf("execution after A done = %+v", exec)
	}
}

// (c) A cancelled still blocks B.
func TestDependencyBlockerCancelledPrerequisiteStillBlocks(t *testing.T) {
	f := newDependencyFixture(t, 0,
		domain.Issue{ID: "a", Number: 1, Title: "A", Status: "cancelled"},
		domain.Issue{ID: "b", Number: 2, Title: "B", DependsOn: []string{"a"}},
	)
	result := f.run()
	if len(f.dispatched) != 0 || result.LastStatus != "success" || len(result.Blockers) != 1 || result.Blockers[0].IssueID != "b" || result.Blockers[0].Prerequisites[0].Status != "cancelled" {
		t.Fatalf("dispatched=%v result=%+v", f.dispatched, result)
	}
}

// (d) A parent waits for its unfinished child.
func TestDependencyBlockerParentWaitsForChild(t *testing.T) {
	f := newDependencyFixture(t, 0,
		domain.Issue{ID: "parent", Number: 1, Title: "Parent"},
		domain.Issue{ID: "child", Number: 2, Title: "Child", ParentID: "parent"},
	)
	f.busy("child")
	result := f.run()
	if len(f.dispatched) != 0 || result.LastStatus != "success" || len(result.Blockers) != 1 {
		t.Fatalf("dispatched=%v result=%+v", f.dispatched, result)
	}
	b := result.Blockers[0]
	if b.IssueID != "parent" || len(b.Prerequisites) != 1 || b.Prerequisites[0].ID != "child" || b.Prerequisites[0].Relation != domain.IssuePrerequisiteChild {
		t.Fatalf("blocker = %+v", b)
	}
}

// (e) Baseline and dependency blockers together: the job waits and LastError
// only carries the baseline reason.
func TestDependencyBlockerWithBaselineWaits(t *testing.T) {
	f := newDependencyFixture(t, 0,
		domain.Issue{ID: "a", Number: 1, Title: "A"},
		domain.Issue{ID: "b", Number: 2, Title: "B", DependsOn: []string{"a"}},
		domain.Issue{ID: "x", Number: 3, Title: "X", RepositoryID: "repo"},
	)
	f.busy("a")
	var guarded []string
	f.svc.SetBaselineGuard(func(_ domain.ScheduleJob, issues []domain.Issue) (map[string]domain.ScheduleJobBlocker, error) {
		for _, issue := range issues {
			guarded = append(guarded, issue.ID)
		}
		return map[string]domain.ScheduleJobBlocker{"repo": {RepositoryID: "repo", Reason: "baseline conflict"}}, nil
	})
	result := f.run()
	if len(f.dispatched) != 0 || result.LastStatus != "waiting" || result.LastError != "baseline conflict" || result.DependencyWaitingTotal != 1 {
		t.Fatalf("dispatched=%v result=%+v", f.dispatched, result)
	}
	if slices.Contains(guarded, "b") {
		t.Fatalf("a dependency-blocked issue reached the guard: %v", guarded)
	}
	if len(result.Blockers) != 2 || result.Blockers[0].IsDependency() || result.Blockers[0].RepositoryID != "repo" || !result.Blockers[1].IsDependency() || result.Blockers[1].IssueID != "b" {
		t.Fatalf("blockers = %+v", result.Blockers)
	}
	if exec := f.execution(result.LastTraceID); exec.Status != "waiting" || exec.Error != "baseline conflict" || len(exec.Blockers) != 2 {
		t.Fatalf("execution = %+v", exec)
	}
}

// (f) A blocked issue does not use up the dispatch limit.
func TestDependencyBlockedIssueDoesNotCountTowardLimit(t *testing.T) {
	f := newDependencyFixture(t, 1,
		domain.Issue{ID: "a", Number: 1, Title: "A"},
		domain.Issue{ID: "blocked", Number: 3, Title: "Blocked", DependsOn: []string{"a"}},
		domain.Issue{ID: "free", Number: 2, Title: "Free"},
	)
	f.busy("a")
	result := f.run()
	if !slices.Equal(f.dispatched, []string{"free"}) || result.LastDispatched != 1 || result.LastStatus != "success" || len(result.Blockers) != 1 {
		t.Fatalf("dispatched=%v result=%+v", f.dispatched, result)
	}
}

// (g) 60 waiting issues store 50 blockers by issue number and the real total.
func TestDependencyBlockersAreCapped(t *testing.T) {
	issues := []domain.Issue{{ID: "a", Number: 1000, Title: "A"}}
	for i := 60; i >= 1; i-- {
		issues = append(issues, domain.Issue{ID: fmt.Sprintf("w%02d", i), Number: i, Title: fmt.Sprintf("W%d", i), DependsOn: []string{"a"}})
	}
	f := newDependencyFixture(t, 0, issues...)
	f.busy("a")
	result := f.run()
	if len(f.dispatched) != 0 || result.LastStatus != "success" || result.DependencyWaitingTotal != 60 || len(result.Blockers) != domain.MaxScheduleDependencyBlockers {
		t.Fatalf("dispatched=%v status=%s total=%d blockers=%d", f.dispatched, result.LastStatus, result.DependencyWaitingTotal, len(result.Blockers))
	}
	for i, b := range result.Blockers {
		if b.IssueNumber != i+1 {
			t.Fatalf("blocker %d number = %d", i, b.IssueNumber)
		}
	}
	if exec := f.execution(result.LastTraceID); exec.DependencyWaitingTotal != 60 || len(exec.Blockers) != domain.MaxScheduleDependencyBlockers {
		t.Fatalf("execution total=%d blockers=%d", exec.DependencyWaitingTotal, len(exec.Blockers))
	}
}

// (h) Without dependencies nothing changes.
func TestNoDependencyKeepsPreviousOutcome(t *testing.T) {
	f := newDependencyFixture(t, 0,
		domain.Issue{ID: "a", Number: 1, Title: "A"},
		domain.Issue{ID: "b", Number: 2, Title: "B"},
	)
	result := f.run()
	if len(f.dispatched) != 2 || result.LastStatus != "success" || result.LastError != "" || result.Blockers != nil || result.DependencyWaitingTotal != 0 {
		t.Fatalf("dispatched=%v result=%+v", f.dispatched, result)
	}
	if exec := f.execution(result.LastTraceID); exec.Blockers != nil || exec.DependencyWaitingTotal != 0 {
		t.Fatalf("execution = %+v", exec)
	}
}

func TestMergeBlockersKeysByKind(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-time.Hour)
	older := now.Add(-2 * time.Hour)
	prev := []domain.ScheduleJobBlocker{
		{RepositoryID: "repo", Since: old}, // legacy baseline, no kind
		{Kind: domain.ScheduleBlockerDependency, IssueID: "b", Since: older},
		// A dependency blocker must not lend its Since to a baseline repository.
		{Kind: domain.ScheduleBlockerDependency, IssueID: "c", RepositoryID: "other", Since: older},
	}
	merged := mergeBlockers(prev,
		map[string]domain.ScheduleJobBlocker{
			"repo":  {Kind: domain.ScheduleBlockerBaseline, Reason: "conflict"},
			"other": {Reason: "conflict"},
		}, now,
		domain.ScheduleJobBlocker{IssueID: "b", IssueNumber: 2},
		domain.ScheduleJobBlocker{IssueID: "d", IssueNumber: 4},
	)
	var got []string
	for _, b := range merged {
		got = append(got, fmt.Sprintf("%s|%s|%s|%v", b.Kind, b.RepositoryID, b.IssueID, b.Since.Sub(now)))
	}
	want := []string{
		"|other||0s",
		"baseline|repo||-1h0m0s",
		"dependency||b|-2h0m0s",
		"dependency||d|0s",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("merged = %v want %v", got, want)
	}
}

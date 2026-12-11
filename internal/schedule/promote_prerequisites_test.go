package schedule

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/tracker"
)

// promoteFixture stores a trigger job matching todo issues with
// promotePrerequisites on, and a dispatcher that behaves like
// httpapi.dispatchScheduledRun (see deferredRerunFixture).
type promoteFixture struct {
	t          *testing.T
	st         *repo.Store
	svc        *Service
	job        domain.ScheduleJob
	dispatched []string
}

func newPromoteFixture(t *testing.T, maxDispatch int, issues ...domain.Issue) *promoteFixture {
	t.Helper()
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	f := &promoteFixture{t: t, st: st}
	for _, issue := range issues {
		f.put(issue)
	}
	f.job = domain.ScheduleJob{ID: "job-promote", Name: "Run todo", ProjectID: "platform", WorkflowID: "wf", Enabled: true,
		IssueStatuses: []string{"todo"}, MaxDispatch: maxDispatch, PromotePrerequisites: true}
	f.saveJob()
	f.svc = New(st, tracker.NewService(), nil)
	f.svc.SetRunDispatcher(f.dispatch)
	return f
}

func issueN(n int, status string, dependsOn ...string) domain.Issue {
	id := "issue-" + string(rune('a'+n-1))
	return domain.Issue{ID: id, ProjectID: "platform", Number: n, Title: strings.ToUpper(id[6:]), Status: status, DependsOn: dependsOn}
}

func (f *promoteFixture) put(issue domain.Issue) {
	f.t.Helper()
	if err := f.st.PutIssue(issue); err != nil {
		f.t.Fatal(err)
	}
}

func (f *promoteFixture) saveJob() {
	f.t.Helper()
	if err := f.st.PutScheduleJob(f.job); err != nil {
		f.t.Fatal(err)
	}
}

func (f *promoteFixture) dispatch(job domain.ScheduleJob, issue domain.Issue, _ string) (string, error) {
	id := "task-" + issue.ID
	if f.st.IssueHasTask(issue.ID) {
		deferred, ok := f.st.DeferredRerunReady(issue)
		if !ok {
			return "", errors.New("The requirement has already gone through LOOP")
		}
		id = "task-rerun-" + deferred.ID
	}
	task, created, err := f.st.ReserveIssueDispatch(domain.Task{ID: id, IssueID: issue.ID, WorkflowID: job.ResolveWorkflow(issue), RunID: "run-" + id, Status: "queued", ScheduleJobID: job.ID})
	if err != nil {
		return "", err
	}
	if !created {
		return "", errors.New("The deferred LOOP of this requirement has already been rerun")
	}
	f.dispatched = append(f.dispatched, task.ID)
	return task.RunID, nil
}

func (f *promoteFixture) run() domain.ScheduleJob {
	f.t.Helper()
	got, err := f.svc.RunNow(f.job.ID)
	if err != nil {
		f.t.Fatalf("job run: %v (%+v)", err, got)
	}
	return got
}

func (f *promoteFixture) operations(issueID string) []domain.IssueOperation {
	f.t.Helper()
	issue, ok := f.st.Issue(issueID)
	if !ok {
		f.t.Fatalf("issue %s missing", issueID)
	}
	return issue.Operations
}

func dependencyBlockerOf(t *testing.T, job domain.ScheduleJob, issueID string) domain.ScheduleJobBlocker {
	t.Helper()
	for _, b := range job.Blockers {
		if b.IsDependency() && b.IssueID == issueID {
			return b
		}
	}
	t.Fatalf("no dependency blocker for %s in %+v", issueID, job.Blockers)
	return domain.ScheduleJobBlocker{}
}

func stuckIDs(b domain.ScheduleJobBlocker) []string {
	var ids []string
	for _, s := range b.Stuck {
		ids = append(ids, s.IssueID)
	}
	return ids
}

// (a) A todo waits for B backlog: the job dispatches B, not A, and notes it
// on both issues and on A's blocker.
func TestPromoteDispatchesBacklogPrerequisiteNotWaiter(t *testing.T) {
	b := issueN(2, "backlog")
	a := issueN(1, "todo", b.ID)
	f := newPromoteFixture(t, 2, a, b)

	got := f.run()
	if got.LastStatus != "success" || got.LastDispatched != 1 || !slices.Equal(f.dispatched, []string{"task-" + b.ID}) {
		t.Fatalf("run = %s %q dispatched %d %v", got.LastStatus, got.LastError, got.LastDispatched, f.dispatched)
	}
	blocker := dependencyBlockerOf(t, got, a.ID)
	if len(blocker.Promoted) != 1 || blocker.Promoted[0].IssueID != b.ID || blocker.Promoted[0].IssueNumber != 2 || blocker.Promoted[0].RunID != "run-task-"+b.ID || len(blocker.Stuck) != 0 || blocker.Rerun {
		t.Fatalf("blocker = %+v", blocker)
	}
	if got.DependencyWaitingTotal != 1 || blocker.Since.IsZero() {
		t.Fatalf("total = %d since = %v", got.DependencyWaitingTotal, blocker.Since)
	}
	opsB, opsA := f.operations(b.ID), f.operations(a.ID)
	if len(opsB) != 1 || !strings.Contains(opsB[0].Detail, f.job.ID) || !strings.Contains(opsB[0].Detail, "#1") {
		t.Fatalf("B operations = %+v", opsB)
	}
	if len(opsA) != 1 || !strings.Contains(opsA[0].Detail, f.job.ID) || !strings.Contains(opsA[0].Detail, "#2") {
		t.Fatalf("A operations = %+v", opsA)
	}
	exec := f.st.ScheduleJobExecutions(repo.ScheduleJobExecutionQuery{JobIDs: []string{f.job.ID}})[0]
	if len(exec.Runs) != 1 || exec.Runs[0].IssueID != b.ID || exec.DependencyWaitingTotal != 1 || len(exec.Blockers) != 1 {
		t.Fatalf("execution = %+v", exec)
	}

	// B now runs: the next execution dispatches nothing, reports B as stuck
	// and writes no further operation; the blocker keeps its Since.
	time.Sleep(2 * time.Millisecond)
	next := f.run()
	if next.LastDispatched != 0 || len(f.dispatched) != 1 {
		t.Fatalf("second run dispatched %d %v", next.LastDispatched, f.dispatched)
	}
	again := dependencyBlockerOf(t, next, a.ID)
	if !slices.Equal(stuckIDs(again), []string{b.ID}) || len(again.Promoted) != 0 || !again.Since.Equal(blocker.Since) {
		t.Fatalf("second blocker = %+v (first since %v)", again, blocker.Since)
	}
	if len(f.operations(a.ID)) != 1 || len(f.operations(b.ID)) != 1 {
		t.Fatalf("operations spammed: A %d B %d", len(f.operations(a.ID)), len(f.operations(b.ID)))
	}
}

// (b) A→B→C with C unfinished and free: only C is dispatched.
func TestPromoteDispatchesDeepestPrerequisiteOnly(t *testing.T) {
	c := issueN(3, "backlog")
	b := issueN(2, "backlog", c.ID)
	a := issueN(1, "todo", b.ID)
	f := newPromoteFixture(t, 5, a, b, c)

	got := f.run()
	if got.LastDispatched != 1 || !slices.Equal(f.dispatched, []string{"task-" + c.ID}) {
		t.Fatalf("dispatched %d %v", got.LastDispatched, f.dispatched)
	}
	blocker := dependencyBlockerOf(t, got, a.ID)
	if len(blocker.Promoted) != 1 || blocker.Promoted[0].IssueID != c.ID {
		t.Fatalf("blocker = %+v", blocker)
	}
	if ops := f.operations(b.ID); len(ops) != 0 {
		t.Fatalf("B operations = %+v", ops)
	}
}

// (c) Prerequisites the job must not touch are reported as stuck.
func TestPromoteLeavesUntouchablePrerequisitesStuck(t *testing.T) {
	cases := map[string]func(f *promoteFixture, b *domain.Issue){
		"blocked":   func(_ *promoteFixture, b *domain.Issue) { b.Status = "blocked" },
		"cancelled": func(_ *promoteFixture, b *domain.Issue) { b.Status = "cancelled" },
		"ignored":   func(_ *promoteFixture, b *domain.Issue) { b.AutomationState = "ignored" },
		"sop-none":  func(_ *promoteFixture, b *domain.Issue) { b.SOPMode = domain.IssueSOPNone },
		"running": func(f *promoteFixture, b *domain.Issue) {
			if err := f.st.PutTask(domain.Task{ID: "task-running", IssueID: b.ID, WorkflowID: "wf", RunID: "run-running", Status: "running"}); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			b := issueN(2, "backlog")
			a := issueN(1, "todo", b.ID)
			f := newPromoteFixture(t, 2, a)
			mutate(f, &b)
			f.put(b)

			got := f.run()
			if got.LastStatus != "success" || got.LastDispatched != 0 || len(f.dispatched) != 0 {
				t.Fatalf("run = %s %q dispatched %d %v", got.LastStatus, got.LastError, got.LastDispatched, f.dispatched)
			}
			blocker := dependencyBlockerOf(t, got, a.ID)
			if !slices.Equal(stuckIDs(blocker), []string{b.ID}) || strings.TrimSpace(blocker.Stuck[0].Reason) == "" || len(blocker.Promoted) != 0 {
				t.Fatalf("blocker = %+v", blocker)
			}
			if len(f.operations(a.ID)) != 0 || len(f.operations(b.ID)) != 0 {
				t.Fatal("operations written without a dispatch")
			}
		})
	}
}

// (d) maxDispatch=1 with two waiting issues: the lower-numbered one wins and
// the other prerequisite is reported as stuck on the limit.
func TestPromoteRespectsLimitByWaiterNumber(t *testing.T) {
	b1 := issueN(4, "backlog")
	b2 := issueN(3, "backlog")
	a2 := issueN(2, "todo", b2.ID)
	a1 := issueN(1, "todo", b1.ID)
	f := newPromoteFixture(t, 1, a2, b2, a1, b1)

	got := f.run()
	if got.LastDispatched != 1 || !slices.Equal(f.dispatched, []string{"task-" + b1.ID}) {
		t.Fatalf("dispatched %d %v", got.LastDispatched, f.dispatched)
	}
	if blocker := dependencyBlockerOf(t, got, a2.ID); !slices.Equal(stuckIDs(blocker), []string{b2.ID}) || !strings.Contains(blocker.Stuck[0].Reason, "maxDispatch") {
		t.Fatalf("A2 blocker = %+v", blocker)
	}
	if blocker := dependencyBlockerOf(t, got, a1.ID); len(blocker.Promoted) != 1 || blocker.Promoted[0].IssueID != b1.ID {
		t.Fatalf("A1 blocker = %+v", blocker)
	}
}

// Prerequisites go before eligible issues, and an eligible issue that is also
// a prerequisite is dispatched once.
func TestPromoteOrdersPrerequisitesFirstAndOnce(t *testing.T) {
	shared := issueN(3, "todo")
	b := issueN(4, "backlog")
	a := issueN(2, "todo", b.ID, shared.ID)
	plain := issueN(1, "todo")
	f := newPromoteFixture(t, 2, plain, a, shared, b)

	got := f.run()
	want := []string{"task-" + shared.ID, "task-" + b.ID}
	if got.LastDispatched != 2 || !slices.Equal(f.dispatched, want) {
		t.Fatalf("dispatched %d %v, want %v", got.LastDispatched, f.dispatched, want)
	}
	if blocker := dependencyBlockerOf(t, got, a.ID); len(blocker.Promoted) != 2 {
		t.Fatalf("blocker = %+v", blocker)
	}

	// With room left, the plain eligible issue follows.
	f.job.MaxDispatch = 5
	f.saveJob()
	f.run()
	if !slices.Equal(f.dispatched, append(want, "task-"+plain.ID)) {
		t.Fatalf("dispatched %v", f.dispatched)
	}
}

// (e) A deferred prerequisite whose own wait is over is rerun.
func TestPromoteRerunsDeferredPrerequisite(t *testing.T) {
	c := issueN(3, "done")
	b := issueN(2, "todo", c.ID)
	a := issueN(1, "todo", b.ID)
	// B is outside the filter: only promotion can rerun it.
	b.Status = "backlog"
	f := newPromoteFixture(t, 2, a, b, c)
	run := domain.Run{ID: "run-deferred-b", Status: "cancelled", ExecutionContext: domain.TelemetryContext{IssueID: b.ID, ProjectID: "platform"},
		Deferral: &domain.RunDeferral{NodeID: "implement", Reason: "needs C", At: time.Now().UTC(), WaitFor: []string{c.ID}}}
	if err := f.st.PutRun(run); err != nil {
		t.Fatal(err)
	}
	if err := f.st.PutTask(domain.Task{ID: "task-deferred-b", IssueID: b.ID, WorkflowID: "wf", RunID: run.ID, Status: domain.TaskStatusDeferred}); err != nil {
		t.Fatal(err)
	}

	got := f.run()
	if got.LastDispatched != 1 || !slices.Equal(f.dispatched, []string{"task-rerun-task-deferred-b"}) {
		t.Fatalf("dispatched %d %v", got.LastDispatched, f.dispatched)
	}
}

// A waiting issue whose own LOOP was deferred is marked rerun on its blocker.
func TestPromoteMarksDeferredWaiterAsRerun(t *testing.T) {
	b := issueN(2, "backlog")
	a := issueN(1, "todo", b.ID)
	f := newPromoteFixture(t, 2, a, b)
	run := domain.Run{ID: "run-deferred-a", Status: "cancelled", ExecutionContext: domain.TelemetryContext{IssueID: a.ID, ProjectID: "platform"},
		Deferral: &domain.RunDeferral{NodeID: "implement", Reason: "needs B", At: time.Now().UTC(), WaitFor: []string{b.ID}}}
	if err := f.st.PutRun(run); err != nil {
		t.Fatal(err)
	}
	if err := f.st.PutTask(domain.Task{ID: "task-deferred-a", IssueID: a.ID, WorkflowID: "wf", RunID: run.ID, Status: domain.TaskStatusDeferred}); err != nil {
		t.Fatal(err)
	}

	got := f.run()
	if !slices.Equal(f.dispatched, []string{"task-" + b.ID}) {
		t.Fatalf("dispatched %v", f.dispatched)
	}
	if blocker := dependencyBlockerOf(t, got, a.ID); !blocker.Rerun || len(blocker.Promoted) != 1 {
		t.Fatalf("blocker = %+v", blocker)
	}
}

// (f) With the flag off nothing is promoted and dispatch order is unchanged.
func TestPromoteOffKeepsDispatchAsBefore(t *testing.T) {
	b := issueN(2, "backlog")
	a := issueN(1, "todo", b.ID)
	plain := issueN(3, "todo")
	other := issueN(4, "todo")
	f := newPromoteFixture(t, 5, a, b, plain, other)
	f.job.PromotePrerequisites = false
	f.saveJob()

	plan := f.svc.planDispatchOrder(f.job, f.svc.scanIssues(f.job, []domain.Issue{plain, a, other}))
	if len(plan.items) != 2 || plan.items[0].issue.ID != plain.ID || plan.items[1].issue.ID != other.ID || plan.items[0].promoted() {
		t.Fatalf("plan = %+v", plan.items)
	}

	got := f.run()
	slices.Sort(f.dispatched)
	if got.LastDispatched != 2 || !slices.Equal(f.dispatched, []string{"task-" + plain.ID, "task-" + other.ID}) {
		t.Fatalf("dispatched %d %v", got.LastDispatched, f.dispatched)
	}
	blocker := dependencyBlockerOf(t, got, a.ID)
	if len(blocker.Promoted) != 0 || len(blocker.Stuck) != 0 {
		t.Fatalf("blocker = %+v", blocker)
	}
	if len(f.operations(b.ID)) != 0 || len(f.operations(a.ID)) != 0 {
		t.Fatal("operations written with promotion off")
	}
}

// (g) A baseline blocker on the prerequisite's repository holds it back and
// the job waits as usual.
func TestPromoteHonorsBaselineGuard(t *testing.T) {
	b := issueN(2, "backlog")
	b.RepositoryID = "repo-b"
	a := issueN(1, "todo", b.ID)
	f := newPromoteFixture(t, 2, a, b)
	var guarded []string
	f.svc.SetBaselineGuard(func(_ domain.ScheduleJob, issues []domain.Issue) (map[string]domain.ScheduleJobBlocker, error) {
		for _, issue := range issues {
			guarded = append(guarded, issue.ID)
		}
		return map[string]domain.ScheduleJobBlocker{"repo-b": {RepositoryID: "repo-b", Reason: "conflict"}}, nil
	})

	got := f.run()
	if got.LastStatus != "waiting" || got.LastError != "conflict" || got.LastDispatched != 0 || len(f.dispatched) != 0 || !slices.Contains(guarded, b.ID) {
		t.Fatalf("run = %s %q dispatched %d %v guarded %v", got.LastStatus, got.LastError, got.LastDispatched, f.dispatched, guarded)
	}
	if len(got.Blockers) != 2 || got.Blockers[0].RepositoryID != "repo-b" || got.Blockers[0].IsDependency() {
		t.Fatalf("blockers = %+v", got.Blockers)
	}
	if blocker := dependencyBlockerOf(t, got, a.ID); !slices.Equal(stuckIDs(blocker), []string{b.ID}) {
		t.Fatalf("blocker = %+v", blocker)
	}
	if len(f.operations(b.ID)) != 0 {
		t.Fatal("operation written without a dispatch")
	}
}

func TestMergeBlockersKeepsSinceByKindAndKey(t *testing.T) {
	old := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	now := old.Add(time.Hour)
	prev := []domain.ScheduleJobBlocker{
		{RepositoryID: "repo", Since: old},
		{Kind: domain.ScheduleBlockerDependency, IssueID: "issue-a", RepositoryID: "", Since: old},
	}
	got := mergeBlockers(prev, map[string]domain.ScheduleJobBlocker{"repo": {Reason: "x"}}, now,
		domain.ScheduleJobBlocker{IssueID: "issue-a"}, domain.ScheduleJobBlocker{IssueID: "issue-b"})
	if len(got) != 3 || !got[0].Since.Equal(old) || got[0].IsDependency() || !got[1].Since.Equal(old) || !got[1].IsDependency() || !got[2].Since.Equal(now) {
		t.Fatalf("merged = %+v", got)
	}
}

package schedule

import (
	"errors"
	"slices"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/tracker"
)

// deferredRerunFixture stores requirement A (#1) whose LOOP was deferred to
// wait for B (#2), a trigger job for the project, and a dispatcher that
// behaves like httpapi.dispatchScheduledRun: an issue that
// repo.DeferredRerunReady accepts gets the one rerun task of its deferral,
// any other issue with a task is refused as already run.
type deferredRerunFixture struct {
	t          *testing.T
	st         *repo.Store
	svc        *Service
	job        domain.ScheduleJob
	a, b       domain.Issue
	dispatched []string
	raceErr    error
}

func newDeferredRerunFixture(t *testing.T) *deferredRerunFixture {
	t.Helper()
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	f := &deferredRerunFixture{t: t, st: st}
	f.b = domain.Issue{ID: "issue-b", ProjectID: "platform", Number: 2, Title: "B", Status: "in_progress"}
	f.a = domain.Issue{ID: "issue-a", ProjectID: "platform", Number: 1, Title: "A", Status: "todo", DependsOn: []string{f.b.ID}}
	f.put(f.b)
	f.put(f.a)
	f.job = domain.ScheduleJob{ID: "job", Name: "Run todo", ProjectID: "platform", WorkflowID: "wf", Enabled: true, IssueStatuses: []string{"todo"}, MaxDispatch: 5}
	if err := st.PutScheduleJob(f.job); err != nil {
		t.Fatal(err)
	}
	f.svc = New(st, tracker.NewService(), nil)
	f.svc.SetRunDispatcher(f.dispatch)
	return f
}

func (f *deferredRerunFixture) put(issue domain.Issue) {
	f.t.Helper()
	if err := f.st.PutIssue(issue); err != nil {
		f.t.Fatal(err)
	}
}

func (f *deferredRerunFixture) dispatch(job domain.ScheduleJob, issue domain.Issue, _ string) (string, error) {
	if f.raceErr != nil {
		return "", f.raceErr
	}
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

// deferA stores a task of A whose run ended deferred waiting for B.
func (f *deferredRerunFixture) deferA() domain.Task {
	f.t.Helper()
	run := domain.Run{ID: "run-deferred", Status: "cancelled", ExecutionContext: domain.TelemetryContext{IssueID: f.a.ID, ProjectID: "platform"},
		Deferral: &domain.RunDeferral{NodeID: "implement", Reason: "needs B", At: time.Now().UTC(), WaitFor: []string{f.b.ID}}}
	if err := f.st.PutRun(run); err != nil {
		f.t.Fatal(err)
	}
	task := domain.Task{ID: "task-deferred", IssueID: f.a.ID, WorkflowID: "wf", RunID: run.ID, Status: domain.TaskStatusDeferred}
	if err := f.st.PutTask(task); err != nil {
		f.t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond) // later tasks sort newer
	return task
}

func (f *deferredRerunFixture) finishB() {
	f.b.Status = "done"
	f.put(f.b)
}

func (f *deferredRerunFixture) run() domain.ScheduleJob {
	f.t.Helper()
	got, err := f.svc.RunNow(f.job.ID)
	if err != nil {
		f.t.Fatalf("job run: %v (%+v)", err, got)
	}
	return got
}

func (f *deferredRerunFixture) lastExecution() domain.ScheduleJobExecution {
	f.t.Helper()
	got := f.st.ScheduleJobExecutions(repo.ScheduleJobExecutionQuery{JobIDs: []string{f.job.ID}})
	if len(got) == 0 {
		f.t.Fatal("no execution recorded")
	}
	return got[0]
}

func TestScheduleRerunsDeferredIssueOnceAfterPrerequisiteDone(t *testing.T) {
	f := newDeferredRerunFixture(t)
	deferred := f.deferA()
	f.finishB()

	first := f.run()
	want := "task-rerun-" + deferred.ID
	if first.LastStatus != "success" || first.LastDispatched != 1 || !slices.Equal(f.dispatched, []string{want}) {
		t.Fatalf("first run = %s dispatched %d %v; want rerun %s", first.LastStatus, first.LastDispatched, f.dispatched, want)
	}
	exec := f.lastExecution()
	if len(exec.Runs) != 1 || exec.Runs[0].IssueID != f.a.ID || exec.Runs[0].RunID != "run-"+want || exec.Dispatched != 1 {
		t.Fatalf("execution = %+v", exec)
	}

	// The rerun is now A's newest task: the next execution leaves A alone.
	second := f.run()
	if second.LastStatus != "success" || second.LastDispatched != 0 || len(f.dispatched) != 1 {
		t.Fatalf("second run = %s dispatched %d %v", second.LastStatus, second.LastDispatched, f.dispatched)
	}
}

func TestScheduleSkipsDeferredIssueWhilePrerequisiteUnfinished(t *testing.T) {
	f := newDeferredRerunFixture(t)
	f.deferA()

	got := f.run()
	if got.LastStatus != "success" || got.LastDispatched != 0 || len(f.dispatched) != 0 {
		t.Fatalf("run = %s dispatched %d %v", got.LastStatus, got.LastDispatched, f.dispatched)
	}
	if eligible, reruns := f.svc.eligibleIssues(f.job, []domain.Issue{f.a}); len(eligible) != 0 || len(reruns) != 0 {
		t.Fatalf("eligible = %v reruns = %v", eligible, reruns)
	}
}

func TestScheduleSkipsDeferredIssueAutoDispatchAlreadyReran(t *testing.T) {
	f := newDeferredRerunFixture(t)
	deferred := f.deferA()
	f.finishB()

	// Automatic start reran A before the job looked: A's newest task is the
	// rerun, so the job does not offer A again.
	if _, _, err := f.st.ReserveIssueDispatch(domain.Task{ID: "task-rerun-" + deferred.ID, IssueID: f.a.ID, WorkflowID: "wf", RunID: "run-auto", Status: "queued"}); err != nil {
		t.Fatal(err)
	}
	got := f.run()
	if got.LastStatus != "success" || got.LastDispatched != 0 || len(f.dispatched) != 0 {
		t.Fatalf("run = %s %q dispatched %d %v", got.LastStatus, got.LastError, got.LastDispatched, f.dispatched)
	}
}

func TestScheduleSkipsDeferredRerunLostToAutoDispatchRace(t *testing.T) {
	for _, msg := range []string{
		"The deferred LOOP of this requirement has already been rerun",
		"The requirement has already gone through LOOP",
		"The required LOOP has already been run",
	} {
		f := newDeferredRerunFixture(t)
		f.deferA()
		f.finishB()
		// Automatic start won between eligibleIssues and dispatch.
		f.raceErr = errors.New(msg)
		got := f.run()
		if got.LastStatus != "success" || got.LastError != "" || got.LastDispatched != 0 {
			t.Fatalf("%q: run = %s %q dispatched %d", msg, got.LastStatus, got.LastError, got.LastDispatched)
		}
		if exec := f.lastExecution(); exec.Status != "success" || len(exec.Runs) != 0 {
			t.Fatalf("%q: execution = %+v", msg, exec)
		}
	}
}

func TestScheduleStillSkipsIssueWithFailedTask(t *testing.T) {
	f := newDeferredRerunFixture(t)
	f.finishB()
	if err := f.st.PutTask(domain.Task{ID: "task-failed", IssueID: f.a.ID, WorkflowID: "wf", RunID: "run-failed", Status: "failed"}); err != nil {
		t.Fatal(err)
	}
	got := f.run()
	if got.LastStatus != "success" || got.LastDispatched != 0 || len(f.dispatched) != 0 {
		t.Fatalf("run = %s dispatched %d %v", got.LastStatus, got.LastDispatched, f.dispatched)
	}
}

func TestScheduleWithoutDependenciesDispatchesAsBefore(t *testing.T) {
	f := newDeferredRerunFixture(t)
	f.a.DependsOn = nil
	f.put(f.a)
	plain := domain.Issue{ID: "issue-c", ProjectID: "platform", Number: 3, Title: "C", Status: "todo"}
	f.put(plain)

	got := f.run()
	if got.LastStatus != "success" || got.LastDispatched != 2 {
		t.Fatalf("run = %s %q dispatched %d", got.LastStatus, got.LastError, got.LastDispatched)
	}
	slices.Sort(f.dispatched)
	if !slices.Equal(f.dispatched, []string{"task-issue-a", "task-issue-c"}) {
		t.Fatalf("dispatched = %v", f.dispatched)
	}
	if eligible, reruns := f.svc.eligibleIssues(f.job, []domain.Issue{f.a, plain}); len(eligible) != 0 || len(reruns) != 0 {
		t.Fatalf("after dispatch eligible = %v reruns = %v", eligible, reruns)
	}
}

func TestScheduleDeferredRerunCountsTowardLimitAndGuard(t *testing.T) {
	f := newDeferredRerunFixture(t)
	f.deferA()
	f.finishB()
	other := domain.Issue{ID: "issue-c", ProjectID: "platform", Number: 3, Title: "C", Status: "todo", RepositoryID: "repo-c"}
	f.put(other)
	f.job.MaxDispatch = 1
	if err := f.st.PutScheduleJob(f.job); err != nil {
		t.Fatal(err)
	}

	eligible, reruns := f.svc.eligibleIssues(f.job, []domain.Issue{f.a, other})
	if len(eligible) != 2 || !reruns[f.a.ID] || reruns[other.ID] {
		t.Fatalf("eligible = %v reruns = %v", eligible, reruns)
	}

	// The baseline guard sees the rerun like any issue and can hold it back.
	var guarded []string
	f.svc.SetBaselineGuard(func(_ domain.ScheduleJob, issues []domain.Issue) (map[string]domain.ScheduleJobBlocker, error) {
		for _, issue := range issues {
			guarded = append(guarded, issue.ID)
		}
		return map[string]domain.ScheduleJobBlocker{"repo-a": {RepositoryID: "repo-a", Reason: "conflict"}}, nil
	})
	f.a.RepositoryID = "repo-a"
	f.put(f.a)
	held := f.run()
	if !slices.Contains(guarded, f.a.ID) || held.LastStatus != "waiting" || !slices.Equal(f.dispatched, []string{"task-issue-c"}) {
		t.Fatalf("guarded %v, run = %s dispatched %v", guarded, held.LastStatus, f.dispatched)
	}

	// With the blocker gone, the rerun uses the job's single dispatch slot.
	f.svc.SetBaselineGuard(nil)
	if err := f.st.PutIssue(domain.Issue{ID: "issue-d", ProjectID: "platform", Number: 4, Title: "D", Status: "todo"}); err != nil {
		t.Fatal(err)
	}
	f.dispatched = nil
	next := f.run()
	if next.LastDispatched != 1 || len(f.dispatched) != 1 {
		t.Fatalf("limit not applied: dispatched %d %v", next.LastDispatched, f.dispatched)
	}
}

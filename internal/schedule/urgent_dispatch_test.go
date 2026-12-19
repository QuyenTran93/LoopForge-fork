package schedule

import (
	"errors"
	"slices"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func withPriority(issue domain.Issue, priority string) domain.Issue {
	issue.Priority = priority
	return issue
}

func (f *promoteFixture) executions() []domain.ScheduleJobExecution {
	return f.st.ScheduleJobExecutions(repo.ScheduleJobExecutionQuery{JobIDs: []string{f.job.ID}, Limit: 20})
}

// Urgent issues go first and are not counted against maxDispatch; the rest
// follow by priority within the limit. Equal ranks keep the job's existing
// order (newest issue first).
func TestScheduleDispatchesByPriorityAndUrgentBypassesMaxDispatch(t *testing.T) {
	low := withPriority(issueN(1, "todo"), "low")
	urgent1 := withPriority(issueN(2, "todo"), "urgent")
	high := withPriority(issueN(3, "todo"), "high")
	urgent2 := withPriority(issueN(4, "todo"), "urgent")
	f := newPromoteFixture(t, 1, low, urgent1, high, urgent2)
	got := f.run()
	want := []string{"task-" + urgent2.ID, "task-" + urgent1.ID, "task-" + high.ID}
	if got.LastDispatched != 3 || !slices.Equal(f.dispatched, want) {
		t.Fatalf("dispatched %d %v, want %v", got.LastDispatched, f.dispatched, want)
	}
}

// A prerequisite of an urgent requirement is urgent too.
func TestSchedulePromotedPrerequisiteInheritsUrgency(t *testing.T) {
	prerequisite := issueN(3, "backlog")
	waiter := withPriority(issueN(1, "todo", prerequisite.ID), "urgent")
	normal := issueN(2, "todo")
	f := newPromoteFixture(t, 1, waiter, normal, prerequisite)
	f.run()
	want := []string{"task-" + prerequisite.ID, "task-" + normal.ID}
	if !slices.Equal(f.dispatched, want) {
		t.Fatalf("dispatched %v, want %v", f.dispatched, want)
	}
}

// Between periodic executions an urgent requirement starts at once; the job's
// schedule is untouched and only a pass that starts something is recorded.
func TestUrgentPassDispatchesOnlyUrgentIssuesWithoutClaimingTheJob(t *testing.T) {
	urgent := withPriority(issueN(1, "todo"), "urgent")
	normal := issueN(2, "todo")
	f := newPromoteFixture(t, 5, urgent, normal)
	f.job.Cron, f.job.IntervalSec = "", 3600
	f.job.LastRunAt = time.Now().UTC().Add(-time.Minute)
	f.saveJob()
	before, _ := f.st.ScheduleJob(f.job.ID)

	f.svc.dispatchUrgentIssues()
	if !slices.Equal(f.dispatched, []string{"task-" + urgent.ID}) {
		t.Fatalf("dispatched %v", f.dispatched)
	}
	after, _ := f.st.ScheduleJob(f.job.ID)
	if !after.LastRunAt.Equal(before.LastRunAt) || after.LastStatus != before.LastStatus {
		t.Fatalf("urgent pass changed the job: lastRunAt %v -> %v, status %q -> %q", before.LastRunAt, after.LastRunAt, before.LastStatus, after.LastStatus)
	}
	execs := f.executions()
	if len(execs) != 1 || execs[0].TriggerOrigin != TriggerOriginUrgent || execs[0].Dispatched != 1 || len(execs[0].Runs) != 1 || execs[0].Runs[0].IssueID != urgent.ID {
		t.Fatalf("executions = %+v", execs)
	}
	f.svc.dispatchUrgentIssues()
	if len(f.dispatched) != 1 || len(f.executions()) != 1 {
		t.Fatalf("idle urgent pass dispatched %v or recorded %d executions", f.dispatched, len(f.executions()))
	}
}

func TestUrgentPassSkipsDisabledAndUnmatchedJobs(t *testing.T) {
	urgent := withPriority(issueN(1, "backlog"), "urgent")
	f := newPromoteFixture(t, 5, urgent)
	f.svc.dispatchUrgentIssues() // the job scans todo only
	f.job.IssueStatuses = []string{"backlog"}
	f.job.Enabled = false
	f.saveJob()
	f.svc.dispatchUrgentIssues()
	if len(f.dispatched) != 0 {
		t.Fatalf("dispatched %v", f.dispatched)
	}
	f.job.Enabled = true
	f.saveJob()
	f.svc.dispatchUrgentIssues()
	if !slices.Equal(f.dispatched, []string{"task-" + urgent.ID}) {
		t.Fatalf("dispatched %v", f.dispatched)
	}
}

// An urgent issue that cannot start backs the job's urgent pass off instead
// of retrying every tick.
func TestUrgentPassBacksOffWhenNothingCanStart(t *testing.T) {
	urgent := withPriority(issueN(1, "todo"), "urgent")
	f := newPromoteFixture(t, 5, urgent)
	calls := 0
	f.svc.SetRunDispatcher(func(domain.ScheduleJob, domain.Issue, string) (string, error) {
		calls++
		return "", errors.New("clarification not met")
	})
	f.svc.dispatchUrgentIssues()
	f.svc.dispatchUrgentIssues()
	if calls != 1 || len(f.executions()) != 0 {
		t.Fatalf("calls=%d executions=%d", calls, len(f.executions()))
	}
	f.svc.mu.Lock()
	f.svc.urgentRetryAt[f.job.ID] = time.Now().Add(-time.Second)
	f.svc.mu.Unlock()
	f.svc.dispatchUrgentIssues()
	if calls != 2 {
		t.Fatalf("no retry after backoff: calls=%d", calls)
	}
}

// The urgent pass pre-checks each urgent issue against its own tasks: one with
// a live LOOP is skipped before scanIssues (which would load the project),
// one never run or with a deferred LOOP is kept for scanIssues to decide.
func TestUrgentPassPrecheckSkipsIssuesWithALoop(t *testing.T) {
	fresh := withPriority(issueN(1, "todo"), "urgent")
	running := withPriority(issueN(2, "todo"), "urgent")
	deferred := withPriority(issueN(3, "todo"), "urgent")
	f := newPromoteFixture(t, 5, fresh, running, deferred)
	if err := f.st.PutTask(domain.Task{ID: "task-running", IssueID: running.ID, WorkflowID: "wf", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	run := domain.Run{ID: "run-deferred-c", Status: "cancelled", ExecutionContext: domain.TelemetryContext{IssueID: deferred.ID, ProjectID: "platform"},
		Deferral: &domain.RunDeferral{NodeID: "implement", Reason: "later", At: time.Now().UTC()}}
	if err := f.st.PutRun(run); err != nil {
		t.Fatal(err)
	}
	if err := f.st.PutTask(domain.Task{ID: "task-deferred-c", IssueID: deferred.ID, WorkflowID: "wf", RunID: run.ID, Status: domain.TaskStatusDeferred}); err != nil {
		t.Fatal(err)
	}
	memo := map[string]bool{}
	for issue, want := range map[*domain.Issue]bool{&fresh: true, &running: false, &deferred: true} {
		if got := f.svc.urgentMayStart(*issue, memo); got != want {
			t.Fatalf("urgentMayStart(%s) = %v, want %v", issue.ID, got, want)
		}
	}

	f.svc.dispatchUrgentIssues()
	if !slices.Contains(f.dispatched, "task-"+fresh.ID) || slices.Contains(f.dispatched, "task-"+running.ID) {
		t.Fatalf("dispatched %v", f.dispatched)
	}
}

// Stop closes stopCh but leaves it set: a stopped scheduler must not start
// an urgent pass.
func TestDispatchUrgentNowSkipsStoppedScheduler(t *testing.T) {
	urgent := withPriority(issueN(1, "todo"), "urgent")
	f := newPromoteFixture(t, 5, urgent)
	f.svc.mu.Lock()
	f.svc.stopCh = make(chan struct{})
	f.svc.mu.Unlock()
	f.svc.Stop()
	f.svc.DispatchUrgentNow()
	time.Sleep(200 * time.Millisecond)
	if len(f.dispatched) != 0 {
		t.Fatalf("stopped scheduler dispatched %v", f.dispatched)
	}
}

package repo

import (
	"testing"
	"time"

	"agentflow/internal/domain"
)

// deferralFixture stores requirement A waiting for B and lets a test give A
// tasks whose runs ended deferred, cancelled or failed.
type deferralFixture struct {
	t  *testing.T
	s  *Store
	a  domain.Issue
	b  domain.Issue
	at time.Time
}

func newDeferralFixture(t *testing.T) *deferralFixture {
	t.Helper()
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	f := &deferralFixture{t: t, s: s, at: time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)}
	f.b = domain.Issue{ID: "issue-b", ProjectID: "platform", Number: 2, Title: "B", Status: "todo"}
	f.a = domain.Issue{ID: "issue-a", ProjectID: "platform", Number: 1, Title: "A", Status: "todo", DependsOn: []string{f.b.ID}}
	f.put(f.b)
	f.put(f.a)
	return f
}

func (f *deferralFixture) put(issue domain.Issue) {
	f.t.Helper()
	if err := f.s.PutIssue(issue); err != nil {
		f.t.Fatal(err)
	}
}

// task stores a task of A whose run ended with runStatus; deferred adds a
// Run.Deferral. Tasks are created in call order.
func (f *deferralFixture) task(id, storedStatus, runStatus string, deferred bool) domain.Task {
	f.t.Helper()
	run := domain.Run{ID: "run-" + id, Status: runStatus, ExecutionContext: domain.TelemetryContext{IssueID: f.a.ID, ProjectID: "platform"}}
	if deferred {
		f.at = f.at.Add(time.Minute)
		run.Deferral = &domain.RunDeferral{NodeID: "implement", Reason: "needs B", At: f.at, WaitFor: []string{f.b.ID}, WorkBranches: map[string]string{"repo-1": "feature/a"}}
	}
	if err := f.s.PutRun(run); err != nil {
		f.t.Fatal(err)
	}
	task := domain.Task{ID: id, IssueID: f.a.ID, WorkflowID: "flow", RunID: run.ID, Status: storedStatus}
	if err := f.s.PutTask(task); err != nil {
		f.t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond) // keep CreatedAt ordered
	stored, _ := f.s.Task(id)
	return stored
}

func (f *deferralFixture) finishB() {
	f.b.Status = "done"
	f.put(f.b)
}

func TestRunDeferralIsPersisted(t *testing.T) {
	f := newDeferralFixture(t)
	f.task("t-deferred", "deferred", "cancelled", true)
	f.task("t-cancelled", "cancelled", "cancelled", false)

	run, ok := f.s.RunState("run-t-deferred")
	if !ok || run.Deferral == nil || run.Deferral.NodeID != "implement" || run.Deferral.WorkBranches["repo-1"] != "feature/a" || len(run.Deferral.WaitFor) != 1 {
		t.Fatalf("deferral not read back: %+v", run.Deferral)
	}
	if plain, _ := f.s.RunState("run-t-cancelled"); plain.Deferral != nil {
		t.Fatalf("a manual cancel read back a deferral: %+v", plain.Deferral)
	}
	ids := f.s.DeferredRunIDs([]string{"run-t-deferred", "run-t-cancelled", "missing", " ", "run-t-deferred"})
	if !ids["run-t-deferred"] || ids["run-t-cancelled"] || len(ids) != 1 {
		t.Fatalf("deferred run ids = %v", ids)
	}
	if ids := f.s.DeferredRunIDs([]string{"run-t-cancelled"}); len(ids) != 0 {
		t.Fatalf("deferred run ids = %v", ids)
	}
	deferrals := f.s.RunDeferrals([]string{"run-t-deferred", "run-t-cancelled", "missing", ""})
	if len(deferrals) != 1 || deferrals["run-t-deferred"].Reason != "needs B" {
		t.Fatalf("run deferrals = %+v", deferrals)
	}

	// A later write of the run (e.g. retention metadata) keeps the deferral.
	run.HumanContext = "touched"
	if err := f.s.PutRun(run); err != nil {
		t.Fatal(err)
	}
	if again, _ := f.s.RunState(run.ID); again.Deferral == nil {
		t.Fatal("rewriting the run dropped its deferral")
	}
}

func TestDeferredRerunReadyWaitsForPrerequisites(t *testing.T) {
	f := newDeferralFixture(t)
	deferred := f.task("t-1", "deferred", "cancelled", true)
	if _, ok := f.s.DeferredRerunReady(f.a); ok {
		t.Fatal("rerun allowed while B is unfinished")
	}
	f.finishB()
	got, ok := f.s.DeferredRerunReady(f.a)
	if !ok || got.ID != deferred.ID || got.RunID != deferred.RunID || got.Status != domain.TaskStatusDeferred {
		t.Fatalf("DeferredRerunReady = %+v, %v; want %s", got, ok, deferred.ID)
	}
}

func TestDeferredRerunReadyRejectsIssueStates(t *testing.T) {
	f := newDeferralFixture(t)
	f.task("t-1", "deferred", "cancelled", true)
	f.finishB()
	for name, mutate := range map[string]func(*domain.Issue){
		"done":      func(i *domain.Issue) { i.Status = "done" },
		"closed":    func(i *domain.Issue) { i.Status = "closed" },
		"cancelled": func(i *domain.Issue) { i.Status = "cancelled" },
		"blocked":   func(i *domain.Issue) { i.Status = "blocked" },
		"ignored":   func(i *domain.Issue) { i.AutomationState = "ignored" },
		"no LOOP":   func(i *domain.Issue) { i.SOPMode = domain.IssueSOPNone },
		"closed by hand": func(i *domain.Issue) {
			i.Status, i.CloseSource = "closed", "manual"
		},
	} {
		t.Run(name, func(t *testing.T) {
			issue := f.a
			mutate(&issue)
			if _, ok := f.s.DeferredRerunReady(issue); ok {
				t.Fatalf("rerun allowed for a %s requirement", name)
			}
		})
	}
	if _, ok := f.s.DeferredRerunReady(f.a); !ok {
		t.Fatal("control: a todo requirement must be ready")
	}
}

func TestDeferredRerunReadyNeedsTheNewestTaskDeferred(t *testing.T) {
	t.Run("no task", func(t *testing.T) {
		f := newDeferralFixture(t)
		f.finishB()
		if _, ok := f.s.DeferredRerunReady(f.a); ok {
			t.Fatal("a requirement without tasks is not a rerun")
		}
	})
	t.Run("manual cancel", func(t *testing.T) {
		f := newDeferralFixture(t)
		f.task("t-1", "cancelled", "cancelled", false)
		f.finishB()
		if _, ok := f.s.DeferredRerunReady(f.a); ok {
			t.Fatal("a manually cancelled LOOP must not rerun")
		}
	})
	t.Run("newer failed task", func(t *testing.T) {
		f := newDeferralFixture(t)
		f.task("t-1", "deferred", "cancelled", true)
		f.task("t-2", "failed", "failed", false)
		f.finishB()
		if _, ok := f.s.DeferredRerunReady(f.a); ok {
			t.Fatal("the newest task failed; the old deferral must not rerun")
		}
	})
	t.Run("deferral not reconciled yet", func(t *testing.T) {
		f := newDeferralFixture(t)
		f.task("t-1", "running", "cancelled", true)
		f.finishB()
		got, ok := f.s.DeferredRerunReady(f.a)
		if !ok || got.ID != "t-1" {
			t.Fatalf("a run that ended deferred must count before task reconciliation: %+v %v", got, ok)
		}
	})
	t.Run("run still active", func(t *testing.T) {
		f := newDeferralFixture(t)
		f.task("t-1", "running", "running", false)
		f.finishB()
		if _, ok := f.s.DeferredRerunReady(f.a); ok {
			t.Fatal("a running LOOP is not deferred")
		}
	})
}

func TestDeferredRerunReadyCapsConsecutiveDeferrals(t *testing.T) {
	f := newDeferralFixture(t)
	f.finishB()
	f.task("t-1", "deferred", "cancelled", true)
	f.task("t-2", "deferred", "cancelled", true)
	got, ok := f.s.DeferredRerunReady(f.a)
	if !ok || got.ID != "t-2" {
		t.Fatalf("two deferrals in a row must still rerun the newest: %+v %v", got, ok)
	}
	f.task("t-3", "deferred", "cancelled", true)
	if _, ok := f.s.DeferredRerunReady(f.a); ok {
		t.Fatalf("%d deferrals in a row must not rerun again", domain.MaxIssueDeferrals)
	}
}

func TestDeferredTaskStreak(t *testing.T) {
	at := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	tasks := []domain.Task{
		{ID: "t-1", Status: "deferred", CreatedAt: at},
		{ID: "t-3", Status: "deferred", CreatedAt: at.Add(2 * time.Minute)},
		{ID: "t-2", Status: "failed", CreatedAt: at.Add(time.Minute)},
		{ID: "t-4", Status: "deferred", CreatedAt: at.Add(2 * time.Minute)},
	}
	latest, count := DeferredTaskStreak(tasks, nil)
	if latest.ID != "t-4" || count != 2 {
		t.Fatalf("streak = %s/%d, want t-4/2 (same CreatedAt: larger id is newer)", latest.ID, count)
	}
	if latest, count := DeferredTaskStreak(tasks[:3], func(task domain.Task) string {
		if task.ID == "t-3" {
			return "completed"
		}
		return task.Status
	}); latest.ID != "t-3" || count != 0 {
		t.Fatalf("streak with a completed newest task = %s/%d", latest.ID, count)
	}
	if _, count := DeferredTaskStreak(nil, nil); count != 0 {
		t.Fatal("no tasks, no streak")
	}
}

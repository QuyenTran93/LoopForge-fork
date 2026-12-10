package httpapi

import (
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/tracker"
)

const deferralFlow = "deferral-flow"

// deferralEnv is a project where requirement A (autoDispatch) waits for B
// and its first LOOP was deferred to wait for B.
type deferralEnv struct {
	t      *testing.T
	st     *repo.Store
	e      *engine.Engine
	h      http.Handler
	issues issuesHandlers
	a, b   domain.Issue
}

func newDeferralEnv(t *testing.T) *deferralEnv {
	t.Helper()
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.PutWorkflow(domain.WorkflowDefinition{ID: deferralFlow, Name: "Deferral", Version: 1, SandboxProfileID: "test-native", Nodes: []domain.WorkflowNode{{ID: "approval", Name: "Approval", Type: "approval", MaxAttempts: 1}}}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutProject(domain.Project{ID: "deferral", Name: "Deferral", OwnerID: 1, WorkflowID: deferralFlow}); err != nil {
		t.Fatal(err)
	}
	e := engine.New(st, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces")))
	env := &deferralEnv{t: t, st: st, e: e, h: New(st, e, tracker.NewService(), "", "")}
	env.issues = issuesHandlers{deps: &deps{repo: st, engine: e}}
	env.b = env.create(map[string]any{"title": "B"})
	env.a = env.create(map[string]any{"title": "A", "dependsOn": []string{env.b.ID}, "autoDispatch": true})
	return env
}

func (env *deferralEnv) create(body map[string]any) domain.Issue {
	env.t.Helper()
	body["projectId"], body["kind"] = "deferral", "requirement"
	return requestJSON[domain.Issue](env.t, env.h, http.MethodPost, "/api/issues", body, http.StatusOK)
}

// endedTask stores a task of issue whose run ended with runStatus; a
// deferral marks the run as deferred. The task is stored as still running,
// as it is until task reconciliation.
func (env *deferralEnv) endedTask(issue domain.Issue, id, runStatus string, deferral *domain.RunDeferral) domain.Task {
	env.t.Helper()
	run := domain.Run{ID: "run-" + id, WorkflowID: deferralFlow, Status: runStatus, Deferral: deferral, ExecutionContext: domain.TelemetryContext{IssueID: issue.ID, ProjectID: issue.ProjectID}}
	if err := env.st.PutRun(run); err != nil {
		env.t.Fatal(err)
	}
	task := domain.Task{ID: id, IssueID: issue.ID, WorkflowID: deferralFlow, RunID: run.ID, Status: "running", DispatchMode: "primary"}
	if err := env.st.PutTask(task); err != nil {
		env.t.Fatal(err)
	}
	if _, err := env.st.PatchIssue(issue.ID, func(current *domain.Issue) error {
		current.LatestTaskID, current.Status = id, "in_progress"
		return nil
	}); err != nil {
		env.t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond) // keep task CreatedAt ordered
	return task
}

func (env *deferralEnv) deferredTask(id string) domain.Task {
	env.t.Helper()
	return env.endedTask(env.a, id, "cancelled", &domain.RunDeferral{
		NodeID: "implement", Reason: "B is not on main", At: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
		WaitFor: []string{env.b.ID}, WorkBranches: map[string]string{"repo-deferral": "feature/a-work"},
	})
}

func (env *deferralEnv) finishB() {
	env.t.Helper()
	requestJSON[domain.Issue](env.t, env.h, http.MethodPut, "/api/issues", map[string]any{"id": env.b.ID, "status": "done"}, http.StatusOK)
}

func (env *deferralEnv) view(issueID string) issueDeletionView {
	env.t.Helper()
	return requestJSON[struct {
		Issue issueDeletionView `json:"issue"`
	}](env.t, env.h, http.MethodGet, "/api/issues/"+issueID, nil, http.StatusOK).Issue
}

func (env *deferralEnv) cancelOnCleanup(task domain.Task) {
	if task.RunID != "" {
		env.t.Cleanup(func() { _ = env.e.Cancel(task.RunID) })
	}
}

func wantConflict(t *testing.T, err error) {
	t.Helper()
	var httpErr HTTPError
	if !errors.As(err, &httpErr) || httpErr.Status != http.StatusConflict {
		t.Fatalf("err = %v, want 409", err)
	}
}

// (a) a deferred run settles the task as deferred and the requirement back
// to todo; (h) the view carries the deferral with the current state of B.
func TestDeferredRunSettlesTaskDeferredAndIssueTodo(t *testing.T) {
	env := newDeferralEnv(t)
	task := env.deferredTask("task-a-1")

	requestJSON[[]domain.Task](t, env.h, http.MethodGet, "/api/tasks", nil, http.StatusOK)
	stored, _ := env.st.Task(task.ID)
	if stored.Status != domain.TaskStatusDeferred {
		t.Fatalf("task status = %q, want deferred", stored.Status)
	}
	view := env.view(env.a.ID)
	if view.Status != "todo" || view.LatestTaskID != task.ID {
		t.Fatalf("issue status = %q latest=%q, want todo/%s", view.Status, view.LatestTaskID, task.ID)
	}
	d := view.Deferral
	if d == nil || d.TaskID != task.ID || d.RunID != task.RunID || d.Count != 1 || !d.At.Equal(time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("deferral view = %+v", d)
	}
	if len(d.WaitFor) != 1 || d.WaitFor[0].ID != env.b.ID || d.WaitFor[0].Number != env.b.Number || d.WaitFor[0].Status != env.b.Status || d.WaitFor[0].Relation != domain.IssuePrerequisiteDependency {
		t.Fatalf("waitFor = %+v", d.WaitFor)
	}
	env.finishB()
	if after := env.view(env.a.ID).Deferral; after == nil || after.WaitFor[0].Status != "done" {
		t.Fatalf("waitFor must carry the current state of B: %+v", after)
	}
	if plain := env.view(env.b.ID); plain.Deferral != nil {
		t.Fatalf("a requirement without a deferred task has no deferral: %+v", plain.Deferral)
	}
	list := requestJSON[[]issueDeletionView](t, env.h, http.MethodGet, "/api/issues?projectId=deferral", nil, http.StatusOK)
	for _, item := range list {
		if (item.ID == env.a.ID) != (item.Deferral != nil) {
			t.Fatalf("list deferral of %s = %+v", item.ID, item.Deferral)
		}
	}
	// A restart reconciles the stored task again and keeps it deferred.
	if status := issueStatusFromLatestTask(domain.Issue{Status: "in_progress"}, domain.TaskStatusDeferred); status != "todo" {
		t.Fatalf("issue status from a deferred task = %q", status)
	}
	if status := issueStatusFromLatestTask(domain.Issue{Status: "closed"}, domain.TaskStatusDeferred); status != "closed" {
		t.Fatalf("a closed requirement stays closed, got %q", status)
	}
}

// (b) a manual cancel keeps the old behaviour.
func TestManualCancelStaysCancelled(t *testing.T) {
	env := newDeferralEnv(t)
	task := env.endedTask(env.a, "task-a-1", "cancelled", nil)
	requestJSON[[]domain.Task](t, env.h, http.MethodGet, "/api/tasks", nil, http.StatusOK)
	if stored, _ := env.st.Task(task.ID); stored.Status != "cancelled" {
		t.Fatalf("task status = %q, want cancelled", stored.Status)
	}
	view := env.view(env.a.ID)
	if view.Status != "cancelled" || view.Deferral != nil {
		t.Fatalf("issue = %q deferral=%+v, want cancelled without deferral", view.Status, view.Deferral)
	}
	env.finishB()
	if started := env.issues.dispatchReadyDependents(map[string]string{}); len(started) != 0 {
		t.Fatalf("a cancelled LOOP was restarted: %+v", started)
	}
}

// (c) B unfinished: no rerun from a schedule nor from the automatic start.
func TestDeferredRerunWaitsForPrerequisite(t *testing.T) {
	env := newDeferralEnv(t)
	env.deferredTask("task-a-1")
	_, err := dispatchIssue(env.issues.deps, dispatchRequest{IssueID: env.a.ID, ScheduleJobID: "job-1"})
	wantConflict(t, err)
	if started := env.issues.dispatchReadyDependents(map[string]string{}); len(started) != 0 {
		t.Fatalf("rerun while B is unfinished: %+v", started)
	}
}

// (d) B done: the automatic start reruns A once, with the deterministic task
// id, and the rerun continues the deferred run's work branch.
func TestAutoDispatchRerunsDeferredLoopOnce(t *testing.T) {
	env := newDeferralEnv(t)
	deferred := env.deferredTask("task-a-1")
	env.finishB()

	reported := map[string]string{}
	started := env.issues.dispatchReadyDependents(reported)
	if len(started) != 1 {
		t.Fatalf("started = %+v, want the rerun of A", started)
	}
	rerun := started[0]
	env.cancelOnCleanup(rerun)
	if rerun.ID != "task-rerun-"+deferred.ID || rerun.DispatchMode != "rerun" || rerun.IssueID != env.a.ID || rerun.TriggerOrigin != issueDependencyTriggerOrigin || rerun.WorkflowID != deferralFlow {
		t.Fatalf("rerun task = %+v", rerun)
	}
	stored, _ := env.st.Issue(env.a.ID)
	if stored.Status != "in_progress" || stored.LatestTaskID != rerun.ID || stored.Operations[len(stored.Operations)-1].Detail != "前置需求已完成，自动重新运行 LOOP" {
		t.Fatalf("rerun not recorded: status=%s latest=%s ops=%+v", stored.Status, stored.LatestTaskID, stored.Operations)
	}
	if again := env.issues.dispatchReadyDependents(reported); len(again) != 0 {
		t.Fatalf("a deferral was rerun twice: %+v", again)
	}
	_, err := dispatchIssue(env.issues.deps, dispatchRequest{IssueID: env.a.ID, ScheduleJobID: "job-1"})
	wantConflict(t, err)
}

func TestDeferredRerunReusesWorkBranch(t *testing.T) {
	env := newDeferralEnv(t)
	if err := env.st.PutRepository(domain.Repository{ID: "repo-deferral", ProjectID: "deferral", Name: "app", CloneURL: "https://git.example.com/team/app.git", DefaultBranch: "main", IntegrateBranch: "integrate"}); err != nil {
		t.Fatal(err)
	}
	if err := env.st.PutRepository(domain.Repository{ID: "repo-other", ProjectID: "deferral", Name: "lib", CloneURL: "https://git.example.com/team/lib.git", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	issue, err := env.st.PatchIssue(env.a.ID, func(current *domain.Issue) error {
		current.RepositoryIDs = []string{"repo-deferral", "repo-other"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	deferred := env.deferredTask("task-a-1")
	env.finishB()
	issue, _ = env.st.Issue(issue.ID)

	plan, err := planIssueDispatch(env.issues.deps, dispatchRequest{IssueID: issue.ID, ScheduleJobID: "job-1", AfterDeferral: true}, issue, 1)
	if err != nil {
		t.Fatal(err)
	}
	if plan.deferredTask == nil || plan.deferredTask.ID != deferred.ID || plan.execution.ScheduleJobID != "job-1" {
		t.Fatalf("plan = %+v", plan)
	}
	byID := map[string]domain.RepositoryContext{}
	for _, rc := range plan.repositories {
		byID[rc.RepositoryID] = rc
	}
	if rc := byID["repo-deferral"]; rc.WorkBranch != "feature/a-work" || !rc.RequireExistingWorkBranch || rc.IntegrateBranch != "" {
		t.Fatalf("deferred repository context = %+v, want the existing work branch", rc)
	}
	if rc := byID["repo-other"]; rc.RequireExistingWorkBranch || rc.WorkBranch != "" {
		t.Fatalf("a repository without a pushed branch must prepare a new one: %+v", rc)
	}
}

// A schedule reruns a ready deferral through its usual entry point and keeps
// its job id and trigger origin.
func TestScheduledDispatchRerunsReadyDeferral(t *testing.T) {
	env := newDeferralEnv(t)
	deferred := env.deferredTask("task-a-1")
	env.finishB()
	sched := &scheduleHandlers{deps: env.issues.deps}
	issue, _ := env.st.Issue(env.a.ID)
	// The job resolves another LOOP; the rerun still continues the deferred one.
	runID, err := sched.dispatchScheduledRun(domain.ScheduleJob{ID: "job-1", WorkflowID: "other-flow"}, issue, "manual_run")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.e.Cancel(runID) })
	task, ok := env.st.Task("task-rerun-" + deferred.ID)
	if !ok || task.RunID != runID || task.DispatchMode != "rerun" || task.ScheduleJobID != "job-1" || task.TriggerOrigin != "manual_run" || task.WorkflowID != deferralFlow {
		t.Fatalf("scheduled rerun task = %+v (found %v)", task, ok)
	}
	if again := env.issues.dispatchReadyDependents(map[string]string{}); len(again) != 0 {
		t.Fatalf("the automatic start reran a deferral the schedule already reran: %+v", again)
	}
}

// (e) two concurrent reruns of one deferral start exactly one run.
func TestConcurrentDeferredRerunsStartOneRun(t *testing.T) {
	env := newDeferralEnv(t)
	deferred := env.deferredTask("task-a-1")
	env.finishB()

	var wg sync.WaitGroup
	results := make([]domain.Task, 2)
	errs := make([]error, 2)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			req := dispatchRequest{IssueID: env.a.ID, TriggerOrigin: issueDependencyTriggerOrigin, AfterDeferral: true}
			if i == 1 {
				req = dispatchRequest{IssueID: env.a.ID, ScheduleJobID: "job-1"}
			}
			results[i], errs[i] = dispatchIssue(env.issues.deps, req)
		}(i)
	}
	wg.Wait()
	succeeded := 0
	for i, err := range errs {
		if err == nil {
			succeeded++
			env.cancelOnCleanup(results[i])
			if results[i].ID != "task-rerun-"+deferred.ID {
				t.Fatalf("rerun task id = %q", results[i].ID)
			}
			continue
		}
		wantConflict(t, err)
	}
	if succeeded != 1 {
		t.Fatalf("%d reruns started, want exactly one (errs %v)", succeeded, errs)
	}
	runs := 0
	for _, task := range env.st.Tasks() {
		if task.IssueID == env.a.ID && task.ID != deferred.ID {
			runs++
		}
	}
	if runs != 1 {
		t.Fatalf("%d rerun tasks stored, want one", runs)
	}
}

// (f) after MaxIssueDeferrals deferrals in a row nothing reruns.
func TestThirdConsecutiveDeferralDoesNotRerun(t *testing.T) {
	env := newDeferralEnv(t)
	env.deferredTask("task-a-1")
	env.deferredTask("task-a-2")
	env.deferredTask("task-a-3")
	env.finishB()
	if started := env.issues.dispatchReadyDependents(map[string]string{}); len(started) != 0 {
		t.Fatalf("rerun after %d deferrals: %+v", domain.MaxIssueDeferrals, started)
	}
	_, err := dispatchIssue(env.issues.deps, dispatchRequest{IssueID: env.a.ID, ScheduleJobID: "job-1"})
	wantConflict(t, err)
	requestJSON[[]domain.Task](t, env.h, http.MethodGet, "/api/tasks", nil, http.StatusOK)
	if d := env.view(env.a.ID).Deferral; d == nil || d.Count != 3 || d.TaskID != "task-a-3" {
		t.Fatalf("deferral view = %+v, want count 3", d)
	}
}

// (g) requirements without relations or tasks dispatch as before, and the
// manual rerun keeps its random task id.
func TestDispatchWithoutDeferralIsUnchanged(t *testing.T) {
	env := newDeferralEnv(t)
	plain := env.create(map[string]any{"title": "Plain"})
	task, err := dispatchIssue(env.issues.deps, dispatchRequest{IssueID: plain.ID, ScheduleJobID: "job-1", AfterDeferral: true})
	if err != nil {
		t.Fatal(err)
	}
	env.cancelOnCleanup(task)
	if task.ID != primaryTaskID(plain.ID, deferralFlow) || task.DispatchMode != "scheduled" || task.TriggerOrigin != "timer" {
		t.Fatalf("scheduled dispatch of an untouched requirement = %+v", task)
	}
	_, err = dispatchIssue(env.issues.deps, dispatchRequest{IssueID: plain.ID, ScheduleJobID: "job-1"})
	wantConflict(t, err)

	rerun, err := dispatchIssue(env.issues.deps, dispatchRequest{IssueID: plain.ID, Rerun: true})
	if err != nil {
		t.Fatal(err)
	}
	env.cancelOnCleanup(rerun)
	if rerun.DispatchMode != "rerun" || strings.HasPrefix(rerun.ID, "task-rerun-") || !strings.HasPrefix(rerun.ID, "task-") {
		t.Fatalf("manual rerun task = %+v", rerun)
	}

	// The automatic start of a requirement that never ran is unchanged.
	env.finishB()
	started := env.issues.dispatchReadyDependents(map[string]string{})
	if len(started) != 1 || started[0].IssueID != env.a.ID || started[0].ID != primaryTaskID(env.a.ID, deferralFlow) || started[0].DispatchMode != "primary" {
		t.Fatalf("automatic first start = %+v", started)
	}
	env.cancelOnCleanup(started[0])
	stored, _ := env.st.Issue(env.a.ID)
	if stored.Operations[len(stored.Operations)-1].Detail != "前置需求全部完成，自动触发 LOOP" {
		t.Fatalf("first start operation = %+v", stored.Operations)
	}
	if view := env.view(env.a.ID); view.Deferral != nil {
		t.Fatalf("a requirement that was never deferred has no deferral: %+v", view.Deferral)
	}
}

// The view reads task statuses as DeferredRerunReady does: a task still
// stored as running whose run ended deferred already shows its deferral.
func TestDeferralViewBeforeReconciliation(t *testing.T) {
	env := newDeferralEnv(t)
	task := env.deferredTask("task-a-1")
	if stored, _ := env.st.Task(task.ID); stored.Status != "running" {
		t.Fatalf("fixture task must be unreconciled, got %q", stored.Status)
	}
	a, _ := env.st.Issue(env.a.ID)
	views := env.issues.issueDeferralViews([]domain.Issue{a}, map[string][]domain.Issue{a.ProjectID: env.st.ProjectIssues(a.ProjectID)})
	if d := views[a.ID]; d == nil || d.TaskID != task.ID || d.Count != 1 || len(d.WaitFor) != 1 || d.WaitFor[0].ID != env.b.ID {
		t.Fatalf("deferral view before reconciliation = %+v", d)
	}
	env.finishB()
	a, _ = env.st.Issue(env.a.ID)
	if _, ok := env.st.DeferredRerunReady(a); !ok {
		t.Fatal("the rerun rule and the view must agree on the unreconciled deferred task")
	}
}

// Reconciliation keeps a stored deferred task deferred and settles a
// cancelled task whose run carries a deferral, e.g. after a restart.
func TestSyncTasksSettlesOnlyCancelledRuns(t *testing.T) {
	env := newDeferralEnv(t)
	task := env.deferredTask("task-a-1")
	stale := task
	stale.Status = "cancelled"
	if err := env.st.PutTask(stale); err != nil {
		t.Fatal(err)
	}
	requestJSON[[]domain.Task](t, env.h, http.MethodGet, "/api/tasks", nil, http.StatusOK)
	if stored, _ := env.st.Task(task.ID); stored.Status != domain.TaskStatusDeferred {
		t.Fatalf("cancelled task of a deferred run = %q, want deferred", stored.Status)
	}
	if runs := cancelledRunsToSettle([]domain.Task{
		{RunID: "r-deferred", Status: domain.TaskStatusDeferred},
		{RunID: "r-cancelled", Status: "running"},
		{RunID: "r-done", Status: "running"},
	}, map[string]string{"r-deferred": "cancelled", "r-cancelled": "cancelled", "r-done": "succeeded"}); len(runs) != 1 || runs[0] != "r-cancelled" {
		t.Fatalf("runs to settle = %v", runs)
	}
}

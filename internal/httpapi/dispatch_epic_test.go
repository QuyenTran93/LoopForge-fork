package httpapi

import (
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/schedule"
	"agentflow/internal/tracker"
)

const (
	epicTestProject = "platform"
	epicTestFlow    = "epic-flow"
	epicTestRepo    = "epic-repo"
	epicTestOther   = "epic-repo-lib"
	epicTestBranch  = "feature/epic-7"
)

type epicDispatchEnv struct {
	t   *testing.T
	st  *repo.Store
	eng *engine.Engine
	d   *deps
}

// newEpicDispatchEnv is a project with repository app (main, scheduled
// integration branch agentflow/integration) and lib, and epic #7 whose epic
// branch for app is feature/epic-7.
func newEpicDispatchEnv(t *testing.T) *epicDispatchEnv {
	t.Helper()
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	for _, r := range []domain.Repository{
		{ID: epicTestRepo, ProjectID: epicTestProject, Name: "app", CloneURL: "https://git.example.com/team/app.git", DefaultBranch: "main", IntegrateBranch: "agentflow/integration"},
		{ID: epicTestOther, ProjectID: epicTestProject, Name: "lib", CloneURL: "https://git.example.com/team/lib.git", DefaultBranch: "main"},
	} {
		if err := st.PutRepository(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.PutWorkflow(domain.WorkflowDefinition{ID: epicTestFlow, Name: "Epic flow", SandboxProfileID: "test-native", Nodes: []domain.WorkflowNode{{ID: "approval", Name: "Approval", Type: "approval"}}}); err != nil {
		t.Fatal(err)
	}
	eng := engine.New(st, runtime.NewManager(filepath.Join(t.TempDir(), "workspaces")))
	env := &epicDispatchEnv{t: t, st: st, eng: eng, d: &deps{repo: st, engine: eng, sync: tracker.NewService(), epicBranchesEnabled: true}}
	env.put(domain.Issue{ID: "epic", Number: 7, Title: "Epic", RepositoryIDs: []string{epicTestRepo}, RepositoryBranches: map[string]string{epicTestRepo: epicTestBranch}})
	return env
}

func (env *epicDispatchEnv) put(issue domain.Issue) domain.Issue {
	env.t.Helper()
	issue.ProjectID, issue.Kind, issue.WorkflowID = epicTestProject, "issue", epicTestFlow
	if err := env.st.PutIssue(issue); err != nil {
		env.t.Fatal(err)
	}
	stored, _ := env.st.Issue(issue.ID)
	return stored
}

func (env *epicDispatchEnv) child(id string, mutate func(*domain.Issue)) domain.Issue {
	env.t.Helper()
	issue := domain.Issue{ID: id, Title: id, ParentID: "epic", RepositoryIDs: []string{epicTestRepo}}
	if mutate != nil {
		mutate(&issue)
	}
	return env.put(issue)
}

func (env *epicDispatchEnv) plan(issue domain.Issue, req dispatchRequest) (issueDispatchPlan, error) {
	env.t.Helper()
	req.IssueID = issue.ID
	return planIssueDispatch(env.d, req, issue, 1)
}

func (env *epicDispatchEnv) dispatch(req dispatchRequest) domain.Run {
	env.t.Helper()
	task, err := dispatchIssue(env.d, req)
	if err != nil {
		env.t.Fatal(err)
	}
	env.t.Cleanup(func() { _ = env.eng.Cancel(task.RunID) })
	run, _ := env.st.Run(task.RunID)
	return run
}

func onlyRepository(t *testing.T, plan issueDispatchPlan) domain.RepositoryContext {
	t.Helper()
	if len(plan.repositories) != 1 {
		t.Fatalf("repositories = %+v, want one", plan.repositories)
	}
	return plan.repositories[0]
}

func wantHTTPError(t *testing.T, err error, status int, message string) {
	t.Helper()
	var he HTTPError
	if !errors.As(err, &he) || he.Status != status || !strings.Contains(he.Message, message) {
		t.Fatalf("err = %v, want %d containing %q", err, status, message)
	}
}

// AC1/AC2: a child, manual or scheduled, starts from and targets the epic
// branch with a generated work branch, and never uses the integration branch.
func TestEpicChildDispatchTargetsEpicBranch(t *testing.T) {
	env := newEpicDispatchEnv(t)
	for _, scheduled := range []bool{false, true} {
		id, req := "child-manual", dispatchRequest{}
		if scheduled {
			id, req.ScheduleJobID = "child-scheduled", "job-1"
		}
		child := env.child(id, nil)
		plan, err := env.plan(child, req)
		if err != nil {
			t.Fatal(err)
		}
		rc := onlyRepository(t, plan)
		if rc.BaseBranch != epicTestBranch || rc.IntegrateBranch != "" || rc.WorkBranch != "" || rc.RequireExistingWorkBranch {
			t.Fatalf("scheduled=%v child repository context = %+v", scheduled, rc)
		}
		if plan.epicParent == nil || plan.epicParent.Number != 7 {
			t.Fatalf("plan epic parent = %+v", plan.epicParent)
		}
		if scheduled {
			run := domain.Run{ExecutionContext: plan.execution, Repositories: plan.repositories}
			if strings.Contains(strings.Join([]string{rc.BaseBranch, rc.IntegrateBranch, rc.WorkBranch}, " "), "agentflow/integration") {
				t.Fatalf("integration branch leaked into %+v", rc)
			}
			if plan.execution.ScheduleJobID != "job-1" || len(run.RepositoryContexts()) != 1 {
				t.Fatalf("scheduled plan = %+v", plan.execution)
			}
		}
	}
}

// AC6: the child prompt names the epic branch as base and MR target, explains
// the epic, and carries no scheduled integration block.
func TestEpicChildDispatchPrompt(t *testing.T) {
	env := newEpicDispatchEnv(t)
	for _, req := range []dispatchRequest{{IssueID: "child-prompt"}, {IssueID: "child-prompt-scheduled", ScheduleJobID: "job-1"}} {
		env.child(req.IssueID, nil)
		run := env.dispatch(req)
		for _, want := range []string{
			"base branch: " + epicTestBranch,
			"merge request target branch: " + epicTestBranch,
			"this issue is part of epic #7; its MR targets the epic branch feature/epic-7, not main",
		} {
			if strings.Count(run.Input, want) != 1 {
				t.Fatalf("%s prompt must contain %q once:\n%s", req.IssueID, want, run.Input)
			}
		}
		if strings.Contains(run.Input, "scheduled integration branch") || strings.Contains(run.Input, "agentflow/integration") {
			t.Fatalf("%s prompt carries the scheduled integration block:\n%s", req.IssueID, run.Input)
		}
		if run.Repository.BaseBranch != epicTestBranch || run.Repository.IntegrateBranch != "" {
			t.Fatalf("%s run repository = %+v", req.IssueID, run.Repository)
		}
	}
}

// AC3: a child continuing its own manual work branch keeps it, still on the
// epic branch.
func TestEpicChildManualWorkBranchTargetsEpic(t *testing.T) {
	env := newEpicDispatchEnv(t)
	for _, scheduled := range []bool{false, true} {
		id, req := "child-own-branch", dispatchRequest{}
		if scheduled {
			id, req.ScheduleJobID = "child-own-branch-scheduled", "job-1"
		}
		child := env.child(id, func(i *domain.Issue) { i.RepositoryBranches = map[string]string{epicTestRepo: "feature/child-own"} })
		plan, err := env.plan(child, req)
		if err != nil {
			t.Fatal(err)
		}
		rc := onlyRepository(t, plan)
		if rc.WorkBranch != "feature/child-own" || !rc.RequireExistingWorkBranch || rc.BaseBranch != epicTestBranch || rc.IntegrateBranch != "" {
			t.Fatalf("scheduled=%v child repository context = %+v", scheduled, rc)
		}
	}
}

// AC4: the shared epic branch cannot be a child's own work branch.
func TestEpicChildWorkBranchEqualToEpicIsRejected(t *testing.T) {
	env := newEpicDispatchEnv(t)
	child := env.child("child-on-epic", func(i *domain.Issue) { i.RepositoryBranches = map[string]string{epicTestRepo: epicTestBranch} })
	_, err := env.plan(child, dispatchRequest{})
	wantHTTPError(t, err, http.StatusBadRequest, "work branch feature/epic-7 is the parent's epic branch")
	if _, err := dispatchIssue(env.d, dispatchRequest{IssueID: child.ID}); err == nil {
		t.Fatal("dispatch accepted the epic branch as a child work branch")
	}
	if env.st.IssueHasTask(child.ID) {
		t.Fatal("a rejected child dispatch created a task")
	}
}

// AC5: a child on a repository the parent has no epic branch for gets 409.
func TestEpicChildWithoutParentEpicBranchConflicts(t *testing.T) {
	env := newEpicDispatchEnv(t)
	child := env.child("child-lib", func(i *domain.Issue) { i.RepositoryIDs = []string{epicTestRepo, epicTestOther} })
	_, err := env.plan(child, dispatchRequest{})
	var he HTTPError
	want := "Parent issue #7 has no epic branch for repository lib; save the parent issue with repositories bound first"
	if !errors.As(err, &he) || he.Status != http.StatusConflict || he.Message != want {
		t.Fatalf("err = %#v, want 409 %q", err, want)
	}
	_, err = env.plan(child, dispatchRequest{ScheduleJobID: "job-1"})
	wantHTTPError(t, err, http.StatusConflict, want)
}

// Without AGENTFLOW_EPIC_BRANCHES no epic branch is created, so children keep
// the non-epic dispatch (default branch, scheduled integration branch).
func TestEpicChildDispatchNeedsEpicBranchesEnabled(t *testing.T) {
	env := newEpicDispatchEnv(t)
	env.d.epicBranchesEnabled = false
	child := env.child("child-disabled", func(i *domain.Issue) { i.RepositoryIDs = []string{epicTestOther} })
	plan, err := env.plan(child, dispatchRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if rc := onlyRepository(t, plan); rc.BaseBranch != "main" || plan.epicParent != nil {
		t.Fatalf("disabled epic branches changed child dispatch: %+v", rc)
	}
	scheduled := env.child("child-disabled-scheduled", nil)
	plan, err = env.plan(scheduled, dispatchRequest{ScheduleJobID: "job-1"})
	if err != nil {
		t.Fatal(err)
	}
	if rc := onlyRepository(t, plan); rc.BaseBranch != "agentflow/integration" || rc.IntegrateBranch != "agentflow/integration" {
		t.Fatalf("disabled epic branches changed scheduled child dispatch: %+v", rc)
	}
}

// AC7: the parent continues its epic branch and targets the default branch,
// manual and scheduled, once its children are finished.
func TestEpicParentDispatchContinuesEpicBranchIntoMain(t *testing.T) {
	env := newEpicDispatchEnv(t)
	child := env.child("child-done", nil)
	parent, _ := env.st.Issue("epic")
	if reason := domain.IssuePrerequisitesBlockedReason(env.st.UnmetIssuePrerequisites(parent), ""); reason == "" {
		t.Fatal("the parent is not blocked while its child is unfinished")
	}
	if _, err := dispatchIssue(env.d, dispatchRequest{IssueID: parent.ID}); err == nil {
		t.Fatal("the parent was dispatched while its child is unfinished")
	} else {
		wantHTTPError(t, err, http.StatusConflict, "")
	}
	child.Status = "done"
	env.put(child)
	parent, _ = env.st.Issue("epic")
	for _, scheduled := range []bool{false, true} {
		req := dispatchRequest{}
		if scheduled {
			req.ScheduleJobID = "job-1"
		}
		plan, err := env.plan(parent, req)
		if err != nil {
			t.Fatal(err)
		}
		rc := onlyRepository(t, plan)
		if rc.WorkBranch != epicTestBranch || !rc.RequireExistingWorkBranch || rc.BaseBranch != "main" || rc.IntegrateBranch != "" || plan.epicParent != nil {
			t.Fatalf("scheduled=%v parent repository context = %+v", scheduled, rc)
		}
	}
	run := env.dispatch(dispatchRequest{IssueID: parent.ID})
	if !strings.Contains(run.Input, "existing work branch: feature/epic-7 (") || !strings.Contains(run.Input, "create or update its MR targeting main)") {
		t.Fatalf("parent prompt must continue the epic branch into main:\n%s", run.Input)
	}
	if strings.Contains(run.Input, "is part of epic") {
		t.Fatalf("parent prompt carries the child epic line:\n%s", run.Input)
	}
}

// AC10: an issue outside any epic keeps today's dispatch, including the
// scheduled integration branch.
func TestNonEpicDispatchUnchanged(t *testing.T) {
	env := newEpicDispatchEnv(t)
	issue := env.put(domain.Issue{ID: "plain", Title: "plain", RepositoryIDs: []string{epicTestRepo}})
	plan, err := env.plan(issue, dispatchRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if rc := onlyRepository(t, plan); rc.BaseBranch != "main" || rc.IntegrateBranch != "" || plan.epicParent != nil {
		t.Fatalf("manual non-epic repository context = %+v", rc)
	}
	plan, err = env.plan(issue, dispatchRequest{ScheduleJobID: "job-1"})
	if err != nil {
		t.Fatal(err)
	}
	if rc := onlyRepository(t, plan); rc.BaseBranch != "agentflow/integration" || rc.IntegrateBranch != "agentflow/integration" {
		t.Fatalf("scheduled non-epic repository context = %+v", rc)
	}
}

// AC3/AC4: the deferred rerun of a child continues its pushed work branch on
// the epic branch; a deferred work branch equal to the epic branch is refused.
func TestEpicChildDeferredRerunTargetsEpic(t *testing.T) {
	for _, tc := range []struct {
		name, epic string
		wantErr    bool
	}{{"continues", epicTestBranch, false}, {"epic as work branch", "feature/a-work", true}} {
		t.Run(tc.name, func(t *testing.T) {
			env := newDeferralEnv(t)
			env.issues.deps.epicBranchesEnabled = true
			if err := env.st.PutRepository(domain.Repository{ID: "repo-deferral", ProjectID: "deferral", Name: "app", CloneURL: "https://git.example.com/team/app.git", DefaultBranch: "main", IntegrateBranch: "integrate"}); err != nil {
				t.Fatal(err)
			}
			if err := env.st.PutIssue(domain.Issue{ID: "deferral-epic", ProjectID: "deferral", Kind: "requirement", Title: "Epic", Number: 40, RepositoryIDs: []string{"repo-deferral"}, RepositoryBranches: map[string]string{"repo-deferral": tc.epic}}); err != nil {
				t.Fatal(err)
			}
			issue, err := env.st.PatchIssue(env.a.ID, func(current *domain.Issue) error {
				current.RepositoryIDs, current.ParentID = []string{"repo-deferral"}, "deferral-epic"
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			env.deferredTask("task-a-1")
			env.finishB()
			issue, _ = env.st.Issue(issue.ID)
			plan, err := planIssueDispatch(env.issues.deps, dispatchRequest{IssueID: issue.ID, ScheduleJobID: "job-1", AfterDeferral: true}, issue, 1)
			if tc.wantErr {
				wantHTTPError(t, err, http.StatusBadRequest, "is the parent's epic branch")
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			rc := onlyRepository(t, plan)
			if rc.WorkBranch != "feature/a-work" || !rc.RequireExistingWorkBranch || rc.BaseBranch != epicTestBranch || rc.IntegrateBranch != "" {
				t.Fatalf("deferred child repository context = %+v", rc)
			}
		})
	}
}

// Review F35: an issue deferred while it was a leaf that gained children
// before its rerun is an epic now. The rerun keeps its recorded epic branch
// (which holds the children's merged work) instead of the deferred run's work
// branch, and is refused (and skipped by a schedule) when they differ.
func TestEpicDeferredRerunKeepsEpicBranchAfterGainingChildren(t *testing.T) {
	for _, tc := range []struct {
		name, ownEpic string
		middle        bool
		wantErr       bool
	}{
		{"middle epic, other branch", "feature/epic-A", true, true},
		{"top-level epic, other branch", "feature/epic-A", false, true},
		{"middle epic, same branch", "feature/a-work", true, false},
		{"top-level epic, same branch", "feature/a-work", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newDeferralEnv(t)
			env.issues.deps.epicBranchesEnabled = true
			if err := env.st.PutRepository(domain.Repository{ID: "repo-deferral", ProjectID: "deferral", Name: "app", CloneURL: "https://git.example.com/team/app.git", DefaultBranch: "main"}); err != nil {
				t.Fatal(err)
			}
			if err := env.st.PutIssue(domain.Issue{ID: "deferral-epic", ProjectID: "deferral", Kind: "requirement", Title: "Epic", Number: 40, RepositoryIDs: []string{"repo-deferral"}, RepositoryBranches: map[string]string{"repo-deferral": epicTestBranch}}); err != nil {
				t.Fatal(err)
			}
			issue, err := env.st.PatchIssue(env.a.ID, func(current *domain.Issue) error {
				current.RepositoryIDs = []string{"repo-deferral"}
				if tc.middle {
					current.ParentID = "deferral-epic"
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			env.deferredTask("task-a-1")
			env.finishB()
			// A gains a child and records its own epic branch.
			if err := env.st.PutIssue(domain.Issue{ID: "deferral-a-child", ProjectID: "deferral", Kind: "requirement", Title: "A child", Number: 41, Status: "done", ParentID: issue.ID, RepositoryIDs: []string{"repo-deferral"}}); err != nil {
				t.Fatal(err)
			}
			if _, err := env.st.PatchIssue(issue.ID, func(current *domain.Issue) error {
				current.RepositoryBranches = map[string]string{"repo-deferral": tc.ownEpic}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			issue, _ = env.st.Issue(issue.ID)
			plan, err := planIssueDispatch(env.issues.deps, dispatchRequest{IssueID: issue.ID, ScheduleJobID: "job-1", AfterDeferral: true}, issue, 1)
			if tc.wantErr {
				wantHTTPError(t, err, http.StatusConflict, "records the epic branch feature/epic-A for repository app, but its deferred LOOP pushed the work branch feature/a-work")
				if !schedule.IsEpicDispatchRefusal(err) {
					t.Fatalf("scheduled job must skip the refusal: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			rc := onlyRepository(t, plan)
			if rc.WorkBranch != tc.ownEpic || !rc.RequireExistingWorkBranch {
				t.Fatalf("deferred epic repository context = %+v", rc)
			}
			if tc.middle && rc.BaseBranch != epicTestBranch {
				t.Fatalf("middle epic must target the parent's epic branch: %+v", rc)
			}
		})
	}
}

// A parent whose stored branch is a shared main or integration branch is not
// an epic: its children would commit straight to that branch, so they get 409.
func TestEpicChildRejectsSharedParentBranch(t *testing.T) {
	for _, shared := range []string{"main", "agentflow/integration", "master"} {
		env := newEpicDispatchEnv(t)
		env.put(domain.Issue{ID: "epic", Number: 7, Title: "Epic", RepositoryIDs: []string{epicTestRepo}, RepositoryBranches: map[string]string{epicTestRepo: shared}})
		child := env.child("child-shared", nil)
		for _, req := range []dispatchRequest{{}, {ScheduleJobID: "job-1"}} {
			_, err := env.plan(child, req)
			wantHTTPError(t, err, http.StatusConflict, "Parent issue #7 uses the shared branch "+shared+" as its epic branch for repository app")
		}
	}
}

// A finished parent has merged (and may have deleted) its epic branch, so a
// child can no longer dispatch onto it.
func TestEpicChildBlockedWhenParentFinished(t *testing.T) {
	for _, status := range []string{"done", "closed", "cancelled"} {
		env := newEpicDispatchEnv(t)
		env.put(domain.Issue{ID: "epic", Number: 7, Title: "Epic", Status: status, RepositoryIDs: []string{epicTestRepo}, RepositoryBranches: map[string]string{epicTestRepo: epicTestBranch}})
		child := env.child("child-late", nil)
		_, err := env.plan(child, dispatchRequest{})
		wantHTTPError(t, err, http.StatusConflict, "Parent issue #7 is "+status+"; its epic branch no longer receives child merge requests. Reopen the parent issue or detach this issue from it")
		if _, err := dispatchIssue(env.d, dispatchRequest{IssueID: child.ID}); err == nil || env.st.IssueHasTask(child.ID) {
			t.Fatalf("status %s: child dispatched onto a finished epic: %v", status, err)
		}
	}
}

// A parent closed on its tracker (even while its local status lags) or whose
// epic MR is merged is finished too.
func TestEpicChildBlockedWhenParentClosedInTrackerOrDelivered(t *testing.T) {
	for name, tc := range map[string]struct {
		parent        domain.Issue
		state, advice string
	}{
		"tracker closed": {
			parent: domain.Issue{Status: "in_progress", Source: "github", ExternalRef: &domain.ExternalRef{Source: "github", ExternalID: "41", ExternalState: "closed"}},
			state:  "closed in its tracker",
			advice: "Reopen the parent issue in its tracker, or detach this issue from it",
		},
		"delivery merged": {
			parent: domain.Issue{Status: "in_review", DeliveryState: "merged"},
			state:  "delivered (its merge request is merged)",
			advice: "Detach this issue from it, or move it under an open epic issue",
		},
	} {
		env := newEpicDispatchEnv(t)
		parent := tc.parent
		parent.ID, parent.Number, parent.Title = "epic", 7, "Epic"
		parent.RepositoryIDs, parent.RepositoryBranches = []string{epicTestRepo}, map[string]string{epicTestRepo: epicTestBranch}
		env.put(parent)
		child := env.child("child-"+strings.ReplaceAll(name, " ", "-"), nil)
		for _, req := range []dispatchRequest{{}, {ScheduleJobID: "job-1"}} {
			_, err := env.plan(child, req)
			wantHTTPError(t, err, http.StatusConflict, "Parent issue #7 is "+tc.state+"; its epic branch no longer receives child merge requests. "+tc.advice)
			// Reopening a delivered parent locally would not bring its epic
			// branch back, so its refusal does not suggest it.
			if name == "delivery merged" && strings.Contains(err.Error(), "Reopen") {
				t.Fatalf("delivered parent refusal suggests reopening: %v", err)
			}
		}
	}
}

// Only an issue with a parent is resolved as an epic child; any other issue
// (including a parent) keeps the non-epic dispatch.
func TestIssueEpicRole(t *testing.T) {
	env := newEpicDispatchEnv(t)
	child := env.child("child-role", nil)
	parent, _ := env.st.Issue("epic")
	if role, _ := issueEpicRole(env.d, parent); role != epicRoleNone {
		t.Fatalf("parent without its own parent role = %v, want none", role)
	}
	if role, got := issueEpicRole(env.d, child); role != epicRoleChild || got.ID != "epic" {
		t.Fatalf("child role = %v, parent %q", role, got.ID)
	}
	env.child("grandchild", func(i *domain.Issue) { i.ParentID = child.ID })
	if role, got := issueEpicRole(env.d, child); role != epicRoleMiddle || got.ID != "epic" {
		t.Fatalf("nested epic role = %v, parent %q; want middle under epic", role, got.ID)
	}
	sibling := env.child("child-sibling", nil)
	if ids := epicChildIDs(env.d, []domain.Issue{parent, child, sibling}); len(ids) != 2 || !ids[sibling.ID] || !ids[child.ID] {
		t.Fatalf("epicChildIDs = %v, want %s and the middle epic %s", ids, sibling.ID, child.ID)
	}
}

// D3: a middle epic (a child with children) continues its own epic branch,
// cut from the grandparent's epic branch, and targets the grandparent's epic
// branch, manual and scheduled, never the default or integration branch.
func TestEpicMiddleDispatchTargetsGrandparentEpic(t *testing.T) {
	env := newEpicDispatchEnv(t)
	middle := env.child("middle", func(i *domain.Issue) {
		i.Number = 8
		i.RepositoryBranches = map[string]string{epicTestRepo: "feature/epic-8"}
	})
	env.child("leaf", func(i *domain.Issue) { i.ParentID = middle.ID; i.Status = "done" })
	middle, _ = env.st.Issue(middle.ID)
	for _, scheduled := range []bool{false, true} {
		req := dispatchRequest{}
		if scheduled {
			req.ScheduleJobID = "job-1"
		}
		plan, err := env.plan(middle, req)
		if err != nil {
			t.Fatal(err)
		}
		rc := onlyRepository(t, plan)
		if rc.WorkBranch != "feature/epic-8" || !rc.RequireExistingWorkBranch || rc.BaseBranch != epicTestBranch || rc.IntegrateBranch != "" {
			t.Fatalf("scheduled=%v middle repository context = %+v", scheduled, rc)
		}
		if plan.epicParent == nil || plan.epicParent.ID != "epic" {
			t.Fatalf("middle plan epic parent = %+v", plan.epicParent)
		}
	}
	run := env.dispatch(dispatchRequest{IssueID: middle.ID})
	for _, want := range []string{"existing work branch: feature/epic-8 (", "create or update its MR targeting feature/epic-7)", "part of epic #7; its MR targets the epic branch feature/epic-7, not main"} {
		if !strings.Contains(run.Input, want) {
			t.Fatalf("middle prompt misses %q:\n%s", want, run.Input)
		}
	}
	// The leaf of the middle epic targets the middle epic's branch.
	leaf, _ := env.st.Issue("leaf")
	plan, err := env.plan(leaf, dispatchRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if rc := onlyRepository(t, plan); rc.BaseBranch != "feature/epic-8" || plan.epicParent.ID != middle.ID {
		t.Fatalf("leaf repository context = %+v", rc)
	}
}

// D3: a middle epic whose grandparent has no epic branch, or whose own branch
// is the grandparent's, is rejected instead of targeting the default branch.
func TestEpicMiddleDispatchNeedsGrandparentEpicBranch(t *testing.T) {
	env := newEpicDispatchEnv(t)
	env.put(domain.Issue{ID: "epic", Number: 7, Title: "Epic", RepositoryIDs: []string{epicTestRepo}})
	middle := env.child("middle", func(i *domain.Issue) {
		i.RepositoryBranches = map[string]string{epicTestRepo: "feature/epic-8"}
	})
	env.child("leaf", func(i *domain.Issue) { i.ParentID = middle.ID; i.Status = "done" })
	_, err := env.plan(middle, dispatchRequest{})
	wantHTTPError(t, err, http.StatusConflict, "has no epic branch")

	env.put(domain.Issue{ID: "epic", Number: 7, Title: "Epic", RepositoryIDs: []string{epicTestRepo}, RepositoryBranches: map[string]string{epicTestRepo: "feature/epic-8"}})
	_, err = env.plan(middle, dispatchRequest{})
	wantHTTPError(t, err, http.StatusBadRequest, "is the parent's epic branch")
}

// Review F2: a middle epic without an epic branch of its own (e.g. a save
// skipped it because an old branch was still on the remote) is refused, not
// run on a fresh branch from the parent's epic branch, and scheduled jobs
// skip it.
func TestEpicMiddleDispatchNeedsOwnEpicBranch(t *testing.T) {
	env := newEpicDispatchEnv(t)
	middle := env.child("middle", func(i *domain.Issue) { i.Number = 8 })
	env.child("leaf", func(i *domain.Issue) { i.ParentID = middle.ID; i.Status = "done" })
	middle, _ = env.st.Issue(middle.ID)
	for _, scheduled := range []bool{false, true} {
		req := dispatchRequest{}
		if scheduled {
			req.ScheduleJobID = "job-1"
		}
		_, err := env.plan(middle, req)
		wantHTTPError(t, err, http.StatusConflict, "Nested epic issue #8 records no epic branch of its own for repository app (parent epic branch "+epicTestBranch+")")
		if !schedule.IsEpicDispatchRefusal(err) {
			t.Fatalf("scheduled job must skip the refusal: %v", err)
		}
	}
}

// The scheduled baseline guard never aligns or blocks a repository for an epic
// child: the child runs on its parent's epic branch, not the integration branch.
func TestScheduledBaselineGuardSkipsEpicChildren(t *testing.T) {
	env := newEpicDispatchEnv(t)
	child := env.child("child-guard", func(i *domain.Issue) { i.RepositoryID = epicTestRepo })
	h := &scheduleHandlers{deps: env.d}
	blocked, err := h.guardScheduledBaseline(domain.ScheduleJob{}, []domain.Issue{child})
	if err != nil || len(blocked) != 0 {
		t.Fatalf("guard for an epic child = %+v, %v; want nothing", blocked, err)
	}
	plain := env.put(domain.Issue{ID: "plain", Title: "plain", RepositoryID: epicTestRepo, RepositoryIDs: []string{epicTestRepo}})
	blocked, err = h.guardScheduledBaseline(domain.ScheduleJob{}, []domain.Issue{child, plain})
	if err != nil || blocked[epicTestRepo].Reason == "" {
		t.Fatalf("guard for a non-epic issue = %+v, %v; want a blocker (no responsible user)", blocked, err)
	}
}

// putMiddleEpic stores middle epic #8 under epic #7 with its own epic branch
// and a leaf, so it dispatches as a middle epic.
func (env *epicDispatchEnv) putMiddleEpic() domain.Issue {
	env.t.Helper()
	middle := env.child("middle", func(i *domain.Issue) {
		i.Number = 8
		i.RepositoryBranches = map[string]string{epicTestRepo: "feature/epic-8"}
	})
	env.child("leaf", func(i *domain.Issue) { i.ParentID = middle.ID; i.Status = "done" })
	middle, _ = env.st.Issue(middle.ID)
	return middle
}

// Review F7: a middle epic whose parent was deleted keeps a branch cut from
// the former parent's epic branch; it is refused instead of targeting main.
// Once detached (saved without a parent) it dispatches into the default branch.
func TestEpicMiddleDispatchRefusedWhenParentDeleted(t *testing.T) {
	env := newEpicDispatchEnv(t)
	middle := env.putMiddleEpic()
	if err := env.st.DeleteIssue("epic"); err != nil {
		t.Fatal(err)
	}
	middle, _ = env.st.Issue(middle.ID)
	if middle.ParentID != "epic" {
		t.Skipf("issue deletion cleared the child's parent: %+v", middle)
	}
	for _, req := range []dispatchRequest{{}, {ScheduleJobID: "job-1"}} {
		_, err := env.plan(middle, req)
		wantHTTPError(t, err, http.StatusConflict, "The parent issue of #8 no longer exists, but #8 keeps the epic branch feature/epic-8 (repository app)")
		// Review F9: a scheduled job skips this refusal instead of failing.
		if !schedule.IsEpicDispatchRefusal(err) {
			t.Fatalf("orphaned middle epic refusal is not skipped by scheduled jobs: %v", err)
		}
	}
	// Review F14: a manually named epic branch is refused the same way.
	manual := middle
	manual.RepositoryBranches = map[string]string{epicTestRepo: "feature/payments"}
	manual.BaseBranch = "feature/payments"
	manual = env.put(manual)
	_, err := env.plan(manual, dispatchRequest{})
	wantHTTPError(t, err, http.StatusConflict, "keeps the epic branch feature/payments (repository app)")
	middle = env.put(middle)
	middle.ParentID = ""
	middle = env.put(middle)
	plan, err := env.plan(middle, dispatchRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if rc := onlyRepository(t, plan); rc.WorkBranch != "feature/epic-8" || rc.BaseBranch != "main" {
		t.Fatalf("detached epic repository context = %+v", rc)
	}
}

// Review F8/F11: a middle epic under a finished parent gets advice that
// matches the reparent guard: detach freely once the parent's work reached the
// default branch (its delivery MR and every ancestor's are merged), otherwise
// merge if needed and delete the epic branch before moving it. Done or closed
// without a merge, closed on the tracker, or merged under an open epic do not
// count as delivered.
func TestEpicMiddleBlockedWhenParentFinishedAdvice(t *testing.T) {
	reopen := "Reopen parent issue #7. To detach or move this epic instead, merge its epic branch into parent issue #7's epic branch if needed and delete it on the remote, then save it with the new parent and clearEpicBranches: true"
	detach := "Detach this issue from it, or move it under an open epic issue"
	for name, tc := range map[string]struct {
		mutate func(env *epicDispatchEnv, parent *domain.Issue)
		want   string
		reject string
	}{
		"cancelled": {func(_ *epicDispatchEnv, i *domain.Issue) { i.Status = "cancelled" }, reopen, detach},
		"tracker closed": {func(_ *epicDispatchEnv, i *domain.Issue) {
			i.Status = "in_progress"
			i.Source = "github"
			i.ExternalRef = &domain.ExternalRef{Source: "github", ExternalID: "41", ExternalState: "closed"}
		}, "delete it on the remote", detach},
		"done":      {func(_ *epicDispatchEnv, i *domain.Issue) { i.Status = "done" }, reopen, detach},
		"closed":    {func(_ *epicDispatchEnv, i *domain.Issue) { i.Status = "closed" }, reopen, detach},
		"delivered": {func(_ *epicDispatchEnv, i *domain.Issue) { markEpicDelivered(i, "in_review") }, detach, "Reopen"},
		// Review F16: delivered without a merged MR (still open) is not
		// delivered.
		"delivered with an open MR": {func(_ *epicDispatchEnv, i *domain.Issue) {
			i.Status, i.DeliveryState = "in_review", "merged"
			i.SetDeliveryMRs([]domain.DeliveryMR{{URL: "https://github.com/acme/web/pull/7", State: "opened"}})
		}, reopen, detach},
		"delivered without an MR": {func(_ *epicDispatchEnv, i *domain.Issue) { i.Status, i.DeliveryState = "in_review", "merged" }, reopen, detach},
		// Review F17: merged into an open grandparent epic: move under it.
		"merged under an open epic": {func(env *epicDispatchEnv, i *domain.Issue) {
			top := env.put(domain.Issue{ID: "top", ProjectID: i.ProjectID, Title: "top", Status: "in_progress", Number: 6})
			i.ParentID = top.ID
			markEpicDelivered(i, "done")
		}, "Move this issue under issue #6, the parent's parent", detach},
		"done under an open epic": {func(env *epicDispatchEnv, i *domain.Issue) {
			top := env.put(domain.Issue{ID: "top", ProjectID: i.ProjectID, Title: "top", Status: "in_progress", Number: 6})
			i.ParentID, i.Status = top.ID, "done"
		}, reopen, "Move this issue under"},
	} {
		env := newEpicDispatchEnv(t)
		middle := env.putMiddleEpic()
		parent, _ := env.st.Issue("epic")
		tc.mutate(env, &parent)
		parent = env.put(parent)
		_, err := env.plan(middle, dispatchRequest{})
		wantHTTPError(t, err, http.StatusConflict, tc.want)
		if tc.reject != "" && strings.Contains(err.Error(), tc.reject) {
			t.Fatalf("%s: advice %q must not contain %q", name, err, tc.reject)
		}
		// Review F9: a scheduled job skips this refusal instead of failing.
		if !schedule.IsEpicDispatchRefusal(err) {
			t.Fatalf("%s: refusal is not skipped by scheduled jobs: %v", name, err)
		}
	}
}

// Review F30: a legacy BaseBranch holding the repository default is not an
// epic branch in the finished-parent advice, as in the reparent guard: the
// middle epic's own value keeps no branch cut from the parent, and a
// grandparent keeping it does not hold the parent's work merged into main.
func TestEpicMiddleFinishedParentAdviceIgnoresDefaultBranch(t *testing.T) {
	detach := "Detach this issue from it, or move it under an open epic issue"
	t.Run("own legacy default branch", func(t *testing.T) {
		env := newEpicDispatchEnv(t)
		middle := env.putMiddleEpic()
		middle.RepositoryBranches, middle.BaseBranch = nil, "main"
		middle = env.put(middle)
		parent, _ := env.st.Issue("epic")
		parent.Status, parent.DeliveryState = "done", "merged"
		parent.SetDeliveryMRs([]domain.DeliveryMR{{RepositoryID: epicTestOther, URL: "https://github.com/acme/lib/pull/1", State: "merged"}})
		parent = env.put(parent)
		repository, _ := env.st.Repository(epicTestRepo)
		err := middleEpicParentFinished(env.d, middle, parent, []domain.Repository{repository})
		wantHTTPError(t, err, http.StatusConflict, detach)
	})
	t.Run("grandparent legacy default branch", func(t *testing.T) {
		env := newEpicDispatchEnv(t)
		middle := env.putMiddleEpic()
		env.put(domain.Issue{ID: "top", Title: "top", Status: "in_progress", Number: 6, RepositoryIDs: []string{epicTestRepo}, BaseBranch: "main"})
		parent, _ := env.st.Issue("epic")
		parent.ParentID, parent.Status, parent.DeliveryState = "top", "done", "merged"
		parent.SetDeliveryMRs([]domain.DeliveryMR{{RepositoryID: epicTestRepo, URL: "https://github.com/acme/app/pull/7", State: "integrated", TargetBranch: "main"}})
		env.put(parent)
		_, err := env.plan(middle, dispatchRequest{})
		wantHTTPError(t, err, http.StatusConflict, "Reopen parent issue #7")
		if strings.Contains(err.Error(), "Move this issue under issue #6") {
			t.Fatalf("advice %q treats the grandparent's default branch as its epic branch", err)
		}
	})
}

// Review F30: an epic branch the platform recorded as cut from the default
// branch holds none of the parent's work, so, as in the reparent guard, its
// repository is left out of the finished-parent delivery check: once the
// parent merged its work for the other repositories, the advice lets the
// epic move as is. A branch of unknown source keeps the reopen advice.
func TestEpicMiddleFinishedParentAdviceSkipsBranchCutFromDefault(t *testing.T) {
	detach := "Detach this issue from it, or move it under an open epic issue"
	for name, tc := range map[string]struct {
		sources map[string]domain.EpicBranchSource
		want    string
		reject  string
	}{
		"cut from default": {map[string]domain.EpicBranchSource{epicTestRepo: {Branch: "feature/epic-8"}}, detach, "Reopen"},
		"unknown source":   {nil, "Reopen parent issue #7", detach},
		"cut from parent":  {map[string]domain.EpicBranchSource{epicTestRepo: {Branch: "feature/epic-8", From: "feature/epic-7"}}, "Reopen parent issue #7", detach},
	} {
		env := newEpicDispatchEnv(t)
		middle := env.putMiddleEpic()
		middle.RepositoryIDs = []string{epicTestRepo, epicTestOther}
		middle.RepositoryBranches = map[string]string{epicTestRepo: "feature/epic-8", epicTestOther: "feature/epic-8"}
		middle.EpicBranchSources = tc.sources
		middle = env.put(middle)
		parent, _ := env.st.Issue("epic")
		parent.Status, parent.DeliveryState = "done", "merged"
		parent.SetDeliveryMRs([]domain.DeliveryMR{{RepositoryID: epicTestOther, URL: "https://github.com/acme/lib/pull/1", State: "merged"}})
		parent = env.put(parent)
		repository, _ := env.st.Repository(epicTestRepo)
		other, _ := env.st.Repository(epicTestOther)
		err := middleEpicParentFinished(env.d, middle, parent, []domain.Repository{repository, other})
		wantHTTPError(t, err, http.StatusConflict, tc.want)
		if strings.Contains(err.Error(), tc.reject) {
			t.Fatalf("%s: advice %q must not contain %q", name, err, tc.reject)
		}
	}
}

// Review-auto F1: a parent moved to another project counts as lost, like a
// deleted one: the middle epic's branch was cut from that parent's epic
// branch, so it is refused instead of targeting main.
func TestEpicMiddleDispatchRefusedWhenParentMovedToAnotherProject(t *testing.T) {
	env := newEpicDispatchEnv(t)
	middle := env.putMiddleEpic()
	parent, _ := env.st.Issue("epic")
	parent.ProjectID = "elsewhere"
	if err := env.st.PutIssue(parent); err != nil {
		t.Fatal(err)
	}
	middle, _ = env.st.Issue(middle.ID)
	_, err := env.plan(middle, dispatchRequest{})
	wantHTTPError(t, err, http.StatusConflict, "The parent issue of #8 no longer exists, but #8 keeps the epic branch feature/epic-8 (repository app)")
}

// Review-auto F2: an epic whose children were all removed still keeps the
// epic branch cut from its deleted parent's; it is refused too, while a plain
// work branch of a childless issue still dispatches.
func TestEpicOrphanWithoutChildrenDispatchRefused(t *testing.T) {
	env := newEpicDispatchEnv(t)
	middle := env.putMiddleEpic()
	leaf, _ := env.st.Issue("leaf")
	leaf.ParentID = ""
	env.put(leaf)
	if err := env.st.DeleteIssue("epic"); err != nil {
		t.Fatal(err)
	}
	middle, _ = env.st.Issue(middle.ID)
	if middle.ParentID != "epic" {
		t.Skipf("issue deletion cleared the child's parent: %+v", middle)
	}
	_, err := env.plan(middle, dispatchRequest{})
	wantHTTPError(t, err, http.StatusConflict, "keeps the epic branch feature/epic-8 (repository app)")

	// A source recorded as another epic's branch is refused whatever its name.
	manual := middle
	manual.RepositoryBranches = map[string]string{epicTestRepo: "feature/payments"}
	manual.BaseBranch = "feature/payments"
	manual.EpicBranchSources = map[string]domain.EpicBranchSource{epicTestRepo: {Branch: "feature/payments", From: epicTestBranch}}
	manual = env.put(manual)
	_, err = env.plan(manual, dispatchRequest{})
	wantHTTPError(t, err, http.StatusConflict, "keeps the epic branch feature/payments (repository app)")

	// A plain work branch of a childless issue is no epic branch.
	plain := manual
	plain.RepositoryBranches = map[string]string{epicTestRepo: "feature/plain"}
	plain.BaseBranch = "feature/plain"
	plain = env.put(plain)
	if _, err := env.plan(plain, dispatchRequest{}); err != nil {
		t.Fatalf("childless issue with a plain work branch: %v", err)
	}
}

// Review-auto F8: a middle epic branch cut from a parent epic branch that was
// recut since holds work from the old base, which the parent's delivery does
// not cover: the finished-parent advice keeps telling to reopen the parent
// instead of letting the epic move as is.
func TestEpicMiddleFinishedParentAdviceKeepsRecutBranchGuarded(t *testing.T) {
	detach := "Detach this issue from it, or move it under an open epic issue"
	for name, tc := range map[string]struct {
		from   string
		want   string
		reject string
	}{
		"cut from delivered parent": {"feature/epic-7", detach, "Reopen"},
		"cut from recut parent":     {domain.EpicBranchFromRecutParent, "Reopen parent issue #7", detach},
	} {
		env := newEpicDispatchEnv(t)
		middle := env.putMiddleEpic()
		middle.RepositoryBranches = map[string]string{epicTestRepo: "feature/epic-8"}
		middle.EpicBranchSources = map[string]domain.EpicBranchSource{epicTestRepo: {Branch: "feature/epic-8", From: tc.from}}
		middle = env.put(middle)
		parent, _ := env.st.Issue("epic")
		parent.Status, parent.DeliveryState = "done", "merged"
		parent.SetDeliveryMRs([]domain.DeliveryMR{{RepositoryID: epicTestRepo, URL: "https://github.com/acme/app/pull/1", State: "merged"}})
		parent = env.put(parent)
		repository, _ := env.st.Repository(epicTestRepo)
		err := middleEpicParentFinished(env.d, middle, parent, []domain.Repository{repository})
		wantHTTPError(t, err, http.StatusConflict, tc.want)
		if strings.Contains(err.Error(), tc.reject) {
			t.Fatalf("%s: advice %q must not contain %q", name, err, tc.reject)
		}
	}
}

// D4: the epic run prompt lists one line per non-cancelled child, ordered by
// number, with its status and delivery MRs (URL and state), or "no MR".
func TestEpicParentPromptListsChildMRs(t *testing.T) {
	env := newEpicDispatchEnv(t)
	env.child("child-merged", func(i *domain.Issue) {
		i.Number, i.Title, i.Status = 12, "Add login\nform", "done"
		i.DeliveryMRs = []domain.DeliveryMR{
			{Repository: "app", URL: "https://git.example.com/team/app/-/merge_requests/5", State: "merged"},
			{URL: "https://git.example.com/team/lib/-/merge_requests/6"},
		}
	})
	env.child("child-legacy", func(i *domain.Issue) {
		i.Number, i.Title, i.Status = 11, "Legacy MR", "done"
		i.DeliveryMRURL, i.DeliveryMRState = "https://git.example.com/team/app/-/merge_requests/4", "integrated"
	})
	env.child("child-none", func(i *domain.Issue) { i.Number, i.Title, i.Status = 13, "No MR yet", "done" })
	env.child("child-cancelled", func(i *domain.Issue) {
		i.Number, i.Title, i.Status = 14, "Dropped", "cancelled"
		i.DeliveryMRURL, i.DeliveryMRState = "https://git.example.com/team/app/-/merge_requests/9", "closed"
	})
	env.put(domain.Issue{ID: "other-parent-child", Number: 15, Title: "Elsewhere", Status: "done", RepositoryIDs: []string{epicTestRepo}})
	run := env.dispatch(dispatchRequest{IssueID: "epic"})
	want := "\n\nChild issues of this epic (each merges into the epic branch through its own LOOP; use this list to describe the epic MR):" +
		"\n- #11 Legacy MR [status: done] — MR: https://git.example.com/team/app/-/merge_requests/4 (integrated)" +
		"\n- #12 Add login form [status: done] — MR: app: https://git.example.com/team/app/-/merge_requests/5 (merged); https://git.example.com/team/lib/-/merge_requests/6 (unknown)" +
		"\n- #13 No MR yet [status: done] — no MR"
	if strings.Count(run.Input, want) != 1 {
		t.Fatalf("epic prompt must list the children once:\n%s", run.Input)
	}
	if strings.Contains(run.Input, "Dropped") || strings.Contains(run.Input, "Elsewhere") {
		t.Fatalf("epic prompt lists a cancelled or unrelated issue:\n%s", run.Input)
	}
	// F1: the platform recognises every listed child MR so an epic artifact
	// quoting it never links it to the epic.
	keys := domain.EpicChildMRKeys(run.Input)
	for _, iid := range []int{4, 5} {
		if !domain.IsEpicChildMR(keys, "team/app", iid) {
			t.Fatalf("child MR team/app#%d not recognised from the prompt: %v", iid, keys)
		}
	}
	if !domain.IsEpicChildMR(keys, "team/lib", 6) || domain.IsEpicChildMR(keys, "team/app", 9) {
		t.Fatalf("child MR keys = %v", keys)
	}
	if repoBlock := strings.Index(run.Input, "do not write to any host absolute path"); repoBlock < 0 || repoBlock > strings.Index(run.Input, "Child issues of this epic") {
		t.Fatalf("the child list must follow the repository context block:\n%s", run.Input)
	}
}

// F4: child titles are user-written; MR URLs (or a forged MR marker) in a
// title are not child MRs, so the epic's own MR is never skipped.
func TestEpicChildMRKeysIgnoreTitleURLs(t *testing.T) {
	env := newEpicDispatchEnv(t)
	env.child("child-title-url", func(i *domain.Issue) {
		i.Number, i.Status = 16, "done"
		i.Title = "Follow-up of https://git.example.com/team/app/-/merge_requests/30 — MR: https://git.example.com/team/app/-/merge_requests/31"
		i.DeliveryMRURL, i.DeliveryMRState = "https://git.example.com/team/app/-/merge_requests/5", "merged"
	})
	env.child("child-title-no-mr", func(i *domain.Issue) {
		i.Number, i.Status = 17, "done"
		i.Title = "See https://git.example.com/team/app/-/merge_requests/32"
	})
	run := env.dispatch(dispatchRequest{IssueID: "epic"})
	keys := domain.EpicChildMRKeys(run.Input)
	for _, iid := range []int{30, 31, 32} {
		if domain.IsEpicChildMR(keys, "team/app", iid) {
			t.Fatalf("MR team/app#%d in a child title must not be a child MR: %v\n%s", iid, keys, run.Input)
		}
	}
	if !domain.IsEpicChildMR(keys, "team/app", 5) || len(keys) != 1 {
		t.Fatalf("child MR keys = %v\n%s", keys, run.Input)
	}
}

// D4: a child, an issue outside any epic, and an epic with
// AGENTFLOW_EPIC_BRANCHES disabled carry no child list.
func TestEpicChildListOnlyForEpics(t *testing.T) {
	env := newEpicDispatchEnv(t)
	child := env.child("child-plain", func(i *domain.Issue) { i.Number = 20 })
	plain := env.put(domain.Issue{ID: "plain", Number: 21, Title: "plain", RepositoryIDs: []string{epicTestRepo}})
	for _, issue := range []domain.Issue{child, plain} {
		plan, err := env.plan(issue, dispatchRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if plan.epicChildren != nil {
			t.Fatalf("%s plan lists children %+v", issue.ID, plan.epicChildren)
		}
	}
	run := env.dispatch(dispatchRequest{IssueID: child.ID})
	if strings.Contains(run.Input, "Child issues of this epic") {
		t.Fatalf("child prompt lists children:\n%s", run.Input)
	}
	epic, _ := env.st.Issue("epic")
	if got := epicChildren(env.d, epic); len(got) != 1 || got[0].ID != child.ID {
		t.Fatalf("epicChildren = %+v", got)
	}
	env.d.epicBranchesEnabled = false
	if got := epicChildren(env.d, epic); got != nil {
		t.Fatalf("epicChildren with epic branches disabled = %+v", got)
	}
}

// D4: a middle epic lists its own children only.
func TestEpicMiddleListsOwnChildren(t *testing.T) {
	env := newEpicDispatchEnv(t)
	middle := env.child("middle", func(i *domain.Issue) { i.Number = 30 })
	env.put(domain.Issue{ID: "grandchild", Number: 31, Title: "Grandchild", ParentID: middle.ID, RepositoryIDs: []string{epicTestRepo}})
	got := epicChildren(env.d, middle)
	if len(got) != 1 || got[0].ID != "grandchild" {
		t.Fatalf("middle epic children = %+v", got)
	}
}

func TestEpicChildrenSection(t *testing.T) {
	many := make([]domain.Issue, maxEpicChildrenListed+3)
	for i := range many {
		many[i] = domain.Issue{Number: i + 1, Title: "t"}
	}
	long := strings.Repeat("é", maxEpicChildTitleRunes+10)
	for _, tc := range []struct {
		name     string
		children []domain.Issue
		want     []string
		absent   []string
	}{
		{name: "empty", children: nil},
		{name: "blank status and state", children: []domain.Issue{{Number: 1, Title: "  a\t b\r\n c ", DeliveryMRs: []domain.DeliveryMR{{URL: " https://x/pull/1 "}, {URL: "  "}}}},
			want: []string{"\n- #1 a b c [status: unknown] — MR: https://x/pull/1 (unknown)"}, absent: []string{"(unknown); "}},
		{name: "only blank MR urls", children: []domain.Issue{{Number: 2, Title: "b", Status: "todo", DeliveryMRs: []domain.DeliveryMR{{URL: " ", State: "opened"}}}},
			want: []string{"\n- #2 b [status: todo] — no MR"}},
		{name: "long title cut", children: []domain.Issue{{Number: 3, Title: long}},
			want: []string{"#3 " + strings.Repeat("é", maxEpicChildTitleRunes) + "… [status"}},
		{name: "capped", children: many,
			want:   []string{"\n- #50 t ", "\n- ... and 3 more child issues"},
			absent: []string{"#51 "}},
	} {
		got := epicChildrenSection(tc.children)
		if len(tc.children) == 0 {
			if got != "" {
				t.Fatalf("%s: section = %q, want empty", tc.name, got)
			}
			continue
		}
		if strings.Count(got, "\n- ") > maxEpicChildrenListed+1 {
			t.Fatalf("%s: too many lines:\n%s", tc.name, got)
		}
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Fatalf("%s: section misses %q:\n%s", tc.name, want, got)
			}
		}
		for _, absent := range tc.absent {
			if strings.Contains(got, absent) {
				t.Fatalf("%s: section contains %q:\n%s", tc.name, absent, got)
			}
		}
	}
}

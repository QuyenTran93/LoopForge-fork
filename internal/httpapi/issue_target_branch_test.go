package httpapi

import (
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
	"agentflow/internal/schedule"
	"agentflow/internal/tracker"
)

func newIssueTargetBranchHandler(t *testing.T) (*repo.Store, http.Handler, []string) {
	t.Helper()
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	ids := putIssueBranchRepositories(t, st)
	return st, New(st, engine.New(st, runtime.NewManager(t.TempDir())), tracker.NewService(), "", ""), ids
}

func requestError(t *testing.T, h http.Handler, method string, body map[string]any, want string) {
	t.Helper()
	got := requestJSON[map[string]string](t, h, method, "/api/issues", body, http.StatusBadRequest)
	if !strings.Contains(got["error"], want) {
		t.Fatalf("error = %q, want it to contain %q", got["error"], want)
	}
}

// AC3/AC8: targets are stored per bound repository, kept by edits that omit
// them, pruned with their repository, and cleared by an empty map.
func TestIssueTargetBranchesCreateEditAndClear(t *testing.T) {
	st, h, ids := newIssueTargetBranchHandler(t)
	created := requestJSON[domain.Issue](t, h, http.MethodPost, "/api/issues", map[string]any{
		"projectId": "platform", "title": "target", "repositoryIds": ids[:2],
		"repositoryBranches": map[string]string{ids[1]: "feature/web"},
		"targetBranches":     map[string]string{ids[0]: " release/1.2 ", ids[1]: ""},
	}, http.StatusOK)
	want := map[string]string{ids[0]: "release/1.2"}
	if !maps.Equal(created.TargetBranches, want) || !maps.Equal(created.RepositoryBranches, map[string]string{ids[1]: "feature/web"}) {
		t.Fatalf("targets not normalized separately from work branches: %+v", created)
	}
	edited := requestJSON[domain.Issue](t, h, http.MethodPut, "/api/issues", map[string]any{"id": created.ID, "title": "target v2"}, http.StatusOK)
	if !maps.Equal(edited.TargetBranches, want) {
		t.Fatalf("an edit omitting targetBranches must keep them: %+v", edited.TargetBranches)
	}
	changed := requestJSON[domain.Issue](t, h, http.MethodPut, "/api/issues", map[string]any{
		"id": created.ID, "targetBranches": map[string]string{ids[0]: "release/1.3", ids[1]: "develop"},
	}, http.StatusOK)
	if !maps.Equal(changed.TargetBranches, map[string]string{ids[0]: "release/1.3", ids[1]: "develop"}) {
		t.Fatalf("targets not replaced: %+v", changed.TargetBranches)
	}
	last := changed.Operations[len(changed.Operations)-1].Detail
	if !strings.Contains(last, "MR 目标分支（"+ids[0]+"） release/1.2 → release/1.3") || !strings.Contains(last, "MR 目标分支（"+ids[1]+"） 仓库默认分支 → develop") {
		t.Fatalf("target changes not audited: %q", last)
	}
	reduced := requestJSON[domain.Issue](t, h, http.MethodPut, "/api/issues", map[string]any{
		"id": created.ID, "repositoryIds": ids[:1], "repositoryId": ids[0],
	}, http.StatusOK)
	if !maps.Equal(reduced.TargetBranches, map[string]string{ids[0]: "release/1.3"}) {
		t.Fatalf("an unbound repository must lose its target: %+v", reduced.TargetBranches)
	}
	cleared := requestJSON[domain.Issue](t, h, http.MethodPut, "/api/issues", map[string]any{
		"id": created.ID, "targetBranches": map[string]string{},
	}, http.StatusOK)
	if len(cleared.TargetBranches) != 0 {
		t.Fatalf("an empty map must clear the targets: %+v", cleared.TargetBranches)
	}
	stored, _ := st.Issue(created.ID)
	if len(stored.TargetBranches) != 0 {
		t.Fatalf("stored targets after clear: %+v", stored.TargetBranches)
	}
}

// AC5/AC6: invalid names, unbound repositories and a target equal to the
// existing work branch are refused with 400.
func TestIssueTargetBranchesValidation(t *testing.T) {
	_, h, ids := newIssueTargetBranchHandler(t)
	base := func(extra map[string]any) map[string]any {
		body := map[string]any{"projectId": "platform", "title": "target", "repositoryIds": ids[:2]}
		maps.Copy(body, extra)
		return body
	}
	for _, branch := range []string{"bad..name", "-x", "a b:c", "HEAD", "release^"} {
		requestError(t, h, http.MethodPost, base(map[string]any{"targetBranches": map[string]string{ids[0]: branch}}), "the MR target branch name")
	}
	requestError(t, h, http.MethodPost, base(map[string]any{"targetBranches": map[string]string{ids[2]: "release/1.2"}}), "not bound to this issue")
	requestError(t, h, http.MethodPost, base(map[string]any{"targetBranches": map[string]string{"repo-of-nobody": "release/1.2"}}), "not bound to this issue")
	requestError(t, h, http.MethodPost, base(map[string]any{
		"repositoryBranches": map[string]string{ids[0]: "feature/same"},
		"targetBranches":     map[string]string{ids[0]: "feature/same"},
	}), "is the same as the existing work branch")
	// Single-repository legacy baseBranch is the work branch too.
	requestError(t, h, http.MethodPost, map[string]any{
		"projectId": "platform", "title": "legacy", "repositoryIds": ids[:1], "baseBranch": "feature/same",
		"targetBranches": map[string]string{ids[0]: "feature/same"},
	}, "is the same as the existing work branch")
	// An edit that only changes the work branch onto the stored target is refused too.
	created := requestJSON[domain.Issue](t, h, http.MethodPost, "/api/issues", base(map[string]any{"targetBranches": map[string]string{ids[0]: "release/1.2"}}), http.StatusOK)
	requestError(t, h, http.MethodPut, map[string]any{"id": created.ID, "repositoryBranches": map[string]string{ids[0]: "release/1.2"}}, "is the same as the existing work branch")
}

func epicTargetSave(t *testing.T, h http.Handler, body map[string]any, status int) epicIssueResponse {
	t.Helper()
	return requestJSON[epicIssueResponse](t, h, http.MethodPut, "/api/issues", body, status)
}

// AC7: with epic branches enabled, a child accepts only its parent's epic
// branch (not stored), and reparenting drops a selected target with a warning.
func TestIssueTargetBranchesEpicChild(t *testing.T) {
	st, h, _ := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, map[string]string{"epic-api": "feature/epic-1"})
	got := requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{
		"id": "epic-child", "repositoryIds": []string{"epic-api"}, "targetBranches": map[string]string{"epic-api": "release/1.2"},
	}, http.StatusBadRequest)
	if !strings.Contains(got["error"], "child of epic") || !strings.Contains(got["error"], "feature/epic-1") || !strings.Contains(got["error"], "release/1.2") {
		t.Fatalf("child target error = %q", got["error"])
	}
	same := epicTargetSave(t, h, map[string]any{
		"id": "epic-child", "repositoryIds": []string{"epic-api"}, "targetBranches": map[string]string{"epic-api": "feature/epic-1"},
	}, http.StatusOK)
	if len(same.TargetBranches) != 0 || len(same.Warnings) != 0 {
		t.Fatalf("the epic branch itself is accepted and not stored: %+v", same)
	}

	// A standalone issue with a target that is moved under the epic.
	standalone := domain.Issue{ID: "standalone", ProjectID: "platform", Title: "standalone", Status: "backlog", Priority: "medium", Kind: "requirement", Source: "local",
		RepositoryIDs: []string{"epic-api"}, RepositoryID: "epic-api", TargetBranches: map[string]string{"epic-api": "release/1.2"}}
	if err := st.PutIssue(standalone); err != nil {
		t.Fatal(err)
	}
	moved := epicTargetSave(t, h, map[string]any{"id": "standalone", "parentId": parent.ID}, http.StatusOK)
	if len(moved.TargetBranches) != 0 {
		t.Fatalf("reparented issue keeps its target: %+v", moved.TargetBranches)
	}
	if len(moved.Warnings) != 1 || !strings.Contains(moved.Warnings[0], "no longer applies") || !strings.Contains(moved.Warnings[0], "api: release/1.2") {
		t.Fatalf("reparent warnings = %+v", moved.Warnings)
	}
	stored, _ := st.Issue("standalone")
	if len(stored.TargetBranches) != 0 || stored.ParentID != parent.ID {
		t.Fatalf("stored reparented issue = %+v", stored)
	}
}

// With epic branches disabled, a child of a parent chooses its target freely.
func TestIssueTargetBranchesChildWithoutEpicFeature(t *testing.T) {
	st, h, _, d := newEpicBranchTestHandlerDeps(t)
	d.epicBranchesEnabled = false
	putEpicFixture(t, st, []string{"epic-api"}, map[string]string{"epic-api": "feature/epic-1"})
	saved := epicTargetSave(t, h, map[string]any{
		"id": "epic-child", "repositoryIds": []string{"epic-api"}, "targetBranches": map[string]string{"epic-api": "release/1.2"},
	}, http.StatusOK)
	if !maps.Equal(saved.TargetBranches, map[string]string{"epic-api": "release/1.2"}) || len(saved.Warnings) != 0 {
		t.Fatalf("child without epic feature: %+v", saved)
	}
}

func targetDispatchEnv(t *testing.T) *epicDispatchEnv {
	t.Helper()
	return newEpicDispatchEnv(t)
}

// AC1: without a target, dispatch is unchanged (TestNonEpicDispatchUnchanged
// covers manual and scheduled); AC2: a target is the base and MR target,
// manual or scheduled, with no integration flow.
func TestIssueTargetBranchDispatch(t *testing.T) {
	env := targetDispatchEnv(t)
	issue := env.put(domain.Issue{ID: "targeted", Title: "targeted", RepositoryIDs: []string{epicTestRepo}, TargetBranches: map[string]string{epicTestRepo: "release/1.2"}})
	for _, req := range []dispatchRequest{{}, {ScheduleJobID: "job-1"}} {
		plan, err := env.plan(issue, req)
		if err != nil {
			t.Fatal(err)
		}
		rc := onlyRepository(t, plan)
		if rc.BaseBranch != "release/1.2" || rc.IntegrateBranch != "" || rc.DefaultBranch != "main" || rc.RequireExistingWorkBranch {
			t.Fatalf("scheduled=%q repository context = %+v", req.ScheduleJobID, rc)
		}
	}
	// A continued work branch keeps the target as MR target.
	continued := env.put(domain.Issue{ID: "continued", Title: "continued", RepositoryIDs: []string{epicTestRepo},
		RepositoryBranches: map[string]string{epicTestRepo: "feature/mine"}, TargetBranches: map[string]string{epicTestRepo: "release/1.2"}})
	plan, err := env.plan(continued, dispatchRequest{ScheduleJobID: "job-1"})
	if err != nil {
		t.Fatal(err)
	}
	if rc := onlyRepository(t, plan); rc.BaseBranch != "release/1.2" || rc.WorkBranch != "feature/mine" || !rc.RequireExistingWorkBranch || rc.IntegrateBranch != "" {
		t.Fatalf("continued repository context = %+v", rc)
	}
	// A stored target equal to the work branch (written around the API) is refused.
	broken := env.put(domain.Issue{ID: "broken", Title: "broken", RepositoryIDs: []string{epicTestRepo},
		RepositoryBranches: map[string]string{epicTestRepo: "release/1.2"}, TargetBranches: map[string]string{epicTestRepo: "release/1.2"}})
	_, err = env.plan(broken, dispatchRequest{})
	wantHTTPError(t, err, http.StatusBadRequest, "is the issue's MR target branch")
}

// AC3: each repository uses its own target; an unlisted one keeps the default
// (or, scheduled, its integration branch).
func TestIssueTargetBranchDispatchMultiRepository(t *testing.T) {
	env := targetDispatchEnv(t)
	issue := env.put(domain.Issue{ID: "multi", Title: "multi", RepositoryIDs: []string{epicTestRepo, epicTestOther}, TargetBranches: map[string]string{epicTestOther: "release/lib"}})
	plan, err := env.plan(issue, dispatchRequest{ScheduleJobID: "job-1"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][2]string{}
	for _, rc := range plan.repositories {
		got[rc.RepositoryID] = [2]string{rc.BaseBranch, rc.IntegrateBranch}
	}
	want := map[string][2]string{epicTestRepo: {"agentflow/integration", "agentflow/integration"}, epicTestOther: {"release/lib", ""}}
	if !maps.Equal(got, want) {
		t.Fatalf("multi repository contexts = %+v, want %+v", got, want)
	}
	plan, err = env.plan(issue, dispatchRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, rc := range plan.repositories {
		wantBase := map[string]string{epicTestRepo: "main", epicTestOther: "release/lib"}[rc.RepositoryID]
		if rc.BaseBranch != wantBase || rc.IntegrateBranch != "" {
			t.Fatalf("manual multi repository context = %+v", rc)
		}
	}
}

// AC2/AC7: the prompt names the target as MR target; a child of an epic
// ignores any stored target and keeps the epic branch.
func TestIssueTargetBranchDispatchPrompt(t *testing.T) {
	env := targetDispatchEnv(t)
	env.put(domain.Issue{ID: "prompt", Title: "prompt", RepositoryIDs: []string{epicTestRepo}, TargetBranches: map[string]string{epicTestRepo: "release/1.2"}})
	run := env.dispatch(dispatchRequest{IssueID: "prompt", ScheduleJobID: "job-1"})
	for _, want := range []string{
		"base branch: release/1.2",
		"merge request target branch: release/1.2",
		"MR target branch selected on this issue: release/1.2; the work branch starts from origin/release/1.2 and its MR targets release/1.2, not the repository default branch main",
	} {
		if strings.Count(run.Input, want) != 1 {
			t.Fatalf("prompt must contain %q once:\n%s", want, run.Input)
		}
	}
	if strings.Contains(run.Input, "scheduled integration branch") || strings.Contains(run.Input, "agentflow/integration") {
		t.Fatalf("prompt carries the integration block:\n%s", run.Input)
	}
	if run.Repository.BaseBranch != "release/1.2" || run.Repository.IntegrateBranch != "" {
		t.Fatalf("run repository = %+v", run.Repository)
	}

	child := env.child("child-target", func(i *domain.Issue) { i.TargetBranches = map[string]string{epicTestRepo: "release/1.2"} })
	plan, err := env.plan(child, dispatchRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if rc := onlyRepository(t, plan); rc.BaseBranch != epicTestBranch {
		t.Fatalf("epic child must target the epic branch: %+v", rc)
	}
}

// A scheduled baseline never blocks or aligns a repository the issue selected
// a target for.
func TestScheduledBaselineSkipsIssueTargetBranch(t *testing.T) {
	env := targetDispatchEnv(t)
	targeted := env.put(domain.Issue{ID: "targeted-guard", Title: "t", RepositoryID: epicTestRepo, RepositoryIDs: []string{epicTestRepo}, TargetBranches: map[string]string{epicTestRepo: "release/1.2"}})
	h := &scheduleHandlers{deps: env.d}
	blocked, err := h.guardScheduledBaseline(domain.ScheduleJob{}, []domain.Issue{targeted})
	if err != nil || len(blocked) != 0 {
		t.Fatalf("guard for a targeted issue = %+v, %v; want nothing", blocked, err)
	}
}

// Review-auto F2: a top-level epic that selected an MR target branch opens its
// MR into that branch, so its epic branch is cut from it, not from the
// repository default branch.
func TestEpicBranchCutFromEpicTargetBranch(t *testing.T) {
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
	want := fmt.Sprintf("feature/epic-%d", parent.Number)
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic v2", "targetBranches": map[string]string{"epic-api": "release/1.2"}}, http.StatusOK)
	if len(stub.created) != 1 || stub.created[0] != (epicBranchCall{"epic-api", want, "release/1.2"}) {
		t.Fatalf("epic branch must be cut from the epic's MR target branch: %+v", stub.created)
	}
	stored, _ := st.Issue(parent.ID)
	if stored.TargetBranchForRepository("epic-api") != "release/1.2" || stored.WorkBranchForRepository("epic-api") != want {
		t.Fatalf("stored epic = %+v", stored)
	}
}

// Review-auto F7: an epic branch cut from the epic's MR target branch records
// that branch as its source, not "" (the default branch): moving the epic
// under another epic would merge the target branch's work into that epic's
// branch, so it is refused like a branch cut from a former parent, and an
// existing remote branch without a recorded source is not taken as its own.
func TestEpicBranchCutFromTargetBranchRecordsSource(t *testing.T) {
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
	branch := fmt.Sprintf("feature/epic-%d", parent.Number)
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic", "targetBranches": map[string]string{"epic-api": "release/1.2"}}, http.StatusOK)
	if len(stub.created) != 1 || stub.created[0] != (epicBranchCall{"epic-api", branch, "release/1.2"}) {
		t.Fatalf("epic branch must be cut from the epic's MR target branch: %+v", stub.created)
	}
	stored, _ := st.Issue(parent.ID)
	if from, known := stored.EpicBranchSourceFor("epic-api", branch); !known || from != "release/1.2" {
		t.Fatalf("epic branch source = %q (known %v), want release/1.2: %+v", from, known, stored.EpicBranchSources)
	}
	other := domain.Issue{ID: "epic-other", Title: "other", ProjectID: "platform", Status: "backlog", Priority: "medium", Kind: "requirement", Source: "local", RepositoryIDs: []string{"epic-api"}, RepositoryID: "epic-api", RepositoryBranches: map[string]string{"epic-api": "feature/epic-other"}}
	if err := st.PutIssue(other); err != nil {
		t.Fatal(err)
	}
	got := requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": parent.ID, "title": "epic", "parentId": other.ID}, http.StatusConflict)
	if !strings.Contains(got["error"], "cut from release/1.2") {
		t.Fatalf("move error = %q, want it to name the target branch source", got["error"])
	}
	if stored, _ := st.Issue(parent.ID); stored.ParentID != "" {
		t.Fatalf("refused move was stored: %+v", stored)
	}

	// An epic branch selecting the default branch as its target still counts
	// as cut from the default branch and moves freely.
	st2, h2, _ := newEpicBranchTestHandler(t)
	parent2 := putEpicFixture(t, st2, []string{"epic-api"}, nil)
	branch2 := fmt.Sprintf("feature/epic-%d", parent2.Number)
	saveEpicIssue(t, h2, map[string]any{"id": parent2.ID, "title": "epic", "targetBranches": map[string]string{"epic-api": "main"}}, http.StatusOK)
	if stored, _ := st2.Issue(parent2.ID); func() bool {
		from, known := stored.EpicBranchSourceFor("epic-api", branch2)
		return !known || from != ""
	}() {
		t.Fatalf("default-branch target must record the default branch source: %+v", stored.EpicBranchSources)
	}

	// A branch found on the remote with no recorded source may have been cut
	// from the default branch: it is not recorded as cut from the target.
	target := epicBranchTarget{repository: domain.Repository{ID: "epic-api", DefaultBranch: "main"}, branch: branch, targetBase: "release/1.2"}
	if target.existingBranchUsable() {
		t.Fatal("an unrecorded remote branch must not count as cut from the selected target branch")
	}
	target.recordedFrom, target.recordedFromKnown = "release/1.2", true
	if !target.existingBranchUsable() {
		t.Fatal("a branch recorded as cut from the selected target branch must be reused")
	}
}

// Review-auto F3: a client that sends the stored target back unchanged while
// attaching the issue to an epic is not choosing a new target: the save goes
// through, the target is cleared and the response warns about it.
func TestIssueTargetBranchesEpicChildUnchangedStoredTarget(t *testing.T) {
	st, h, _ := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, map[string]string{"epic-api": "feature/epic-1"})
	standalone := domain.Issue{ID: "standalone", ProjectID: "platform", Title: "standalone", Status: "backlog", Priority: "medium", Kind: "requirement", Source: "local",
		RepositoryIDs: []string{"epic-api"}, RepositoryID: "epic-api", TargetBranches: map[string]string{"epic-api": "release/1.2"}}
	if err := st.PutIssue(standalone); err != nil {
		t.Fatal(err)
	}
	moved := epicTargetSave(t, h, map[string]any{
		"id": "standalone", "parentId": parent.ID, "repositoryIds": []string{"epic-api"},
		"targetBranches": map[string]string{"epic-api": "release/1.2"},
	}, http.StatusOK)
	if len(moved.TargetBranches) != 0 || len(moved.Warnings) != 1 || !strings.Contains(moved.Warnings[0], "no longer applies") {
		t.Fatalf("unchanged stored target on reparent = %+v", moved)
	}
	// Once a child, any target other than the epic branch is refused again.
	requestError(t, h, http.MethodPut, map[string]any{"id": "standalone", "targetBranches": map[string]string{"epic-api": "release/1.2"}}, "child of epic")
}

// Review-auto F5: a continued work branch is not cut from the target again;
// the prompt says the run continues it and its MR targets the target.
func TestIssueTargetBranchDispatchPromptContinuedWorkBranch(t *testing.T) {
	env := targetDispatchEnv(t)
	env.put(domain.Issue{ID: "continued-prompt", Title: "continued", RepositoryIDs: []string{epicTestRepo},
		RepositoryBranches: map[string]string{epicTestRepo: "feature/mine"}, TargetBranches: map[string]string{epicTestRepo: "release/1.2"}})
	run := env.dispatch(dispatchRequest{IssueID: "continued-prompt"})
	want := "MR target branch selected on this issue: release/1.2; the run continues the existing work branch feature/mine and its MR targets release/1.2, not the repository default branch main"
	if strings.Count(run.Input, want) != 1 || strings.Contains(run.Input, "starts from origin/release/1.2") {
		t.Fatalf("prompt for a continued work branch:\n%s", run.Input)
	}
}

// Review-auto F2: once a top-level epic keeps an epic branch, changing its MR
// target branch is refused with 409 (the branch was cut from its recorded
// source and is not cut again); keeping the target, or setting one equal to
// the recorded source, still saves.
func TestEpicTargetBranchChangeRefusedWhileEpicBranchKept(t *testing.T) {
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
	branch := fmt.Sprintf("feature/epic-%d", parent.Number)
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic", "targetBranches": map[string]string{"epic-api": "release/1.2"}}, http.StatusOK)
	if len(stub.created) != 1 {
		t.Fatalf("epic branch not created: %+v", stub.created)
	}

	for _, targets := range []map[string]string{{"epic-api": "release/2.0"}, {}, {"epic-api": "main"}} {
		got := requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": parent.ID, "title": "epic", "targetBranches": targets}, http.StatusConflict)
		if !strings.Contains(got["error"], branch) || !strings.Contains(got["error"], "cut from release/1.2") {
			t.Fatalf("target change %v error = %q", targets, got["error"])
		}
		if stored, _ := st.Issue(parent.ID); stored.TargetBranchForRepository("epic-api") != "release/1.2" {
			t.Fatalf("refused target change %v was stored: %+v", targets, stored.TargetBranches)
		}
	}
	// Unchanged or omitted targets still save.
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic v2", "targetBranches": map[string]string{"epic-api": "release/1.2"}}, http.StatusOK)
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic v3"}, http.StatusOK)

	// An epic branch cut from the default branch: selecting the default branch
	// as target matches its source and saves; another target is refused.
	st2, h2, _ := newEpicBranchTestHandler(t)
	parent2 := putEpicFixture(t, st2, []string{"epic-api"}, nil)
	saveEpicIssue(t, h2, map[string]any{"id": parent2.ID, "title": "epic"}, http.StatusOK)
	saveEpicIssue(t, h2, map[string]any{"id": parent2.ID, "title": "epic", "targetBranches": map[string]string{"epic-api": "main"}}, http.StatusOK)
	got := requestJSON[map[string]string](t, h2, http.MethodPut, "/api/issues", map[string]any{"id": parent2.ID, "title": "epic", "targetBranches": map[string]string{"epic-api": "release/1.2"}}, http.StatusConflict)
	if !strings.Contains(got["error"], "cut from the default branch main") {
		t.Fatalf("default-branch epic target change error = %q", got["error"])
	}

	// Deleting the epic branch on the remote and clearing it lets the target
	// change through: a new epic branch is cut from the new target.
	stub.mu.Lock()
	delete(stub.existing, "epic-api/"+branch)
	stub.mu.Unlock()
	stub.reset()
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic", "repositoryBranches": map[string]string{"epic-api": ""}, "clearEpicBranches": true, "targetBranches": map[string]string{"epic-api": "release/2.0"}}, http.StatusOK)
	if len(stub.created) != 1 || stub.created[0] != (epicBranchCall{"epic-api", branch, "release/2.0"}) {
		t.Fatalf("epic branch must be cut again from the new target: %+v", stub.created)
	}
	if stored, _ := st.Issue(parent.ID); stored.TargetBranchForRepository("epic-api") != "release/2.0" || stored.WorkBranchForRepository("epic-api") != branch {
		t.Fatalf("target change with clearEpicBranches not stored: %+v", stored)
	}
}

// Review-auto F4: a scheduled job recognises the target/work-branch dispatch
// refusal, so it skips and reports that issue instead of failing the job.
func TestIssueTargetBranchWorkConflictIsScheduledSkip(t *testing.T) {
	err := issueTargetBranchWorkConflict(domain.Repository{ID: "api", Name: "api"}, "release/1.2", "release/1.2")
	if err == nil || !schedule.IsTargetBranchDispatchRefusal(err) {
		t.Fatalf("conflict refusal %v is not recognised by the scheduler", err)
	}
	if issueTargetBranchWorkConflict(domain.Repository{ID: "api"}, "feature/x", "release/1.2") != nil {
		t.Fatal("a different work branch must not conflict")
	}
}

// Review-auto F10/F11: the epic target-change 409 carries a code the web form
// handles, and the recovery it documents works: clearEpicBranches: true with
// the new target alone (no repositoryBranches) is refused while the old epic
// branch exists on the remote, then clears it and cuts a new one from the new
// target. Nested epics cut from the old epic branch are named in a warning and
// their recorded sources are marked as cut from a recut parent branch.
func TestEpicTargetBranchChangeClearRecutsAndMarksNestedEpics(t *testing.T) {
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
	branch := fmt.Sprintf("feature/epic-%d", parent.Number)
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic", "targetBranches": map[string]string{"epic-api": "release/1.2"}}, http.StatusOK)
	if len(stub.created) != 1 || stub.created[0] != (epicBranchCall{"epic-api", branch, "release/1.2"}) {
		t.Fatalf("epic branch not cut from the target: %+v", stub.created)
	}
	// A nested epic (with its own child) cut from the epic branch.
	nested := domain.Issue{ID: "epic-nested", Title: "nested", ProjectID: "platform", Status: "backlog", Priority: "medium", Kind: "requirement", Source: "local", ParentID: parent.ID,
		RepositoryIDs: []string{"epic-api"}, RepositoryID: "epic-api", RepositoryBranches: map[string]string{"epic-api": "feature/epic-nested"},
		EpicBranchSources: map[string]domain.EpicBranchSource{"epic-api": {Branch: "feature/epic-nested", From: branch}}}
	if err := st.PutIssue(nested); err != nil {
		t.Fatal(err)
	}
	if err := st.PutIssue(domain.Issue{ID: "epic-nested-leaf", Title: "leaf", ProjectID: "platform", Status: "backlog", Priority: "medium", Kind: "requirement", Source: "local", ParentID: nested.ID}); err != nil {
		t.Fatal(err)
	}
	nested, _ = st.Issue(nested.ID)

	change := map[string]any{"id": parent.ID, "title": "epic", "targetBranches": map[string]string{"epic-api": "release/2.0"}}
	out := requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", change, http.StatusConflict)
	if out["code"] != epicTargetChangeRefusedCode || !strings.Contains(out["error"], "clearEpicBranches: true") {
		t.Fatalf("target change 409 = %+v", out)
	}

	// The documented resend, without repositoryBranches: refused while the
	// old branch still exists on the remote, and nothing is stored.
	change["clearEpicBranches"] = true
	out = requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", change, http.StatusConflict)
	if !strings.Contains(out["error"], "cannot clear the epic branch "+branch) {
		t.Fatalf("clear while the branch exists = %+v", out)
	}
	if stored, _ := st.Issue(parent.ID); stored.TargetBranchForRepository("epic-api") != "release/1.2" || stored.WorkBranchForRepository("epic-api") != branch {
		t.Fatalf("refused clear was stored: %+v", stored)
	}
	// Review-auto F15: sending the branch blank is refused the same way.
	blank := maps.Clone(change)
	blank["repositoryBranches"] = map[string]string{"epic-api": ""}
	out = requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", blank, http.StatusConflict)
	if !strings.Contains(out["error"], "cannot clear the epic branch "+branch) {
		t.Fatalf("blank clear while the branch exists = %+v", out)
	}
	if stored, _ := st.Issue(parent.ID); stored.TargetBranchForRepository("epic-api") != "release/1.2" || stored.WorkBranchForRepository("epic-api") != branch {
		t.Fatalf("refused blank clear was stored: %+v", stored)
	}

	// Once deleted on the remote, the same resend recuts the branch from the
	// new target.
	stub.mu.Lock()
	delete(stub.existing, "epic-api/"+branch)
	stub.mu.Unlock()
	stub.reset()
	got := saveEpicIssue(t, h, change, http.StatusOK)
	if len(stub.created) != 1 || stub.created[0] != (epicBranchCall{"epic-api", branch, "release/2.0"}) {
		t.Fatalf("epic branch must be recut from the new target: %+v", stub.created)
	}
	stored, _ := st.Issue(parent.ID)
	if stored.TargetBranchForRepository("epic-api") != "release/2.0" || stored.WorkBranchForRepository("epic-api") != branch {
		t.Fatalf("target change with clearEpicBranches not stored: %+v", stored)
	}
	if from, known := stored.EpicBranchSourceFor("epic-api", branch); !known || from != "release/2.0" {
		t.Fatalf("recut epic branch source = %q (known %v)", from, known)
	}
	want := fmt.Sprintf("Nested epics below issue #%d still record epic branches cut from its old epic branch %s, which this save replaces: #%d (feature/epic-nested)", parent.Number, branch, nested.Number)
	if !strings.Contains(strings.Join(got.Warnings, "\n"), want) {
		t.Fatalf("nested epic warning = %v; want %q", got.Warnings, want)
	}
	if after, _ := st.Issue(nested.ID); after.EpicBranchSources["epic-api"].From != domain.EpicBranchFromRecutParent {
		t.Fatalf("nested epic source not marked recut: %+v", after.EpicBranchSources)
	}
}

// Review-auto F14: a top-level epic branch planned from one MR target is not
// recorded (or pushed) once another save changed that target meanwhile; the
// default branch and an empty selection are the same base.
func TestEpicBranchBaseChangedOnTargetChange(t *testing.T) {
	h := issuesHandlers{deps: &deps{epicBranchesEnabled: true}}
	repository := domain.Repository{ID: "web", Name: "web", DefaultBranch: "main"}
	target := epicBranchTarget{repository: repository, branch: "feature/epic-3", targetBase: "release/1.2"}
	issue := domain.Issue{ID: "epic", Number: 3, TargetBranches: map[string]string{"web": "release/1.2"}}
	if moved := h.epicBranchBaseChanged(issue, target); moved != "" {
		t.Fatalf("unchanged target reported: %q", moved)
	}
	issue.TargetBranches = map[string]string{"web": "release/2.0"}
	if moved := h.epicBranchBaseChanged(issue, target); !strings.Contains(moved, "MR target branch of issue #3 changed from release/1.2") {
		t.Fatalf("changed target not reported: %q", moved)
	}
	issue.TargetBranches = nil
	if moved := h.epicBranchBaseChanged(issue, target); moved == "" {
		t.Fatal("cleared target not reported")
	}
	defaultTarget := epicBranchTarget{repository: repository, branch: "feature/epic-3"}
	issue.TargetBranches = map[string]string{"web": "main"}
	if moved := h.epicBranchBaseChanged(issue, defaultTarget); moved != "" {
		t.Fatalf("default branch selected explicitly reported as a change: %q", moved)
	}
}

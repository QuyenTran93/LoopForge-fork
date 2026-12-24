package httpapi

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

type epicBranchCall struct{ repositoryID, branch, from string }

type epicBranchStub struct {
	mu       sync.Mutex
	calls    []epicBranchCall
	existing map[string]bool  // repositoryID/branch already on the remote
	fail     map[string]error // repositoryID -> error
	created  []epicBranchCall
	during   func(repositoryID string) // runs inside each git call
}

func (s *epicBranchStub) ensure(_ context.Context, _ int64, repository domain.Repository, branch, from string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	call := epicBranchCall{repository.ID, branch, from}
	s.calls = append(s.calls, call)
	if s.during != nil {
		s.during(repository.ID)
	}
	if err := s.fail[repository.ID]; err != nil {
		return false, err
	}
	if s.existing[repository.ID+"/"+branch] {
		return false, nil
	}
	if s.existing == nil {
		s.existing = map[string]bool{}
	}
	s.existing[repository.ID+"/"+branch] = true
	s.created = append(s.created, call)
	return true, nil
}

func (s *epicBranchStub) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls, s.created = nil, nil
}

func newEpicBranchTestHandler(t *testing.T) (*repo.Store, http.Handler, *epicBranchStub) {
	t.Helper()
	st, router, stub, _ := newEpicBranchTestHandlerDeps(t)
	return st, router, stub
}

func newEpicBranchTestHandlerDeps(t *testing.T) (*repo.Store, http.Handler, *epicBranchStub, *deps) {
	t.Helper()
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	for _, r := range []domain.Repository{
		{ID: "epic-api", ProjectID: "platform", Name: "api", DefaultBranch: "main"},
		{ID: "epic-web", ProjectID: "platform", Name: "web", DefaultBranch: "develop"},
		{ID: "epic-prefixed", ProjectID: "platform", Name: "prefixed", DefaultBranch: "main", WorkBranchNaming: &domain.WorkBranchNaming{Mode: domain.WorkBranchNamingPrefix, Prefix: "epic/"}},
		{ID: "epic-ai", ProjectID: "platform", Name: "ai", DefaultBranch: "main", WorkBranchNaming: &domain.WorkBranchNaming{Mode: domain.WorkBranchNamingAI, ExecutorID: "codex", Model: "gpt"}},
		{ID: "epic-shared", ProjectID: "platform", Name: "shared", DefaultBranch: "epic-1", WorkBranchNaming: &domain.WorkBranchNaming{Mode: domain.WorkBranchNamingPrefix}},
	} {
		if err := st.PutRepository(r); err != nil {
			t.Fatal(err)
		}
	}
	stub := &epicBranchStub{}
	d := &deps{repo: st, ensureRemoteBranch: stub.ensure}
	h := &issuesHandlers{deps: d}
	router := gin.New()
	router.Any("/api/issues", h.issues)
	return st, router, stub, d
}

type epicIssueResponse struct {
	domain.Issue
	Warnings []string `json:"warnings"`
}

// putEpicFixture stores parent and child directly, bypassing the save hook.
func putEpicFixture(t *testing.T, st *repo.Store, repositoryIDs []string, parentBranches map[string]string) domain.Issue {
	t.Helper()
	parent := domain.Issue{ID: "epic-parent", ProjectID: "platform", Title: "epic", Status: "backlog", Priority: "medium", Kind: "requirement", Source: "local", RepositoryIDs: repositoryIDs, RepositoryID: repositoryIDs[0], RepositoryBranches: parentBranches}
	if len(repositoryIDs) == 1 && parentBranches != nil {
		parent.BaseBranch = parentBranches[repositoryIDs[0]]
	}
	if err := st.PutIssue(parent); err != nil {
		t.Fatal(err)
	}
	child := domain.Issue{ID: "epic-child", ProjectID: "platform", Title: "child", Status: "backlog", Priority: "medium", Kind: "requirement", Source: "local", ParentID: parent.ID}
	if err := st.PutIssue(child); err != nil {
		t.Fatal(err)
	}
	stored, _ := st.Issue(parent.ID)
	if stored.Number <= 0 {
		t.Fatalf("fixture parent has no number: %+v", stored)
	}
	return stored
}

func saveEpicIssue(t *testing.T, h http.Handler, body map[string]any, status int) epicIssueResponse {
	t.Helper()
	return requestJSON[epicIssueResponse](t, h, http.MethodPut, "/api/issues", body, status)
}

func TestEpicBranchCreatedForSingleRepositoryParent(t *testing.T) { // AC1
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
	want := fmt.Sprintf("feature/epic-%d", parent.Number)
	got := saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic v2"}, http.StatusOK)
	if len(stub.created) != 1 || stub.created[0] != (epicBranchCall{"epic-api", want, "main"}) {
		t.Fatalf("unexpected git calls: %+v", stub.calls)
	}
	stored, _ := st.Issue(parent.ID)
	if stored.RepositoryBranches["epic-api"] != want || stored.BaseBranch != want || got.BaseBranch != want || len(got.Warnings) != 0 {
		t.Fatalf("epic branch not recorded: stored=%+v response=%+v", stored, got)
	}
}

func TestEpicBranchMultiRepositoryUsesEachDefaultBranch(t *testing.T) { // AC2
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api", "epic-web"}, nil)
	want := fmt.Sprintf("feature/epic-%d", parent.Number)
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic"}, http.StatusOK)
	calls := map[string]string{}
	for _, call := range stub.created {
		if call.branch != want {
			t.Fatalf("unexpected branch %+v", call)
		}
		calls[call.repositoryID] = call.from
	}
	if !maps.Equal(calls, map[string]string{"epic-api": "main", "epic-web": "develop"}) {
		t.Fatalf("each repository must branch from its own default: %+v", stub.calls)
	}
	stored, _ := st.Issue(parent.ID)
	if !maps.Equal(stored.RepositoryBranches, map[string]string{"epic-api": want, "epic-web": want}) || stored.BaseBranch != "" {
		t.Fatalf("multi-repository epic branches: %+v", stored)
	}
}

func TestEpicBranchExistingRemoteBranchIsOnlyRecorded(t *testing.T) { // AC3
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
	want := fmt.Sprintf("feature/epic-%d", parent.Number)
	stub.existing = map[string]bool{"epic-api/" + want: true}
	got := saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic"}, http.StatusOK)
	if len(stub.calls) != 1 || len(stub.created) != 0 {
		t.Fatalf("existing branch must not be pushed: calls=%+v created=%+v", stub.calls, stub.created)
	}
	if stored, _ := st.Issue(parent.ID); stored.RepositoryBranches["epic-api"] != want {
		t.Fatalf("existing branch was not recorded: %+v", stored)
	}
	if len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "api") || !strings.Contains(got.Warnings[0], "already existed") {
		t.Fatalf("recording a pre-existing branch must warn: %+v", got.Warnings)
	}
}

func TestEpicBranchNamingModes(t *testing.T) { // AC4
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-prefixed", "epic-ai"}, nil)
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic"}, http.StatusOK)
	stored, _ := st.Issue(parent.ID)
	want := map[string]string{"epic-prefixed": fmt.Sprintf("epic/epic-%d", parent.Number), "epic-ai": fmt.Sprintf("feature/epic-%d", parent.Number)}
	if !maps.Equal(stored.RepositoryBranches, want) || len(stub.created) != 2 {
		t.Fatalf("naming modes: %+v calls=%+v", stored.RepositoryBranches, stub.calls)
	}
}

func TestEpicBranchSharedNameRejected(t *testing.T) { // AC5
	st, h, stub := newEpicBranchTestHandler(t)
	repository, _ := st.Repository("epic-shared")
	parent := putEpicFixture(t, st, []string{"epic-api", "epic-shared"}, nil)
	repository.DefaultBranch = fmt.Sprintf("epic-%d", parent.Number)
	if err := st.PutRepository(repository); err != nil {
		t.Fatal(err)
	}
	out := requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": parent.ID, "title": "renamed"}, http.StatusBadRequest)
	if !strings.Contains(out["error"], "shared") || len(stub.calls) != 0 {
		t.Fatalf("shared epic name must fail before any git call: %v calls=%+v", out, stub.calls)
	}
	if stored, _ := st.Issue(parent.ID); stored.Title != "epic" || len(stored.RepositoryBranches) != 0 {
		t.Fatalf("rejected save must not persist: %+v", stored)
	}
}

func TestEpicBranchRecordedBranchKept(t *testing.T) { // AC6
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api", "epic-web"}, map[string]string{"epic-api": "feature/manual"})
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic"}, http.StatusOK)
	for _, call := range stub.calls {
		if call.repositoryID == "epic-api" {
			t.Fatalf("recorded repository must not be touched: %+v", stub.calls)
		}
	}
	stored, _ := st.Issue(parent.ID)
	if stored.RepositoryBranches["epic-api"] != "feature/manual" || stored.RepositoryBranches["epic-web"] != fmt.Sprintf("feature/epic-%d", parent.Number) {
		t.Fatalf("recorded branch must be kept: %+v", stored.RepositoryBranches)
	}
	stub.reset()
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic again"}, http.StatusOK)
	if len(stub.calls) != 0 {
		t.Fatalf("second save must make no git call: %+v", stub.calls)
	}
}

func TestEpicBranchChildSaveUpdatesParent(t *testing.T) { // AC7
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
	child := saveEpicIssue(t, h, map[string]any{"projectId": "platform", "title": "new child", "parentId": parent.ID, "repositoryIds": []string{"epic-web"}}, http.StatusOK)
	want := fmt.Sprintf("feature/epic-%d", parent.Number)
	stored, _ := st.Issue(parent.ID)
	if stored.RepositoryBranches["epic-api"] != want || stored.BaseBranch != want || len(stub.created) != 1 {
		t.Fatalf("child save must record the parent's epic branch: %+v calls=%+v", stored, stub.calls)
	}
	if len(stored.Operations) == 0 || !strings.Contains(stored.Operations[len(stored.Operations)-1].Detail, want) {
		t.Fatalf("parent update was not audited: %+v", stored.Operations)
	}
	storedChild, _ := st.Issue(child.ID)
	if len(storedChild.RepositoryBranches) != 0 || storedChild.BaseBranch != "" {
		t.Fatalf("child branches must be unchanged: %+v", storedChild)
	}
}

func TestEpicBranchPlainIssueMakesNoGitCall(t *testing.T) { // AC8
	st, h, stub := newEpicBranchTestHandler(t)
	created := saveEpicIssue(t, h, map[string]any{"projectId": "platform", "title": "plain", "repositoryIds": []string{"epic-api"}}, http.StatusOK)
	saveEpicIssue(t, h, map[string]any{"id": created.ID, "title": "plain v2"}, http.StatusOK)
	if len(stub.calls) != 0 {
		t.Fatalf("issue without children or parent must not touch a remote: %+v", stub.calls)
	}
	if stored, _ := st.Issue(created.ID); len(stored.RepositoryBranches) != 0 || stored.BaseBranch != "" {
		t.Fatalf("plain issue got a branch: %+v", stored)
	}
}

func TestEpicBranchUnreachableRemoteWarns(t *testing.T) { // AC9
	st, h, stub := newEpicBranchTestHandler(t)
	stub.fail = map[string]error{"epic-web": errors.New("could not read Username: terminal prompts disabled")}
	parent := putEpicFixture(t, st, []string{"epic-api", "epic-web"}, nil)
	got := saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic"}, http.StatusOK)
	if len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "web") || strings.Contains(got.Warnings[0], "Username") {
		t.Fatalf("expected one sanitized warning naming the repository: %+v", got.Warnings)
	}
	stored, _ := st.Issue(parent.ID)
	if _, ok := stored.RepositoryBranches["epic-web"]; ok || stored.RepositoryBranches["epic-api"] == "" {
		t.Fatalf("only reachable repositories are recorded: %+v", stored.RepositoryBranches)
	}
}

func TestEpicBranchRecordedForParentBoundThroughProjectDefault(t *testing.T) { // f1
	st, h, stub := newEpicBranchTestHandler(t)
	project, ok := st.Project("platform")
	if !ok {
		t.Fatal("test project missing")
	}
	project.DefaultRepositoryID = "epic-api"
	if err := st.PutProject(project); err != nil {
		t.Fatal(err)
	}
	parent := domain.Issue{ID: "epic-parent", ProjectID: "platform", Title: "epic", Status: "backlog", Priority: "medium", Kind: "requirement", Source: "local"}
	if err := st.PutIssue(parent); err != nil {
		t.Fatal(err)
	}
	parent, _ = st.Issue(parent.ID)
	saveEpicIssue(t, h, map[string]any{"projectId": "platform", "title": "child", "parentId": parent.ID}, http.StatusOK)
	want := fmt.Sprintf("feature/epic-%d", parent.Number)
	stored, _ := st.Issue(parent.ID)
	if stored.RepositoryBranches["epic-api"] != want || stored.BaseBranch != want || stored.RepositoryID != "epic-api" || len(stub.created) != 1 {
		t.Fatalf("default-repository epic branch must be recorded: %+v calls=%+v", stored, stub.calls)
	}
	stub.reset()
	saveEpicIssue(t, h, map[string]any{"projectId": "platform", "title": "child 2", "parentId": parent.ID}, http.StatusOK)
	if len(stub.calls) != 0 {
		t.Fatalf("recorded default-repository branch must not be checked again: %+v", stub.calls)
	}
}

func TestEpicBranchIgnoresLegacyDefaultBaseBranch(t *testing.T) { // f2
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
	parent.BaseBranch = "main"
	if err := st.PutIssue(parent); err != nil {
		t.Fatal(err)
	}
	saveEpicIssue(t, h, map[string]any{"projectId": "platform", "title": "child", "parentId": parent.ID}, http.StatusOK)
	want := fmt.Sprintf("feature/epic-%d", parent.Number)
	stored, _ := st.Issue(parent.ID)
	if stored.RepositoryBranches["epic-api"] != want || stored.BaseBranch != want || len(stub.created) != 1 {
		t.Fatalf("legacy default BaseBranch must not hide the epic branch: %+v calls=%+v", stored, stub.calls)
	}
}

func TestEpicBranchNotPushedWhenSaveRejected(t *testing.T) { // f3
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
	requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"projectId": "platform", "title": "child", "parentId": parent.ID, "syncTarget": "bogus"}, http.StatusBadRequest)
	if len(stub.calls) != 0 {
		t.Fatalf("a rejected save must not push: %+v", stub.calls)
	}
	if stored, _ := st.Issue(parent.ID); len(stored.RepositoryBranches) != 0 {
		t.Fatalf("a rejected save must not record: %+v", stored)
	}
}

func TestEpicBranchKeepsConcurrentIssueUpdate(t *testing.T) { // f4
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
	stub.during = func(string) {
		if _, err := st.PatchIssue(parent.ID, func(issue *domain.Issue) error {
			issue.Description = "concurrent edit"
			return nil
		}); err != nil {
			t.Error(err)
		}
	}
	got := saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic v2"}, http.StatusOK)
	stored, _ := st.Issue(parent.ID)
	want := fmt.Sprintf("feature/epic-%d", parent.Number)
	if stored.Description != "concurrent edit" || stored.Title != "epic v2" || stored.BaseBranch != want || got.BaseBranch != want {
		t.Fatalf("update made during the git call was lost: stored=%+v response=%+v", stored, got)
	}
}

func TestEpicBranchParentRecordFailureWarns(t *testing.T) { // f5
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
	stub.during = func(string) {
		if err := st.DeleteIssue(parent.ID); err != nil {
			t.Error(err)
		}
	}
	got := saveEpicIssue(t, h, map[string]any{"projectId": "platform", "title": "child", "parentId": parent.ID}, http.StatusOK)
	if got.ID == "" || len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "parent") {
		t.Fatalf("parent record failure must return the saved child with a warning: %+v", got)
	}
	if _, ok := st.Issue(got.ID); !ok {
		t.Fatalf("child was not saved")
	}
}

func TestEpicBranchOwnedByAnotherEpicIsNotShared(t *testing.T) { // f8
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
	want := fmt.Sprintf("feature/epic-%d", parent.Number)
	// Another project binds the same remote and already has an epic with the
	// same number recording the branch.
	if err := st.PutProject(domain.Project{ID: "other", Name: "other"}); err != nil {
		t.Fatal(err)
	}
	for _, r := range []domain.Repository{
		{ID: "epic-api", ProjectID: "platform", Name: "api", DefaultBranch: "main", CloneURL: "https://example.com/org/api.git"},
		{ID: "other-api", ProjectID: "other", Name: "api-mirror", DefaultBranch: "main", CloneURL: "https://EXAMPLE.com/org/api/"},
	} {
		if err := st.PutRepository(r); err != nil {
			t.Fatal(err)
		}
	}
	owner := domain.Issue{ID: "other-epic", ProjectID: "other", Title: "other epic", Status: "backlog", Priority: "medium", Kind: "requirement", Source: "local", RepositoryIDs: []string{"other-api"}, RepositoryID: "other-api", RepositoryBranches: map[string]string{"other-api": want}, BaseBranch: want}
	if err := st.PutIssue(owner); err != nil {
		t.Fatal(err)
	}
	got := saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic"}, http.StatusOK)
	if len(stub.calls) != 0 {
		t.Fatalf("a branch owned by another epic must not touch the remote: %+v", stub.calls)
	}
	if stored, _ := st.Issue(parent.ID); stored.WorkBranchForRepository("epic-api") != "" {
		t.Fatalf("branch owned by another epic was recorded: %+v", stored)
	}
	if len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "api") || !strings.Contains(got.Warnings[0], "another issue") {
		t.Fatalf("expected an ownership warning naming the repository: %+v", got.Warnings)
	}
	// The owner lives in another project: its number and title must not leak.
	if strings.Contains(got.Warnings[0], "other epic") || strings.Contains(got.Warnings[0], "#") {
		t.Fatalf("ownership warning leaked an issue from another project: %q", got.Warnings[0])
	}
}

func TestEpicBranchOwnedByEpicInSameProjectIsNamed(t *testing.T) { // f10
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
	want := fmt.Sprintf("feature/epic-%d", parent.Number)
	owner := domain.Issue{ID: "same-epic", ProjectID: "platform", Title: "sibling epic", Status: "backlog", Priority: "medium", Kind: "requirement", Source: "local", RepositoryIDs: []string{"epic-api"}, RepositoryID: "epic-api", RepositoryBranches: map[string]string{"epic-api": want}, BaseBranch: want}
	if err := st.PutIssue(owner); err != nil {
		t.Fatal(err)
	}
	stored, _ := st.Issue(owner.ID)
	got := saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic"}, http.StatusOK)
	if len(stub.calls) != 0 {
		t.Fatalf("a branch owned by another epic must not touch the remote: %+v", stub.calls)
	}
	ref := fmt.Sprintf("issue #%d (sibling epic)", stored.Number)
	if len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], ref) {
		t.Fatalf("same-project owner should be named %q: %+v", ref, got.Warnings)
	}
}

func TestEpicBranchRecordedBeforeUrgentDispatch(t *testing.T) { // f9
	for _, tc := range []struct {
		name string
		body func(parentID string) map[string]any
	}{
		{"parent save", func(parentID string) map[string]any {
			return map[string]any{"id": parentID, "title": "epic", "priority": "urgent"}
		}},
		{"child save", func(parentID string) map[string]any {
			return map[string]any{"projectId": "platform", "title": "urgent child", "parentId": parentID, "priority": "urgent"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, h, _, d := newEpicBranchTestHandlerDeps(t)
			parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
			want := fmt.Sprintf("feature/epic-%d", parent.Number)
			dispatched, seen := 0, ""
			d.urgentDispatch = func() {
				dispatched++
				stored, _ := st.Issue(parent.ID)
				seen = stored.WorkBranchForRepository("epic-api")
			}
			saveEpicIssue(t, h, tc.body(parent.ID), http.StatusOK)
			if dispatched != 1 || seen != want {
				t.Fatalf("urgent dispatch must see the recorded epic branch: dispatched=%d seen=%q", dispatched, seen)
			}
		})
	}
}

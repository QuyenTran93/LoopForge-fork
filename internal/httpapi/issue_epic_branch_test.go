package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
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
	// withCtx runs inside each git call with its context; a non-nil error
	// fails that call.
	withCtx func(ctx context.Context, repositoryID string) error
	// checked lists the remote existence checks; existsErr fails them.
	checked   []string
	existsErr error
	// duringExists runs inside each remote existence check, unlocked.
	duringExists func(repositoryID string)
}

func (s *epicBranchStub) ensure(ctx context.Context, _ int64, repository domain.Repository, branch, from string) (bool, error) {
	call := epicBranchCall{repository.ID, branch, from}
	s.mu.Lock()
	s.calls = append(s.calls, call)
	during, withCtx := s.during, s.withCtx
	s.mu.Unlock()
	// Hooks run unlocked: saves run repositories concurrently.
	if during != nil {
		during(repository.ID)
	}
	if withCtx != nil {
		if err := withCtx(ctx, repository.ID); err != nil {
			return false, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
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

// exists reports a branch on the stub remote; existsErr fails the check.
func (s *epicBranchStub) exists(_ context.Context, _ int64, repository domain.Repository, branch string) (bool, error) {
	s.mu.Lock()
	duringExists := s.duringExists
	s.mu.Unlock()
	if duringExists != nil {
		duringExists(repository.ID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checked = append(s.checked, repository.ID+"/"+branch)
	if s.existsErr != nil {
		return false, s.existsErr
	}
	return s.existing[repository.ID+"/"+branch], nil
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
	d := &deps{repo: st, ensureRemoteBranch: stub.ensure, remoteBranchExists: stub.exists, epicBranchesEnabled: true}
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

func TestEpicBranchStaleFormKeepsRecordedEpicBranch(t *testing.T) { // review f1
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
	want := fmt.Sprintf("feature/epic-%d", parent.Number)
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic"}, http.StatusOK)
	stub.reset()
	// A form loaded before the epic branch was recorded resends blank branches.
	got := saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "stale form", "repositoryIds": []string{"epic-api"}, "baseBranch": "", "repositoryBranches": map[string]string{}}, http.StatusOK)
	stored, _ := st.Issue(parent.ID)
	if stored.RepositoryBranches["epic-api"] != want || stored.BaseBranch != want || got.BaseBranch != want {
		t.Fatalf("stale form erased the epic branch: %+v", stored)
	}
	if len(stub.calls) != 0 {
		t.Fatalf("kept epic branch must not be pushed again: %+v", stub.calls)
	}
	// review-auto 9a8470d9 f1: the restore is reported, not silent.
	if len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "Repository api") || !strings.Contains(got.Warnings[0], want) || !strings.Contains(got.Warnings[0], "clearEpicBranches") || !strings.Contains(got.Warnings[0], "records the epic branch again") {
		t.Fatalf("restoring a blank epic branch must warn: %+v", got.Warnings)
	}
	// A save that leaves the branches out keeps them without a warning.
	if got := saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "no branches sent"}, http.StatusOK); len(got.Warnings) != 0 {
		t.Fatalf("omitted branches must not warn: %+v", got.Warnings)
	}
	// An explicit different branch still replaces it.
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "manual", "repositoryIds": []string{"epic-api"}, "baseBranch": "feature/manual", "repositoryBranches": map[string]string{"epic-api": "feature/manual"}}, http.StatusOK)
	if stored, _ := st.Issue(parent.ID); stored.RepositoryBranches["epic-api"] != "feature/manual" || len(stub.calls) != 0 {
		t.Fatalf("explicit branch must replace the epic branch: %+v calls=%+v", stored.RepositoryBranches, stub.calls)
	}
}

func TestEpicBranchStaleFormKeepsMultiRepositoryEpicBranches(t *testing.T) { // review f1
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api", "epic-web"}, nil)
	want := fmt.Sprintf("feature/epic-%d", parent.Number)
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic"}, http.StatusOK)
	stub.reset()
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "stale", "repositoryIds": []string{"epic-api", "epic-web"}, "baseBranch": "", "repositoryBranches": map[string]string{"epic-api": "", "epic-web": ""}}, http.StatusOK)
	stored, _ := st.Issue(parent.ID)
	if stored.RepositoryBranches["epic-api"] != want || stored.RepositoryBranches["epic-web"] != want || stored.BaseBranch != "" || len(stub.calls) != 0 {
		t.Fatalf("stale form erased epic branches: %+v calls=%+v", stored, stub.calls)
	}
}

func TestEpicBranchSkippedForFinishedEpic(t *testing.T) { // review f6
	for _, status := range []string{"done", "closed", "cancelled"} {
		t.Run(status, func(t *testing.T) {
			st, h, stub := newEpicBranchTestHandler(t)
			parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
			saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic", "status": status}, http.StatusOK)
			saveEpicIssue(t, h, map[string]any{"projectId": "platform", "title": "late child", "parentId": parent.ID}, http.StatusOK)
			if len(stub.calls) != 0 {
				t.Fatalf("finished epic must not get a branch: %+v", stub.calls)
			}
			if stored, _ := st.Issue(parent.ID); len(stored.RepositoryBranches) != 0 || stored.BaseBranch != "" {
				t.Fatalf("finished epic recorded a branch: %+v", stored)
			}
		})
	}
}

func TestEpicBranchSurvivesClientDisconnect(t *testing.T) { // review f4
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
	stub.withCtx = func(ctx context.Context, _ string) error {
		if _, ok := ctx.Deadline(); !ok {
			return errors.New("git context has no deadline")
		}
		return ctx.Err()
	}
	raw, _ := json.Marshal(map[string]any{"id": parent.ID, "title": "epic"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the client is gone by the time the branch is pushed
	req := httptest.NewRequest(http.MethodPut, "/api/issues", bytes.NewReader(raw)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if stored, _ := st.Issue(parent.ID); stored.BaseBranch != fmt.Sprintf("feature/epic-%d", parent.Number) || len(stub.created) != 1 {
		t.Fatalf("disconnect aborted the epic branch: %+v calls=%+v", stored, stub.calls)
	}
}

func TestEpicBranchSaveBudgetCapsTotalGitTime(t *testing.T) { // review f3
	previous, previousConcurrency := epicBranchSaveBudget, epicBranchConcurrency
	epicBranchSaveBudget, epicBranchConcurrency = 50*time.Millisecond, 1
	t.Cleanup(func() { epicBranchSaveBudget, epicBranchConcurrency = previous, previousConcurrency })
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api", "epic-web"}, nil)
	stub.withCtx = func(ctx context.Context, _ string) error {
		<-ctx.Done() // a slow remote uses up the whole budget
		return ctx.Err()
	}
	got := saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic"}, http.StatusOK)
	if len(stub.calls) != 1 {
		t.Fatalf("the second repository must be skipped once the budget is spent: %+v", stub.calls)
	}
	if len(got.Warnings) != 2 || !strings.Contains(strings.Join(got.Warnings, "\n"), "ran out of time") {
		t.Fatalf("expected a warning per repository: %+v", got.Warnings)
	}
	if stored, _ := st.Issue(parent.ID); len(stored.RepositoryBranches) != 0 {
		t.Fatalf("nothing may be recorded: %+v", stored.RepositoryBranches)
	}
}

func TestEpicBranchHangingRepositoriesDoNotBlockHealthyOne(t *testing.T) { // review f10
	previous := epicBranchSaveBudget
	epicBranchSaveBudget = 500 * time.Millisecond
	t.Cleanup(func() { epicBranchSaveBudget = previous })
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api", "epic-web", "epic-prefixed"}, nil)
	stub.withCtx = func(ctx context.Context, repositoryID string) error {
		if repositoryID == "epic-prefixed" {
			return nil
		}
		// Each hanging remote runs until its per-repository timeout; here
		// that is the whole save budget.
		<-ctx.Done()
		return ctx.Err()
	}
	started := time.Now()
	got := saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic"}, http.StatusOK)
	if elapsed := time.Since(started); elapsed > 2*epicBranchSaveBudget {
		t.Fatalf("hanging repositories ran one after another: %s", elapsed)
	}
	if len(stub.calls) != 3 {
		t.Fatalf("every repository must get a git call: %+v", stub.calls)
	}
	stored, _ := st.Issue(parent.ID)
	if stored.RepositoryBranches["epic-prefixed"] != fmt.Sprintf("epic/epic-%d", parent.Number) {
		t.Fatalf("the healthy repository must get its epic branch: %+v", stored.RepositoryBranches)
	}
	if stored.RepositoryBranches["epic-api"] != "" || stored.RepositoryBranches["epic-web"] != "" {
		t.Fatalf("hanging repositories must not be recorded: %+v", stored.RepositoryBranches)
	}
	joined := strings.Join(got.Warnings, "\n")
	if len(got.Warnings) != 2 || !strings.Contains(joined, "Repository api") || !strings.Contains(joined, "Repository web") {
		t.Fatalf("expected one warning per hanging repository: %+v", got.Warnings)
	}
}

func TestEpicBranchTimeoutWarnsSeparately(t *testing.T) { // review-auto f3
	st, h, stub := newEpicBranchTestHandler(t)
	stub.fail = map[string]error{"epic-web": fmt.Errorf("fetch main: %w", context.DeadlineExceeded)}
	parent := putEpicFixture(t, st, []string{"epic-api", "epic-web"}, nil)
	got := saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic"}, http.StatusOK)
	if len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "web") || !strings.Contains(got.Warnings[0], "timed out") || strings.Contains(got.Warnings[0], "credentials") {
		t.Fatalf("expected a timeout warning naming the repository: %+v", got.Warnings)
	}
}

func TestEpicBranchClearedAfterChildrenDetached(t *testing.T) { // review-auto f2
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic"}, http.StatusOK)
	// Detach the only child: the parent is no longer an epic.
	saveEpicIssue(t, h, map[string]any{"id": "epic-child", "title": "child", "parentId": ""}, http.StatusOK)
	stub.reset()
	got := saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic", "repositoryIds": []string{"epic-api"}, "baseBranch": "", "repositoryBranches": map[string]string{}}, http.StatusOK)
	stored, _ := st.Issue(parent.ID)
	if stored.WorkBranchForRepository("epic-api") != "" || got.BaseBranch != "" {
		t.Fatalf("explicit clear on an issue without children must be honored: %+v", stored)
	}
	if len(stub.calls) != 0 {
		t.Fatalf("an issue without children must not touch the remote: %+v", stub.calls)
	}
}

func TestEpicBranchClearFromCurrentFormIsHonored(t *testing.T) { // review-auto f2
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
	want := fmt.Sprintf("feature/epic-%d", parent.Number)
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic"}, http.StatusOK)
	recorded, _ := st.Issue(parent.ID)
	stub.reset()
	// A stale form sends the refreshed updatedAt with the blank branches it
	// loaded before the epic branch was recorded: blank is kept.
	for _, loadedAt := range []time.Time{recorded.UpdatedAt.Add(-time.Hour), recorded.UpdatedAt, recorded.UpdatedAt.Add(time.Hour)} {
		saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic", "updatedAt": loadedAt, "repositoryIds": []string{"epic-api"}, "baseBranch": "", "repositoryBranches": map[string]string{}}, http.StatusOK)
		current, _ := st.Issue(parent.ID)
		if current.WorkBranchForRepository("epic-api") != want || len(stub.calls) != 0 {
			t.Fatalf("stale form (updatedAt %v) erased the epic branch: %+v calls=%+v", loadedAt, current.RepositoryBranches, stub.calls)
		}
	}
	// clearEpicBranches marks the clear as deliberate: it restores automatic
	// creation, so the epic branch is ensured on the remote again.
	stub.existing = map[string]bool{}
	got := saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic", "clearEpicBranches": true, "repositoryIds": []string{"epic-api"}, "baseBranch": "", "repositoryBranches": map[string]string{}}, http.StatusOK)
	if len(stub.calls) != 1 || len(stub.created) != 1 || stub.created[0].branch != want {
		t.Fatalf("deliberate clear must re-ensure the epic branch: calls=%+v created=%+v", stub.calls, stub.created)
	}
	if stored, _ := st.Issue(parent.ID); stored.WorkBranchForRepository("epic-api") != want || got.BaseBranch != want {
		t.Fatalf("re-ensured epic branch not recorded: %+v", stored)
	}
}

func TestEpicBranchOwnerMatchedAcrossSSHAndHTTPS(t *testing.T) { // review-auto f4
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
	want := fmt.Sprintf("feature/epic-%d", parent.Number)
	if err := st.PutProject(domain.Project{ID: "other", Name: "other"}); err != nil {
		t.Fatal(err)
	}
	for _, r := range []domain.Repository{
		{ID: "epic-api", ProjectID: "platform", Name: "api", DefaultBranch: "main", CloneURL: "https://Example.com/org/api.git"},
		{ID: "other-api", ProjectID: "other", Name: "api-ssh", DefaultBranch: "main", CloneURL: "git@example.com:org/api.git"},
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
		t.Fatalf("a branch owned through the SSH form of the remote must not be pushed: %+v", stub.calls)
	}
	if stored, _ := st.Issue(parent.ID); stored.WorkBranchForRepository("epic-api") != "" {
		t.Fatalf("branch owned by another epic was recorded: %+v", stored.RepositoryBranches)
	}
	if len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "another issue") {
		t.Fatalf("expected an ownership warning: %+v", got.Warnings)
	}
}

func TestRepositoryRemoteKey(t *testing.T) { // review-auto f4
	same := []string{
		"https://github.com/Org/Api.git",
		"https://github.com/org/api",
		"https://github.com/org/api/",
		"https://token:x@github.com:443/org/api.git",
		"http://github.com/org/api.git",
		"ssh://git@github.com/org/api.git",
		"ssh://git@github.com:22/org/api",
		"git@github.com:org/api.git",
		"github.com:org/api",
		"git://github.com/org/api.git",
	}
	want := repositoryRemoteKey(domain.Repository{CloneURL: same[0]})
	if want != "github.com/org/api" {
		t.Fatalf("key = %q", want)
	}
	for _, remote := range same[1:] {
		if got := repositoryRemoteKey(domain.Repository{CloneURL: remote}); got != want {
			t.Errorf("repositoryRemoteKey(%q) = %q, want %q", remote, got, want)
		}
	}
	for _, remote := range []string{"https://github.com/org/web.git", "git@gitlab.com:org/api.git", "https://github.com/other/api"} {
		if got := repositoryRemoteKey(domain.Repository{CloneURL: remote}); got == want {
			t.Errorf("repositoryRemoteKey(%q) must differ from %q", remote, want)
		}
	}
	if got := repositoryRemoteKey(domain.Repository{LocalPath: "/srv/git/api.git/"}); got != "srv/git/api" {
		t.Errorf("local path key = %q", got)
	}
	if got := repositoryRemoteKey(domain.Repository{}); got != "" {
		t.Errorf("empty remote key = %q", got)
	}
}

// Until dispatch runs children on the epic branch (D2), a recorded epic
// branch would make parent runs work on a branch missing the child work that
// merged into the default branch, so epic branches are off by default.
func TestEpicBranchDisabledByDefault(t *testing.T) { // review-auto f1
	st, h, stub, d := newEpicBranchTestHandlerDeps(t)
	d.epicBranchesEnabled = false
	parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic"}, http.StatusOK)
	saveEpicIssue(t, h, map[string]any{"id": "epic-child", "title": "child", "parentId": parent.ID}, http.StatusOK)
	if len(stub.calls) != 0 {
		t.Fatalf("disabled epic branches must not touch the remote: %+v", stub.calls)
	}
	if stored, _ := st.Issue(parent.ID); stored.WorkBranchForRepository("epic-api") != "" || stored.BaseBranch != "" {
		t.Fatalf("disabled epic branches must not be recorded: %+v", stored)
	}
	// A manual branch named like the epic branch is a plain branch: it can be
	// cleared.
	want := fmt.Sprintf("feature/epic-%d", parent.Number)
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic", "repositoryIds": []string{"epic-api"}, "baseBranch": want, "repositoryBranches": map[string]string{"epic-api": want}}, http.StatusOK)
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic", "repositoryIds": []string{"epic-api"}, "baseBranch": "", "repositoryBranches": map[string]string{}}, http.StatusOK)
	if stored, _ := st.Issue(parent.ID); stored.WorkBranchForRepository("epic-api") != "" {
		t.Fatalf("disabled epic branches must not protect a manual branch: %+v", stored)
	}
}

func TestEpicBranchesEnabledFromEnv(t *testing.T) { // review-auto f1
	for value, want := range map[string]bool{"": false, "0": false, "false": false, "off": false, "1": true, "true": true, " Yes ": true, "ON": true} {
		got := epicBranchesEnabledFromEnv(func(key string) string {
			if key != epicBranchesEnvVar {
				t.Fatalf("unexpected env key %q", key)
			}
			return value
		})
		if got != want {
			t.Fatalf("%s=%q: got %v, want %v", epicBranchesEnvVar, value, got, want)
		}
	}
}

func TestEpicBranchStaleFormKeepsEpicBranchAfterPrefixChange(t *testing.T) { // review-auto 4231d706 f1
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
	want := fmt.Sprintf("feature/epic-%d", parent.Number)
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic"}, http.StatusOK)
	stub.reset()
	// The repository prefix changes after the epic branch was recorded.
	if err := st.PutRepository(domain.Repository{ID: "epic-api", ProjectID: "platform", Name: "api", DefaultBranch: "main", WorkBranchNaming: &domain.WorkBranchNaming{Mode: domain.WorkBranchNamingPrefix, Prefix: "epic/"}}); err != nil {
		t.Fatal(err)
	}
	got := saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "stale form", "repositoryIds": []string{"epic-api"}, "baseBranch": "", "repositoryBranches": map[string]string{}}, http.StatusOK)
	stored, _ := st.Issue(parent.ID)
	if stored.RepositoryBranches["epic-api"] != want || stored.BaseBranch != want || got.BaseBranch != want {
		t.Fatalf("prefix change let a stale form erase the epic branch: %+v", stored)
	}
	if len(stub.calls) != 0 {
		t.Fatalf("recorded epic branch must not be pushed again: %+v", stub.calls)
	}
}

func TestEpicBranchOwnershipRecheckedWhenRecording(t *testing.T) { // review-auto 4231d706 f4
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
	want := fmt.Sprintf("feature/epic-%d", parent.Number)
	// Another epic records the same branch while this save runs git.
	stub.during = func(string) {
		owner := domain.Issue{ID: "racing-epic", ProjectID: "platform", Title: "racing epic", Status: "backlog", Priority: "medium", Kind: "requirement", Source: "local", RepositoryIDs: []string{"epic-api"}, RepositoryID: "epic-api", RepositoryBranches: map[string]string{"epic-api": want}, BaseBranch: want}
		if err := st.PutIssue(owner); err != nil {
			t.Error(err)
		}
	}
	got := saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic"}, http.StatusOK)
	if stored, _ := st.Issue(parent.ID); stored.WorkBranchForRepository("epic-api") != "" {
		t.Fatalf("branch recorded by another epic meanwhile was shared: %+v", stored.RepositoryBranches)
	}
	found := false
	for _, w := range got.Warnings {
		if strings.Contains(w, "racing epic") && strings.Contains(w, want) {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a warning naming the racing owner: %+v", got.Warnings)
	}
}

func TestEpicBranchRecordingResetsClarifySession(t *testing.T) { // review-auto 4231d706 f5
	st, h, _ := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
	if _, err := st.PatchIssue(parent.ID, func(issue *domain.Issue) error {
		issue.Clarification.SessionID = "clarify-session"
		issue.Clarification.SessionUserID = 7
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// A child save records the parent's epic branch through storeEpicBranches only.
	saveEpicIssue(t, h, map[string]any{"projectId": "platform", "title": "child", "parentId": parent.ID}, http.StatusOK)
	stored, _ := st.Issue(parent.ID)
	if stored.WorkBranchForRepository("epic-api") == "" {
		t.Fatalf("epic branch was not recorded: %+v", stored)
	}
	if stored.Clarification.SessionID != "" || stored.Clarification.SessionUserID != 0 {
		t.Fatalf("recording an epic branch must reset the clarify session: %+v", stored.Clarification)
	}
}

func TestEpicBranchAttachingIssueRecordingBranchIsNotRivalOwner(t *testing.T) { // review-auto 9a8470d9 f2
	st, h, stub := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-api"}, nil)
	want := fmt.Sprintf("feature/epic-%d", parent.Number)
	// An existing standalone issue already records the epic's branch name and
	// is now attached to the epic: its stored ParentID is still empty.
	loose := domain.Issue{ID: "loose", ProjectID: "platform", Title: "loose", Status: "backlog", Priority: "medium", Kind: "requirement", Source: "local", RepositoryIDs: []string{"epic-api"}, RepositoryID: "epic-api", RepositoryBranches: map[string]string{"epic-api": want}, BaseBranch: want}
	if err := st.PutIssue(loose); err != nil {
		t.Fatal(err)
	}
	got := saveEpicIssue(t, h, map[string]any{"id": loose.ID, "title": "loose", "parentId": parent.ID}, http.StatusOK)
	for _, warning := range got.Warnings {
		if strings.Contains(warning, "already recorded by") {
			t.Fatalf("the issue being attached was treated as a rival owner: %+v", got.Warnings)
		}
	}
	stored, _ := st.Issue(parent.ID)
	if stored.RepositoryBranches["epic-api"] != want || len(stub.calls) != 1 {
		t.Fatalf("parent epic branch must be recorded when its new child records the name: %+v calls=%+v", stored.RepositoryBranches, stub.calls)
	}
}

// putNestedEpicFixture stores grandparent → middle → leaf directly, bypassing
// the save hook. grandBranches are recorded on the grandparent; the middle is
// bound to middleRepos with no branch.
func putNestedEpicFixture(t *testing.T, st *repo.Store, grandRepos []string, grandBranches map[string]string, middleRepos []string) (grand, middle domain.Issue) {
	t.Helper()
	put := func(issue domain.Issue) domain.Issue {
		issue.ProjectID, issue.Status, issue.Priority, issue.Kind, issue.Source = "platform", "backlog", "medium", "requirement", "local"
		if err := st.PutIssue(issue); err != nil {
			t.Fatal(err)
		}
		stored, _ := st.Issue(issue.ID)
		if stored.Number <= 0 {
			t.Fatalf("fixture %s has no number", issue.ID)
		}
		return stored
	}
	grand = put(domain.Issue{ID: "epic-grand", Title: "grand", RepositoryIDs: grandRepos, RepositoryID: grandRepos[0], RepositoryBranches: grandBranches})
	middle = put(domain.Issue{ID: "epic-middle", Title: "middle", ParentID: grand.ID, RepositoryIDs: middleRepos, RepositoryID: middleRepos[0]})
	put(domain.Issue{ID: "epic-leaf", Title: "leaf", ParentID: middle.ID})
	return grand, middle
}

// D3: saving a middle epic cuts its epic branch from the grandparent's
// recorded epic branch, not from the default branch.
func TestEpicBranchMiddleCutFromGrandparentEpic(t *testing.T) {
	st, h, stub := newEpicBranchTestHandler(t)
	_, middle := putNestedEpicFixture(t, st, []string{"epic-web"}, map[string]string{"epic-web": "feature/epic-grand"}, []string{"epic-web"})
	want := fmt.Sprintf("feature/epic-%d", middle.Number)
	got := saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "middle v2"}, http.StatusOK)
	if len(stub.calls) != 1 || stub.calls[0] != (epicBranchCall{"epic-web", want, "feature/epic-grand"}) {
		t.Fatalf("middle epic branch must be cut from the grandparent's: %+v", stub.calls)
	}
	if stored, _ := st.Issue(middle.ID); stored.RepositoryBranches["epic-web"] != want || len(got.Warnings) != 0 {
		t.Fatalf("middle epic branch not recorded: %+v warnings=%v", stored, got.Warnings)
	}
}

// D3: when the same save creates the grandparent's epic branch, the middle
// epic branch is cut from it only after it exists.
func TestEpicBranchMiddleWaitsForGrandparentCreatedBySameSave(t *testing.T) {
	st, h, stub := newEpicBranchTestHandler(t)
	grand, middle := putNestedEpicFixture(t, st, []string{"epic-api"}, nil, []string{"epic-api"})
	grandBranch, want := fmt.Sprintf("feature/epic-%d", grand.Number), fmt.Sprintf("feature/epic-%d", middle.Number)
	saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "middle v2"}, http.StatusOK)
	wantCalls := []epicBranchCall{{"epic-api", grandBranch, "main"}, {"epic-api", want, grandBranch}}
	if fmt.Sprint(stub.calls) != fmt.Sprint(wantCalls) {
		t.Fatalf("git calls = %+v, want %+v in order", stub.calls, wantCalls)
	}
	storedGrand, _ := st.Issue(grand.ID)
	storedMiddle, _ := st.Issue(middle.ID)
	if storedGrand.RepositoryBranches["epic-api"] != grandBranch || storedMiddle.RepositoryBranches["epic-api"] != want {
		t.Fatalf("branches not recorded: grand=%+v middle=%+v", storedGrand.RepositoryBranches, storedMiddle.RepositoryBranches)
	}

	// The grandparent branch fails: the middle branch is skipped, not cut
	// from main.
	st2, h2, stub2 := newEpicBranchTestHandler(t)
	_, middle2 := putNestedEpicFixture(t, st2, []string{"epic-api"}, nil, []string{"epic-api"})
	stub2.fail = map[string]error{"epic-api": errors.New("unreachable")}
	got := saveEpicIssue(t, h2, map[string]any{"id": middle2.ID, "title": "middle v2"}, http.StatusOK)
	if len(stub2.calls) != 1 || !strings.Contains(strings.Join(got.Warnings, "\n"), "parent epic branch") {
		t.Fatalf("dependent middle branch must be skipped: calls=%+v warnings=%v", stub2.calls, got.Warnings)
	}
	if stored, _ := st2.Issue(middle2.ID); len(stored.RepositoryBranches) != 0 {
		t.Fatalf("skipped middle branch was recorded: %+v", stored.RepositoryBranches)
	}
}

// D3: a middle epic whose grandparent has no epic branch for its repository,
// is finished, or uses a shared branch still saves (an unrelated edit is never
// blocked), but its epic branch is skipped with a warning naming the cause and
// is never cut from the default branch.
func TestEpicBranchMiddleWithoutGrandparentEpicWarns(t *testing.T) {
	cases := map[string]struct {
		grandRepos    []string
		grandBranches map[string]string
		grandStatus   string
		message       string
	}{
		"missing":  {grandRepos: []string{"epic-api"}, grandBranches: map[string]string{"epic-api": "feature/epic-grand"}, message: "has no epic branch for repository web"},
		"finished": {grandRepos: []string{"epic-web"}, grandBranches: map[string]string{"epic-web": "feature/epic-grand"}, grandStatus: "done", message: "done"},
		"shared":   {grandRepos: []string{"epic-web"}, grandBranches: map[string]string{"epic-web": "release"}, message: "shared branch"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			st, h, stub := newEpicBranchTestHandler(t)
			grand, middle := putNestedEpicFixture(t, st, tc.grandRepos, tc.grandBranches, []string{"epic-web"})
			if tc.grandStatus != "" {
				grand.Status = tc.grandStatus
				if err := st.PutIssue(grand); err != nil {
					t.Fatal(err)
				}
			}
			if name == "shared" {
				repository, _ := st.Repository("epic-web")
				repository.IntegrateBranch = "release"
				if err := st.PutRepository(repository); err != nil {
					t.Fatal(err)
				}
			}
			got := saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "renamed"}, http.StatusOK)
			warnings := strings.Join(got.Warnings, "\n")
			wantCause := fmt.Sprintf("epic branch feature/epic-%d of issue #%d was not created because it is cut from its parent's epic branch", middle.Number, middle.Number)
			if !strings.Contains(warnings, wantCause) || !strings.Contains(warnings, tc.message) || len(stub.calls) != 0 {
				t.Fatalf("middle save warnings=%v calls=%+v; want a warning containing %q and %q", got.Warnings, stub.calls, wantCause, tc.message)
			}
			if stored, _ := st.Issue(middle.ID); stored.Title != "renamed" || len(stored.RepositoryBranches) != 0 {
				t.Fatalf("middle save must persist the edit without an epic branch: %+v", stored)
			}
		})
	}
}

// D3: saving a leaf of a middle epic creates the middle epic branch from the
// grandparent's; without a grandparent branch the leaf still saves, and the
// middle epic branch is skipped with a warning instead of cut from main.
func TestEpicBranchLeafSaveCutsMiddleFromGrandparent(t *testing.T) {
	st, h, stub := newEpicBranchTestHandler(t)
	_, middle := putNestedEpicFixture(t, st, []string{"epic-web"}, map[string]string{"epic-web": "feature/epic-grand"}, []string{"epic-web"})
	want := fmt.Sprintf("feature/epic-%d", middle.Number)
	saveEpicIssue(t, h, map[string]any{"id": "epic-leaf", "title": "leaf v2"}, http.StatusOK)
	if len(stub.calls) != 1 || stub.calls[0] != (epicBranchCall{"epic-web", want, "feature/epic-grand"}) {
		t.Fatalf("middle branch from a leaf save: %+v", stub.calls)
	}

	st2, h2, stub2 := newEpicBranchTestHandler(t)
	_, middle2 := putNestedEpicFixture(t, st2, []string{"epic-api"}, nil, []string{"epic-web"})
	got := saveEpicIssue(t, h2, map[string]any{"id": "epic-leaf", "title": "leaf v2"}, http.StatusOK)
	if len(stub2.calls) != 0 || !strings.Contains(strings.Join(got.Warnings, "\n"), "has no epic branch") {
		t.Fatalf("leaf save without grandparent branch: calls=%+v warnings=%v", stub2.calls, got.Warnings)
	}
	if stored, _ := st2.Issue(middle2.ID); len(stored.RepositoryBranches) != 0 {
		t.Fatalf("middle branch recorded without a grandparent branch: %+v", stored.RepositoryBranches)
	}
	if leaf, _ := st2.Issue("epic-leaf"); leaf.Title != "leaf v2" {
		t.Fatalf("leaf save was not stored: %+v", leaf)
	}
}

// Review F1: an epic that already records its epic branch cannot move to a
// different parent (or be detached) while it keeps that branch: the branch was
// cut from the old base. Replacing or clearing the branch lets the move through.
func TestEpicBranchReparentMiddleWithRecordedBranchConflicts(t *testing.T) {
	st, h, stub := newEpicBranchTestHandler(t)
	grand, middle := putNestedEpicFixture(t, st, []string{"epic-web"}, map[string]string{"epic-web": "feature/epic-grand"}, []string{"epic-web"})
	middleBranch := fmt.Sprintf("feature/epic-%d", middle.Number)
	middle.RepositoryBranches = map[string]string{"epic-web": middleBranch}
	if err := st.PutIssue(middle); err != nil {
		t.Fatal(err)
	}
	other := domain.Issue{ID: "epic-other", Title: "other", ProjectID: "platform", Status: "backlog", Priority: "medium", Kind: "requirement", Source: "local", RepositoryIDs: []string{"epic-web"}, RepositoryID: "epic-web", RepositoryBranches: map[string]string{"epic-web": "feature/epic-other"}}
	if err := st.PutIssue(other); err != nil {
		t.Fatal(err)
	}
	for name, parentID := range map[string]string{"reparent": other.ID, "detach": ""} {
		out := requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "moved", "parentId": parentID}, http.StatusConflict)
		want := fmt.Sprintf("Issue #%d already records the epic branch %s (repository web), cut from the epic branch of parent issue #%d", middle.Number, middleBranch, grand.Number)
		if !strings.Contains(out["error"], want) || len(stub.calls) != 0 {
			t.Fatalf("%s: save = %v calls=%+v; want 409 containing %q", name, out, stub.calls, want)
		}
		// Review F5: the web form offers clearEpicBranches on this code.
		if out["code"] != epicReparentRefusedCode {
			t.Fatalf("%s: reparent 409 code = %q", name, out["code"])
		}
		if stored, _ := st.Issue(middle.ID); stored.ParentID != grand.ID || stored.Title != "middle" {
			t.Fatalf("%s: rejected move must not persist: %+v", name, stored)
		}
	}

	// An unchanged parent saves as before.
	saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "middle v2"}, http.StatusOK)

	// Replacing the recorded branch lets the move through.
	saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "moved", "parentId": other.ID, "repositoryBranches": map[string]string{"epic-web": "feature/middle-under-other"}}, http.StatusOK)
	if stored, _ := st.Issue(middle.ID); stored.ParentID != other.ID {
		t.Fatalf("move with a replaced branch was not stored: %+v", stored)
	}
}

// Review F3: a middle epic branch whose source epic branch is missing on the
// remote says so instead of blaming the remote or credentials.
func TestEpicBranchMissingSourceBranchWarning(t *testing.T) {
	st, h, stub := newEpicBranchTestHandler(t)
	_, middle := putNestedEpicFixture(t, st, []string{"epic-web"}, map[string]string{"epic-web": "feature/epic-grand"}, []string{"epic-web"})
	stub.fail = map[string]error{"epic-web": fmt.Errorf("fetch feature/epic-grand: %w: exit 128", gitwork.ErrSourceBranchMissing)}
	got := saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "middle v2"}, http.StatusOK)
	warnings := strings.Join(got.Warnings, "\n")
	if !strings.Contains(warnings, "the branch feature/epic-grand it is cut from does not exist on the remote") || strings.Contains(warnings, "credentials") {
		t.Fatalf("missing source warning = %v", got.Warnings)
	}
}

// putMovableMiddleEpic stores the nested fixture with the middle epic's own
// epic branch recorded, plus a top-level epic "epic-other" (with its epic
// branch) to move it under.
func putMovableMiddleEpic(t *testing.T, st *repo.Store) (grand, middle domain.Issue, middleBranch string) {
	t.Helper()
	grand, middle = putNestedEpicFixture(t, st, []string{"epic-web"}, map[string]string{"epic-web": "feature/epic-grand"}, []string{"epic-web"})
	middleBranch = fmt.Sprintf("feature/epic-%d", middle.Number)
	middle.RepositoryBranches = map[string]string{"epic-web": middleBranch}
	if err := st.PutIssue(middle); err != nil {
		t.Fatal(err)
	}
	other := domain.Issue{ID: "epic-other", Title: "other", ProjectID: "platform", Status: "backlog", Priority: "medium", Kind: "requirement", Source: "local", RepositoryIDs: []string{"epic-web"}, RepositoryID: "epic-web", RepositoryBranches: map[string]string{"epic-web": "feature/epic-other"}}
	if err := st.PutIssue(other); err != nil {
		t.Fatal(err)
	}
	middle, _ = st.Issue(middle.ID)
	return grand, middle, middleBranch
}

// Review F5/F10: the reparent 409 tells to merge if needed and delete the
// branch, and clearEpicBranches: true alone (branch fields omitted) lets the
// move through once it is deleted. While the old branch is still on the
// remote the move is refused, so no later save (of the epic or of a child)
// can record it again under the new parent.
func TestEpicBranchReparentWithClearCutsFromNewBase(t *testing.T) {
	st, h, stub := newEpicBranchTestHandler(t)
	grand, middle, middleBranch := putMovableMiddleEpic(t, st)
	out := requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "moved", "parentId": "epic-other"}, http.StatusConflict)
	if !strings.Contains(out["error"], "if needed and delete it on the remote, then save with clearEpicBranches: true") {
		t.Fatalf("409 recovery steps = %q", out["error"])
	}

	// The old branch still exists: the move is refused and nothing changes.
	stub.existing = map[string]bool{"epic-web/" + middleBranch: true}
	out = requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "moved", "parentId": "epic-other", "clearEpicBranches": true}, http.StatusConflict)
	if !strings.Contains(out["error"], fmt.Sprintf("cannot clear the epic branch %s (repository web) while it still exists on the remote", middleBranch)) || len(stub.calls) != 0 {
		t.Fatalf("move with the old branch on the remote = %q calls=%+v", out["error"], stub.calls)
	}
	stored, _ := st.Issue(middle.ID)
	if stored.ParentID != grand.ID || stored.RepositoryBranches["epic-web"] != middleBranch {
		t.Fatalf("refused move was stored: %+v", stored)
	}
	// A later save of the epic or of its child keeps the old parent and branch.
	saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "middle v2"}, http.StatusOK)
	saveEpicIssue(t, h, map[string]any{"id": "epic-leaf", "title": "leaf v2"}, http.StatusOK)
	if stored, _ := st.Issue(middle.ID); stored.ParentID != grand.ID || stored.RepositoryBranches["epic-web"] != middleBranch || len(stub.created) != 0 {
		t.Fatalf("later saves changed the epic: %+v created=%+v", stored, stub.created)
	}

	// The remote cannot be checked: the move is refused too.
	stub.existing = map[string]bool{}
	stub.existsErr = errors.New("unreachable")
	out = requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "moved", "parentId": "epic-other", "clearEpicBranches": true}, http.StatusConflict)
	if !strings.Contains(out["error"], "the remote could not be checked") {
		t.Fatalf("unchecked remote = %q", out["error"])
	}

	// Deleted on the remote: the move cuts it from the new parent's branch.
	stub.existsErr = nil
	stub.reset()
	saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "moved", "parentId": "epic-other", "clearEpicBranches": true}, http.StatusOK)
	if len(stub.created) != 1 || stub.created[0] != (epicBranchCall{"epic-web", middleBranch, "feature/epic-other"}) {
		t.Fatalf("branch must be cut from the new parent's epic branch: %+v", stub.created)
	}
	if stored, _ := st.Issue(middle.ID); stored.ParentID != "epic-other" || stored.RepositoryBranches["epic-web"] != middleBranch {
		t.Fatalf("new branch not recorded: %+v", stored)
	}
}

// Review F5: detaching with clearEpicBranches: true after the branch was
// deleted cuts it again from the default branch in the same save.
func TestEpicBranchDetachWithClearCutsFromDefaultBranch(t *testing.T) {
	st, h, stub := newEpicBranchTestHandler(t)
	_, middle, middleBranch := putMovableMiddleEpic(t, st)
	saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "detached", "parentId": "", "clearEpicBranches": true}, http.StatusOK)
	if len(stub.created) != 1 || stub.created[0] != (epicBranchCall{"epic-web", middleBranch, "develop"}) {
		t.Fatalf("detached epic branch must be cut from the default branch: %+v", stub.created)
	}
	if stored, _ := st.Issue(middle.ID); stored.ParentID != "" || stored.RepositoryBranches["epic-web"] != middleBranch {
		t.Fatalf("detach not stored: %+v", stored)
	}
}

// Review F6/F8/F11/F12: the reparent guard only lets an epic keep its branch
// when it was cut from the default branch (top-level), or from a parent whose
// work reached the default branch: the parent's delivery MR and every
// ancestor's are merged. Clearing a deleted parent (the web form sends "" when
// the parent is not loaded) saves with a warning.
func TestEpicBranchReparentGuardScope(t *testing.T) {
	t.Run("deleted parent", func(t *testing.T) {
		st, h, _ := newEpicBranchTestHandler(t)
		grand, middle, middleBranch := putMovableMiddleEpic(t, st)
		if err := st.DeleteIssue(grand.ID); err != nil {
			t.Fatal(err)
		}
		got := saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "renamed", "parentId": ""}, http.StatusOK)
		if !strings.Contains(strings.Join(got.Warnings, "\n"), "former parent, which no longer exists") {
			t.Fatalf("deleted parent warning missing: %v", got.Warnings)
		}
		if stored, _ := st.Issue(middle.ID); stored.Title != "renamed" || stored.ParentID != "" || stored.RepositoryBranches["epic-web"] != middleBranch {
			t.Fatalf("edit after parent deletion not stored: %+v", stored)
		}
	})
	t.Run("deleted parent, moved under another epic", func(t *testing.T) { // F12
		st, h, _ := newEpicBranchTestHandler(t)
		grand, middle, _ := putMovableMiddleEpic(t, st)
		if err := st.DeleteIssue(grand.ID); err != nil {
			t.Fatal(err)
		}
		if stored, _ := st.Issue(middle.ID); stored.ParentID != grand.ID {
			t.Skipf("issue deletion cleared the child's parent: %+v", stored)
		}
		out := requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "moved", "parentId": "epic-other"}, http.StatusConflict)
		if !strings.Contains(out["error"], "no longer exists") || !strings.Contains(out["error"], "Save it without a parent to keep that branch") {
			t.Fatalf("move after parent deletion = %q", out["error"])
		}
	})
	t.Run("top-level epic", func(t *testing.T) {
		st, h, _ := newEpicBranchTestHandler(t)
		putMovableMiddleEpic(t, st)
		saveEpicIssue(t, h, map[string]any{"id": "epic-grand", "title": "grand", "parentId": "epic-other"}, http.StatusOK)
		if stored, _ := st.Issue("epic-grand"); stored.ParentID != "epic-other" {
			t.Fatalf("top-level epic move not stored: %+v", stored)
		}
	})
	t.Run("parent delivered", func(t *testing.T) {
		st, h, _ := newEpicBranchTestHandler(t)
		grand, middle, _ := putMovableMiddleEpic(t, st)
		markEpicDelivered(&grand, "in_review")
		if err := st.PutIssue(grand); err != nil {
			t.Fatal(err)
		}
		saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "moved", "parentId": ""}, http.StatusOK)
		if stored, _ := st.Issue(middle.ID); stored.ParentID != "" {
			t.Fatalf("move under a delivered parent not stored: %+v", stored)
		}
	})
	// F11: done, closed or cancelled without a merged delivery is not
	// delivered; the move is refused.
	for name, mutate := range map[string]func(*domain.Issue){
		"parent done":      func(i *domain.Issue) { i.Status = "done" },
		"parent closed":    func(i *domain.Issue) { i.Status = "closed" },
		"parent cancelled": func(i *domain.Issue) { i.Status = "cancelled" },
		"parent tracker closed": func(i *domain.Issue) {
			i.Source = "github"
			i.ExternalRef = &domain.ExternalRef{Source: "github", ExternalID: "41", ExternalState: "closed"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			st, h, _ := newEpicBranchTestHandler(t)
			grand, middle, _ := putMovableMiddleEpic(t, st)
			mutate(&grand)
			if err := st.PutIssue(grand); err != nil {
				t.Fatal(err)
			}
			requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "moved", "parentId": ""}, http.StatusConflict)
		})
	}
	// F11: four levels. The parent's MR merged into its own parent's epic
	// branch, which is still open: the work is not on the default branch.
	t.Run("parent merged under an open epic", func(t *testing.T) {
		st, h, _ := newEpicBranchTestHandler(t)
		grand, middle, _ := putMovableMiddleEpic(t, st)
		top := domain.Issue{ID: "epic-top", Title: "top", ProjectID: "platform", Status: "backlog", Priority: "medium", Kind: "requirement", Source: "local", RepositoryIDs: []string{"epic-web"}, RepositoryID: "epic-web", RepositoryBranches: map[string]string{"epic-web": "feature/epic-top"}}
		if err := st.PutIssue(top); err != nil {
			t.Fatal(err)
		}
		grand.ParentID = top.ID
		markEpicDelivered(&grand, "done")
		if err := st.PutIssue(grand); err != nil {
			t.Fatal(err)
		}
		requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "moved", "parentId": ""}, http.StatusConflict)

		// Once the top epic is merged too, the work is on the default branch.
		top, _ = st.Issue(top.ID)
		markEpicDelivered(&top, "done")
		if err := st.PutIssue(top); err != nil {
			t.Fatal(err)
		}
		saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "moved", "parentId": ""}, http.StatusOK)
	})
	// F12: a finished epic is guarded too, so cancelling, moving and
	// reopening it cannot carry the old branch to the new parent.
	t.Run("cancel, move and reopen", func(t *testing.T) {
		st, h, _ := newEpicBranchTestHandler(t)
		_, middle, _ := putMovableMiddleEpic(t, st)
		saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "middle", "status": "cancelled"}, http.StatusOK)
		requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "middle", "status": "cancelled", "parentId": "epic-other"}, http.StatusConflict)
		requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "middle", "status": "done", "parentId": ""}, http.StatusConflict)
	})
	// F12: detaching the children first does not drop the guard for a
	// branch named like the issue's own epic branch.
	t.Run("children detached first", func(t *testing.T) {
		st, h, _ := newEpicBranchTestHandler(t)
		_, middle, middleBranch := putMovableMiddleEpic(t, st)
		saveEpicIssue(t, h, map[string]any{"id": "epic-leaf", "title": "leaf", "parentId": ""}, http.StatusOK)
		out := requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "moved", "parentId": "epic-other"}, http.StatusConflict)
		if !strings.Contains(out["error"], middleBranch) {
			t.Fatalf("childless move = %q", out["error"])
		}
		// An ordinary child with a non-epic work branch still moves freely.
		saveEpicIssue(t, h, map[string]any{"id": "epic-leaf", "title": "leaf", "parentId": "epic-other", "repositoryIds": []string{"epic-web"}, "repositoryBranches": map[string]string{"epic-web": "feature/leaf-work"}}, http.StatusOK)
		saveEpicIssue(t, h, map[string]any{"id": "epic-leaf", "title": "leaf", "parentId": ""}, http.StatusOK)
	})
}

// Review F13: moving an epic that has nested epics with recorded branches
// recuts only its own branch; the save names the nested epics whose branches
// were cut from its old branch (four levels: top > grand > middle > leaf).
func TestEpicBranchReparentNamesNestedEpicsBelow(t *testing.T) {
	st, h, stub := newEpicBranchTestHandler(t)
	grand, middle, middleBranch := putMovableMiddleEpic(t, st)
	top := domain.Issue{ID: "epic-top", Title: "top", ProjectID: "platform", Status: "backlog", Priority: "medium", Kind: "requirement", Source: "local", RepositoryIDs: []string{"epic-web"}, RepositoryID: "epic-web", RepositoryBranches: map[string]string{"epic-web": "feature/epic-top"}}
	if err := st.PutIssue(top); err != nil {
		t.Fatal(err)
	}
	grand.ParentID = top.ID
	if err := st.PutIssue(grand); err != nil {
		t.Fatal(err)
	}
	got := saveEpicIssue(t, h, map[string]any{"id": grand.ID, "title": "grand", "parentId": "epic-other", "clearEpicBranches": true}, http.StatusOK)
	warnings := strings.Join(got.Warnings, "\n")
	want := fmt.Sprintf("Nested epics below issue #%d still record epic branches cut from its old epic branch feature/epic-grand, which this save replaces: #%d (%s)", grand.Number, middle.Number, middleBranch)
	if !strings.Contains(warnings, want) {
		t.Fatalf("nested epic warning = %v; want %q", got.Warnings, want)
	}
	if len(stub.created) != 1 || stub.created[0].from != "feature/epic-other" {
		t.Fatalf("moved epic branch must be cut from the new parent's: %+v", stub.created)
	}
}

// Review F14: clearEpicBranches clears a manually named epic branch, the one
// the reparent 409 names, and an orphaned middle epic with a manual branch is
// refused at dispatch.
func TestEpicBranchReparentClearsManualEpicBranch(t *testing.T) {
	st, h, stub := newEpicBranchTestHandler(t)
	_, middle, _ := putMovableMiddleEpic(t, st)
	middle.RepositoryBranches = map[string]string{"epic-web": "feature/payments"}
	if err := st.PutIssue(middle); err != nil {
		t.Fatal(err)
	}
	out := requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "moved", "parentId": "epic-other"}, http.StatusConflict)
	if !strings.Contains(out["error"], "feature/payments") {
		t.Fatalf("409 must name the manual branch: %q", out["error"])
	}
	// Review-auto F4: a manually named branch is never planned again, so
	// clearing it does not require deleting it on the remote; only the new
	// epic branch is checked before it is pushed (review F22).
	stub.existing = map[string]bool{"epic-web/feature/payments": true}
	saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "moved", "parentId": "epic-other", "clearEpicBranches": true}, http.StatusOK)
	if slices.Contains(stub.checked, "epic-web/feature/payments") {
		t.Fatalf("manual branch must not be checked on the remote: %v", stub.checked)
	}
	want := fmt.Sprintf("feature/epic-%d", middle.Number)
	if stored, _ := st.Issue(middle.ID); stored.ParentID != "epic-other" || stored.RepositoryBranches["epic-web"] != want {
		t.Fatalf("manual branch not replaced by a new epic branch: %+v", stored)
	}
}

// Review F3 (round 2): a middle epic detached while the save checks whether
// its branch exists on the remote is not pushed from the old parent's epic
// branch, so a later save of the now top-level epic cannot find and record a
// branch cut from another epic.
func TestEpicBranchNotPushedWhenParentChangesBeforePush(t *testing.T) {
	st, h, stub := newEpicBranchTestHandler(t)
	_, middle := putNestedEpicFixture(t, st, []string{"epic-web"}, map[string]string{"epic-web": "feature/epic-grand"}, []string{"epic-web"})
	want := fmt.Sprintf("feature/epic-%d", middle.Number)
	stub.duringExists = func(string) {
		stub.mu.Lock()
		stub.duringExists = nil
		stub.mu.Unlock()
		moved, _ := st.Issue(middle.ID)
		moved.ParentID = ""
		if err := st.PutIssue(moved); err != nil {
			t.Error(err)
		}
	}
	got := saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "middle v2"}, http.StatusOK)
	if len(stub.calls) != 0 {
		t.Fatalf("branch cut from the old parent was pushed: %+v", stub.calls)
	}
	if !strings.Contains(strings.Join(got.Warnings, "\n"), fmt.Sprintf("epic branch %s was not created because issue #%d was moved to another parent", want, middle.Number)) {
		t.Fatalf("warnings = %v", got.Warnings)
	}
	stored, _ := st.Issue(middle.ID)
	if stored.ParentID != "" || len(stored.RepositoryBranches) != 0 || len(stored.EpicBranchSources) != 0 {
		t.Fatalf("issue changed by the skipped push: %+v", stored)
	}
	// The next save of the now top-level epic cuts it from the default branch.
	saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "middle v3"}, http.StatusOK)
	if len(stub.calls) != 1 || stub.calls[0] != (epicBranchCall{"epic-web", want, "develop"}) {
		t.Fatalf("top-level epic branch must be cut from the default branch: %+v", stub.calls)
	}
}

// Review F15: an epic moved while another save is still creating its branch
// does not record that branch, which was cut from the old parent's.
func TestEpicBranchNotRecordedWhenParentChangesDuringCreation(t *testing.T) {
	st, h, stub := newEpicBranchTestHandler(t)
	_, middle := putNestedEpicFixture(t, st, []string{"epic-web"}, map[string]string{"epic-web": "feature/epic-grand"}, []string{"epic-web"})
	other := domain.Issue{ID: "epic-other", Title: "other", ProjectID: "platform", Status: "backlog", Priority: "medium", Kind: "requirement", Source: "local", RepositoryIDs: []string{"epic-web"}, RepositoryID: "epic-web", RepositoryBranches: map[string]string{"epic-web": "feature/epic-other"}}
	if err := st.PutIssue(other); err != nil {
		t.Fatal(err)
	}
	stub.during = func(string) {
		moved, _ := st.Issue(middle.ID)
		moved.ParentID = other.ID
		if err := st.PutIssue(moved); err != nil {
			t.Error(err)
		}
	}
	got := saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "middle v2"}, http.StatusOK)
	if !strings.Contains(strings.Join(got.Warnings, "\n"), fmt.Sprintf("was not recorded because issue #%d was moved to another parent", middle.Number)) {
		t.Fatalf("warnings = %v", got.Warnings)
	}
	if stored, _ := st.Issue(middle.ID); stored.ParentID != other.ID || len(stored.RepositoryBranches) != 0 {
		t.Fatalf("branch cut from the old parent was recorded: %+v", stored)
	}

	// The parent's epic branch changed meanwhile: not recorded either.
	st2, h2, stub2 := newEpicBranchTestHandler(t)
	grand2, middle2 := putNestedEpicFixture(t, st2, []string{"epic-web"}, map[string]string{"epic-web": "feature/epic-grand"}, []string{"epic-web"})
	stub2.during = func(string) {
		changed, _ := st2.Issue(grand2.ID)
		changed.RepositoryBranches = map[string]string{"epic-web": "feature/grand-v2"}
		changed.BaseBranch = "feature/grand-v2"
		if err := st2.PutIssue(changed); err != nil {
			t.Error(err)
		}
	}
	got = saveEpicIssue(t, h2, map[string]any{"id": middle2.ID, "title": "middle v2"}, http.StatusOK)
	if !strings.Contains(strings.Join(got.Warnings, "\n"), "changed from feature/epic-grand") {
		t.Fatalf("source change warnings = %v", got.Warnings)
	}
	if stored, _ := st2.Issue(middle2.ID); len(stored.RepositoryBranches) != 0 {
		t.Fatalf("branch cut from the old source was recorded: %+v", stored)
	}
}

// markEpicDelivered marks issue delivered with a merged delivery MR.
func markEpicDelivered(issue *domain.Issue, status string) {
	issue.Status, issue.DeliveryState = status, "merged"
	issue.SetDeliveryMRs([]domain.DeliveryMR{{URL: "https://github.com/acme/" + issue.ID + "/pull/1", State: "merged"}})
}

// Review F16: a parent marked delivered counts only once its delivery MRs
// really merged; an open (or missing) MR keeps the reparent guard.
func TestEpicBranchReparentNeedsMergedParentMRs(t *testing.T) {
	for name, tc := range map[string]struct {
		mrs    []domain.DeliveryMR
		status int
	}{
		"no MR":          {nil, http.StatusConflict},
		"open MR":        {[]domain.DeliveryMR{{URL: "https://github.com/acme/web/pull/1", State: "opened"}}, http.StatusConflict},
		"one MR open":    {[]domain.DeliveryMR{{URL: "https://github.com/acme/web/pull/1", State: "merged"}, {URL: "https://github.com/acme/api/pull/2", State: "opened"}}, http.StatusConflict},
		"integrated MR":  {[]domain.DeliveryMR{{URL: "https://github.com/acme/web/pull/1", State: "integrated"}}, http.StatusConflict},
		"other repo MR":  {[]domain.DeliveryMR{{RepositoryID: "epic-api", URL: "https://github.com/acme/api/pull/1", State: "merged"}}, http.StatusConflict},
		"merged MR":      {[]domain.DeliveryMR{{RepositoryID: "epic-web", URL: "https://github.com/acme/web/pull/1", State: "merged"}}, http.StatusOK},
		"closed and one": {[]domain.DeliveryMR{{URL: "https://github.com/acme/web/pull/1", State: "closed"}, {URL: "https://github.com/acme/web/pull/2", State: "merged"}}, http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			st, h, _ := newEpicBranchTestHandler(t)
			grand, middle, _ := putMovableMiddleEpic(t, st)
			grand.Status, grand.DeliveryState = "in_review", "merged"
			grand.SetDeliveryMRs(tc.mrs)
			if err := st.PutIssue(grand); err != nil {
				t.Fatal(err)
			}
			saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "moved", "parentId": ""}, tc.status)
		})
	}
}

// Review F17: a nested epic may move to the ancestor whose epic branch already
// holds its parent's merged work, but not while the parent is unmerged.
func TestEpicBranchReparentToAncestorWithParentWork(t *testing.T) {
	setup := func(t *testing.T, merged bool) (*repo.Store, http.Handler, domain.Issue) {
		st, h, _ := newEpicBranchTestHandler(t)
		grand, middle, _ := putMovableMiddleEpic(t, st)
		top := domain.Issue{ID: "epic-top", Title: "top", ProjectID: "platform", Status: "in_progress", Priority: "medium", Kind: "requirement", Source: "local", RepositoryIDs: []string{"epic-web"}, RepositoryID: "epic-web", RepositoryBranches: map[string]string{"epic-web": "feature/epic-top"}}
		if err := st.PutIssue(top); err != nil {
			t.Fatal(err)
		}
		grand.ParentID = top.ID
		if merged {
			markEpicDelivered(&grand, "done")
		}
		if err := st.PutIssue(grand); err != nil {
			t.Fatal(err)
		}
		return st, h, middle
	}
	t.Run("parent merged into the ancestor", func(t *testing.T) {
		st, h, middle := setup(t, true)
		saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "moved", "parentId": "epic-top"}, http.StatusOK)
		if stored, _ := st.Issue(middle.ID); stored.ParentID != "epic-top" {
			t.Fatalf("move to the ancestor not stored: %+v", stored)
		}
		// The ancestor is still open: detaching or moving elsewhere is refused.
	})
	t.Run("parent merged, moved elsewhere", func(t *testing.T) {
		_, h, middle := setup(t, true)
		requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "moved", "parentId": "epic-other"}, http.StatusConflict)
		requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "moved", "parentId": ""}, http.StatusConflict)
	})
	t.Run("parent not merged", func(t *testing.T) {
		_, h, middle := setup(t, false)
		requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "moved", "parentId": "epic-top"}, http.StatusConflict)
	})
}

// Review F18: a move that replaces the epic branch with another one names the
// nested epics whose branches were cut from the old branch.
func TestEpicBranchReparentReplacingBranchNamesNestedEpics(t *testing.T) {
	st, h, _ := newEpicBranchTestHandler(t)
	grand, middle, middleBranch := putMovableMiddleEpic(t, st)
	top := domain.Issue{ID: "epic-top", Title: "top", ProjectID: "platform", Status: "backlog", Priority: "medium", Kind: "requirement", Source: "local", RepositoryIDs: []string{"epic-web"}, RepositoryID: "epic-web", RepositoryBranches: map[string]string{"epic-web": "feature/epic-top"}}
	if err := st.PutIssue(top); err != nil {
		t.Fatal(err)
	}
	grand.ParentID = top.ID
	if err := st.PutIssue(grand); err != nil {
		t.Fatal(err)
	}
	got := saveEpicIssue(t, h, map[string]any{"id": grand.ID, "title": "grand", "parentId": "epic-other", "repositoryIds": []string{"epic-web"}, "repositoryBranches": map[string]string{"epic-web": "feature/grand-v2"}}, http.StatusOK)
	want := fmt.Sprintf("Nested epics below issue #%d still record epic branches cut from its old epic branch feature/epic-grand, which this save replaces: #%d (%s)", grand.Number, middle.Number, middleBranch)
	if !strings.Contains(strings.Join(got.Warnings, "\n"), want) {
		t.Fatalf("nested epic warning = %v; want %q", got.Warnings, want)
	}
	// A save that keeps the branch (no move) does not warn.
	got = saveEpicIssue(t, h, map[string]any{"id": grand.ID, "title": "grand v2"}, http.StatusOK)
	if strings.Contains(strings.Join(got.Warnings, "\n"), "Nested epics below") {
		t.Fatalf("save without a move warned: %v", got.Warnings)
	}
}

// Review F19: a middle epic branch found on the remote is not recorded unless
// the platform created it for this issue from the same parent epic branch.
func TestEpicBranchMiddleExistingRemoteBranchNotRecorded(t *testing.T) {
	st, h, stub := newEpicBranchTestHandler(t)
	_, middle := putNestedEpicFixture(t, st, []string{"epic-web"}, map[string]string{"epic-web": "feature/epic-grand"}, []string{"epic-web"})
	branch := fmt.Sprintf("feature/epic-%d", middle.Number)
	stub.existing = map[string]bool{"epic-web/" + branch: true}
	got := saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "middle v2"}, http.StatusOK)
	if stored, _ := st.Issue(middle.ID); stored.RepositoryBranches["epic-web"] != "" {
		t.Fatalf("existing middle epic branch was recorded: %+v", stored)
	}
	if !strings.Contains(strings.Join(got.Warnings, "\n"), fmt.Sprintf("epic branch %s already exists on the remote but was not created from feature/epic-grand for this issue", branch)) {
		t.Fatalf("warnings = %v", got.Warnings)
	}

	// Created by the platform from the same parent branch, then cleared: the
	// next save records it again.
	stored, _ := st.Issue(middle.ID)
	stored.EpicBranchSources = map[string]domain.EpicBranchSource{"epic-web": {Branch: branch, From: "feature/epic-grand"}}
	if err := st.PutIssue(stored); err != nil {
		t.Fatal(err)
	}
	saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "middle v3"}, http.StatusOK)
	if stored, _ := st.Issue(middle.ID); stored.RepositoryBranches["epic-web"] != branch {
		t.Fatalf("branch created from the same source was not recorded: %+v", stored)
	}

	// Recorded from another source: refused again.
	stored, _ = st.Issue(middle.ID)
	stored.RepositoryBranches, stored.BaseBranch = nil, ""
	stored.EpicBranchSources = map[string]domain.EpicBranchSource{"epic-web": {Branch: branch, From: "feature/epic-old"}}
	if err := st.PutIssue(stored); err != nil {
		t.Fatal(err)
	}
	saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "middle v4"}, http.StatusOK)
	if stored, _ := st.Issue(middle.ID); stored.RepositoryBranches["epic-web"] != "" {
		t.Fatalf("branch cut from another source was recorded: %+v", stored)
	}
}

// Review F20: a top-level epic whose branch the platform cut from the default
// branch can be moved under an epic and moved back; a branch of unknown source
// keeps the guard, and a client cannot claim a source.
func TestEpicBranchTopLevelMoveCanBeUndone(t *testing.T) {
	st, h, _ := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-web"}, nil)
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic"}, http.StatusOK)
	branch := fmt.Sprintf("feature/epic-%d", parent.Number)
	stored, _ := st.Issue(parent.ID)
	if from, known := stored.EpicBranchSourceFor("epic-web", branch); !known || from != "" {
		t.Fatalf("epic branch source not recorded: %+v", stored)
	}
	other := domain.Issue{ID: "epic-other", Title: "other", ProjectID: "platform", Status: "backlog", Priority: "medium", Kind: "requirement", Source: "local", RepositoryIDs: []string{"epic-web"}, RepositoryID: "epic-web", RepositoryBranches: map[string]string{"epic-web": "feature/epic-other"}}
	if err := st.PutIssue(other); err != nil {
		t.Fatal(err)
	}
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic", "parentId": other.ID}, http.StatusOK)
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic", "parentId": ""}, http.StatusOK)
	if stored, _ := st.Issue(parent.ID); stored.ParentID != "" || stored.RepositoryBranches["epic-web"] != branch {
		t.Fatalf("undo of the move not stored: %+v", stored)
	}

	// A branch the platform did not cut (unknown source) stays guarded, even
	// when a client sends a source.
	st2, h2, _ := newEpicBranchTestHandler(t)
	_, middle, middleBranch := putMovableMiddleEpic(t, st2)
	requestJSON[map[string]string](t, h2, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "moved", "parentId": "", "epicBranchSources": map[string]any{"epic-web": map[string]string{"branch": middleBranch}}}, http.StatusConflict)
	if stored, _ := st2.Issue(middle.ID); len(stored.EpicBranchSources) != 0 {
		t.Fatalf("client set epic branch sources: %+v", stored.EpicBranchSources)
	}
}

// Review F17: a nested epic's delivery MR merges into its parent's epic
// branch, which the delivery tracker records as "integrated": that counts for
// a move to the ancestor holding the parent's work, but not an integrated MR
// into another branch, and not for a detach while the ancestor is unmerged.
func TestEpicBranchReparentToAncestorAcceptsIntegratedMR(t *testing.T) {
	setup := func(t *testing.T, target string, topMerged bool) (*repo.Store, http.Handler, domain.Issue) {
		st, h, _ := newEpicBranchTestHandler(t)
		grand, middle, _ := putMovableMiddleEpic(t, st)
		top := domain.Issue{ID: "epic-top", Title: "top", ProjectID: "platform", Status: "in_progress", Priority: "medium", Kind: "requirement", Source: "local", RepositoryIDs: []string{"epic-web"}, RepositoryID: "epic-web", RepositoryBranches: map[string]string{"epic-web": "feature/epic-top"}}
		if topMerged {
			markEpicDelivered(&top, "done")
		}
		if err := st.PutIssue(top); err != nil {
			t.Fatal(err)
		}
		grand.ParentID = top.ID
		grand.Status, grand.DeliveryState = "done", "merged"
		grand.SetDeliveryMRs([]domain.DeliveryMR{{RepositoryID: "epic-web", URL: "https://github.com/acme/web/pull/7", State: "integrated", TargetBranch: target}})
		if err := st.PutIssue(grand); err != nil {
			t.Fatal(err)
		}
		return st, h, middle
	}
	t.Run("integrated into the ancestor's epic branch", func(t *testing.T) {
		st, h, middle := setup(t, "feature/epic-top", false)
		saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "moved", "parentId": "epic-top"}, http.StatusOK)
		if stored, _ := st.Issue(middle.ID); stored.ParentID != "epic-top" {
			t.Fatalf("move to the ancestor not stored: %+v", stored)
		}
	})
	t.Run("integrated, unknown target branch", func(t *testing.T) {
		_, h, middle := setup(t, "", false)
		saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "moved", "parentId": "epic-top"}, http.StatusOK)
	})
	t.Run("integrated into another branch", func(t *testing.T) {
		_, h, middle := setup(t, "release", false)
		requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "moved", "parentId": "epic-top"}, http.StatusConflict)
	})
	t.Run("detach while the ancestor is unmerged", func(t *testing.T) {
		_, h, middle := setup(t, "feature/epic-top", false)
		requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "moved", "parentId": ""}, http.StatusConflict)
	})
	t.Run("detach once the ancestor merged into the default branch", func(t *testing.T) {
		_, h, middle := setup(t, "feature/epic-top", true)
		saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "moved", "parentId": ""}, http.StatusOK)
	})
}

// Review F22: an epic branch the platform created for the issue is not
// reported as foreign: a concurrent save that recorded it first, or a pending
// source stored before an earlier push whose recording failed, make the save
// record it (or leave it recorded) quietly.
func TestEpicBranchOwnBranchNotReportedForeign(t *testing.T) {
	t.Run("concurrent child saves", func(t *testing.T) {
		st, h, stub := newEpicBranchTestHandler(t)
		_, middle := putNestedEpicFixture(t, st, []string{"epic-web"}, map[string]string{"epic-web": "feature/epic-grand"}, []string{"epic-web"})
		branch := fmt.Sprintf("feature/epic-%d", middle.Number)
		var started atomic.Bool
		var inner epicIssueResponse
		stub.during = func(string) {
			// The other save runs to completion while this one is pushing.
			if started.CompareAndSwap(false, true) {
				inner = saveEpicIssue(t, h, map[string]any{"id": "epic-leaf", "title": "leaf b"}, http.StatusOK)
			}
		}
		got := saveEpicIssue(t, h, map[string]any{"id": "epic-leaf", "title": "leaf a"}, http.StatusOK)
		for _, warnings := range [][]string{got.Warnings, inner.Warnings} {
			if joined := strings.Join(warnings, "\n"); strings.Contains(joined, "already exist") || strings.Contains(joined, "Delete it") {
				t.Fatalf("own epic branch reported as foreign: %v", warnings)
			}
		}
		stored, _ := st.Issue(middle.ID)
		if stored.RepositoryBranches["epic-web"] != branch {
			t.Fatalf("middle epic branch not recorded: %+v", stored)
		}
		if from, known := stored.EpicBranchSourceFor("epic-web", branch); !known || from != "feature/epic-grand" {
			t.Fatalf("source not recorded: %+v", stored.EpicBranchSources)
		}
	})
	t.Run("retry after a failed record", func(t *testing.T) {
		st, h, stub := newEpicBranchTestHandler(t)
		grand, middle := putNestedEpicFixture(t, st, []string{"epic-web"}, map[string]string{"epic-web": "feature/epic-grand"}, []string{"epic-web"})
		branch := fmt.Sprintf("feature/epic-%d", middle.Number)
		// The first save pushes the branch, but its parent moves meanwhile
		// and back, so the branch is not recorded.
		stub.during = func(string) {
			moved, _ := st.Issue(middle.ID)
			moved.ParentID = ""
			if err := st.PutIssue(moved); err != nil {
				t.Error(err)
			}
		}
		saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "middle v2"}, http.StatusOK)
		stub.during = nil
		stored, _ := st.Issue(middle.ID)
		if stored.RepositoryBranches["epic-web"] != "" || len(stub.created) != 1 {
			t.Fatalf("first save: %+v created=%+v", stored, stub.created)
		}
		if from, known := stored.EpicBranchIntentFor("epic-web", branch); !known || from != "feature/epic-grand" {
			t.Fatalf("pending source not stored before the push: %+v", stored.EpicBranchSources)
		}
		if _, known := stored.EpicBranchSourceFor("epic-web", branch); known {
			t.Fatalf("pending source counts as recorded: %+v", stored.EpicBranchSources)
		}
		stored.ParentID = grand.ID
		if err := st.PutIssue(stored); err != nil {
			t.Fatal(err)
		}
		got := saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "middle v3"}, http.StatusOK)
		if joined := strings.Join(got.Warnings, "\n"); strings.Contains(joined, "already exist") || strings.Contains(joined, "Delete it") {
			t.Fatalf("retry reported the platform's own branch as foreign: %v", got.Warnings)
		}
		stored, _ = st.Issue(middle.ID)
		if stored.RepositoryBranches["epic-web"] != branch {
			t.Fatalf("retry did not record the branch: %+v", stored)
		}
		if from, known := stored.EpicBranchSourceFor("epic-web", branch); !known || from != "feature/epic-grand" {
			t.Fatalf("retry did not finalize the source: %+v", stored.EpicBranchSources)
		}
	})
	t.Run("existing branch is not claimed by a pending source", func(t *testing.T) {
		st, h, stub := newEpicBranchTestHandler(t)
		_, middle := putNestedEpicFixture(t, st, []string{"epic-web"}, map[string]string{"epic-web": "feature/epic-grand"}, []string{"epic-web"})
		branch := fmt.Sprintf("feature/epic-%d", middle.Number)
		stub.existing = map[string]bool{"epic-web/" + branch: true}
		saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "middle v2"}, http.StatusOK)
		saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "middle v3"}, http.StatusOK)
		if stored, _ := st.Issue(middle.ID); stored.RepositoryBranches["epic-web"] != "" || len(stored.EpicBranchSources) != 0 {
			t.Fatalf("foreign existing branch claimed: %+v", stored)
		}
	})
}

// Review F23: a top-level epic whose kept branch was cut from a former
// (deleted) parent's epic branch cannot be moved under another epic in two
// saves; one detached because its parent's work was delivered can.
func TestEpicBranchTopLevelMoveChecksRecordedSource(t *testing.T) {
	setup := func(t *testing.T) (*repo.Store, http.Handler, domain.Issue, domain.Issue, string) {
		st, h, _ := newEpicBranchTestHandler(t)
		grand, middle, middleBranch := putMovableMiddleEpic(t, st)
		middle.EpicBranchSources = map[string]domain.EpicBranchSource{"epic-web": {Branch: middleBranch, From: "feature/epic-grand"}}
		if err := st.PutIssue(middle); err != nil {
			t.Fatal(err)
		}
		return st, h, grand, middle, middleBranch
	}
	t.Run("deleted parent, then moved", func(t *testing.T) {
		st, h, grand, middle, middleBranch := setup(t)
		if err := st.DeleteIssue(grand.ID); err != nil {
			t.Fatal(err)
		}
		saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "detached", "parentId": ""}, http.StatusOK)
		out := requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "moved", "parentId": "epic-other"}, http.StatusConflict)
		if !strings.Contains(out["error"], middleBranch) || !strings.Contains(out["error"], "cut from feature/epic-grand") {
			t.Fatalf("two-step move = %q", out["error"])
		}
		if stored, _ := st.Issue(middle.ID); stored.ParentID != "" {
			t.Fatalf("refused move was stored: %+v", stored)
		}
	})
	t.Run("delivered parent, then moved", func(t *testing.T) {
		st, h, grand, middle, middleBranch := setup(t)
		markEpicDelivered(&grand, "done")
		if err := st.PutIssue(grand); err != nil {
			t.Fatal(err)
		}
		saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "detached", "parentId": ""}, http.StatusOK)
		stored, _ := st.Issue(middle.ID)
		if from, known := stored.EpicBranchSourceFor("epic-web", middleBranch); !known || from != "" {
			t.Fatalf("delivered detach must reset the source: %+v", stored.EpicBranchSources)
		}
		saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "moved", "parentId": "epic-other"}, http.StatusOK)
	})
}

// Review F26: an epic moved straight from a parent whose work reached the
// default branch to another epic resets its branch source, so the move can be
// corrected later (detached) like a detach followed by a move. A move to an
// ancestor that only holds the parent's work keeps the source.
func TestEpicBranchMoveFromDeliveredParentResetsSource(t *testing.T) {
	t.Run("delivered parent, moved, then detached", func(t *testing.T) {
		st, h, _ := newEpicBranchTestHandler(t)
		grand, middle, middleBranch := putMovableMiddleEpic(t, st)
		middle.EpicBranchSources = map[string]domain.EpicBranchSource{"epic-web": {Branch: middleBranch, From: "feature/epic-grand"}}
		if err := st.PutIssue(middle); err != nil {
			t.Fatal(err)
		}
		markEpicDelivered(&grand, "done")
		if err := st.PutIssue(grand); err != nil {
			t.Fatal(err)
		}
		saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "moved", "parentId": "epic-other"}, http.StatusOK)
		stored, _ := st.Issue(middle.ID)
		if from, known := stored.EpicBranchSourceFor("epic-web", middleBranch); !known || from != "" {
			t.Fatalf("move from a delivered parent must reset the source: %+v", stored.EpicBranchSources)
		}
		saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "detached", "parentId": ""}, http.StatusOK)
		if stored, _ := st.Issue(middle.ID); stored.ParentID != "" || stored.RepositoryBranches["epic-web"] != middleBranch {
			t.Fatalf("detach after the move not stored: %+v", stored)
		}
	})
	t.Run("work only reached the ancestor", func(t *testing.T) {
		st, h, _ := newEpicBranchTestHandler(t)
		grand, middle, middleBranch := putMovableMiddleEpic(t, st)
		middle.EpicBranchSources = map[string]domain.EpicBranchSource{"epic-web": {Branch: middleBranch, From: "feature/epic-grand"}}
		if err := st.PutIssue(middle); err != nil {
			t.Fatal(err)
		}
		top := domain.Issue{ID: "epic-top", Title: "top", ProjectID: "platform", Status: "in_progress", Priority: "medium", Kind: "requirement", Source: "local", RepositoryIDs: []string{"epic-web"}, RepositoryID: "epic-web", RepositoryBranches: map[string]string{"epic-web": "feature/epic-top"}}
		if err := st.PutIssue(top); err != nil {
			t.Fatal(err)
		}
		grand.ParentID = top.ID
		grand.Status, grand.DeliveryState = "done", "merged"
		grand.SetDeliveryMRs([]domain.DeliveryMR{{RepositoryID: "epic-web", URL: "https://github.com/acme/web/pull/7", State: "integrated", TargetBranch: "feature/epic-top"}})
		if err := st.PutIssue(grand); err != nil {
			t.Fatal(err)
		}
		saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "moved", "parentId": top.ID}, http.StatusOK)
		stored, _ := st.Issue(middle.ID)
		if from, known := stored.EpicBranchSourceFor("epic-web", middleBranch); !known || from != "feature/epic-grand" {
			t.Fatalf("move to an ancestor must keep the source: %+v", stored.EpicBranchSources)
		}
		requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "detached", "parentId": ""}, http.StatusConflict)
	})
}

// Review F27: an epic whose branch has no recorded source, detached from a
// deleted parent, records that its source is a former parent's epic branch:
// moving it under another epic afterwards is still refused, and its source is
// never recorded as the default branch.
func TestEpicBranchOrphanWithoutSourceKeepsGuard(t *testing.T) {
	st, h, _ := newEpicBranchTestHandler(t)
	grand, middle, middleBranch := putMovableMiddleEpic(t, st)
	if len(middle.EpicBranchSources) != 0 {
		t.Fatalf("fixture has a source: %+v", middle.EpicBranchSources)
	}
	if err := st.DeleteIssue(grand.ID); err != nil {
		t.Fatal(err)
	}
	got := saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "detached", "parentId": ""}, http.StatusOK)
	if !strings.Contains(strings.Join(got.Warnings, "\n"), "no longer exists") {
		t.Fatalf("detach from a deleted parent must warn: %v", got.Warnings)
	}
	stored, _ := st.Issue(middle.ID)
	if from, known := stored.EpicBranchSourceFor("epic-web", middleBranch); !known || from != domain.EpicBranchFromFormerParent {
		t.Fatalf("former parent source not recorded: %+v", stored.EpicBranchSources)
	}
	out := requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "moved", "parentId": "epic-other"}, http.StatusConflict)
	if !strings.Contains(out["error"], middleBranch) || !strings.Contains(out["error"], domain.EpicBranchFromFormerParent) {
		t.Fatalf("two-step move = %q", out["error"])
	}
	stored, _ = st.Issue(middle.ID)
	if stored.ParentID != "" {
		t.Fatalf("refused move was stored: %+v", stored)
	}
	if from, _ := stored.EpicBranchSourceFor("epic-web", middleBranch); from == "" {
		t.Fatalf("source recorded as the default branch: %+v", stored.EpicBranchSources)
	}
	// Saving it again without a parent keeps it top-level and guarded.
	saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "detached again", "parentId": ""}, http.StatusOK)
	requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "moved", "parentId": "epic-other"}, http.StatusConflict)
}

// Review F24: a top-level epic whose branch has no recorded source (older,
// manual or existing branch) can be moved under an epic and back.
func TestEpicBranchTopLevelMoveWithoutSourceCanBeUndone(t *testing.T) {
	st, h, _ := newEpicBranchTestHandler(t)
	parent := putEpicFixture(t, st, []string{"epic-web"}, map[string]string{"epic-web": "feature/payments"})
	other := domain.Issue{ID: "epic-other", Title: "other", ProjectID: "platform", Status: "backlog", Priority: "medium", Kind: "requirement", Source: "local", RepositoryIDs: []string{"epic-web"}, RepositoryID: "epic-web", RepositoryBranches: map[string]string{"epic-web": "feature/epic-other"}}
	if err := st.PutIssue(other); err != nil {
		t.Fatal(err)
	}
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic", "parentId": other.ID}, http.StatusOK)
	stored, _ := st.Issue(parent.ID)
	if from, known := stored.EpicBranchSourceFor("epic-web", "feature/payments"); !known || from != "" {
		t.Fatalf("default branch not recorded as the source: %+v", stored.EpicBranchSources)
	}
	saveEpicIssue(t, h, map[string]any{"id": parent.ID, "title": "epic", "parentId": ""}, http.StatusOK)
	if stored, _ := st.Issue(parent.ID); stored.ParentID != "" || stored.RepositoryBranches["epic-web"] != "feature/payments" {
		t.Fatalf("undo of the move not stored: %+v", stored)
	}
}

// Review F25: when a move recuts an epic's branch under the same name, the
// nested epics' sources naming the old branch are dropped, so a nested epic
// branch still on the remote is not recorded as cut from the new one.
func TestEpicBranchMoveDropsNestedEpicSources(t *testing.T) {
	st, h, stub := newEpicBranchTestHandler(t)
	grand, middle := putNestedEpicFixture(t, st, []string{"epic-web"}, nil, []string{"epic-web"})
	grandBranch := fmt.Sprintf("feature/epic-%d", grand.Number)
	middleBranch := fmt.Sprintf("feature/epic-%d", middle.Number)
	grand.RepositoryBranches, grand.BaseBranch = map[string]string{"epic-web": grandBranch}, grandBranch
	if err := st.PutIssue(grand); err != nil {
		t.Fatal(err)
	}
	middle.RepositoryBranches, middle.BaseBranch = map[string]string{"epic-web": middleBranch}, middleBranch
	middle.EpicBranchSources = map[string]domain.EpicBranchSource{"epic-web": {Branch: middleBranch, From: grandBranch}}
	if err := st.PutIssue(middle); err != nil {
		t.Fatal(err)
	}
	other := domain.Issue{ID: "epic-other", Title: "other", ProjectID: "platform", Status: "backlog", Priority: "medium", Kind: "requirement", Source: "local", RepositoryIDs: []string{"epic-web"}, RepositoryID: "epic-web", RepositoryBranches: map[string]string{"epic-web": "feature/epic-other"}}
	if err := st.PutIssue(other); err != nil {
		t.Fatal(err)
	}
	// The grandparent moves and recuts its branch under the same name.
	stub.existing = map[string]bool{"epic-web/" + middleBranch: true}
	got := saveEpicIssue(t, h, map[string]any{"id": grand.ID, "title": "grand", "parentId": other.ID, "clearEpicBranches": true}, http.StatusOK)
	if !strings.Contains(strings.Join(got.Warnings, "\n"), "Nested epics below") {
		t.Fatalf("nested epic warning missing: %v", got.Warnings)
	}
	if stored, _ := st.Issue(grand.ID); stored.RepositoryBranches["epic-web"] != grandBranch {
		t.Fatalf("grand branch not recut: %+v", stored)
	}
	// Review F1: the entry is kept with a source that never matches, so the
	// nested branch never counts as cut from the default branch either.
	if stored, _ := st.Issue(middle.ID); len(stored.EpicBranchSources) != 1 || stored.EpicBranchSources["epic-web"] != (domain.EpicBranchSource{Branch: middleBranch, From: domain.EpicBranchFromRecutParent}) {
		t.Fatalf("nested epic source naming the old branch not marked recut: %+v", stored.EpicBranchSources)
	}
	// The nested epic clears its branch without deleting it on the remote:
	// the old branch is not recorded as cut from the recut one.
	got = saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "middle", "clearEpicBranches": true, "repositoryIds": []string{"epic-web"}, "baseBranch": "", "repositoryBranches": map[string]string{}}, http.StatusOK)
	if stored, _ := st.Issue(middle.ID); stored.RepositoryBranches["epic-web"] != "" {
		t.Fatalf("old nested epic branch recorded as cut from the recut branch: %+v warnings=%v", stored, got.Warnings)
	}
	if !strings.Contains(strings.Join(got.Warnings, "\n"), "already exists on the remote but was not created from "+grandBranch) {
		t.Fatalf("warnings = %v", got.Warnings)
	}
	// Review F1: detaching the nested epic while its old branch is still on
	// the remote does not record that branch as a top-level epic branch.
	got = saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "middle", "parentId": "", "repositoryIds": []string{"epic-web"}, "baseBranch": "", "repositoryBranches": map[string]string{}}, http.StatusOK)
	stored, _ := st.Issue(middle.ID)
	if stored.ParentID != "" || stored.RepositoryBranches["epic-web"] != "" {
		t.Fatalf("old nested epic branch recorded after detaching: %+v warnings=%v", stored, got.Warnings)
	}
	if !strings.Contains(strings.Join(got.Warnings, "\n"), "already exists on the remote but was not created from develop") {
		t.Fatalf("detach warnings = %v", got.Warnings)
	}
	if source := stored.EpicBranchSources["epic-web"]; source.From != domain.EpicBranchFromRecutParent {
		t.Fatalf("recut marker lost after detaching: %+v", stored.EpicBranchSources)
	}
}

// Review F28: an epic leaving a parent whose work reached the default branch
// on only some repositories resets its branch sources on those repositories
// only. Here the middle epic moves to the top epic, which holds its parent's
// work on both repositories but delivered it to the default branch only on
// web: web's source is reset, api's is kept, so detaching it is still refused.
func TestEpicBranchLeaveDeliveredParentResetsPerRepository(t *testing.T) {
	st, h, _ := newEpicBranchTestHandler(t)
	repos := []string{"epic-web", "epic-api"}
	grand, middle := putNestedEpicFixture(t, st, repos, map[string]string{"epic-web": "feature/epic-grand", "epic-api": "feature/epic-grand"}, repos)
	middleBranch := fmt.Sprintf("feature/epic-%d", middle.Number)
	middle.RepositoryBranches = map[string]string{"epic-web": middleBranch, "epic-api": middleBranch}
	middle.EpicBranchSources = map[string]domain.EpicBranchSource{
		"epic-web": {Branch: middleBranch, From: "feature/epic-grand"},
		"epic-api": {Branch: middleBranch, From: "feature/epic-grand"},
	}
	if err := st.PutIssue(middle); err != nil {
		t.Fatal(err)
	}
	top := domain.Issue{ID: "epic-top", Title: "top", ProjectID: "platform", Status: "done", Priority: "medium", Kind: "requirement", Source: "local", RepositoryIDs: repos, RepositoryID: "epic-web", RepositoryBranches: map[string]string{"epic-web": "feature/epic-top", "epic-api": "feature/epic-top"}, DeliveryState: "merged"}
	top.SetDeliveryMRs([]domain.DeliveryMR{{RepositoryID: "epic-web", URL: "https://github.com/acme/web/pull/9", State: "merged"}})
	if err := st.PutIssue(top); err != nil {
		t.Fatal(err)
	}
	grand.ParentID = top.ID
	grand.Status, grand.DeliveryState = "done", "merged"
	grand.SetDeliveryMRs([]domain.DeliveryMR{
		{RepositoryID: "epic-web", URL: "https://github.com/acme/web/pull/7", State: "integrated", TargetBranch: "feature/epic-top"},
		{RepositoryID: "epic-api", URL: "https://github.com/acme/api/pull/8", State: "integrated", TargetBranch: "feature/epic-top"},
	})
	if err := st.PutIssue(grand); err != nil {
		t.Fatal(err)
	}
	saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "moved", "parentId": top.ID}, http.StatusOK)
	stored, _ := st.Issue(middle.ID)
	if from, known := stored.EpicBranchSourceFor("epic-web", middleBranch); !known || from != "" {
		t.Fatalf("delivered repository must reset its source: %+v", stored.EpicBranchSources)
	}
	if from, known := stored.EpicBranchSourceFor("epic-api", middleBranch); !known || from != "feature/epic-grand" {
		t.Fatalf("undelivered repository must keep its source: %+v", stored.EpicBranchSources)
	}
	out := requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "detached", "parentId": ""}, http.StatusConflict)
	if !strings.Contains(out["error"], "repository api") || strings.Contains(out["error"], "repository web") {
		t.Fatalf("detach must stay guarded on api only: %q", out["error"])
	}
}

// Review F31: a merged delivery MR that names no repository does not count as
// delivery of every repository of a multi-repository epic.
func TestEpicDeliveryMergedUnnamedMRMultiRepository(t *testing.T) {
	single := domain.Issue{ID: "single", Status: "done", DeliveryState: "merged", RepositoryID: "epic-web"}
	single.SetDeliveryMRs([]domain.DeliveryMR{{URL: "https://github.com/acme/web/pull/1", State: "merged"}})
	if !single.DeliveryLocked() {
		t.Fatalf("fixture not delivery-locked: %+v", single)
	}
	if !epicDeliveryMerged(single, nil, []string{"epic-web"}) {
		t.Fatal("unnamed merged MR of a single-repository epic must count")
	}
	multi := domain.Issue{ID: "multi", Status: "done", DeliveryState: "merged", RepositoryIDs: []string{"epic-web", "epic-api"}, RepositoryID: "epic-web"}
	multi.SetDeliveryMRs([]domain.DeliveryMR{{URL: "https://github.com/acme/web/pull/1", State: "merged"}})
	for _, ids := range [][]string{{"epic-web", "epic-api"}, {"epic-web"}, {"epic-api"}} {
		if epicDeliveryMerged(multi, nil, ids) {
			t.Fatalf("unnamed merged MR counted as delivery of %v of a multi-repository epic", ids)
		}
	}
	if epicDeliveryMerged(single, nil, []string{"epic-web", "epic-api"}) {
		t.Fatal("unnamed merged MR counted for two repositories")
	}
	multi.SetDeliveryMRs([]domain.DeliveryMR{
		{RepositoryID: "epic-web", URL: "https://github.com/acme/web/pull/1", State: "merged"},
		{RepositoryID: "epic-api", URL: "https://github.com/acme/api/pull/2", State: "merged"},
	})
	if !epicDeliveryMerged(multi, nil, []string{"epic-web", "epic-api"}) {
		t.Fatal("named merged MRs of every repository must count")
	}
}

// Review F33: a save that replaced another save's pending source does not
// claim the branch it then finds on the remote: the other save may have
// pushed it from its own source.
func TestEpicBranchReplacedPendingSourceNotClaimed(t *testing.T) {
	st, _, stub, d := newEpicBranchTestHandlerDeps(t)
	_, middle := putNestedEpicFixture(t, st, []string{"epic-web"}, map[string]string{"epic-web": "feature/epic-grand"}, []string{"epic-web"})
	branch := fmt.Sprintf("feature/epic-%d", middle.Number)
	middle, _ = st.Issue(middle.ID)
	middle.EpicBranchSources = map[string]domain.EpicBranchSource{"epic-web": {Branch: branch, From: "feature/epic-old", Pending: true}}
	if err := st.PutIssue(middle); err != nil {
		t.Fatal(err)
	}
	web, _ := st.Repository("epic-web")
	stub.during = func(string) {
		// The other save pushes the branch from its own source first.
		stub.mu.Lock()
		stub.existing = map[string]bool{"epic-web/" + branch: true}
		stub.mu.Unlock()
	}
	h := issuesHandlers{deps: d}
	target := epicBranchTarget{repository: web, branch: branch, from: "feature/epic-grand", parentID: middle.ParentID, issueID: middle.ID}
	results := h.ensureEpicBranchTargets(context.Background(), 0, []epicBranchTarget{target})
	if len(results) != 1 || results[0].ok || results[0].ownSource {
		t.Fatalf("branch pushed by another save from another source was claimed: %+v", results)
	}
	if joined := strings.Join(results[0].warnings, "\n"); !strings.Contains(joined, "already exists on the remote") {
		t.Fatalf("expected the foreign-branch warning: %v", results[0].warnings)
	}
	stored, _ := st.Issue(middle.ID)
	if source := stored.EpicBranchSources["epic-web"]; source.Branch != branch || source.From != domain.EpicBranchFromContested || !source.Pending {
		t.Fatalf("replaced pending source must be marked contested, got %+v", source)
	}
	// A later save from the same source (e.g. a retry after the warning)
	// must not claim the branch the other save pushed either.
	stub.during = nil
	results = h.ensureEpicBranchTargets(context.Background(), 0, []epicBranchTarget{target})
	if len(results) != 1 || results[0].ok || results[0].ownSource {
		t.Fatalf("retry claimed a branch whose pending source was contested: %+v", results)
	}
}

// Review-auto F3: the remote check of a cleared epic branch may take a while;
// an update stored meanwhile is not overwritten by the move's stale copy.
func TestEpicBranchClearRefusedWhenIssueChangesDuringRemoteCheck(t *testing.T) {
	st, h, stub, d := newEpicBranchTestHandlerDeps(t)
	_, middle, middleBranch := putMovableMiddleEpic(t, st)
	d.remoteBranchExists = func(ctx context.Context, userID int64, repository domain.Repository, branch string) (bool, error) {
		if branch == middleBranch {
			current, _ := st.Issue(middle.ID)
			current.Description = "edited concurrently"
			if err := st.PutIssue(current); err != nil {
				t.Fatal(err)
			}
		}
		return stub.exists(ctx, userID, repository, branch)
	}
	out := requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "moved", "parentId": "epic-other", "clearEpicBranches": true}, http.StatusConflict)
	if !strings.Contains(out["error"], "changed while its epic branches were checked on the remote") || len(stub.created) != 0 {
		t.Fatalf("concurrent update during the remote check = %q created=%+v", out["error"], stub.created)
	}
	if stored, _ := st.Issue(middle.ID); stored.Description != "edited concurrently" || stored.ParentID == "epic-other" {
		t.Fatalf("concurrent update was overwritten: %+v", stored)
	}
}

// Review-auto F1: a parent moved to another project counts as lost in the
// reparent guard too, so its former middle epic cannot move under another
// epic with the branch cut from that parent's epic branch.
func TestEpicBranchReparentGuardsParentMovedToAnotherProject(t *testing.T) {
	st, h, _ := newEpicBranchTestHandler(t)
	grand, middle, middleBranch := putMovableMiddleEpic(t, st)
	grand.ProjectID = "elsewhere"
	if err := st.PutIssue(grand); err != nil {
		t.Fatal(err)
	}
	out := requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "moved", "parentId": "epic-other"}, http.StatusConflict)
	if !strings.Contains(out["error"], fmt.Sprintf("no longer exists, but #%d keeps the epic branch %s", middle.Number, middleBranch)) {
		t.Fatalf("move away from a parent in another project = %q", out["error"])
	}
}

// Review F4: the write rechecks the stored issue against the copy the reparent
// guard checked, and refuses with 409 when another save changed its parent,
// branches or epic branch sources meanwhile.
func TestEpicGuardStaleOnWrite(t *testing.T) {
	h := issuesHandlers{deps: &deps{epicBranchesEnabled: true}}
	existing := domain.Issue{ID: "epic", Number: 3, ParentID: "grand", BaseBranch: "feature/epic-3", RepositoryBranches: map[string]string{"web": "feature/epic-3"}, EpicBranchSources: map[string]domain.EpicBranchSource{"web": {Branch: "feature/epic-3", From: "feature/epic-1"}}}
	if err := h.epicGuardStale(existing, existing); err != nil {
		t.Fatalf("unchanged issue refused: %v", err)
	}
	empty := domain.Issue{ID: "plain", Number: 4, RepositoryBranches: map[string]string{}}
	if err := h.epicGuardStale(empty, domain.Issue{ID: "plain", Number: 4}); err != nil {
		t.Fatalf("nil and empty branches must compare equal: %v", err)
	}
	changes := map[string]func(*domain.Issue){
		"parent":   func(i *domain.Issue) { i.ParentID = "" },
		"base":     func(i *domain.Issue) { i.BaseBranch = "feature/other" },
		"branches": func(i *domain.Issue) { i.RepositoryBranches = map[string]string{"web": "feature/other"} },
		"sources": func(i *domain.Issue) {
			i.EpicBranchSources = map[string]domain.EpicBranchSource{"web": {Branch: "feature/epic-3"}}
		},
		// Review-auto F14: a concurrent MR target change moves the base a
		// top-level epic branch is cut from.
		"targets": func(i *domain.Issue) { i.TargetBranches = map[string]string{"web": "release/2.0"} },
	}
	for name, change := range changes {
		stored := existing
		change(&stored)
		err := h.epicGuardStale(existing, stored)
		var he HTTPError
		if !errors.As(err, &he) || he.Status != http.StatusConflict || !strings.Contains(he.Message, "Issue #3 was changed by another save meanwhile") {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	// Without epic branches the guard does not run, so nothing is rechecked.
	h.epicBranchesEnabled = false
	stored := existing
	stored.ParentID = ""
	if err := h.epicGuardStale(existing, stored); err != nil {
		t.Fatalf("disabled epic branches refused: %v", err)
	}
}

// Review-auto F6: a move with clearEpicBranches that sends the recorded epic
// branch blank still counts it as cleared: while the old branch is on the
// remote the move is refused, and once it is deleted the save cuts it again
// from the new base instead of recording the old one.
func TestEpicBranchClearWithBlankBranchChecksOldBranch(t *testing.T) {
	st, h, stub := newEpicBranchTestHandler(t)
	grand, middle, middleBranch := putMovableMiddleEpic(t, st)
	body := map[string]any{"id": middle.ID, "title": "detached", "parentId": "", "clearEpicBranches": true, "repositoryIds": []string{"epic-web"}, "baseBranch": "", "repositoryBranches": map[string]string{}}
	stub.existing = map[string]bool{"epic-web/" + middleBranch: true}
	out := requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", body, http.StatusConflict)
	if !strings.Contains(out["error"], fmt.Sprintf("cannot clear the epic branch %s (repository web) while it still exists on the remote", middleBranch)) || len(stub.calls) != 0 {
		t.Fatalf("blank clearing move with the old branch on the remote = %q calls=%+v", out["error"], stub.calls)
	}
	if stored, _ := st.Issue(middle.ID); stored.ParentID != grand.ID || stored.RepositoryBranches["epic-web"] != middleBranch {
		t.Fatalf("refused move was stored: %+v", stored)
	}
	stub.existing = map[string]bool{}
	stub.reset()
	saveEpicIssue(t, h, body, http.StatusOK)
	if len(stub.created) != 1 || stub.created[0] != (epicBranchCall{"epic-web", middleBranch, "develop"}) {
		t.Fatalf("branch must be cut again from the default branch: %+v", stub.created)
	}
	stored, _ := st.Issue(middle.ID)
	if stored.ParentID != "" || stored.RepositoryBranches["epic-web"] != middleBranch {
		t.Fatalf("detach not stored: %+v", stored)
	}
	if from, known := stored.EpicBranchSourceFor("epic-web", middleBranch); !known || from != "" {
		t.Fatalf("recut branch source = %q known=%v", from, known)
	}
}

// Review-auto F7: a move with clearEpicBranches stores the new branch source
// as pending before pushing, and skips the push when the issue moves again
// meanwhile: the branch would be cut from the old base, and the issue's old
// source entry would let a later save record it as cut from that source.
func TestEpicBranchClearedBranchStoresSourceBeforePush(t *testing.T) {
	t.Run("pending source stored before the push", func(t *testing.T) {
		st, h, stub := newEpicBranchTestHandler(t)
		_, middle, middleBranch := putMovableMiddleEpic(t, st)
		middle.EpicBranchSources = map[string]domain.EpicBranchSource{"epic-web": {Branch: middleBranch, From: "feature/epic-grand"}}
		if err := st.PutIssue(middle); err != nil {
			t.Fatal(err)
		}
		var during domain.EpicBranchSource
		stub.during = func(string) {
			current, _ := st.Issue(middle.ID)
			during = current.EpicBranchSources["epic-web"]
		}
		saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "moved", "parentId": "epic-other", "clearEpicBranches": true}, http.StatusOK)
		if during != (domain.EpicBranchSource{Branch: middleBranch, From: "feature/epic-other", Pending: true}) {
			t.Fatalf("source during the push = %+v", during)
		}
		if len(stub.created) != 1 || stub.created[0] != (epicBranchCall{"epic-web", middleBranch, "feature/epic-other"}) {
			t.Fatalf("branch must be cut from the new parent's epic branch: %+v", stub.created)
		}
	})
	t.Run("moved again before the push", func(t *testing.T) {
		st, h, stub := newEpicBranchTestHandler(t)
		_, middle, middleBranch := putMovableMiddleEpic(t, st)
		checks := 0
		stub.duringExists = func(string) {
			// The first check is the clearing move's remote check; the
			// second runs right before the push.
			if checks++; checks != 2 {
				return
			}
			current, _ := st.Issue(middle.ID)
			current.ParentID = ""
			if err := st.PutIssue(current); err != nil {
				t.Error(err)
			}
		}
		got := saveEpicIssue(t, h, map[string]any{"id": middle.ID, "title": "moved", "parentId": "epic-other", "clearEpicBranches": true}, http.StatusOK)
		if len(stub.created) != 0 {
			t.Fatalf("branch cut from the old base was pushed: %+v", stub.created)
		}
		if !strings.Contains(strings.Join(got.Warnings, "\n"), fmt.Sprintf("epic branch %s was not created because", middleBranch)) {
			t.Fatalf("warnings = %v", got.Warnings)
		}
	})
}

// Review-auto F8: a nested epic whose branch was cut from a parent epic
// branch recut since stays guarded once that parent is delivered: the
// parent's delivery does not cover the old base, so the move is refused and
// the recut marker is not reset to the default branch.
func TestEpicBranchRecutNestedBranchGuardedAfterParentDelivered(t *testing.T) {
	st, h, _ := newEpicBranchTestHandler(t)
	grand, middle, middleBranch := putMovableMiddleEpic(t, st)
	middle.EpicBranchSources = map[string]domain.EpicBranchSource{"epic-web": {Branch: middleBranch, From: domain.EpicBranchFromRecutParent}}
	if err := st.PutIssue(middle); err != nil {
		t.Fatal(err)
	}
	markEpicDelivered(&grand, "done")
	if err := st.PutIssue(grand); err != nil {
		t.Fatal(err)
	}
	for _, parentID := range []string{"", "epic-other"} {
		out := requestJSON[map[string]string](t, h, http.MethodPut, "/api/issues", map[string]any{"id": middle.ID, "title": "moved", "parentId": parentID}, http.StatusConflict)
		if !strings.Contains(out["error"], "recut since") || !strings.Contains(out["error"], middleBranch) {
			t.Fatalf("move to %q = %q", parentID, out["error"])
		}
	}
	stored, _ := st.Issue(middle.ID)
	if stored.ParentID != grand.ID || stored.EpicBranchSources["epic-web"].From != domain.EpicBranchFromRecutParent {
		t.Fatalf("refused move changed the epic: %+v", stored)
	}
	// reparentEpicBranchSources keeps the marker on a delivered parent too.
	h2 := issuesHandlers{deps: &deps{repo: st, epicBranchesEnabled: true}}
	moved := stored
	moved.ParentID = ""
	h2.reparentEpicBranchSources(&moved, stored)
	if moved.EpicBranchSources["epic-web"].From != domain.EpicBranchFromRecutParent {
		t.Fatalf("recut marker reset: %+v", moved.EpicBranchSources)
	}
}

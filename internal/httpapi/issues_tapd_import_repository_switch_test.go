package httpapi

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

// Reimporting a TAPD story into a different single repository without an
// explicit branch must not carry the old repository's work branch over: the
// branch only exists in the repository it was chosen for.
func TestImportTAPDRepositorySwitchDropsPreviousBaseBranch(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	for _, id := range []string{"switch-old-repo", "switch-new-repo"} {
		if err := st.PutRepository(domain.Repository{ID: id, ProjectID: "platform", Name: id, DefaultBranch: "master"}); err != nil {
			t.Fatal(err)
		}
	}
	const storyID = "1010000000100007160"
	h := newTAPDImportHandler(t, st, t.TempDir(), `{"data":[{"id":"`+storyID+`","name":"切换仓库重新导入","status":"open"}]}`)
	payload := map[string]any{"projectId": "platform", "repositoryId": "switch-old-repo", "baseBranch": "feature/old-repo-work",
		"url": "https://tapd.example.com/tapd_fe/10000000/story/detail/" + storyID}
	imported := requestJSON[domain.Issue](t, h, http.MethodPost, "/api/issues/import-tapd", payload, http.StatusOK)
	if imported.RepositoryID != "switch-old-repo" || imported.BaseBranch != "feature/old-repo-work" || imported.RepositoryBranches != nil {
		t.Fatalf("initial single-repository import must keep the selected branch: %+v", imported)
	}

	delete(payload, "baseBranch")
	payload["repositoryId"] = "switch-new-repo"
	switched := requestJSON[domain.Issue](t, h, http.MethodPost, "/api/issues/import-tapd", payload, http.StatusOK)
	if switched.ID != imported.ID {
		t.Fatalf("reimport must update the existing issue: got %q, want %q", switched.ID, imported.ID)
	}
	if switched.RepositoryID != "switch-new-repo" || len(switched.RepositoryIDs) > 1 {
		t.Fatalf("reimport must bind the newly selected repository: %+v", switched)
	}
	if switched.BaseBranch != "" || switched.WorkBranchForRepository("switch-new-repo") != "" {
		t.Fatalf("switching repositories without a branch must drop the old repository's branch: %+v", switched)
	}
	stored, ok := st.Issue(imported.ID)
	if !ok || stored.BaseBranch != "" || stored.RepositoryID != "switch-new-repo" {
		t.Fatalf("persisted issue kept the old repository's branch: %+v", stored)
	}
}

// Reimporting a TAPD story with explicit branches must keep the epic branch
// recorded on it, like an issue save does (review f11).
func TestImportTAPDKeepsRecordedEpicBranch(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.PutRepository(domain.Repository{ID: "tapd-epic-repo", ProjectID: "platform", Name: "tapd-epic-repo", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(epicBranchesEnvVar, "1")
	const storyID = "1010000000100007161"
	h := newTAPDImportHandler(t, st, t.TempDir(), `{"data":[{"id":"`+storyID+`","name":"史诗重新导入","status":"open"}]}`)
	payload := map[string]any{"projectId": "platform", "repositoryId": "tapd-epic-repo",
		"url": "https://tapd.example.com/tapd_fe/10000000/story/detail/" + storyID}
	imported := requestJSON[domain.Issue](t, h, http.MethodPost, "/api/issues/import-tapd", payload, http.StatusOK)
	if imported.Number <= 0 {
		t.Fatalf("imported issue has no number: %+v", imported)
	}
	// Only an issue with children is an epic whose branch is kept.
	if err := st.PutIssue(domain.Issue{ID: "tapd-epic-child", ProjectID: "platform", Title: "child", Status: "backlog", Priority: "medium", Kind: "requirement", Source: "local", ParentID: imported.ID}); err != nil {
		t.Fatal(err)
	}
	epicBranch := "feature/epic-" + strconv.Itoa(imported.Number)
	if _, err := st.PatchIssue(imported.ID, func(issue *domain.Issue) error {
		issue.BaseBranch = epicBranch
		issue.RepositoryBranches = map[string]string{"tapd-epic-repo": epicBranch}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	payload["baseBranch"] = ""
	payload["repositoryBranches"] = map[string]string{}
	reimported := requestJSON[struct {
		domain.Issue
		Warnings []string `json:"warnings"`
	}](t, h, http.MethodPost, "/api/issues/import-tapd", payload, http.StatusOK)
	if reimported.ID != imported.ID || reimported.WorkBranchForRepository("tapd-epic-repo") != epicBranch {
		t.Fatalf("reimport with blank explicit branches erased the epic branch: %+v", reimported)
	}
	// TAPD import has no clearEpicBranches option, so its warning must not
	// advise sending one to this endpoint (review f4).
	if len(reimported.Warnings) != 1 || !strings.Contains(reimported.Warnings[0], "TAPD import cannot clear it") || strings.Contains(reimported.Warnings[0], "send clearEpicBranches") ||
		!strings.Contains(reimported.Warnings[0], "PUT /api/issues") || !strings.Contains(reimported.Warnings[0], "no children") {
		t.Fatalf("reimport warning must give advice TAPD import can follow: %+v", reimported.Warnings)
	}

	payload["baseBranch"] = "feature/other-work"
	delete(payload, "repositoryBranches")
	replaced := requestJSON[domain.Issue](t, h, http.MethodPost, "/api/issues/import-tapd", payload, http.StatusOK)
	if replaced.WorkBranchForRepository("tapd-epic-repo") != "feature/other-work" {
		t.Fatalf("an explicit different branch must still replace the epic branch: %+v", replaced)
	}
}

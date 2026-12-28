package engine

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
)

// An issue's MR target branch (dispatch sets BaseBranch to it and clears the
// integration branch) is the base of the new work branch and of
// AGENTFLOW_BASE_BRANCH; the work branch starts from origin/<target>.
func TestPrepareRepositoryCutsWorkBranchFromIssueTargetBranch(t *testing.T) {
	ctx := context.Background()
	remote := newBranchRemote(t)
	rc := domain.RepositoryContext{RepositoryID: "repo", Name: "app", CloneURL: remote, BaseBranch: "feature/existing", DefaultBranch: "master",
		WorkBranch: "feature/from-target", CreateNewWorkBranch: true}
	workspace := filepath.Join(t.TempDir(), "workspace")
	if err := prepareRepository(ctx, workspace, rc); err != nil {
		t.Fatalf("checkout from the target branch: %v", err)
	}
	if branch, _ := gitC(ctx, workspace, "branch", "--show-current"); strings.TrimSpace(branch) != rc.WorkBranch {
		t.Fatalf("work branch = %q", branch)
	}
	head, _ := gitC(ctx, workspace, "rev-parse", "HEAD")
	target, _ := gitC(ctx, "", "--git-dir", remote, "rev-parse", "refs/heads/feature/existing")
	if strings.TrimSpace(head) == "" || strings.TrimSpace(head) != strings.TrimSpace(target) {
		t.Fatalf("work branch head %q, want origin/feature/existing %q", head, target)
	}
	if got := repositoryBaseBranch(rc); got != "feature/existing" {
		t.Fatalf("AGENTFLOW_BASE_BRANCH source = %q", got)
	}
	if got := runnerCheckoutDefaultBranch(rc); got != "master" {
		t.Fatalf("runner checkout must report a missing target branch as final, default = %q", got)
	}
}

// AC4: a missing target branch fails the run with an error naming the branch
// and the repository; it is never created or replaced by the default branch.
func TestPrepareRepositoriesMissingIssueTargetBranchNamesRepository(t *testing.T) {
	remote := newBranchRemote(t)
	before := remoteHeads(t, remote)
	rc := domain.RepositoryContext{RepositoryID: "repo", Name: "app", WorkspaceDir: "app", CloneURL: remote, BaseBranch: "release/missing", DefaultBranch: "master",
		WorkBranch: "feature/new", CreateNewWorkBranch: true}
	err := prepareRepositories(context.Background(), t.TempDir(), []domain.RepositoryContext{rc})
	if err == nil {
		t.Fatal("a missing target branch was checked out")
	}
	if !errors.Is(err, gitwork.ErrBaseBranchMissing) || gitwork.AgentCanRecoverCheckout(err) {
		t.Fatalf("a missing target branch must fail the run: %v", err)
	}
	for _, want := range []string{"repository app:", "base branch release/missing does not exist on origin", "it is not recreated automatically"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not contain %q", err, want)
		}
	}
	if after := remoteHeads(t, remote); after != before {
		t.Fatalf("remote refs changed:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

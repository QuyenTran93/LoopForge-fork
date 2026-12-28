package runner

import (
	"context"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
)

// AC2/AC4 on a remote execution machine: a new work branch is cut from the
// issue's MR target branch, and a missing target branch fails with an error
// naming the branch and the repository instead of falling back.
func TestCheckoutInvocationIssueTargetBranch(t *testing.T) {
	remote := bareRemoteWithBaseline(t)
	runGitT(t, remote, "branch", "release/1.2", "master")
	inv := &domain.RunnerInvocation{Repositories: []domain.RunnerRepository{{
		RepositoryID: "repo", Name: "app", CloneURL: remote, Ref: "release/1.2", DefaultBranch: "master", WorkBranch: "feature/from-target", CreateNewWorkBranch: true,
	}}}
	workspace := t.TempDir()
	if err := checkoutInvocationRepositories(context.Background(), workspace, inv); err != nil {
		t.Fatalf("checkout from the target branch: %v", err)
	}
	if branch := strings.TrimSpace(runGitT(t, workspace, "branch", "--show-current")); branch != "feature/from-target" {
		t.Fatalf("work branch = %q", branch)
	}
	if head, target := strings.TrimSpace(runGitT(t, workspace, "rev-parse", "HEAD")), strings.TrimSpace(runGitT(t, remote, "rev-parse", "refs/heads/release/1.2")); head != target {
		t.Fatalf("head %q, want release/1.2 %q", head, target)
	}

	before := runGitT(t, remote, "for-each-ref", "--format=%(refname)")
	inv.Repositories[0].Ref = "release/missing"
	err := checkoutInvocationRepositories(context.Background(), t.TempDir(), inv)
	if err == nil || !gitwork.IsBaseBranchMissing(err) || gitwork.AgentCanRecoverCheckout(err) {
		t.Fatalf("missing target branch error = %v", err)
	}
	for _, want := range []string{"repository app:", "base branch release/missing does not exist on origin"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not contain %q", err, want)
		}
	}
	if after := runGitT(t, remote, "for-each-ref", "--format=%(refname)"); after != before {
		t.Fatalf("remote refs changed: %q -> %q", before, after)
	}
}

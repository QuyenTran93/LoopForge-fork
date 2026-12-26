package runner

import (
	"context"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
)

// A remote execution machine must not hand a missing epic base branch to the
// first agent: it would recreate the epic branch from the default branch.
func TestCloneRepositoryMissingEpicBaseBranchIsFinal(t *testing.T) {
	remote := bareRemoteWithBaseline(t)
	before := runGitT(t, remote, "for-each-ref", "--format=%(refname)")
	repo := &domain.RunnerRepository{RepositoryID: "repo", CloneURL: remote, Ref: "feature/epic-7", DefaultBranch: "master", WorkBranch: "feature/child", CreateNewWorkBranch: true}
	err := cloneRepository(context.Background(), t.TempDir(), repo)
	if err == nil || !strings.Contains(err.Error(), "base branch feature/epic-7 does not exist on origin") || !strings.Contains(err.Error(), "it is not recreated automatically") {
		t.Fatalf("missing epic branch error = %v", err)
	}
	if gitwork.AgentCanRecoverCheckout(err) {
		t.Fatalf("missing epic branch would fall back to the agent: %v", err)
	}
	if after := runGitT(t, remote, "for-each-ref", "--format=%(refname)"); after != before {
		t.Fatalf("remote refs changed: %q -> %q", before, after)
	}
	// An invocation from a platform that does not send the default branch, and a
	// missing default branch, keep the recoverable raw clone error.
	for _, legacy := range []*domain.RunnerRepository{
		{RepositoryID: "repo", CloneURL: remote, Ref: "feature/epic-7"},
		{RepositoryID: "repo", CloneURL: remote, Ref: "main", DefaultBranch: "main"},
	} {
		err := cloneRepository(context.Background(), t.TempDir(), legacy)
		if err == nil || gitwork.IsBaseBranchMissing(err) || !gitwork.AgentCanRecoverCheckout(err) {
			t.Fatalf("ref %s default %q: error = %v", legacy.Ref, legacy.DefaultBranch, err)
		}
	}
}

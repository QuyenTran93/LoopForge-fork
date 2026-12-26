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

func remoteHeads(t *testing.T, remote string) string {
	t.Helper()
	out, err := gitC(context.Background(), "", "ls-remote", "--heads", remote)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A child issue checks out its parent's epic branch. When that branch is gone
// the checkout fails clearly and never recreates it from the default branch.
func TestPrepareRepositoryMissingEpicBaseBranchFailsWithoutSeeding(t *testing.T) {
	remote := newBranchRemote(t)
	before := remoteHeads(t, remote)
	for _, tc := range []struct {
		name string
		rc   domain.RepositoryContext
	}{
		{"http", domain.RepositoryContext{RepositoryID: "repo", CloneURL: remote, BaseBranch: "feature/epic-7", DefaultBranch: "master"}},
		// A scheduled integration branch other than the epic still is not
		// seeded here: only IntegrateBranch == BaseBranch seeds.
		{"http with other integrate", domain.RepositoryContext{RepositoryID: "repo", CloneURL: remote, BaseBranch: "feature/epic-7", DefaultBranch: "master", IntegrateBranch: "agentflow/integration"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := prepareRepository(context.Background(), filepath.Join(t.TempDir(), "workspace"), tc.rc)
			if err == nil {
				t.Fatal("a missing epic branch was checked out")
			}
			if !errors.Is(err, gitwork.ErrBaseBranchMissing) || gitwork.AgentCanRecoverCheckout(err) {
				t.Fatalf("a missing epic branch must fail the run, not reach the agent fallback: %v", err)
			}
			for _, want := range []string{"base branch feature/epic-7 does not exist on origin", "it is not recreated automatically"} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error %q does not contain %q", err, want)
				}
			}
			if after := remoteHeads(t, remote); after != before {
				t.Fatalf("remote refs changed:\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

// An SSH checkout never seeds a branch either. Without a key the clone fails
// on authentication, which must not be reported as a missing branch; with a
// key, git's "not found in upstream" error goes through the same wrapping
// (TestMissingBaseBranchErrorOnlyWrapsMissingNonDefaultBranch).
func TestPrepareRepositoryEpicBaseBranchOverSSHNeverPushes(t *testing.T) {
	remote := newBranchRemote(t)
	before := remoteHeads(t, remote)
	rc := domain.RepositoryContext{RepositoryID: "repo", Provider: domain.RepositoryProviderSSH, CloneURL: remote, BaseBranch: "feature/epic-7", DefaultBranch: "master"}
	err := prepareRepository(context.Background(), filepath.Join(t.TempDir(), "workspace"), rc)
	if err == nil {
		t.Fatal("SSH checkout without a key succeeded")
	}
	if strings.Contains(err.Error(), "does not exist on origin") || gitwork.IsBaseBranchMissing(err) {
		t.Fatalf("an SSH key error was reported as a missing branch: %v", err)
	}
	if after := remoteHeads(t, remote); after != before {
		t.Fatalf("remote refs changed:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// Scheduled non-epic runs still seed their missing integration branch.
func TestPrepareRepositoryStillSeedsScheduledIntegrateBranch(t *testing.T) {
	ctx := context.Background()
	remote := newBranchRemote(t)
	rc := domain.RepositoryContext{RepositoryID: "repo", CloneURL: remote, BaseBranch: "agentflow/integration", IntegrateBranch: "agentflow/integration", DefaultBranch: "master"}
	if err := prepareRepository(ctx, filepath.Join(t.TempDir(), "workspace"), rc); err != nil {
		t.Fatalf("seed integration branch: %v", err)
	}
	if !strings.Contains(remoteHeads(t, remote), "refs/heads/agentflow/integration") {
		t.Fatal("integration branch was not seeded")
	}
}

// Only a missing branch is reported as missing; a missing default branch and
// other failures keep the raw error.
func TestMissingBaseBranchErrorOnlyWrapsMissingNonDefaultBranch(t *testing.T) {
	rc := domain.RepositoryContext{DefaultBranch: "main"}
	missing := errString("git clone: fatal: Remote branch feature/epic-7 not found in upstream origin")
	if got := missingBaseBranchError(rc, "feature/epic-7", missing); !strings.Contains(got.Error(), "base branch feature/epic-7 does not exist on origin; it is not recreated automatically") {
		t.Fatalf("missing epic branch not explained: %v", got)
	}
	if got := missingBaseBranchError(rc, "main", missing); got != error(missing) {
		t.Fatalf("default branch error rewritten: %v", got)
	}
	auth := errString("git clone: fatal: Authentication failed")
	if got := missingBaseBranchError(rc, "feature/epic-7", auth); got != error(auth) {
		t.Fatalf("auth error rewritten: %v", got)
	}
	if got := missingBaseBranchError(rc, "feature/epic-7", nil); got != nil {
		t.Fatalf("nil error rewritten: %v", got)
	}
	// A missing scheduled integration branch stays recoverable (it is seeded,
	// or the first agent may recover it), also on the SSH early return.
	scheduled := domain.RepositoryContext{DefaultBranch: "main", IntegrateBranch: "agentflow/integration"}
	if got := missingBaseBranchError(scheduled, "agentflow/integration", missing); got != error(missing) {
		t.Fatalf("integration branch error rewritten: %v", got)
	}
}

type errString string

func (e errString) Error() string { return string(e) }

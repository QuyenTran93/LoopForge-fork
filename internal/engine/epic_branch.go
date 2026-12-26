package engine

import (
	"context"
	"fmt"
	"strings"

	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
)

// EnsureRemoteBranch makes branch exist on repository's remote, created from
// the tip of from, using userID's git credentials. It reports whether the
// branch was created; an existing branch is never moved.
func (e *Engine) EnsureRemoteBranch(ctx context.Context, userID int64, repository domain.Repository, branch, from string) (bool, error) {
	rc := domain.RepositoryContext{
		RepositoryID: repository.ID, Provider: repository.Provider, Name: repository.Name,
		GongfengProjectID: repository.GongfengProjectID, WebURL: repository.WebURL, CloneURL: repository.CloneURL,
		BaseBranch: repository.DefaultBranch, DefaultBranch: repository.DefaultBranch, IntegrateBranch: repository.IntegrateBranch,
		LocalPath: repository.LocalPath,
	}
	remote := repositoryCheckoutRemote(rc)
	if remote == "" {
		return false, fmt.Errorf("repository %s has no clone URL", repository.Name)
	}
	if strings.TrimSpace(from) == "" {
		return false, fmt.Errorf("repository %s has no default branch", repository.Name)
	}
	ctx, cancel := context.WithTimeout(ctx, gitwork.EnsureRemoteBranchTimeout)
	defer cancel()
	return gitwork.EnsureRemoteBranch(e.gitContextForRepository(ctx, userID, rc, remote), remote, branch, from)
}

// RemoteBranchExists reports whether branch exists on repository's remote,
// using userID's git credentials.
func (e *Engine) RemoteBranchExists(ctx context.Context, userID int64, repository domain.Repository, branch string) (bool, error) {
	rc := domain.RepositoryContext{
		RepositoryID: repository.ID, Provider: repository.Provider, Name: repository.Name,
		GongfengProjectID: repository.GongfengProjectID, WebURL: repository.WebURL, CloneURL: repository.CloneURL,
		BaseBranch: repository.DefaultBranch, DefaultBranch: repository.DefaultBranch, IntegrateBranch: repository.IntegrateBranch,
		LocalPath: repository.LocalPath,
	}
	remote := repositoryCheckoutRemote(rc)
	if remote == "" {
		return false, fmt.Errorf("repository %s has no clone URL", repository.Name)
	}
	ctx, cancel := context.WithTimeout(ctx, gitwork.EnsureRemoteBranchTimeout)
	defer cancel()
	return gitwork.RemoteBranchExists(e.gitContextForRepository(ctx, userID, rc, remote), remote, branch)
}

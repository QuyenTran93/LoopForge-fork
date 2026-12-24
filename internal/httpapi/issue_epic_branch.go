package httpapi

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"agentflow/internal/domain"
)

// ensureRemoteBranchFunc creates branch on repository's remote from the tip of
// from with userID's credentials, reporting whether it was created.
type ensureRemoteBranchFunc func(ctx context.Context, userID int64, repository domain.Repository, branch, from string) (bool, error)

type epicBranchTarget struct {
	repository domain.Repository
	branch     string
	parent     bool // recorded on the saved issue's parent, not on the issue
}

// ensureEpicBranches makes sure every repository of an epic (a requirement
// with children) has its epic branch on the remote and records it in the
// epic's RepositoryBranches. It covers v itself when v has children, and v's
// parent when v is a child. Branches v already has are recorded in v; the
// parent's new branches are returned as parentUpdate for the caller to store
// after v. Repositories that already have a recorded branch are never touched,
// so a deleted epic branch is not recreated. Invalid names fail the whole save
// before any push; unreachable remotes only produce warnings.
func (h issuesHandlers) ensureEpicBranches(c *gin.Context, v *domain.Issue) (*domain.Issue, []string, error) {
	var targets []epicBranchTarget
	var parent domain.Issue
	if strings.TrimSpace(v.ID) != "" && h.issueHasChildren(*v) {
		if stored, ok := h.repo.Issue(v.ID); ok && stored.Number > 0 {
			planned, err := h.epicBranchTargets(stored.Number, *v, false)
			if err != nil {
				return nil, nil, err
			}
			targets = append(targets, planned...)
		}
	}
	if parentID := strings.TrimSpace(v.ParentID); parentID != "" && parentID != v.ID {
		if stored, ok := h.repo.Issue(parentID); ok && stored.Number > 0 && stored.ProjectID == v.ProjectID {
			parent = stored
			planned, err := h.epicBranchTargets(stored.Number, stored, true)
			if err != nil {
				return nil, nil, err
			}
			targets = append(targets, planned...)
		}
	}
	if len(targets) == 0 || h.ensureRemoteBranch == nil {
		return nil, nil, nil
	}
	var userID int64
	if user, ok := h.requestUser(c.Request, true); ok && user != nil {
		userID = user.ID
	}
	own, parentBranches := map[string]string{}, map[string]string{}
	var warnings []string
	for _, target := range targets {
		repository := target.repository
		if _, err := h.ensureRemoteBranch(c.Request.Context(), userID, repository, target.branch, strings.TrimSpace(repository.DefaultBranch)); err != nil {
			log.Printf("ensure epic branch %s on repository %s: %v", target.branch, repository.ID, err)
			warnings = append(warnings, fmt.Sprintf("Repository %s: epic branch %s could not be created or verified on the remote (remote unreachable or credentials missing); it was not recorded", repository.Name, target.branch))
			continue
		}
		if target.parent {
			parentBranches[repository.ID] = target.branch
		} else {
			own[repository.ID] = target.branch
		}
	}
	if len(own) > 0 {
		recordIssueRepositoryBranches(v, own)
	}
	if len(parentBranches) == 0 {
		return nil, warnings, nil
	}
	recordIssueRepositoryBranches(&parent, parentBranches)
	return &parent, warnings, nil
}

func (h issuesHandlers) issueHasChildren(issue domain.Issue) bool {
	for _, other := range h.repo.ProjectIssues(issue.ProjectID) {
		if other.ID != issue.ID && strings.TrimSpace(other.ParentID) == issue.ID {
			return true
		}
	}
	return false
}

// epicBranchTargets lists the bound repositories of epic that have no branch
// recorded yet, with their validated epic branch names.
func (h issuesHandlers) epicBranchTargets(number int, epic domain.Issue, parent bool) ([]epicBranchTarget, error) {
	var targets []epicBranchTarget
	for _, id := range h.issueBoundRepositoryIDs(epic) {
		if epic.WorkBranchForRepository(id) != "" {
			continue
		}
		repository, ok := h.repo.Repository(id)
		if !ok || repository.ProjectID != epic.ProjectID {
			continue
		}
		branch, err := domain.EpicBranchName(number, repository)
		if err == nil && issueSharedBranch(branch, repository) {
			err = fmt.Errorf("epic branch %s is a shared branch", branch)
		}
		if err != nil {
			return nil, HTTPError{Status: http.StatusBadRequest, Message: fmt.Sprintf("Repository %s: %v; adjust the repository work-branch prefix", repository.Name, err)}
		}
		targets = append(targets, epicBranchTarget{repository: repository, branch: branch, parent: parent})
	}
	return targets, nil
}

func (h issuesHandlers) issueBoundRepositoryIDs(issue domain.Issue) []string {
	ids := issue.EffectiveRepositoryIDs()
	if len(ids) == 0 {
		if project, ok := h.repo.Project(issue.ProjectID); ok && strings.TrimSpace(project.DefaultRepositoryID) != "" {
			ids = []string{strings.TrimSpace(project.DefaultRepositoryID)}
		}
	}
	return ids
}

// recordIssueRepositoryBranches adds branches for repositories that have none
// yet, keeping every recorded branch, and keeps BaseBranch in step for a
// single repository.
func recordIssueRepositoryBranches(issue *domain.Issue, added map[string]string) bool {
	ids := issue.EffectiveRepositoryIDs()
	branches := make(map[string]string, len(ids))
	changed := false
	for _, id := range ids {
		if branch := issue.WorkBranchForRepository(id); branch != "" {
			branches[id] = branch
		} else if branch := added[id]; branch != "" {
			branches[id] = branch
			changed = true
		}
	}
	if !changed {
		return false
	}
	issue.RepositoryBranches = branches
	issue.BaseBranch = ""
	if len(ids) == 1 {
		issue.BaseBranch = branches[ids[0]]
	}
	return true
}

// storeParentEpicBranches records the parent's new epic branches without
// overwriting a branch set concurrently.
func (h issuesHandlers) storeParentEpicBranches(c *gin.Context, update *domain.Issue) error {
	if update == nil {
		return nil
	}
	added := make(map[string]string, len(update.RepositoryBranches))
	for id, branch := range update.RepositoryBranches {
		added[id] = branch
	}
	_, err := h.repo.PatchIssue(update.ID, func(parent *domain.Issue) error {
		before := *parent
		if recordIssueRepositoryBranches(parent, added) {
			if detail, changes := issueChangeDetail(before, *parent); len(changes) != 0 {
				h.recordIssueOperation(c, parent, "update", detail, changes...)
			}
		}
		return nil
	})
	return err
}

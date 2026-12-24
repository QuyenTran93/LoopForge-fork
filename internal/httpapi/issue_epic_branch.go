package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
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
}

// epicBranchPlan lists the epic branches a save still has to create and
// record: on the saved issue itself when it has children, and on its parent
// when it is a child.
type epicBranchPlan struct {
	own      []epicBranchTarget
	parentID string
	parent   []epicBranchTarget
}

func (p epicBranchPlan) empty() bool { return len(p.own) == 0 && len(p.parent) == 0 }

// planEpicBranches validates the epic branch names of v (when v has children)
// and of v's parent (when v is a child) without touching any remote, so an
// invalid or shared name fails the save before anything is pushed or stored.
// Repositories that already have a recorded branch are skipped, so a deleted
// epic branch is never recreated by a save.
func (h issuesHandlers) planEpicBranches(v domain.Issue) (epicBranchPlan, error) {
	var plan epicBranchPlan
	if strings.TrimSpace(v.ID) != "" && h.issueHasChildren(v) {
		if stored, ok := h.repo.Issue(v.ID); ok && stored.Number > 0 {
			targets, err := h.epicBranchTargets(stored.Number, v)
			if err != nil {
				return epicBranchPlan{}, err
			}
			plan.own = targets
		}
	}
	if parentID := strings.TrimSpace(v.ParentID); parentID != "" && parentID != v.ID {
		if stored, ok := h.repo.Issue(parentID); ok && stored.Number > 0 && stored.ProjectID == v.ProjectID {
			targets, err := h.epicBranchTargets(stored.Number, stored)
			if err != nil {
				return epicBranchPlan{}, err
			}
			plan.parentID, plan.parent = stored.ID, targets
		}
	}
	return plan, nil
}

// applyEpicBranches runs after the issue is stored: it makes sure each planned
// epic branch exists on its remote and records it on the issue (issueID) or on
// its parent with PatchIssue, keeping any branch recorded meanwhile. Remote and
// storage failures never fail the save; they come back as warnings.
func (h issuesHandlers) applyEpicBranches(c *gin.Context, plan epicBranchPlan, issueID string) []string {
	if plan.empty() || h.ensureRemoteBranch == nil {
		return nil
	}
	var userID int64
	if user, ok := h.requestUser(c.Request, true); ok && user != nil {
		userID = user.ID
	}
	var warnings []string
	ensure := func(targets []epicBranchTarget) map[string]string {
		added := map[string]string{}
		for _, target := range targets {
			repository := target.repository
			if _, err := h.ensureRemoteBranch(c.Request.Context(), userID, repository, target.branch, strings.TrimSpace(repository.DefaultBranch)); err != nil {
				log.Printf("ensure epic branch %s on repository %s: %v", target.branch, repository.ID, err)
				warnings = append(warnings, fmt.Sprintf("Repository %s: epic branch %s could not be created or verified on the remote (remote unreachable or credentials missing); it was not recorded", repository.Name, target.branch))
				continue
			}
			added[repository.ID] = target.branch
		}
		return added
	}
	if added := ensure(plan.own); len(added) > 0 {
		if err := h.storeEpicBranches(c, issueID, added); err != nil {
			log.Printf("record epic branches on issue %s: %v", issueID, err)
			warnings = append(warnings, fmt.Sprintf("Epic branches were created but could not be recorded on this issue: %s", epicBranchList(added)))
		}
	}
	if added := ensure(plan.parent); len(added) > 0 {
		if err := h.storeEpicBranches(c, plan.parentID, added); err != nil {
			log.Printf("record epic branches on parent issue %s: %v", plan.parentID, err)
			warnings = append(warnings, fmt.Sprintf("Epic branches were created but could not be recorded on the parent issue: %s", epicBranchList(added)))
		}
	}
	return warnings
}

func epicBranchList(added map[string]string) string {
	branches := make([]string, 0, len(added))
	for _, branch := range added {
		if !slices.Contains(branches, branch) {
			branches = append(branches, branch)
		}
	}
	slices.Sort(branches)
	return strings.Join(branches, ", ")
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
func (h issuesHandlers) epicBranchTargets(number int, epic domain.Issue) ([]epicBranchTarget, error) {
	// Older intake and tracker sync stored the repository default as
	// BaseBranch; that is not an epic branch.
	h.normalizeLegacyIssueBaseBranch(&epic)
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
		targets = append(targets, epicBranchTarget{repository: repository, branch: branch})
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

// errEpicBranchesUnchanged skips the write when nothing new is recorded.
var errEpicBranchesUnchanged = errors.New("epic branches unchanged")

// recordIssueRepositoryBranches adds branches for bound repositories that have
// none yet, keeping every recorded branch, and keeps BaseBranch in step for a
// single repository. An issue bound only through the project default
// repository gets that repository bound explicitly, so the recorded branch is
// read back for the same repository it was created on.
func (h issuesHandlers) recordIssueRepositoryBranches(issue *domain.Issue, added map[string]string) bool {
	next := *issue
	h.normalizeLegacyIssueBaseBranch(&next)
	ids := h.issueBoundRepositoryIDs(next)
	branches := make(map[string]string, len(ids))
	changed := false
	for _, id := range ids {
		if branch := next.WorkBranchForRepository(id); branch != "" {
			branches[id] = branch
		} else if branch := added[id]; branch != "" {
			branches[id] = branch
			changed = true
		}
	}
	if !changed {
		return false
	}
	if len(next.EffectiveRepositoryIDs()) == 0 {
		next.RepositoryIDs = ids
		next.RepositoryID = ids[0]
	}
	next.RepositoryBranches = branches
	next.BaseBranch = ""
	if len(ids) == 1 {
		next.BaseBranch = branches[ids[0]]
	}
	*issue = next
	return true
}

// storeEpicBranches records new epic branches on the stored issue without
// overwriting fields or branches changed concurrently, and audits the change.
func (h issuesHandlers) storeEpicBranches(c *gin.Context, issueID string, added map[string]string) error {
	_, err := h.repo.PatchIssue(issueID, func(issue *domain.Issue) error {
		before := *issue
		if !h.recordIssueRepositoryBranches(issue, added) {
			return errEpicBranchesUnchanged
		}
		if detail, changes := issueChangeDetail(before, *issue); len(changes) != 0 {
			h.recordIssueOperation(c, issue, "update", detail, changes...)
		}
		return nil
	})
	if errors.Is(err, errEpicBranchesUnchanged) {
		return nil
	}
	return err
}

package httpapi

import (
	"fmt"
	"net/http"
	"strings"

	"agentflow/internal/domain"
)

// epicRole is the part an issue plays in an epic for dispatch.
type epicRole int

const (
	// epicRoleNone: the issue is neither an epic nor part of one.
	epicRoleNone epicRole = iota
	// epicRoleParent: the issue has children; it continues its epic branch
	// (recorded as its own work branch) and targets the default branch.
	epicRoleParent
	// epicRoleChild: the issue belongs to an epic; it starts from and targets
	// the parent's epic branch.
	epicRoleChild
)

// issueEpicRole decides whether issue dispatches as an epic parent, an epic
// child or neither. An issue that has children plays the parent role even when
// it also has a parent (nested epics are not supported yet). For a child it
// returns the stored parent. Without AGENTFLOW_EPIC_BRANCHES, children keep the
// non-epic dispatch, because no epic branch is created for their parent.
func issueEpicRole(d *deps, issue domain.Issue) (epicRole, domain.Issue) {
	for _, other := range d.repo.ProjectIssues(issue.ProjectID) {
		if other.ID != issue.ID && strings.TrimSpace(other.ParentID) == issue.ID {
			return epicRoleParent, domain.Issue{}
		}
	}
	parentID := strings.TrimSpace(issue.ParentID)
	if !d.epicBranchesEnabled || parentID == "" || parentID == issue.ID {
		return epicRoleNone, domain.Issue{}
	}
	parent, ok := d.repo.Issue(parentID)
	if !ok || parent.ProjectID != issue.ProjectID {
		return epicRoleNone, domain.Issue{}
	}
	return epicRoleChild, parent
}

// parentEpicBranches resolves the parent's epic branch for every repository a
// child runs on. A repository without one fails the dispatch with 409, since
// the child would otherwise target the default branch.
func parentEpicBranches(parent domain.Issue, repositories []domain.Repository) (map[string]string, error) {
	branches := make(map[string]string, len(repositories))
	for _, repository := range repositories {
		epic := parent.WorkBranchForRepository(repository.ID)
		if epic == "" {
			return nil, HTTPError{http.StatusConflict, fmt.Sprintf("Parent issue #%d has no epic branch for repository %s; save the parent issue with repositories bound first", parent.Number, epicRepositoryName(repository))}
		}
		branches[repository.ID] = epic
	}
	return branches, nil
}

// childWorkBranchOnEpic rejects a child work branch (manual or from a deferred
// run) equal to its parent's epic branch: the epic branch is shared by every
// child and only receives their merge requests.
func childWorkBranchOnEpic(repository domain.Repository, workBranch, epic string) error {
	if workBranch != "" && workBranch == epic {
		return HTTPError{http.StatusBadRequest, fmt.Sprintf("Repository %s: work branch %s is the parent's epic branch, which is shared by its child issues; choose another work branch", epicRepositoryName(repository), workBranch)}
	}
	return nil
}

// epicChildContextLine is the prompt line telling the agent that its MR
// targets the epic branch rather than the default branch.
func epicChildContextLine(parent domain.Issue, rc domain.RepositoryContext) string {
	return fmt.Sprintf("\n  - this issue is part of epic #%d; its MR targets the epic branch %s, not %s", parent.Number, rc.BaseBranch, rc.DefaultBranch)
}

func epicRepositoryName(repository domain.Repository) string {
	if name := strings.TrimSpace(repository.Name); name != "" {
		return name
	}
	return repository.ID
}

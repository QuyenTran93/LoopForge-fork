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

// issueEpicRole decides whether issue dispatches as an epic child. Only an
// issue with a parent can be one, so any other issue returns epicRoleNone
// without reading the project's issues. A child that has children of its own
// plays the parent role (nested epics are not supported yet). For a child it
// returns the stored parent. Without AGENTFLOW_EPIC_BRANCHES, children keep the
// non-epic dispatch, because no epic branch is created for their parent.
func issueEpicRole(d *deps, issue domain.Issue) (epicRole, domain.Issue) {
	parentID := strings.TrimSpace(issue.ParentID)
	if !d.epicBranchesEnabled || parentID == "" || parentID == issue.ID {
		return epicRoleNone, domain.Issue{}
	}
	parent, ok := d.repo.Issue(parentID)
	if !ok || parent.ProjectID != issue.ProjectID {
		return epicRoleNone, domain.Issue{}
	}
	for _, other := range d.repo.ProjectIssues(issue.ProjectID) {
		if other.ID != issue.ID && strings.TrimSpace(other.ParentID) == issue.ID {
			return epicRoleParent, domain.Issue{}
		}
	}
	return epicRoleChild, parent
}

// isEpicChild reports whether issue dispatches on its parent's epic branch,
// so it ignores the repository's scheduled integration branch.
func isEpicChild(d *deps, issue domain.Issue) bool {
	role, _ := issueEpicRole(d, issue)
	return role == epicRoleChild
}

// parentEpicBranches resolves the parent's epic branch for every repository a
// child runs on. The dispatch fails with 409 when the parent is finished (its
// epic branch has been merged and may be gone), when a repository has no epic
// branch (the child would otherwise target the default branch), or when the
// parent's branch is a shared main or integration branch (the child would
// target it directly).
func parentEpicBranches(parent domain.Issue, repositories []domain.Repository) (map[string]string, error) {
	if parent.Completed() || strings.EqualFold(strings.TrimSpace(parent.Status), "cancelled") {
		return nil, HTTPError{http.StatusConflict, fmt.Sprintf("Parent issue #%d is %s; its epic branch no longer receives child merge requests. Reopen the parent issue or detach this issue from it", parent.Number, strings.ToLower(strings.TrimSpace(parent.Status)))}
	}
	branches := make(map[string]string, len(repositories))
	for _, repository := range repositories {
		epic := parent.WorkBranchForRepository(repository.ID)
		if epic == "" {
			return nil, HTTPError{http.StatusConflict, fmt.Sprintf("Parent issue #%d has no epic branch for repository %s; save the parent issue with repositories bound first", parent.Number, epicRepositoryName(repository))}
		}
		if issueSharedBranch(epic, repository) {
			return nil, HTTPError{http.StatusConflict, fmt.Sprintf("Parent issue #%d uses the shared branch %s as its epic branch for repository %s; set a dedicated feature branch on the parent issue", parent.Number, epic, epicRepositoryName(repository))}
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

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
	// epicRoleChild: the issue belongs to an epic; it starts from and targets
	// the parent's epic branch.
	epicRoleChild
	// epicRoleMiddle: the issue belongs to an epic and has children of its
	// own (a nested epic). It continues its own epic branch (recorded as its
	// work branch), which was cut from the parent's epic branch, and targets
	// the parent's epic branch.
	epicRoleMiddle
)

// issueEpicRole decides whether issue dispatches on its parent's epic branch.
// Only an issue with a parent can, so any other issue (including a top-level
// epic, which targets the default branch) returns epicRoleNone without reading
// the project's issues. A child that has children of its own is a middle epic.
// For a child or a middle epic it returns the stored parent. Without
// AGENTFLOW_EPIC_BRANCHES, children keep the non-epic dispatch, because no
// epic branch is created for their parent.
func issueEpicRole(d *deps, issue domain.Issue) (epicRole, domain.Issue) {
	return epicRoleWith(d, issue, func(projectID string) map[string]bool {
		return projectParentIDs(d.repo.ProjectIssues(projectID))
	})
}

// epicRoleWith is issueEpicRole with parentIDs returning the IDs of the
// project's issues that have children; it is only called for an issue whose
// parent exists in the same project.
func epicRoleWith(d *deps, issue domain.Issue, parentIDs func(projectID string) map[string]bool) (epicRole, domain.Issue) {
	parentID := strings.TrimSpace(issue.ParentID)
	if !d.epicBranchesEnabled || parentID == "" || parentID == issue.ID {
		return epicRoleNone, domain.Issue{}
	}
	parent, ok := d.repo.Issue(parentID)
	if !ok || parent.ProjectID != issue.ProjectID {
		return epicRoleNone, domain.Issue{}
	}
	if parentIDs(issue.ProjectID)[issue.ID] {
		return epicRoleMiddle, parent
	}
	return epicRoleChild, parent
}

// onParentEpic reports a role that starts from and targets the parent's epic
// branch.
func (r epicRole) onParentEpic() bool { return r == epicRoleChild || r == epicRoleMiddle }

// projectParentIDs returns the IDs of the issues that have at least one child.
func projectParentIDs(issues []domain.Issue) map[string]bool {
	out := map[string]bool{}
	for _, issue := range issues {
		if parentID := strings.TrimSpace(issue.ParentID); parentID != "" && parentID != issue.ID {
			out[parentID] = true
		}
	}
	return out
}

// epicChildIDs returns the IDs of the issues that dispatch on their parent's
// epic branch (children and middle epics), so they ignore the repository's scheduled integration branch.
// It reads each project's issues at most once for the whole batch (a scheduled
// execution checks every matched issue).
func epicChildIDs(d *deps, issues []domain.Issue) map[string]bool {
	if !d.epicBranchesEnabled {
		return nil
	}
	byProject := map[string]map[string]bool{}
	parentIDs := func(projectID string) map[string]bool {
		ids, ok := byProject[projectID]
		if !ok {
			ids = projectParentIDs(d.repo.ProjectIssues(projectID))
			byProject[projectID] = ids
		}
		return ids
	}
	out := map[string]bool{}
	for _, issue := range issues {
		if role, _ := epicRoleWith(d, issue, parentIDs); role.onParentEpic() {
			out[issue.ID] = true
		}
	}
	return out
}

// parentEpicBranches resolves the parent's epic branch for every repository a
// child (or a middle epic) runs on. The dispatch fails with 409 when the parent is finished (its
// epic branch has been merged and may be gone), when a repository has no epic
// branch (the child would otherwise target the default branch), or when the
// parent's branch is a shared main or integration branch (the child would
// target it directly).
func parentEpicBranches(parent domain.Issue, repositories []domain.Repository) (map[string]string, error) {
	return parentEpicBranchesWith(parent, repositories, nil)
}

// parentEpicBranchesWith is parentEpicBranches where planned holds, per
// repository, an epic branch of parent that is not recorded yet but is created
// by the same save before it is used.
func parentEpicBranchesWith(parent domain.Issue, repositories []domain.Repository, planned map[string]string) (map[string]string, error) {
	if state, advice := epicParentFinishedState(parent); state != "" {
		return nil, HTTPError{http.StatusConflict, fmt.Sprintf("Parent issue #%d is %s; its epic branch no longer receives child merge requests. %s", parent.Number, state, advice)}
	}
	branches := make(map[string]string, len(repositories))
	for _, repository := range repositories {
		epic := parent.WorkBranchForRepository(repository.ID)
		if epic == "" {
			epic = planned[repository.ID]
		}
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

// epicParentFinishedState describes a parent epic that is finished, with the
// advice that fits that state, or returns "" while it still receives child
// merge requests. A parent closed on its tracker counts even when the local
// status lags behind, and so does a parent whose delivery (the epic MR into the
// default branch) is merged: reopening such a parent locally would not bring
// its epic branch back, so the child is pointed to another epic instead.
func epicParentFinishedState(parent domain.Issue) (state, advice string) {
	switch {
	case parent.GongfengClosed() || parent.TrackerClosed():
		return "closed in its tracker", "Reopen the parent issue in its tracker, or detach this issue from it"
	case parent.DeliveryLocked():
		return "delivered (its merge request is merged)", "Detach this issue from it, or move it under an open epic issue"
	case epicIssueFinished(parent):
		return strings.ToLower(strings.TrimSpace(parent.Status)), "Reopen the parent issue or detach this issue from it"
	}
	return "", ""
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

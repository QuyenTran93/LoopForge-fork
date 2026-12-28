package httpapi

import (
	"fmt"
	"net/http"
	"sort"
	"strings"

	"agentflow/internal/domain"
)

// normalizeIssueTargetBranches validates the MR target branches an issue
// selected (see domain.Issue.TargetBranches) against its bound repositories
// and drops blank entries. A target must be a valid branch name of a bound
// repository and must differ from that repository's existing work branch: an
// MR cannot target its own source branch. Whether the branch exists on the
// remote is only checked when a run checks it out, which then fails instead of
// falling back to the default branch.
func normalizeIssueTargetBranches(issue *domain.Issue, repositories []domain.Repository) error {
	if issue.TargetBranches == nil {
		return nil
	}
	bound := make(map[string]domain.Repository, len(repositories))
	for _, repository := range repositories {
		bound[repository.ID] = repository
	}
	ids := make([]string, 0, len(issue.TargetBranches))
	for id := range issue.TargetBranches {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	targets := make(map[string]string, len(ids))
	for _, id := range ids {
		repository, ok := bound[strings.TrimSpace(id)]
		if !ok {
			return fmt.Errorf("The MR target branch specifies a code repository %s that is not bound to this issue", id)
		}
		branch := strings.TrimSpace(issue.TargetBranches[id])
		if branch == "" {
			continue
		}
		if !domain.ValidGitBranchName(branch) {
			return fmt.Errorf("Repository %s: the MR target branch name %s is invalid, please fill in an existing branch name such as release/1.2", epicRepositoryName(repository), branch)
		}
		if work := issue.WorkBranchForRepository(repository.ID); work != "" && work == branch {
			return fmt.Errorf("Repository %s: the MR target branch %s is the same as the existing work branch to continue; an MR cannot target its own source branch. Choose another MR target branch or clear one of them", epicRepositoryName(repository), branch)
		}
		targets[repository.ID] = branch
	}
	issue.TargetBranches = targets
	if len(targets) == 0 {
		issue.TargetBranches = nil
	}
	return nil
}

// keepIssueTargetBranches keeps, on an edit that did not send targetBranches,
// the stored targets of repositories that stay bound. ids are the issue's
// repositories (the project default when none is bound).
func keepIssueTargetBranches(issue *domain.Issue, previous domain.Issue, ids []string) {
	issue.TargetBranches = nil
	for _, id := range ids {
		if branch := previous.TargetBranchForRepository(id); branch != "" {
			if issue.TargetBranches == nil {
				issue.TargetBranches = map[string]string{}
			}
			issue.TargetBranches[id] = branch
		}
	}
}

// issueRepositoryIDsOrDefault lists the issue's repositories, or the project
// default repository when none is bound (as bindIssueRepositories does).
func (h issuesHandlers) issueRepositoryIDsOrDefault(issue domain.Issue) []string {
	ids := issue.EffectiveRepositoryIDs()
	if len(ids) == 0 {
		if project, ok := h.repo.Project(issue.ProjectID); ok && strings.TrimSpace(project.DefaultRepositoryID) != "" {
			ids = []string{strings.TrimSpace(project.DefaultRepositoryID)}
		}
	}
	return ids
}

// epicTargetParent returns the parent epic whose epic branch the issue's MR
// targets: with AGENTFLOW_EPIC_BRANCHES enabled, the stored parent in the
// same project (the dispatch rule of issueEpicRole).
func (h issuesHandlers) epicTargetParent(issue domain.Issue) (domain.Issue, bool) {
	parentID := strings.TrimSpace(issue.ParentID)
	if !h.epicBranchesEnabled || parentID == "" || parentID == issue.ID {
		return domain.Issue{}, false
	}
	parent, ok := h.repo.Issue(parentID)
	if !ok || parent.ProjectID != issue.ProjectID {
		return domain.Issue{}, false
	}
	return parent, true
}

// applyEpicChildTargetBranches enforces that a child of an epic always
// targets its parent's epic branch. A target sent for a child must name that
// epic branch (it is then redundant and not stored); any other value is
// refused with 400. A stored target of an issue that becomes (or already is)
// a child no longer applies: it is dropped and the save warns about it.
// provided reports whether the request sent targetBranches.
func (h issuesHandlers) applyEpicChildTargetBranches(issue *domain.Issue, existing domain.Issue, found, provided bool) ([]string, error) {
	parent, ok := h.epicTargetParent(*issue)
	if !ok {
		return nil, nil
	}
	if provided {
		ids := make([]string, 0, len(issue.TargetBranches))
		for id := range issue.TargetBranches {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			branch := strings.TrimSpace(issue.TargetBranches[id])
			epic := parent.WorkBranchForRepository(id)
			// The stored target the client sent back unchanged (e.g. a full
			// issue saved while attaching it to an epic) is not a new choice:
			// it is cleared below with a warning, as when it is omitted.
			if branch == "" || branch == epic || (found && branch == existing.TargetBranchForRepository(id)) {
				continue
			}
			name := id
			if repository, found := h.repo.Repository(id); found {
				name = epicRepositoryName(repository)
			}
			if epic == "" {
				return nil, HTTPError{http.StatusBadRequest, fmt.Sprintf("Repository %s: this issue is a child of epic #%d, so its MR always targets the parent's epic branch and cannot target %s; clear the MR target branch", name, parent.Number, branch)}
			}
			return nil, HTTPError{http.StatusBadRequest, fmt.Sprintf("Repository %s: this issue is a child of epic #%d, so its MR always targets the epic branch %s and cannot target %s; clear the MR target branch", name, parent.Number, epic, branch)}
		}
	}
	issue.TargetBranches = nil
	if !found || len(existing.TargetBranches) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(existing.TargetBranches))
	for id := range existing.TargetBranches {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		branch := existing.TargetBranchForRepository(id)
		if branch == "" {
			continue
		}
		name := id
		if repository, found := h.repo.Repository(id); found {
			name = epicRepositoryName(repository)
		}
		parts = append(parts, name+": "+branch)
	}
	if len(parts) == 0 {
		return nil, nil
	}
	return []string{fmt.Sprintf("This issue is a child of epic #%d, so its MR targets the parent's epic branch; the MR target branch selected before (%s) no longer applies and was cleared", parent.Number, strings.Join(parts, ", "))}, nil
}

// issueTargetBranchWorkConflict refuses a dispatch whose work branch (selected
// or pushed by a deferred run) is the MR target branch the issue selected.
func issueTargetBranchWorkConflict(repository domain.Repository, workBranch, target string) error {
	if workBranch != "" && workBranch == target {
		return HTTPError{http.StatusBadRequest, fmt.Sprintf("Repository %s: the work branch %s is the issue's MR target branch; an MR cannot target its own source branch. Change the MR target branch or the existing work branch", epicRepositoryName(repository), workBranch)}
	}
	return nil
}

// issueTargetBranchContextLine is the prompt line telling the agent that its
// MR targets the branch selected on the issue rather than the default branch.
// A continued work branch (selected on the issue or pushed by a deferred run)
// already exists, so it is not cut from the target branch again.
func issueTargetBranchContextLine(rc domain.RepositoryContext) string {
	if rc.RequireExistingWorkBranch {
		return fmt.Sprintf("\n  - MR target branch selected on this issue: %s; the run continues the existing work branch %s and its MR targets %s, not the repository default branch %s", rc.BaseBranch, rc.WorkBranch, rc.BaseBranch, rc.DefaultBranch)
	}
	return fmt.Sprintf("\n  - MR target branch selected on this issue: %s; the work branch starts from origin/%s and its MR targets %s, not the repository default branch %s", rc.BaseBranch, rc.BaseBranch, rc.BaseBranch, rc.DefaultBranch)
}

// guardEpicTargetBranchChange refuses with 409 a save that changes the MR
// target branch of a repository in which the top-level epic v keeps its epic
// branch: that branch was cut from its recorded source (the default branch,
// the MR target branch selected before, or a former parent's epic branch), so
// merging it into the new target would carry that source's work along, and
// the branch is not cut again for the new target. Clearing the epic branch
// (clearEpicBranches: true after deleting it on the remote) or picking a
// different branch lets the change through. A target equal to the recorded
// source (e.g. the default branch for a branch cut from it) is allowed.
// Children of an epic do not keep a target of their own (see
// applyEpicChildTargetBranches) and are not checked.
func (h issuesHandlers) guardEpicTargetBranchChange(v, existing domain.Issue) error {
	if !h.epicBranchesEnabled || existing.Number <= 0 {
		return nil
	}
	if _, child := h.epicTargetParent(v); child {
		return nil
	}
	h.normalizeLegacyIssueBaseBranch(&existing)
	hasChildren := h.issueHasChildren(v)
	var list []string
	for _, id := range h.issueBoundRepositoryIDs(v) {
		before, after := existing.TargetBranchForRepository(id), v.TargetBranchForRepository(id)
		if before == after {
			continue
		}
		branch := v.WorkBranchForRepository(id)
		if branch == "" || branch != existing.WorkBranchForRepository(id) {
			continue
		}
		from, known := existing.EpicBranchIntentFor(id, branch)
		if !known {
			// An epic branch the platform did not record a source for was
			// cut from the default branch while the epic was top-level.
			if !hasChildren || !recordedEpicBranchName(existing.Number, branch) {
				continue
			}
			from = ""
		}
		repository, ok := h.repo.Repository(id)
		if !ok {
			continue
		}
		source := after
		if source == strings.TrimSpace(repository.DefaultBranch) {
			source = ""
		}
		if source == from {
			continue
		}
		cut, next := from, after
		if cut == "" {
			cut = "the default branch " + strings.TrimSpace(repository.DefaultBranch)
		}
		if next == "" {
			next = "the default branch " + strings.TrimSpace(repository.DefaultBranch)
		}
		list = append(list, fmt.Sprintf("%s (repository %s, cut from %s; new MR target %s)", branch, epicRepositoryName(repository), cut, next))
	}
	if len(list) == 0 {
		return nil
	}
	sort.Strings(list)
	return HTTPError{http.StatusConflict, fmt.Sprintf("Issue #%d keeps the epic branch %s; changing its MR target branch would merge the work of the branch it was cut from into the new target, and the epic branch is not cut again. Keep the MR target branch, or merge the epic branch if needed, delete it on the remote and save with the new MR target branch and clearEpicBranches: true to cut a new one from the new target (or pick a different branch)", existing.Number, strings.Join(list, ", "))}
}

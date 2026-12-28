package httpapi

import (
	"fmt"
	"net/http"
	"sort"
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

// deferredIssueIsEpic reports whether issue, about to rerun a deferred LOOP,
// has children now (a middle epic, or a top-level epic). With
// AGENTFLOW_EPIC_BRANCHES disabled no epic branch is recorded for it, so the
// rerun keeps continuing the deferred run's work branch.
func deferredIssueIsEpic(d *deps, issue domain.Issue, role epicRole) bool {
	if !d.epicBranchesEnabled {
		return false
	}
	if role == epicRoleMiddle {
		return true
	}
	return projectParentIDs(d.repo.ProjectIssues(issue.ProjectID))[issue.ID]
}

// deferredEpicBranchConflict refuses the rerun of a deferred LOOP of an issue
// that gained children meanwhile: the rerun would continue the work branch the
// deferred run pushed instead of the recorded epic branch, leaving out the
// children's merged work. A scheduled job skips it (see
// schedule.IsEpicDispatchRefusal).
func deferredEpicBranchConflict(issue domain.Issue, repository domain.Repository, epic, deferred string) error {
	return HTTPError{http.StatusConflict, fmt.Sprintf("Issue #%d has children now and records the epic branch %s for repository %s, but its deferred LOOP pushed the work branch %s; its deferred rerun would leave out the children's merged work. Merge %s into %s if needed, then rerun the LOOP explicitly, which continues on %s", issue.Number, epic, epicRepositoryName(repository), deferred, deferred, epic, epic)}
}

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

// middleEpicParentFinished refuses with 409 the dispatch of the middle epic
// issue whose parent is finished, with advice that matches guardEpicReparent:
// once the parent's work reached the default branch (its delivery MRs and
// every ancestor's are merged, see epicDeliveredToDefault), or the epic keeps
// only branches cut from the default branch, the epic may be detached or moved
// as is; when the parent's work only reached the grandparent's epic branch
// (see epicWorkReaches) it may move under the grandparent; otherwise (done or
// closed without a merge, cancelled, or an MR still open) its recorded epic
// branch still holds the parent's work and has to be merged if needed and
// deleted before the move.
func middleEpicParentFinished(d *deps, issue, parent domain.Issue, repositories []domain.Repository) error {
	state, _ := epicParentFinishedState(parent)
	if state == "" {
		return nil
	}
	// Like guardEpicReparent (see reparentKeptBranches), a legacy BaseBranch
	// holding the repository default is not an epic branch: such a repository
	// keeps no branch cut from the parent.
	h := issuesHandlers{deps: d}
	h.normalizeLegacyIssueBaseBranch(&issue)
	h.normalizeLegacyIssueBaseBranch(&parent)
	var repositoryIDs []string
	recorded := false
	// recut is set when a recorded branch was cut from a parent epic branch
	// recut since: the parent's delivery does not cover its old base.
	recut := false
	for _, repository := range repositories {
		branch := issue.WorkBranchForRepository(repository.ID)
		if branch == "" || issueSharedBranch(branch, repository) {
			continue
		}
		recorded = true
		// Like guardEpicReparent, a branch the platform cut from the default
		// branch holds none of the parent's work: that repository keeps no
		// branch cut from the parent and is left out of the delivery check.
		from, known := issue.EpicBranchSourceFor(repository.ID, branch)
		if known && from == "" {
			continue
		}
		if known && from == domain.EpicBranchFromRecutParent {
			recut = true
		}
		repositoryIDs = append(repositoryIDs, repository.ID)
	}
	// Without a recorded branch the advice stays the one for a branch cut
	// from the parent: the run would record one from it. When every recorded
	// branch was cut from the default branch, the epic may move as is.
	fromParent := len(repositoryIDs) > 0 || !recorded
	advice := "Detach this issue from it, or move it under an open epic issue; its epic branch only adds work already delivered by the parent"
	grandparentID := strings.TrimSpace(parent.ParentID)
	grandparent, hasGrandparent := h.epicLookupIssue(grandparentID)
	switch {
	case !fromParent || (!recut && epicDeliveredToDefault(h.epicLookupIssue, parent, repositoryIDs)):
	case !recut && grandparentID != "" && grandparentID != parent.ID && hasGrandparent && epicWorkReaches(h.epicLookupIssue, parent, grandparentID, repositoryIDs):
		advice = fmt.Sprintf("Move this issue under issue #%d, the parent's parent, whose epic branch already holds the parent's merged work, or reopen parent issue #%d", grandparent.Number, parent.Number)
	default:
		advice = fmt.Sprintf("Reopen parent issue #%d. To detach or move this epic instead, merge its epic branch into parent issue #%d's epic branch if needed and delete it on the remote, then save it with the new parent and clearEpicBranches: true to cut a new one from the new base", parent.Number, parent.Number)
	}
	return HTTPError{http.StatusConflict, fmt.Sprintf("Parent issue #%d is %s; its epic branch no longer receives merge requests from this nested epic. %s", parent.Number, state, advice)}
}

// orphanedMiddleEpic refuses with 409 the dispatch of an epic whose parent is
// lost (deleted, or moved to another project, which epicRoleWith treats as no
// parent) while it keeps a recorded epic branch: that branch may have been cut
// from the former parent's epic branch, so a run would silently target the
// default branch with the former parent's work. An issue with children counts
// any recorded work branch (an epic branch or a manually named one); an issue
// whose children were all removed only counts a branch it recorded as its epic
// branch (named like its epic branch, or with a known source other than the
// default branch), so its plain run work branches still dispatch. Saving the
// issue without the parent (the save warns about the kept branch), or after
// deleting the branch with clearEpicBranches: true, lets it dispatch.
func orphanedMiddleEpic(d *deps, issue domain.Issue, repositories []domain.Repository) error {
	parentID := strings.TrimSpace(issue.ParentID)
	if !d.epicBranchesEnabled || parentID == "" || parentID == issue.ID {
		return nil
	}
	if parent, ok := d.repo.Issue(parentID); ok && parent.ProjectID == issue.ProjectID {
		return nil
	}
	hasChildren := projectParentIDs(d.repo.ProjectIssues(issue.ProjectID))[issue.ID]
	var kept []string
	for _, repository := range repositories {
		// The repository default (a legacy BaseBranch) is no epic branch.
		branch := issue.WorkBranchForRepository(repository.ID)
		if branch == "" || issueSharedBranch(branch, repository) {
			continue
		}
		// A branch the platform cut from the default branch holds no work
		// of the former parent.
		from, known := issue.EpicBranchSourceFor(repository.ID, branch)
		if known && from == "" {
			continue
		}
		if !hasChildren && !known && !recordedEpicBranchName(issue.Number, branch) {
			continue
		}
		kept = append(kept, fmt.Sprintf("%s (repository %s)", branch, epicRepositoryName(repository)))
	}
	if len(kept) == 0 {
		return nil
	}
	return HTTPError{http.StatusConflict, fmt.Sprintf("The parent issue of #%d no longer exists, but #%d keeps the epic branch %s, cut from the former parent's epic branch; a run would target the default branch with the former parent's work. Save the issue without a parent to keep that branch, or merge it if needed, delete it on the remote and save without a parent and with clearEpicBranches: true to cut a new one from the default branch", issue.Number, issue.Number, strings.Join(kept, ", "))}
}

// middleEpicBranchMissing refuses with 409 the dispatch of a middle epic
// (issue, a child of parent with children of its own) that records no epic
// branch of its own for a bound repository: its run would start a new work
// branch from the parent's epic branch (epics, by repository) instead of
// continuing its epic branch, which its children merge into. A save records
// the branch (it may be skipped with a warning, e.g. when an old branch still
// exists on the remote after clearEpicBranches).
func middleEpicBranchMissing(issue, parent domain.Issue, repositories []domain.Repository, epics map[string]string) error {
	var missing []string
	for _, repository := range repositories {
		if issue.WorkBranchForRepository(repository.ID) != "" {
			continue
		}
		missing = append(missing, fmt.Sprintf("%s (parent epic branch %s)", epicRepositoryName(repository), epics[repository.ID]))
	}
	if len(missing) == 0 {
		return nil
	}
	return HTTPError{http.StatusConflict, fmt.Sprintf("Nested epic issue #%d records no epic branch of its own for repository %s; a run would start a new branch from parent issue #%d's epic branch instead of the nested epic branch its children merge into. Save issue #%d to create its epic branch (if the save warns that an old branch still exists on the remote, merge it if needed and delete it first), then dispatch again", issue.Number, strings.Join(missing, ", "), parent.Number, issue.Number)}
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

// maxEpicChildrenListed bounds the child lines of an epic run prompt.
const maxEpicChildrenListed = 50

// maxEpicChildTitleRunes bounds one child title in an epic run prompt.
const maxEpicChildTitleRunes = 200

// epicChildren returns the non-cancelled children of issue in its project,
// ordered by number, when issue is an epic (it has children) and
// AGENTFLOW_EPIC_BRANCHES is enabled; nil otherwise.
func epicChildren(d *deps, issue domain.Issue) []domain.Issue {
	if !d.epicBranchesEnabled || strings.TrimSpace(issue.ID) == "" {
		return nil
	}
	var out []domain.Issue
	for _, child := range d.repo.ProjectIssues(issue.ProjectID) {
		if child.ID == issue.ID || strings.TrimSpace(child.ParentID) != issue.ID {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(child.Status), "cancelled") {
			continue
		}
		out = append(out, child)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Number != out[j].Number {
			return out[i].Number < out[j].Number
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// epicChildrenSection is the epic run prompt block listing each child with
// its status and delivery MRs (URL and state), so the agent can describe the
// epic MR. It is empty without children.
func epicChildrenSection(children []domain.Issue) string {
	if len(children) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n" + domain.EpicChildrenPromptHeading)
	for i, child := range children {
		if i == maxEpicChildrenListed {
			fmt.Fprintf(&b, "\n- ... and %d more child issues", len(children)-maxEpicChildrenListed)
			break
		}
		status := epicPromptText(child.Status, 0)
		if status == "" {
			status = "unknown"
		}
		fmt.Fprintf(&b, "\n- #%d %s [status: %s]%s", child.Number, epicPromptText(child.Title, maxEpicChildTitleRunes), status, epicChildMRs(child))
	}
	return b.String()
}

// epicChildMRs renders a child's delivery MRs as " — MR: <url> (<state>)",
// each prefixed with the repository when known, or " — no MR"
// (domain.EpicChildMRsMarker / domain.EpicChildNoMR, which
// domain.EpicChildMRKeys parses back).
func epicChildMRs(child domain.Issue) string {
	var parts []string
	for _, mr := range child.DeliveryMRList() {
		url := epicPromptText(mr.URL, 0)
		if url == "" {
			continue
		}
		state := epicPromptText(mr.State, 0)
		if state == "" {
			state = "unknown"
		}
		part := fmt.Sprintf("%s (%s)", url, state)
		if repository := epicPromptText(mr.Repository, 0); repository != "" {
			part = repository + ": " + part
		}
		parts = append(parts, part)
	}
	if len(parts) == 0 {
		return domain.EpicChildNoMR
	}
	return domain.EpicChildMRsMarker + strings.Join(parts, "; ")
}

// epicPromptText folds text onto one line (any whitespace run becomes one
// space) and, when limit > 0, cuts it to limit runes.
func epicPromptText(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	if limit > 0 {
		if runes := []rune(text); len(runes) > limit {
			text = string(runes[:limit]) + "…"
		}
	}
	return text
}

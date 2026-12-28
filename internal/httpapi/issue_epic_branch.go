package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
)

// epicBranchSaveBudget caps the total git time one issue save spends on epic
// branches; each repository is further bounded by the engine's own timeout.
var epicBranchSaveBudget = 30 * time.Second

// epicBranchesEnvVar turns epic branch creation on issue save on. It is off
// by default until dispatch runs children on the epic branch (plan item D2):
// before that, child work merges into the default branch, so a parent run on
// a recorded epic branch would work on a stale branch missing that work.
const epicBranchesEnvVar = "AGENTFLOW_EPIC_BRANCHES"

// epicBranchesEnabledFromEnv reports whether AGENTFLOW_EPIC_BRANCHES enables
// epic branches ("1", "true", "yes" or "on").
func epicBranchesEnabledFromEnv(lookup func(string) string) bool {
	switch strings.ToLower(strings.TrimSpace(lookup(epicBranchesEnvVar))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// epicBranchConcurrency caps how many repositories one save runs git work for
// at the same time.
var epicBranchConcurrency = 8

// ensureRemoteBranchFunc creates branch on repository's remote from the tip of
// from with userID's credentials, reporting whether it was created.
type ensureRemoteBranchFunc func(ctx context.Context, userID int64, repository domain.Repository, branch, from string) (bool, error)

// remoteBranchExistsFunc reports whether branch exists on repository's remote,
// checked with userID's credentials.
type remoteBranchExistsFunc func(ctx context.Context, userID int64, repository domain.Repository, branch string) (bool, error)

type epicBranchTarget struct {
	repository domain.Repository
	branch     string
	// from is the branch the epic branch is cut from: the epic's parent's
	// epic branch for a middle epic, or "" for the repository's default
	// branch.
	from string
	// targetBase is the MR target branch a top-level epic selected for the
	// repository (see domain.Issue.TargetBranches): its MR merges into that
	// branch, so its epic branch is cut from it instead of the default
	// branch. It is ignored once from names a parent's epic branch.
	targetBase string
	// fromPlanned marks a from branch that is the parent's epic branch
	// created by the same save; it is only used once that branch exists.
	fromPlanned bool
	// parentID is the ParentID of the issue that records the branch when the
	// save was planned: the branch is not recorded if the issue moved since,
	// or if its parent's epic branch (from) changed.
	parentID string
	// fresh marks a branch name the issue recorded before a save that moved
	// it to another parent and cleared it: it was cut from the old base, so
	// it is only recorded when this save creates it.
	fresh bool
	// recordedFrom is the source the issue recording the branch stored for
	// this branch name when the platform created it earlier, or was about to
	// (recordedFromKnown), see domain.Issue.EpicBranchIntentFor.
	recordedFrom      string
	recordedFromKnown bool
	// issueID is the issue that records the branch.
	issueID string
	// created is set once the branch was pushed by this save, rather than
	// found on the remote.
	created bool
}

// existingBranchUsable reports whether an epic branch found on the remote
// (not created by this save) may be recorded: it must have been created by
// the platform for this issue from the same source. Without a stored source
// only a top-level epic branch (cut from the default branch) is recorded as
// is; a middle epic branch found on the remote may have been cut from a former
// parent's epic branch and would carry that parent's work into the new one,
// and a top-level epic branch meant to be cut from a selected MR target branch
// may have been cut from the default branch.
func (t epicBranchTarget) existingBranchUsable() bool {
	if t.recordedFromKnown {
		return t.recordedFrom == t.recordSource()
	}
	return t.recordSource() == ""
}

// recordSource is the source recorded for the target's epic branch (see
// domain.EpicBranchSource.From): the parent's epic branch for a middle epic,
// the MR target branch a top-level epic selected when it is not the
// repository's default branch, or "" for the default branch. Unlike from, it
// names the selected target branch, so a branch cut from it is never taken
// for one cut from the default branch (which moves freely, see
// guardEpicReparent).
func (t epicBranchTarget) recordSource() string {
	if from := strings.TrimSpace(t.from); from != "" {
		return from
	}
	if base := strings.TrimSpace(t.targetBase); base != "" && base != strings.TrimSpace(t.repository.DefaultBranch) {
		return base
	}
	return ""
}

// source is the branch the target's epic branch is created from.
func (t epicBranchTarget) source() string {
	if from := strings.TrimSpace(t.from); from != "" {
		return from
	}
	if base := strings.TrimSpace(t.targetBase); base != "" {
		return base
	}
	return strings.TrimSpace(t.repository.DefaultBranch)
}

// epicBranchPlan lists the epic branches a save still has to create and
// record: on the saved issue itself when it has children, and on its parent
// when it is a child.
type epicBranchPlan struct {
	own      []epicBranchTarget
	parentID string
	parent   []epicBranchTarget
	// warnings report epic branches skipped while planning, e.g. because
	// another epic already owns the same branch on the same remote.
	warnings []string
}

// epicBranchScope holds the issues and repositories loaded once per save for
// epic branch ownership checks.
type epicBranchScope struct {
	issues       []domain.Issue
	repositories []domain.Repository
	// boundRepositoryIDs resolves an issue's repositories, looking up each
	// project's default repository at most once.
	boundRepositoryIDs func(domain.Issue) []string
}

// epicIssueFinished reports an epic that is done, cancelled or closed on its
// tracker; saving it must not push a new epic branch.
func epicIssueFinished(issue domain.Issue) bool {
	return issue.Completed() || strings.EqualFold(strings.TrimSpace(issue.Status), "cancelled") || issue.GongfengClosed() || issue.TrackerClosed()
}

// newEpicBranchScope loads the issues and repositories used for epic branch
// ownership checks.
func (h issuesHandlers) newEpicBranchScope() *epicBranchScope {
	defaults := map[string]string{}
	return &epicBranchScope{issues: h.repo.Issues(), repositories: h.repo.Repositories(), boundRepositoryIDs: func(issue domain.Issue) []string {
		if ids := issue.EffectiveRepositoryIDs(); len(ids) > 0 {
			return ids
		}
		id, ok := defaults[issue.ProjectID]
		if !ok {
			if project, found := h.repo.Project(issue.ProjectID); found {
				id = strings.TrimSpace(project.DefaultRepositoryID)
			}
			defaults[issue.ProjectID] = id
		}
		if id == "" {
			return nil
		}
		return []string{id}
	}}
}

func (p epicBranchPlan) empty() bool { return len(p.own) == 0 && len(p.parent) == 0 }

// planEpicBranches validates the epic branch names of v (when v has children)
// and of v's parent (when v is a child) without touching any remote, so an
// invalid or shared name fails the save before anything is pushed or stored.
// Repositories that already have a recorded branch are skipped, so a deleted
// epic branch is never recreated by a save.
// Finished or cancelled epics get no new branch.
//
// A middle epic (an epic that is itself a child) cuts its epic branch from
// its parent's epic branch instead of the default branch. When that parent
// epic branch is missing (and not created by this save), the parent is
// finished, or its branch is shared, the middle epic branch of that repository
// is skipped with a warning naming the cause, never cut from the default
// branch (that would merge the middle epic past its parent); the rest of the
// save goes through.
func (h issuesHandlers) planEpicBranches(v domain.Issue) (epicBranchPlan, error) {
	var plan epicBranchPlan
	if !h.epicBranchesEnabled {
		return plan, nil
	}
	// Issues and repositories are loaded once per save, and only when an
	// epic branch is actually needed, for the ownership checks below.
	var scope *epicBranchScope
	loadScope := func() *epicBranchScope {
		if scope == nil {
			scope = h.newEpicBranchScope()
			scope.issues = overlayPendingIssue(scope.issues, v)
		}
		return scope
	}
	// The parent is planned first: a middle epic saved here may cut its own
	// epic branch from the parent's epic branch this save creates.
	parent, hasParent := h.epicParentOf(v)
	if hasParent && !epicIssueFinished(parent) {
		targets, warnings, err := h.epicBranchTargets(loadScope, parent.Number, parent)
		if err != nil {
			return epicBranchPlan{}, err
		}
		// The parent is a middle epic when it has a parent of its own: cut
		// its branch from that one. This save is for another issue, so a
		// missing source only skips the parent's branch with a warning.
		if grandparent, ok := h.epicParentOf(parent); ok && len(targets) > 0 {
			var skipped []string
			targets, skipped = h.setEpicBranchSources(targets, parent.Number, grandparent, nil)
			warnings = append(warnings, skipped...)
		}
		for i := range targets {
			targets[i].parentID = strings.TrimSpace(parent.ParentID)
			targets[i].issueID = parent.ID
		}
		plan.parentID, plan.parent = parent.ID, targets
		plan.warnings = append(plan.warnings, warnings...)
	}
	if strings.TrimSpace(v.ID) != "" && !epicIssueFinished(v) && h.issueHasChildren(v) {
		if stored, ok := h.repo.Issue(v.ID); ok && stored.Number > 0 {
			targets, warnings, err := h.epicBranchTargets(loadScope, stored.Number, v)
			if err != nil {
				return epicBranchPlan{}, err
			}
			if hasParent && len(targets) > 0 {
				planned := make(map[string]string, len(plan.parent))
				for _, target := range plan.parent {
					planned[target.repository.ID] = target.branch
				}
				var skipped []string
				targets, skipped = h.setEpicBranchSources(targets, stored.Number, parent, planned)
				warnings = append(warnings, skipped...)
			}
			for i := range targets {
				targets[i].parentID = strings.TrimSpace(v.ParentID)
				targets[i].issueID = v.ID
			}
			plan.own = targets
			plan.warnings = append(plan.warnings, warnings...)
		}
	}
	return plan, nil
}

// epicParentOf returns the stored parent of issue when it is in the same
// project and numbered, the parent whose epic branch issue builds on.
func (h issuesHandlers) epicParentOf(issue domain.Issue) (domain.Issue, bool) {
	parentID := strings.TrimSpace(issue.ParentID)
	if parentID == "" || parentID == issue.ID {
		return domain.Issue{}, false
	}
	parent, ok := h.repo.Issue(parentID)
	if !ok || parent.Number <= 0 || parent.ProjectID != issue.ProjectID {
		return domain.Issue{}, false
	}
	return parent, true
}

// epicParentLost reports an issue whose recorded parent no longer exists in
// its project: deleted, or moved to another project, which epicRoleWith and
// epicParentOf treat as no parent. Its kept epic branch may still hold the
// former parent's work.
func (h issuesHandlers) epicParentLost(issue domain.Issue) bool {
	parentID := strings.TrimSpace(issue.ParentID)
	if parentID == "" || parentID == issue.ID {
		return false
	}
	parent, ok := h.repo.Issue(parentID)
	return !ok || parent.ProjectID != issue.ProjectID
}

// setEpicBranchSources cuts every target (the epic branches of the middle
// epic numbered number) from parent's epic branch for the same repository.
// planned holds the epic branches of parent this save creates; a target using
// one is marked so it is only created once that branch exists. A target whose
// repository has no usable parent epic branch (parent finished, branch missing
// or shared) is dropped with a warning naming the cause, so it is never cut
// from the default branch and the save itself still goes through.
func (h issuesHandlers) setEpicBranchSources(targets []epicBranchTarget, number int, parent domain.Issue, planned map[string]string) ([]epicBranchTarget, []string) {
	h.normalizeLegacyIssueBaseBranch(&parent)
	kept := make([]epicBranchTarget, 0, len(targets))
	var warnings []string
	for _, target := range targets {
		id := target.repository.ID
		sources, err := parentEpicBranchesWith(parent, []domain.Repository{target.repository}, planned)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("Repository %s: epic branch %s of issue #%d was not created because it is cut from its parent's epic branch: %s", epicRepositoryName(target.repository), target.branch, number, httpErrorMessage(err)))
			continue
		}
		target.from = sources[id]
		target.fromPlanned = parent.WorkBranchForRepository(id) == "" && planned[id] != ""
		kept = append(kept, target)
	}
	return kept, warnings
}

// epicDeliveryMerged reports an epic whose delivery really merged: it is
// delivery-locked and its recorded delivery MRs are merged, not only marked
// delivered. At least one MR must be merged and every MR that is not closed
// must be merged (an open, reopened or unknown MR still has work in flight).
// A top-level epic (into is nil) needs MRs merged into the default branch
// ("merged"; "integrated" only reached a baseline branch). A nested epic's
// delivery MR merges into its parent's (into) epic branch, which the delivery
// tracker records as "integrated": that counts too, unless the MR names a
// target branch other than one of into's epic branches. When the MRs name
// their repositories, or the epic (or the check) spans more than one
// repository, each of repositoryIDs needs a merged MR naming it: the epic
// branch of a repository without one never delivered its work, and an MR that
// names no repository only counts for an epic bound to a single repository.
func epicDeliveryMerged(issue domain.Issue, into *domain.Issue, repositoryIDs []string) bool {
	if !issue.DeliveryLocked() {
		return false
	}
	mrs := issue.DeliveryMRList()
	live, merged := 0, 0
	mergedRepositories := map[string]bool{}
	named := false
	for _, mr := range mrs {
		if strings.TrimSpace(mr.RepositoryID) != "" {
			named = true
		}
		switch strings.ToLower(strings.TrimSpace(mr.State)) {
		case "closed":
			continue
		case "merged":
			merged++
			mergedRepositories[strings.TrimSpace(mr.RepositoryID)] = true
		case "integrated":
			if into != nil && mergedIntoEpicBranch(mr, *into, repositoryIDs) {
				merged++
				mergedRepositories[strings.TrimSpace(mr.RepositoryID)] = true
			}
		}
		live++
	}
	if live == 0 || merged != live {
		return false
	}
	if named || epicSpansRepositories(issue, repositoryIDs) {
		for _, id := range repositoryIDs {
			if !mergedRepositories[strings.TrimSpace(id)] {
				return false
			}
		}
	}
	return true
}

// epicSpansRepositories reports an epic bound to, or checked for, more than
// one repository: an MR that names no repository cannot tell which of them it
// delivered.
func epicSpansRepositories(issue domain.Issue, repositoryIDs []string) bool {
	if len(issue.EffectiveRepositoryIDs()) > 1 {
		return true
	}
	distinct := map[string]bool{}
	for _, id := range repositoryIDs {
		if id = strings.TrimSpace(id); id != "" {
			distinct[id] = true
		}
	}
	return len(distinct) > 1
}

// mergedIntoEpicBranch reports whether the delivery MR mr may have merged into
// an epic branch of parent: its target branch is unknown, or it is parent's
// epic branch for the MR's repository (or, without one, for any of
// repositoryIDs).
func mergedIntoEpicBranch(mr domain.DeliveryMR, parent domain.Issue, repositoryIDs []string) bool {
	target := strings.TrimSpace(mr.TargetBranch)
	if target == "" {
		return true
	}
	ids := repositoryIDs
	if id := strings.TrimSpace(mr.RepositoryID); id != "" {
		ids = []string{id}
	}
	for _, id := range ids {
		if branch := parent.WorkBranchForRepository(id); branch != "" && branch == target {
			return true
		}
	}
	return false
}

// epicLookupIssue loads an issue for the epic delivery checks (see
// epicWorkReaches) with a legacy BaseBranch holding the repository default
// read as blank (see normalizeLegacyIssueBaseBranch): that value is not an
// epic branch, so an ancestor keeping it must not count as the target of an
// integrated delivery MR into the default branch.
func (h issuesHandlers) epicLookupIssue(id string) (domain.Issue, bool) {
	issue, ok := h.repo.Issue(id)
	if ok {
		h.normalizeLegacyIssueBaseBranch(&issue)
	}
	return issue, ok
}

// epicDeliveredToDefault reports a parent epic whose work reached the default
// branch: its delivery MRs are merged (see epicDeliveryMerged), and so are
// every ancestor's, because a nested epic's delivery MR only merges into its
// own parent's epic branch. A done or closed epic without a merged delivery,
// or a chain with a deleted ancestor, does not count. lookup loads an issue by
// ID; repositoryIDs are the repositories whose epic branches matter.
func epicDeliveredToDefault(lookup func(string) (domain.Issue, bool), parent domain.Issue, repositoryIDs []string) bool {
	return epicWorkReaches(lookup, parent, "", repositoryIDs)
}

// epicWorkReaches reports whether the work of parent epic reached the epic
// branch of the ancestor targetID (or, with targetID "" or not an ancestor,
// the default branch): every epic from parent up to (not including) targetID
// has merged its delivery (see epicDeliveryMerged) into its own parent's epic
// branch ("integrated" for a nested epic) or, for the top-level epic, into
// the default branch. A chain with a deleted ancestor or a cycle does not
// count.
func epicWorkReaches(lookup func(string) (domain.Issue, bool), parent domain.Issue, targetID string, repositoryIDs []string) bool {
	targetID = strings.TrimSpace(targetID)
	seen := map[string]bool{}
	for current := parent; ; {
		if targetID != "" && current.ID == targetID {
			return true
		}
		seen[current.ID] = true
		next := strings.TrimSpace(current.ParentID)
		if next == "" || next == current.ID {
			return epicDeliveryMerged(current, nil, repositoryIDs)
		}
		if seen[next] {
			return false
		}
		ancestor, ok := lookup(next)
		if !ok {
			return false
		}
		if !epicDeliveryMerged(current, &ancestor, repositoryIDs) {
			return false
		}
		current = ancestor
	}
}

// reparentKeptBranches returns, per repository, the branches v keeps from
// existing that the reparent guard covers: every kept branch while v has
// children (whatever its name), and otherwise only branches named like
// existing's own epic branch (an epic whose children were detached). Finished
// epics count too: one could otherwise be cancelled, moved and reopened with
// its old branch.
func (h issuesHandlers) reparentKeptBranches(v, existing domain.Issue) map[string]string {
	h.normalizeLegacyIssueBaseBranch(&existing)
	current := v
	h.normalizeLegacyIssueBaseBranch(&current)
	hasChildren := h.issueHasChildren(v)
	kept := map[string]string{}
	for _, id := range h.issueBoundRepositoryIDs(current) {
		branch := current.WorkBranchForRepository(id)
		if branch == "" || existing.WorkBranchForRepository(id) != branch {
			continue
		}
		if !hasChildren && !recordedEpicBranchName(existing.Number, branch) {
			continue
		}
		kept[id] = branch
	}
	return kept
}

// epicReparented reports a save that changes the parent of an issue that
// already exists as a numbered issue.
func (h issuesHandlers) epicReparented(v, existing domain.Issue) bool {
	return h.epicBranchesEnabled && existing.Number > 0 && strings.TrimSpace(v.ParentID) != strings.TrimSpace(existing.ParentID)
}

// clearReparentedEpicBranches handles clearEpicBranches on a save that moves
// an epic to another parent (or detaches it): it blanks every branch the
// reparent guard would report (see reparentKeptBranches), including manually
// named ones, to let the save cut fresh ones from the new base. A recorded
// branch the request already sends blank counts as cleared too: the save
// would plan the same epic branch name again and find the old branch on the
// remote. It returns those old branches per repository; the save must not
// record them again (see refuseClearedEpicBranchesOnRemote and
// epicBranchTarget.fresh).
func (h issuesHandlers) clearReparentedEpicBranches(v *domain.Issue, existing domain.Issue, clear bool) map[string]string {
	if !clear || !h.epicReparented(*v, existing) {
		return nil
	}
	old := h.reparentKeptBranches(*v, existing)
	maps.Copy(old, h.reparentBlankedBranches(*v, existing))
	if len(old) == 0 {
		return nil
	}
	current := *v
	h.normalizeLegacyIssueBaseBranch(&current)
	branches := map[string]string{}
	for _, id := range h.issueBoundRepositoryIDs(current) {
		if branch := current.WorkBranchForRepository(id); branch != "" && branch != old[id] {
			branches[id] = branch
		}
	}
	v.RepositoryBranches = branches
	v.BaseBranch = ""
	return old
}

// reparentBlankedBranches returns, per repository still bound to v, the
// branches existing recorded that v sends blank, with the same coverage as
// reparentKeptBranches: every recorded branch while v has children, and
// otherwise only branches named like existing's own epic branch.
func (h issuesHandlers) reparentBlankedBranches(v, existing domain.Issue) map[string]string {
	h.normalizeLegacyIssueBaseBranch(&existing)
	current := v
	h.normalizeLegacyIssueBaseBranch(&current)
	hasChildren := h.issueHasChildren(v)
	blanked := map[string]string{}
	for _, id := range h.issueBoundRepositoryIDs(current) {
		branch := existing.WorkBranchForRepository(id)
		if branch == "" || current.WorkBranchForRepository(id) != "" {
			continue
		}
		if !hasChildren && !recordedEpicBranchName(existing.Number, branch) {
			continue
		}
		blanked[id] = branch
	}
	return blanked
}

// refuseClearedEpicBranchesOnRemote refuses with 409 a move that clears epic
// branches (clearEpicBranches) while one of them still exists on its remote:
// a branch named like the epic's own epic branch does not change name, so any
// later save of the epic or of one of its children would find that branch and
// record it again under the new parent, with the old parent's work. A manually
// named branch is never planned again, so clearing it does not require
// deleting it. Without a remote check (tests) the save goes on, and only this
// save refuses to record them.
//
// existing is the issue as read before the check: the remote calls may take
// up to epicBranchSaveBudget, so the issue is read again afterwards and the
// save is refused when another write changed it meanwhile, instead of
// overwriting that update with the stale copy.
func (h issuesHandlers) refuseClearedEpicBranchesOnRemote(c *gin.Context, existing domain.Issue, cleared map[string]string) error {
	if h.remoteBranchExists == nil {
		return nil
	}
	ids := make([]string, 0, len(cleared))
	for id, branch := range cleared {
		if recordedEpicBranchName(existing.Number, branch) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	slices.Sort(ids)
	var userID int64
	if user, ok := h.requestUser(c.Request, true); ok && user != nil {
		userID = user.ID
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), epicBranchSaveBudget)
	defer cancel()
	var found, unknown []string
	for _, id := range ids {
		repository, ok := h.repo.Repository(id)
		if !ok {
			continue
		}
		entry := fmt.Sprintf("%s (repository %s)", cleared[id], epicRepositoryName(repository))
		exists, err := h.remoteBranchExists(ctx, userID, repository, cleared[id])
		if err != nil {
			log.Printf("check epic branch %s on repository %s: %v", cleared[id], id, err)
			unknown = append(unknown, entry)
			continue
		}
		if exists {
			found = append(found, entry)
		}
	}
	if len(found) > 0 {
		return HTTPError{http.StatusConflict, fmt.Sprintf("Issue #%d cannot clear the epic branch %s while it still exists on the remote: it was cut from the old base and the next save would record it again. Merge it if needed and delete it on the remote, then save again with clearEpicBranches: true", existing.Number, strings.Join(found, ", "))}
	}
	if len(unknown) > 0 {
		return HTTPError{http.StatusConflict, fmt.Sprintf("Issue #%d cannot clear the epic branch %s: the remote could not be checked (remote unreachable, credentials missing or timed out). Make sure the branch is deleted on the remote and the remote is reachable, then save again", existing.Number, strings.Join(unknown, ", "))}
	}
	if current, ok := h.repo.Issue(existing.ID); !ok || !reflect.DeepEqual(current, existing) {
		return HTTPError{http.StatusConflict, fmt.Sprintf("Issue #%d changed while its epic branches were checked on the remote; reload it and save again", existing.Number)}
	}
	return nil
}

// reparentReplacedBranches returns, per repository, the epic branches existing
// recorded (see reparentKeptBranches) that a save moving it to another parent
// replaces with another branch or clears: nested epics below it were cut from
// those old branches.
func (h issuesHandlers) reparentReplacedBranches(v, existing domain.Issue) map[string]string {
	if !h.epicReparented(v, existing) {
		return nil
	}
	h.normalizeLegacyIssueBaseBranch(&existing)
	current := v
	h.normalizeLegacyIssueBaseBranch(&current)
	hasChildren := h.issueHasChildren(v)
	replaced := map[string]string{}
	for _, id := range h.issueBoundRepositoryIDs(existing) {
		branch := existing.WorkBranchForRepository(id)
		if branch == "" || current.WorkBranchForRepository(id) == branch {
			continue
		}
		if !hasChildren && !recordedEpicBranchName(existing.Number, branch) {
			continue
		}
		replaced[id] = branch
	}
	return replaced
}

// targetChangeReplacedBranches returns, per repository, the epic branches the
// top-level epic existing recorded (with the coverage of reparentKeptBranches)
// that a save changing that repository's MR target branch replaces with
// another branch or clears (e.g. clearEpicBranches, see
// clearTargetChangedEpicBranches): the new epic branch is cut from the new
// target, possibly under the same name, and nested epics below were cut from
// the old one. A save that also changes the parent is covered by
// reparentReplacedBranches.
func (h issuesHandlers) targetChangeReplacedBranches(v, existing domain.Issue) map[string]string {
	if !h.epicBranchesEnabled || existing.Number <= 0 || h.epicReparented(v, existing) {
		return nil
	}
	if _, child := h.epicTargetParent(v); child {
		return nil
	}
	h.normalizeLegacyIssueBaseBranch(&existing)
	current := v
	h.normalizeLegacyIssueBaseBranch(&current)
	hasChildren := h.issueHasChildren(v)
	replaced := map[string]string{}
	for _, id := range h.issueBoundRepositoryIDs(existing) {
		if existing.TargetBranchForRepository(id) == current.TargetBranchForRepository(id) {
			continue
		}
		branch := existing.WorkBranchForRepository(id)
		if branch == "" || current.WorkBranchForRepository(id) == branch {
			continue
		}
		if !hasChildren && !recordedEpicBranchName(existing.Number, branch) {
			continue
		}
		replaced[id] = branch
	}
	if len(replaced) == 0 {
		return nil
	}
	return replaced
}

// nestedEpicsBelowWarning names the nested epics below the epic issue whose
// epic branches a move replaces or clears (cleared): they record epic branches
// cut from its old epic branch and would keep that work while targeting its
// new one.
func (h issuesHandlers) nestedEpicsBelowWarning(issue domain.Issue, cleared map[string]string) []string {
	if len(cleared) == 0 || strings.TrimSpace(issue.ID) == "" {
		return nil
	}
	issues := h.repo.ProjectIssues(issue.ProjectID)
	children := map[string][]domain.Issue{}
	for _, other := range issues {
		if parentID := strings.TrimSpace(other.ParentID); parentID != "" && parentID != other.ID {
			children[parentID] = append(children[parentID], other)
		}
	}
	var nested []string
	seen := map[string]bool{issue.ID: true}
	queue := []string{issue.ID}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for _, child := range children[id] {
			if seen[child.ID] {
				continue
			}
			seen[child.ID] = true
			queue = append(queue, child.ID)
			if len(children[child.ID]) == 0 {
				continue
			}
			h.normalizeLegacyIssueBaseBranch(&child)
			var branches []string
			for repositoryID := range cleared {
				if branch := child.WorkBranchForRepository(repositoryID); branch != "" {
					branches = append(branches, branch)
				}
			}
			if len(branches) > 0 {
				slices.Sort(branches)
				nested = append(nested, fmt.Sprintf("#%d (%s)", child.Number, strings.Join(branches, ", ")))
			}
		}
	}
	if len(nested) == 0 {
		return nil
	}
	slices.Sort(nested)
	return []string{fmt.Sprintf("Nested epics below issue #%d still record epic branches cut from its old epic branch %s, which this save replaces: %s. They may hold work from its old base and now merge into issue #%d's new epic branch; merge them if needed, delete them on the remote and save each with its branch blank and clearEpicBranches: true to cut them from the new branch", issue.Number, epicBranchList(cleared), strings.Join(nested, ", "), issue.Number)}
}

// markNestedEpicBranchSourcesRecut marks, on the epics below issue, the recorded
// sources naming an epic branch of issue that a move replaced or cleared
// (replaced, by repository) as domain.EpicBranchFromRecutParent: the branch
// may be recut from the new base under the same name, and a nested epic
// branch cut from the old one must not count as cut from the new one, nor,
// once the nested epic is detached, as a top-level branch of unknown source
// cut from the default branch (see existingBranchUsable). The entry is kept
// rather than deleted so its source stays known. Storage failures are only
// logged; the nested epics then keep the old entry.
func (h issuesHandlers) markNestedEpicBranchSourcesRecut(issue domain.Issue, replaced map[string]string) {
	if len(replaced) == 0 || strings.TrimSpace(issue.ID) == "" {
		return
	}
	children := map[string][]domain.Issue{}
	for _, other := range h.repo.ProjectIssues(issue.ProjectID) {
		if parentID := strings.TrimSpace(other.ParentID); parentID != "" && parentID != other.ID {
			children[parentID] = append(children[parentID], other)
		}
	}
	stale := func(nested domain.Issue) bool {
		for id, source := range nested.EpicBranchSources {
			if from := strings.TrimSpace(source.From); from != "" && from == strings.TrimSpace(replaced[id]) {
				return true
			}
		}
		return false
	}
	seen := map[string]bool{issue.ID: true}
	queue := []string{issue.ID}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for _, child := range children[id] {
			if seen[child.ID] {
				continue
			}
			seen[child.ID] = true
			queue = append(queue, child.ID)
			if !stale(child) {
				continue
			}
			_, err := h.repo.PatchIssue(child.ID, func(nested *domain.Issue) error {
				if !stale(*nested) {
					return errEpicBranchesUnchanged
				}
				sources := make(map[string]domain.EpicBranchSource, len(nested.EpicBranchSources))
				for key, source := range nested.EpicBranchSources {
					if from := strings.TrimSpace(source.From); from != "" && from == strings.TrimSpace(replaced[key]) {
						source.From = domain.EpicBranchFromRecutParent
					}
					sources[key] = source
				}
				nested.EpicBranchSources = sources
				return nil
			})
			if err != nil && !errors.Is(err, errEpicBranchesUnchanged) {
				log.Printf("drop epic branch sources of nested epic %s: %v", child.ID, err)
			}
		}
	}
}

// markFreshEpicBranches marks the planned own epic branches that reuse a name
// in old (the branches cleared by a reparenting save): they must be newly
// created from the new base, never recorded as they already exist.
func markFreshEpicBranches(plan *epicBranchPlan, old map[string]string) {
	for i, target := range plan.own {
		if old[target.repository.ID] != "" && old[target.repository.ID] == target.branch {
			plan.own[i].fresh = true
		}
	}
}

// guardEpicReparent refuses with 409 a save that moves an epic to a different
// parent, or detaches it, while it keeps an epic branch it already recorded
// (see reparentKeptBranches) that was cut from a parent whose work has not
// reached the default branch (see epicDeliveredToDefault): a run would merge
// the old parent's work into the new parent's epic branch (or the default
// branch). Replacing the branch, or clearing it with clearEpicBranches after
// deleting it, lets the move through. A top-level epic was cut from the
// default branch and moves freely, unless the platform recorded its branch as
// cut from the MR target branch it selected (see guardTopLevelEpicMove); so
// does a kept branch the platform recorded
// as cut from the default branch (see domain.Issue.EpicBranchSourceFor), e.g.
// when a top-level epic moved under a parent is moved back. A nested epic may
// also move to an ancestor whose epic branch already holds its parent's work
// (see epicWorkReaches). When the old parent no longer exists, only clearing
// the parent is allowed, with a warning, since the kept branch may still hold
// that parent's work; moving it under another epic is refused.
func (h issuesHandlers) guardEpicReparent(v, existing domain.Issue) ([]string, error) {
	if !h.epicReparented(v, existing) {
		return nil, nil
	}
	kept := h.reparentKeptBranches(v, existing)
	for id, branch := range kept {
		if from, known := existing.EpicBranchSourceFor(id, branch); known && from == "" {
			delete(kept, id)
		}
	}
	if len(kept) == 0 {
		return nil, nil
	}
	oldID := strings.TrimSpace(existing.ParentID)
	if oldID == "" || oldID == existing.ID {
		return nil, h.guardTopLevelEpicMove(v, existing, kept)
	}
	list := make([]string, 0, len(kept))
	for id, branch := range kept {
		name := id
		if repository, ok := h.repo.Repository(id); ok {
			name = epicRepositoryName(repository)
		}
		list = append(list, fmt.Sprintf("%s (repository %s)", branch, name))
	}
	slices.Sort(list)
	branches := strings.Join(list, ", ")
	if h.epicParentLost(existing) {
		if strings.TrimSpace(v.ParentID) != "" {
			return nil, HTTPError{http.StatusConflict, fmt.Sprintf("The parent issue of #%d no longer exists, but #%d keeps the epic branch %s, cut from the former parent's epic branch; moving it under another epic would merge the former parent's work into that epic's branch. Save it without a parent to keep that branch, or merge it if needed, delete it on the remote and save with the new parent and clearEpicBranches: true to cut a new one from the new base", existing.Number, existing.Number, branches)}
		}
		return []string{fmt.Sprintf("Issue #%d keeps the epic branch %s, cut from the epic branch of its former parent, which no longer exists; that branch may still hold the former parent's work, which now goes to the default branch", existing.Number, branches)}, nil
	}
	old, ok := h.epicParentOf(existing)
	repositoryIDs := make([]string, 0, len(kept))
	var recut []string
	for id, branch := range kept {
		repositoryIDs = append(repositoryIDs, id)
		if from, known := existing.EpicBranchSourceFor(id, branch); known && from == domain.EpicBranchFromRecutParent {
			recut = append(recut, branch)
		}
	}
	// A kept branch cut from a parent epic branch that was recut since holds
	// work from the old base, which the parent's delivery does not cover.
	if len(recut) > 0 {
		slices.Sort(recut)
		return nil, HTTPError{http.StatusConflict, fmt.Sprintf("Issue #%d keeps the epic branch %s, cut from a parent epic branch that was recut since; it may hold work from the old base that the parent's delivery does not cover, so changing its parent would merge that work into the new target. Merge it if needed, delete it on the remote and save with the new parent and clearEpicBranches: true to cut a new one from the new base (or pick a different branch)", existing.Number, strings.Join(slices.Compact(recut), ", "))}
	}
	if !ok || epicWorkReaches(h.epicLookupIssue, old, v.ParentID, repositoryIDs) {
		return nil, nil
	}
	return nil, HTTPError{http.StatusConflict, fmt.Sprintf("Issue #%d already records the epic branch %s, cut from the epic branch of parent issue #%d; changing its parent would merge that parent's work into the new target. Merge the epic branch into parent issue #%d's epic branch if needed and delete it on the remote, then save with clearEpicBranches: true to cut a new one from the new base (or pick a different branch) to change the parent", existing.Number, branches, old.Number, old.Number)}
}

// epicReparentRefusedCode is the error code of a 409 from guardEpicReparent:
// the save moves an epic that keeps an epic branch cut from its old base. A
// client (the web issue form) may offer to resend the save with
// clearEpicBranches: true to cut a new branch from the new base.
const epicReparentRefusedCode = "epic_branch_reparent"

// epicReparentRefusal adds epicReparentRefusedCode to a 409 from
// guardEpicReparent; other errors are returned as is.
func epicReparentRefusal(err error) error {
	var he HTTPError
	if errors.As(err, &he) && he.Status == http.StatusConflict {
		return apperr.New(apperr.Conflict, he.Message).With("code", epicReparentRefusedCode)
	}
	return err
}

// guardTopLevelEpicMove refuses with 409 moving the top-level epic existing
// under a parent while it keeps an epic branch (kept) whose recorded source is
// not the default branch: it was cut from a former parent (e.g. one deleted
// since, see guardEpicReparent; domain.EpicBranchFromFormerParent when that
// source was unknown) and may still hold that parent's work, or from the MR
// target branch the epic selected (see epicBranchTarget.recordSource) and
// holds that branch's work. Kept branches
// without a recorded source were cut from the default branch while the epic
// was top-level (see reparentEpicBranchSources) and move freely.
func (h issuesHandlers) guardTopLevelEpicMove(v, existing domain.Issue, kept map[string]string) error {
	if strings.TrimSpace(v.ParentID) == "" {
		return nil
	}
	var list []string
	for id, branch := range kept {
		from, known := existing.EpicBranchSourceFor(id, branch)
		if !known || from == "" {
			continue
		}
		name := id
		if repository, ok := h.repo.Repository(id); ok {
			name = epicRepositoryName(repository)
		}
		list = append(list, fmt.Sprintf("%s (repository %s, cut from %s)", branch, name, from))
	}
	if len(list) == 0 {
		return nil
	}
	slices.Sort(list)
	return HTTPError{http.StatusConflict, fmt.Sprintf("Issue #%d keeps the epic branch %s, cut from a branch other than the default branch (the epic branch of a former parent, or the MR target branch the epic selected); moving it under another epic would merge that branch's work into the new epic's branch. Merge it if needed, delete it on the remote and save with the new parent and clearEpicBranches: true to cut a new one from the new base (or pick a different branch)", existing.Number, strings.Join(list, ", "))}
}

// epicGuardStale refuses with 409 a save whose stored issue (stored, read
// when the save is written) no longer has the parent, branches, MR target
// branches or epic branch sources of the copy the reparent guard and the epic
// branch plan checked (existing, read when the request started): another
// save changed them meanwhile, e.g. moved the issue or recorded its epic branch, and an omitted
// parentId would be taken from the new row while the branches still come
// from the old one.
func (h issuesHandlers) epicGuardStale(existing, stored domain.Issue) error {
	if !h.epicBranchesEnabled {
		return nil
	}
	if strings.TrimSpace(existing.ParentID) == strings.TrimSpace(stored.ParentID) &&
		strings.TrimSpace(existing.BaseBranch) == strings.TrimSpace(stored.BaseBranch) &&
		maps.Equal(existing.RepositoryBranches, stored.RepositoryBranches) &&
		maps.Equal(existing.EpicBranchSources, stored.EpicBranchSources) &&
		maps.Equal(existing.TargetBranches, stored.TargetBranches) {
		return nil
	}
	return HTTPError{http.StatusConflict, fmt.Sprintf("Issue #%d was changed by another save meanwhile (its parent, branches, MR target branches or epic branch sources); reload it and save again", existing.Number)}
}

// reparentEpicBranchSources updates v's recorded epic branch sources for a
// save that moves existing to another parent once guardEpicReparent let it
// through, so later moves judge the kept branches by where they were cut from:
//   - a top-level epic moved under a parent records the default branch ("")
//     as the source of each kept branch without a known source: it was cut
//     while the epic was top-level, so moving it back stays allowed;
//   - an epic moved away from a parent whose work reached the default branch
//     (see epicDeliveredToDefault), detached or moved straight under another
//     epic, records the default branch as the source of each kept branch on
//     a repository where that work is delivered: its old parent's work there
//     is on the default branch, so a later move must not be refused for it.
//     Delivery is checked per repository, so repositories still waiting for
//     the old parent's work keep their source and stay guarded. A move to an ancestor that only holds the old parent's work (see
//     epicWorkReaches) keeps the source, so it stays guarded;
//   - an epic detached from a deleted parent keeps a known source, so it
//     stays guarded (see guardTopLevelEpicMove); a kept branch without a known
//     source records domain.EpicBranchFromFormerParent, so a later move under
//     another epic is still refused and never treated as cut from the default
//     branch.
func (h issuesHandlers) reparentEpicBranchSources(v *domain.Issue, existing domain.Issue) {
	if !h.epicReparented(*v, existing) {
		return
	}
	kept := h.reparentKeptBranches(*v, existing)
	if len(kept) == 0 {
		return
	}
	oldID := strings.TrimSpace(existing.ParentID)
	topLevel := oldID == "" || oldID == existing.ID
	reset := map[string]string{}
	from := ""
	if topLevel {
		for id, branch := range kept {
			if _, known := existing.EpicBranchSourceFor(id, branch); !known {
				reset[id] = branch
			}
		}
	} else if h.epicParentLost(existing) {
		if strings.TrimSpace(v.ParentID) != "" {
			return
		}
		for id, branch := range kept {
			if _, known := existing.EpicBranchSourceFor(id, branch); !known {
				reset[id] = branch
			}
		}
		from = domain.EpicBranchFromFormerParent
	} else {
		old, ok := h.epicParentOf(existing)
		if !ok {
			return
		}
		for id, branch := range kept {
			if !epicDeliveredToDefault(h.epicLookupIssue, old, []string{id}) {
				continue
			}
			// A branch cut from a recut parent branch keeps its marker: the
			// parent's delivery does not cover its old base.
			if source, known := existing.EpicBranchSourceFor(id, branch); !known || (source != "" && source != domain.EpicBranchFromRecutParent) {
				reset[id] = branch
			}
		}
	}
	if len(reset) == 0 {
		return
	}
	sources := make(map[string]domain.EpicBranchSource, len(v.EpicBranchSources)+len(reset))
	for key, value := range v.EpicBranchSources {
		sources[key] = value
	}
	for id, branch := range reset {
		sources[id] = domain.EpicBranchSource{Branch: branch, From: from}
	}
	v.EpicBranchSources = sources
}

// httpErrorMessage returns the client message of an HTTPError, or err's text.
func httpErrorMessage(err error) string {
	var he HTTPError
	if errors.As(err, &he) {
		return he.Message
	}
	return err.Error()
}

// applyEpicBranches runs after the issue is stored: it makes sure each planned
// epic branch exists on its remote and records it on the issue (issueID) or on
// its parent with PatchIssue, keeping any branch recorded meanwhile. Remote and
// storage failures never fail the save; they come back as warnings.
func (h issuesHandlers) applyEpicBranches(c *gin.Context, plan epicBranchPlan, issueID string) []string {
	if plan.empty() || h.ensureRemoteBranch == nil {
		return plan.warnings
	}
	var userID int64
	if user, ok := h.requestUser(c.Request, true); ok && user != nil {
		userID = user.ID
	}
	warnings := slices.Clone(plan.warnings)
	// The issue is already stored: a client disconnect must not abort the
	// push, and the whole save gets one bounded budget for git work.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), epicBranchSaveBudget)
	defer cancel()
	// Repositories are handled concurrently, each bounded by the engine's
	// per-repository timeout, so hanging remotes cannot use up the budget of
	// healthy ones. A middle epic branch cut from a parent epic branch this
	// save creates waits for that branch: the parent targets run first and a
	// failed one skips the dependent target.
	dependent := slices.ContainsFunc(plan.own, func(t epicBranchTarget) bool { return t.fromPlanned })
	var ownResults, parentResults []epicBranchResult
	if !dependent {
		results := h.ensureEpicBranchTargets(ctx, userID, append(slices.Clone(plan.own), plan.parent...))
		ownResults, parentResults = results[:len(plan.own)], results[len(plan.own):]
	} else {
		parentResults = h.ensureEpicBranchTargets(ctx, userID, plan.parent)
		ready := map[string]bool{}
		for i, target := range plan.parent {
			ready[target.repository.ID] = parentResults[i].ok
		}
		var runnable []epicBranchTarget
		var runnableIdx []int
		ownResults = make([]epicBranchResult, len(plan.own))
		for i, target := range plan.own {
			if target.fromPlanned && !ready[target.repository.ID] {
				ownResults[i] = epicBranchResult{warnings: []string{fmt.Sprintf("Repository %s: epic branch %s was skipped because the parent epic branch %s it is cut from could not be created; it was not recorded", target.repository.Name, target.branch, target.from)}}
				continue
			}
			runnable, runnableIdx = append(runnable, target), append(runnableIdx, i)
		}
		for j, result := range h.ensureEpicBranchTargets(ctx, userID, runnable) {
			ownResults[runnableIdx[j]] = result
		}
	}
	ensure := func(results []epicBranchResult, targets []epicBranchTarget) map[string]epicBranchTarget {
		added := map[string]epicBranchTarget{}
		for i, target := range targets {
			result := results[i]
			warnings = append(warnings, result.warnings...)
			if result.ok {
				target.created = result.created
				if result.ownSource {
					target.recordedFrom, target.recordedFromKnown = target.recordSource(), true
				}
				added[target.repository.ID] = target
			}
		}
		return added
	}
	// Parent warnings come first when the parent ran first.
	var parentAdded map[string]epicBranchTarget
	if dependent {
		parentAdded = ensure(parentResults, plan.parent)
	}
	if added := ensure(ownResults, plan.own); len(added) > 0 {
		skipped, err := h.storeEpicBranches(c, issueID, added)
		warnings = append(warnings, skipped...)
		if err != nil {
			log.Printf("record epic branches on issue %s: %v", issueID, err)
			warnings = append(warnings, fmt.Sprintf("Epic branches were created but could not be recorded on this issue: %s", epicTargetList(added)))
		}
	}
	if !dependent {
		parentAdded = ensure(parentResults, plan.parent)
	}
	if added := parentAdded; len(added) > 0 {
		skipped, err := h.storeEpicBranches(c, plan.parentID, added)
		warnings = append(warnings, skipped...)
		if err != nil {
			log.Printf("record epic branches on parent issue %s: %v", plan.parentID, err)
			warnings = append(warnings, fmt.Sprintf("Epic branches were created but could not be recorded on the parent issue: %s", epicTargetList(added)))
		}
	}
	return warnings
}

type epicBranchResult struct {
	ok bool
	// created reports a branch pushed by this save.
	created bool
	// ownSource reports an existing branch the platform created (or was
	// about to create) for the issue from the target's source.
	ownSource bool
	warnings  []string
}

// ensureEpicBranchTargets makes sure each target's epic branch exists on its
// remote, running at most epicBranchConcurrency repositories at a time. A
// target that cannot start before ctx ends is skipped with a warning.
// Results keep the order of targets.
func (h issuesHandlers) ensureEpicBranchTargets(ctx context.Context, userID int64, targets []epicBranchTarget) []epicBranchResult {
	results := make([]epicBranchResult, len(targets))
	limit := max(epicBranchConcurrency, 1)
	slots := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for i, target := range targets {
		repository := target.repository
		skipped := epicBranchResult{warnings: []string{fmt.Sprintf("Repository %s: epic branch %s was skipped because the save ran out of time for git operations; it was not recorded", repository.Name, target.branch)}}
		if ctx.Err() != nil {
			results[i] = skipped
			continue
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			results[i] = skipped
			continue
		}
		if ctx.Err() != nil {
			<-slots
			results[i] = skipped
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			replaced, moved := h.storePendingEpicBranchSource(ctx, userID, target)
			if moved != "" {
				// The branch would be cut from the old base and recorded
				// on no issue; a later save could find it on the remote.
				results[i] = epicBranchResult{warnings: []string{fmt.Sprintf("Repository %s: epic branch %s was not created because %s since the save started; save the issue again to cut it from the new base", repository.Name, target.branch, moved)}}
				return
			}
			created, err := h.ensureRemoteBranch(ctx, userID, repository, target.branch, target.source())
			if err != nil {
				log.Printf("ensure epic branch %s on repository %s: %v", target.branch, repository.ID, err)
				reason := "remote unreachable or credentials missing"
				switch {
				case errors.Is(err, context.DeadlineExceeded):
					reason = "git operations timed out"
				case errors.Is(err, gitwork.ErrSourceBranchMissing):
					reason = fmt.Sprintf("the branch %s it is cut from does not exist on the remote", target.source())
				}
				results[i] = epicBranchResult{warnings: []string{fmt.Sprintf("Repository %s: epic branch %s could not be created or verified on the remote (%s); it was not recorded", repository.Name, target.branch, reason)}}
				return
			}
			ownSource := false
			if !created && !target.fresh && !target.existingBranchUsable() && !replaced {
				// A save that replaced another save's pending source never
				// claims an existing branch: that save may have pushed it
				// from its own source meanwhile.
				// Another save may have created and recorded the branch
				// meanwhile, or this issue's earlier save created it but
				// failed to record it: the stored issue then records the
				// branch or its pending source.
				switch h.epicBranchAlreadyOwn(target) {
				case epicBranchRecorded:
					results[i] = epicBranchResult{ok: true}
					return
				case epicBranchOwnSource:
					ownSource = true
				}
			}
			if !created && !target.fresh && !ownSource && !target.existingBranchUsable() {
				source := target.source()
				results[i] = epicBranchResult{warnings: []string{fmt.Sprintf("Repository %s: epic branch %s already exists on the remote but was not created from %s for this issue; it may have been cut from a former parent's epic branch and was not recorded. Delete it on the remote (merge it first if needed) and save again to cut it from %s, or pick a different branch", repository.Name, target.branch, source, source)}}
				return
			}
			if !created && target.fresh {
				results[i] = epicBranchResult{warnings: []string{fmt.Sprintf("Repository %s: epic branch %s still exists on the remote and was cut from the issue's old parent; it was not recorded. Delete it on the remote (merge it first if needed) and save again to cut it from the new base, or pick a different branch", repository.Name, target.branch)}}
				return
			}
			result := epicBranchResult{ok: true, created: created, ownSource: ownSource}
			if !created && !ownSource && !(target.recordedFromKnown && target.existingBranchUsable()) {
				// Issue numbers are only unique per project and tracker
				// issues reuse external numbers, so a branch that already
				// exists may belong to another epic: record it, but say so.
				result.warnings = []string{fmt.Sprintf("Repository %s: epic branch %s already existed on the remote and was recorded as is; check that it belongs to this epic", repository.Name, target.branch)}
			}
			results[i] = result
		}()
	}
	wg.Wait()
	return results
}

// epicBranchOwnership is what the stored issue says about an existing epic
// branch, see epicBranchAlreadyOwn.
type epicBranchOwnership int

const (
	epicBranchForeign epicBranchOwnership = iota
	// epicBranchRecorded: the issue already records the branch.
	epicBranchRecorded
	// epicBranchOwnSource: the issue stores the target's source (pending or
	// final) for the branch.
	epicBranchOwnSource
)

// epicBranchAlreadyOwn rereads the issue recording target to tell whether an
// existing epic branch is the platform's own: a concurrent save may have
// recorded it since this save was planned, or stored its pending source
// before pushing it (see storePendingEpicBranchSource).
func (h issuesHandlers) epicBranchAlreadyOwn(target epicBranchTarget) epicBranchOwnership {
	if strings.TrimSpace(target.issueID) == "" {
		return epicBranchForeign
	}
	issue, ok := h.repo.Issue(target.issueID)
	if !ok {
		return epicBranchForeign
	}
	h.normalizeLegacyIssueBaseBranch(&issue)
	id := target.repository.ID
	if issue.WorkBranchForRepository(id) == target.branch && strings.TrimSpace(issue.ParentID) == target.parentID {
		return epicBranchRecorded
	}
	if from, known := issue.EpicBranchIntentFor(id, target.branch); known && from == target.recordSource() {
		return epicBranchOwnSource
	}
	return epicBranchForeign
}

// storePendingEpicBranchSource stores target's source as pending on the issue
// recording it before the branch is pushed, so a retry after a failed record
// or a concurrent save of the same branch recognises the branch as the
// platform's own (see epicBranchAlreadyOwn). It only does so for a branch that
// would otherwise be refused when found on the remote (see
// existingBranchUsable), or that a reparenting save cleared (fresh: the
// issue's old source entry would otherwise stay and a later save could take a
// branch cut from the new parent as cut from the old source), and that the
// remote reports missing: a branch that
// already exists may have been cut from another base. Failures are logged and
// leave the earlier behaviour (the branch is refused if found later). It
// reports whether it replaced a pending source with a different one: another
// save may be pushing the branch from that source, so this save must not
// claim the branch when it finds it on the remote. The replaced entry then
// stores domain.EpicBranchFromContested instead of this save's source, so a
// later save (a retry included) does not claim the branch either.
//
// moved is set (see epicBranchBaseChanged) when the issue recording target
// was moved, or its parent's epic branch changed, since the save was planned:
// the caller must not push the branch, which would be cut from the old base
// and recorded on no issue, so a later save could find it on the remote.
func (h issuesHandlers) storePendingEpicBranchSource(ctx context.Context, userID int64, target epicBranchTarget) (replaced bool, moved string) {
	if h.remoteBranchExists == nil || strings.TrimSpace(target.issueID) == "" || (!target.fresh && target.existingBranchUsable()) {
		return false, ""
	}
	exists, err := h.remoteBranchExists(ctx, userID, target.repository, target.branch)
	if err != nil || exists {
		if err != nil {
			log.Printf("check epic branch %s on repository %s: %v", target.branch, target.repository.ID, err)
		}
		return false, ""
	}
	from := target.recordSource()
	id := target.repository.ID
	_, err = h.repo.PatchIssue(target.issueID, func(issue *domain.Issue) error {
		replaced, moved = false, ""
		if changed := h.epicBranchBaseChanged(*issue, target); changed != "" {
			moved = changed
			return errEpicBranchesUnchanged
		}
		recorded := *issue
		h.normalizeLegacyIssueBaseBranch(&recorded)
		if recorded.WorkBranchForRepository(id) != "" {
			return errEpicBranchesUnchanged
		}
		stored := domain.EpicBranchSource{Branch: target.branch, From: from, Pending: true}
		if current, known := issue.EpicBranchIntentFor(id, target.branch); known {
			if current == from {
				return errEpicBranchesUnchanged
			}
			if source := issue.EpicBranchSources[id]; source.Pending && strings.TrimSpace(source.Branch) == target.branch {
				replaced = true
				// Another save may be pushing the branch from its source:
				// mark the source unknown instead of storing this save's,
				// so neither this save nor a later one (a retry included)
				// claims a branch it finds on the remote.
				if current == domain.EpicBranchFromContested {
					return errEpicBranchesUnchanged
				}
				stored.From = domain.EpicBranchFromContested
			}
		}
		sources := make(map[string]domain.EpicBranchSource, len(issue.EpicBranchSources)+1)
		for key, value := range issue.EpicBranchSources {
			sources[key] = value
		}
		sources[id] = stored
		issue.EpicBranchSources = sources
		return nil
	})
	if err != nil && !errors.Is(err, errEpicBranchesUnchanged) {
		log.Printf("store pending epic branch source %s on issue %s: %v", target.branch, target.issueID, err)
		return false, ""
	}
	return replaced, moved
}

func epicTargetList(added map[string]epicBranchTarget) string {
	branches := make(map[string]string, len(added))
	for id, target := range added {
		branches[id] = target.branch
	}
	return epicBranchList(branches)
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
// recorded yet, with their validated epic branch names. A repository whose
// epic branch is already recorded by another issue on the same remote is
// skipped with a warning, so two epics with the same number never share one
// branch.
func (h issuesHandlers) epicBranchTargets(loadScope func() *epicBranchScope, number int, epic domain.Issue) ([]epicBranchTarget, []string, error) {
	// Older intake and tracker sync stored the repository default as
	// BaseBranch; that is not an epic branch.
	h.normalizeLegacyIssueBaseBranch(&epic)
	var targets []epicBranchTarget
	var warnings []string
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
			return nil, nil, HTTPError{Status: http.StatusBadRequest, Message: fmt.Sprintf("Repository %s: %v; adjust the repository work-branch prefix", repository.Name, err)}
		}
		target := epicBranchTarget{repository: repository, branch: branch, targetBase: epic.TargetBranchForRepository(id)}
		target.recordedFrom, target.recordedFromKnown = epic.EpicBranchIntentFor(id, branch)
		targets = append(targets, target)
	}
	if len(targets) == 0 {
		return nil, nil, nil
	}
	scope := loadScope()
	kept := targets[:0]
	for _, target := range targets {
		if owner, ok := epicBranchOwner(scope, epic, target.repository, target.branch); ok {
			// Repositories and issues are project-scoped: only name an owner
			// in the epic's own project, never one the user may not access.
			ownerRef := "another issue"
			if owner.ProjectID == epic.ProjectID {
				ownerRef = fmt.Sprintf("issue #%d (%s)", owner.Number, owner.Title)
			}
			warnings = append(warnings, fmt.Sprintf("Repository %s: epic branch %s is already recorded by %s; it was not recorded for this epic", target.repository.Name, target.branch, ownerRef))
			continue
		}
		kept = append(kept, target)
	}
	return kept, warnings, nil
}

// overlayPendingIssue replaces the stored copy of the issue being saved with
// its pending version (or adds it when it is new). Planning runs before the
// save, so the stored copy may still hold an old ParentID: an issue being
// attached to an epic must count as that epic's child, not as a rival owner
// of the epic branch.
func overlayPendingIssue(issues []domain.Issue, pending domain.Issue) []domain.Issue {
	out := make([]domain.Issue, 0, len(issues)+1)
	replaced := false
	for _, issue := range issues {
		if pending.ID != "" && issue.ID == pending.ID {
			out = append(out, pending)
			replaced = true
			continue
		}
		out = append(out, issue)
	}
	if !replaced {
		out = append(out, pending)
	}
	return out
}

// epicBranchOwner finds another issue that already records branch on
// repository or on any repository with the same remote. The epic's own
// children are not owners: they build on the epic branch.
func epicBranchOwner(scope *epicBranchScope, epic domain.Issue, repository domain.Repository, branch string) (domain.Issue, bool) {
	key := repositoryRemoteKey(repository)
	sameRemote := map[string]bool{repository.ID: true}
	for _, other := range scope.repositories {
		if key != "" && repositoryRemoteKey(other) == key {
			sameRemote[other.ID] = true
		}
	}
	for _, other := range scope.issues {
		if other.ID == epic.ID || (epic.ID != "" && strings.TrimSpace(other.ParentID) == epic.ID) {
			continue
		}
		for _, id := range scope.boundRepositoryIDs(other) {
			if sameRemote[id] && other.WorkBranchForRepository(id) == branch {
				return other, true
			}
		}
	}
	return domain.Issue{}, false
}

// repositoryRemoteKey normalizes a repository's remote so repositories bound
// to the same remote in different projects compare equal, whatever form the
// clone URL takes: https://host/org/repo.git, ssh://git@host:22/org/repo and
// git@host:org/repo all give "host/org/repo". Scheme, user and port are
// ignored (one host serves HTTPS and SSH on different ports); host and path
// compare case-insensitively. Local paths are only cleaned.
func repositoryRemoteKey(repository domain.Repository) string {
	remote := strings.TrimSpace(repository.CloneURL)
	if remote == "" {
		remote = strings.TrimSpace(repository.LocalPath)
	}
	if remote == "" {
		return ""
	}
	host, path := "", remote
	if scheme, rest, ok := strings.Cut(remote, "://"); ok && scheme != "" && !strings.ContainsAny(scheme, "/\\") {
		if strings.EqualFold(scheme, "file") {
			path = rest
		} else if u, err := url.Parse(remote); err == nil && u.Host != "" {
			host, path = u.Hostname(), u.Path
		} else {
			authority, p, _ := strings.Cut(rest, "/")
			host, path = authority, p
		}
	} else if authority, p, ok := strings.Cut(remote, ":"); ok && !strings.ContainsAny(authority, "/\\") && len(authority) > 1 {
		// scp-like syntax: [user@]host:path. A one-letter "authority" is
		// a Windows drive, not a host.
		host, path = authority, p
	}
	if at := strings.LastIndex(host, "@"); at >= 0 {
		host = host[at+1:]
	}
	if h, _, ok := strings.Cut(host, ":"); ok && !strings.HasPrefix(host, "[") {
		host = h
	}
	host = strings.Trim(host, "[]")
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	path = strings.Trim(path, "/")
	if host == "" {
		return strings.ToLower(path)
	}
	return strings.ToLower(host + "/" + path)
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
// Ownership is checked again under the issue write lock: another epic may have
// recorded the same branch on the same remote since the save was planned, and
// such a branch is skipped with a warning instead of being shared. So is a
// branch whose issue moved to another parent, or whose parent's epic branch
// (the source it was cut from) changed, since the save was planned: it was
// cut from the old base. Recording a branch resets the issue's clarification
// session, like any other branch edit.
func (h issuesHandlers) storeEpicBranches(c *gin.Context, issueID string, added map[string]epicBranchTarget) ([]string, error) {
	var warnings []string
	_, err := h.repo.PatchIssue(issueID, func(issue *domain.Issue) error {
		warnings = nil
		before := *issue
		scope := h.newEpicBranchScope()
		owned := make(map[string]string, len(added))
		for id, target := range added {
			branch := target.branch
			repository, ok := h.repo.Repository(id)
			if !ok {
				repository = domain.Repository{ID: id, Name: id}
			}
			if moved := h.epicBranchBaseChanged(*issue, target); moved != "" {
				warnings = append(warnings, fmt.Sprintf("Repository %s: epic branch %s was not recorded because %s since the save started; it was cut from the old base. Delete it on the remote (merge it first if needed) and save the issue again to cut it from the new base", repository.Name, branch, moved))
				continue
			}
			if owner, taken := epicBranchOwner(scope, *issue, repository, branch); taken {
				ownerRef := "another issue"
				if owner.ProjectID == issue.ProjectID {
					ownerRef = fmt.Sprintf("issue #%d (%s)", owner.Number, owner.Title)
				}
				warnings = append(warnings, fmt.Sprintf("Repository %s: epic branch %s was recorded by %s meanwhile; it was not recorded for this epic", repository.Name, branch, ownerRef))
				continue
			}
			owned[id] = branch
		}
		slices.Sort(warnings)
		recorded := before
		h.normalizeLegacyIssueBaseBranch(&recorded)
		if !h.recordIssueRepositoryBranches(issue, owned) {
			return errEpicBranchesUnchanged
		}
		recordEpicBranchSources(issue, recorded, owned, added)
		h.invalidateIssueClarifySessionOnRepositoryChange(issue, before)
		if detail, changes := issueChangeDetail(before, *issue); len(changes) != 0 {
			h.recordIssueOperation(c, issue, "update", detail, changes...)
		}
		return nil
	})
	if errors.Is(err, errEpicBranchesUnchanged) {
		return warnings, nil
	}
	return warnings, err
}

// recordEpicBranchSources stores, for each branch in owned that the save just
// recorded on issue (before holds the issue's previous branches), the branch
// it was cut from, when that is known: the save created it, or it matches the
// source stored when the platform created it earlier.
func recordEpicBranchSources(issue *domain.Issue, before domain.Issue, owned map[string]string, added map[string]epicBranchTarget) {
	for id, branch := range owned {
		target := added[id]
		if before.WorkBranchForRepository(id) != "" || issue.WorkBranchForRepository(id) != branch {
			continue
		}
		if !target.created && !(target.recordedFromKnown && target.recordedFrom == target.recordSource()) {
			continue
		}
		sources := make(map[string]domain.EpicBranchSource, len(issue.EpicBranchSources)+1)
		for key, value := range issue.EpicBranchSources {
			sources[key] = value
		}
		sources[id] = domain.EpicBranchSource{Branch: branch, From: target.recordSource()}
		issue.EpicBranchSources = sources
	}
}

// epicBranchBaseChanged describes how the base of target changed since the
// save was planned, or returns "": issue (the stored issue recording target)
// has another parent now, that parent's epic branch for the repository is
// no longer the branch target was cut from, or (a top-level epic) the MR
// target branch it selected for the repository changed. A source planned by the same save
// may still be unrecorded.
func (h issuesHandlers) epicBranchBaseChanged(issue domain.Issue, target epicBranchTarget) string {
	if strings.TrimSpace(issue.ParentID) != target.parentID {
		return fmt.Sprintf("issue #%d was moved to another parent", issue.Number)
	}
	from := strings.TrimSpace(target.from)
	if from == "" {
		// A top-level epic branch is cut from the MR target branch the epic
		// selected (or the default branch): another save may have changed
		// that target since this one was planned.
		current := target
		current.targetBase = issue.TargetBranchForRepository(target.repository.ID)
		if current.source() != target.source() {
			return fmt.Sprintf("the MR target branch of issue #%d changed from %s", issue.Number, target.source())
		}
		return ""
	}
	parent, ok := h.repo.Issue(target.parentID)
	if !ok {
		return fmt.Sprintf("the parent issue of #%d was deleted", issue.Number)
	}
	if parent.ProjectID != issue.ProjectID {
		return fmt.Sprintf("the parent issue of #%d was moved to another project", issue.Number)
	}
	h.normalizeLegacyIssueBaseBranch(&parent)
	current := parent.WorkBranchForRepository(target.repository.ID)
	if current == from || (current == "" && target.fromPlanned) {
		return ""
	}
	return fmt.Sprintf("the epic branch of parent issue #%d changed from %s", parent.Number, from)
}

// recordedEpicBranchName reports whether branch is an epic branch for number,
// whatever work-branch prefix it was created with: the repository prefix may
// have changed since the branch was recorded.
func recordedEpicBranchName(number int, branch string) bool {
	return number > 0 && strings.HasSuffix(strings.TrimSpace(branch), "epic-"+strconv.Itoa(number))
}

// Hints for keepRecordedEpicBranches warnings. Clearing a recorded epic branch
// only sticks once the issue has no children; while it still has children the
// same save records (and if needed pushes) the epic branch again.
const (
	epicBranchClearHintSave       = "send clearEpicBranches: true to clear it (while the issue has children the save records the epic branch again; pick a different branch to replace it)"
	epicBranchClearHintTAPDImport = "TAPD import cannot clear it; pick a different branch to replace it, or clear it with an issue save (PUT /api/issues) sending clearEpicBranches: true, which only sticks once the issue has no children"
)

// keepRecordedEpicBranches restores the epic branches recorded on existing
// that an edit leaves blank. The web form always resends the branches it
// loaded, so a form opened before the epic branch was recorded would otherwise
// erase it, and the next save would push it again even after it was deleted.
// Only branches named like an epic branch of existing are kept, whatever
// prefix they were created with (the repository's work-branch prefix may have
// changed since); an explicit different branch still replaces it.
//
// A blank branch is a deliberate clear, and is honored, only when the issue
// has no children left (it is no longer an epic) or the request sets
// clearEpicBranches. The client's updatedAt is not trusted for this: a form
// can resend a refreshed updatedAt with the branches it loaded earlier.
// Clearing an epic's branch restores automatic creation, so the save ensures
// the epic branch again.
//
// It returns one save warning per branch the edit left blank and that was
// restored, so the client learns why its blank branch came back. clearHint
// tells the client how to clear it from the endpoint it called; an endpoint
// without clearEpicBranches must not advise sending it.
func (h issuesHandlers) keepRecordedEpicBranches(v *domain.Issue, existing domain.Issue, clear bool, clearHint string) []string {
	if !h.epicBranchesEnabled || existing.Number <= 0 || clear {
		return nil
	}
	if !h.issueHasChildren(*v) {
		return nil
	}
	h.normalizeLegacyIssueBaseBranch(&existing)
	kept := map[string]string{}
	for _, id := range h.issueBoundRepositoryIDs(existing) {
		branch := existing.WorkBranchForRepository(id)
		if branch == "" {
			continue
		}
		if recordedEpicBranchName(existing.Number, branch) {
			kept[id] = branch
		}
	}
	if len(kept) == 0 {
		return nil
	}
	before := *v
	h.normalizeLegacyIssueBaseBranch(&before)
	if !h.recordIssueRepositoryBranches(v, kept) {
		return nil
	}
	var warnings []string
	for id, branch := range kept {
		if before.WorkBranchForRepository(id) != "" || v.WorkBranchForRepository(id) != branch {
			continue
		}
		name := id
		if repository, ok := h.repo.Repository(id); ok && strings.TrimSpace(repository.Name) != "" {
			name = repository.Name
		}
		warnings = append(warnings, fmt.Sprintf("Repository %s: epic branch %s was left blank and was kept; %s", name, branch, clearHint))
	}
	slices.Sort(warnings)
	return warnings
}

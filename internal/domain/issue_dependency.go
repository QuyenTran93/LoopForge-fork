package domain

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"agentflow/internal/locale"
)

// MaxIssueDependencies bounds how many prerequisites one requirement lists.
const MaxIssueDependencies = 50

const (
	// IssuePrerequisiteDependency is a requirement listed in DependsOn.
	IssuePrerequisiteDependency = "dependency"
	// IssuePrerequisiteChild is a child the parent integrates.
	IssuePrerequisiteChild = "child"
)

// IssuePrerequisite is one unfinished requirement another one waits for.
type IssuePrerequisite struct {
	ID       string `json:"id"`
	Number   int    `json:"number"`
	Title    string `json:"title"`
	Status   string `json:"status"`
	Relation string `json:"relation"`
}

// NormalizeIssueRelations trims the parent and drops blank or repeated
// prerequisites.
func NormalizeIssueRelations(issue *Issue) {
	issue.ParentID = strings.TrimSpace(issue.ParentID)
	issue.DependsOn = compactStrings(issue.DependsOn)
}

// UnmetIssuePrerequisites lists what issue still waits for among
// projectIssues: unfinished DependsOn entries in their listed order, then the
// unfinished children by number. A deleted prerequisite no longer blocks. A
// cancelled child left the parent's scope, while a cancelled dependency still
// blocks because the downstream requirement lost an input someone must replace.
func UnmetIssuePrerequisites(issue Issue, projectIssues []Issue) []IssuePrerequisite {
	byID := make(map[string]Issue, len(projectIssues))
	for _, other := range projectIssues {
		if other.ProjectID == issue.ProjectID {
			byID[other.ID] = other
		}
	}
	var out []IssuePrerequisite
	for _, id := range issue.DependsOn {
		dep, ok := byID[strings.TrimSpace(id)]
		if !ok || dep.ID == issue.ID || dep.Completed() {
			continue
		}
		out = append(out, issuePrerequisite(dep, IssuePrerequisiteDependency))
	}
	var children []IssuePrerequisite
	for _, child := range byID {
		if child.ID == issue.ID || strings.TrimSpace(child.ParentID) != issue.ID || child.Completed() || child.Status == "cancelled" {
			continue
		}
		children = append(children, issuePrerequisite(child, IssuePrerequisiteChild))
	}
	sort.Slice(children, func(i, j int) bool { return children[i].Number < children[j].Number })
	return append(out, children...)
}

func issuePrerequisite(issue Issue, relation string) IssuePrerequisite {
	return IssuePrerequisite{ID: issue.ID, Number: issue.Number, Title: issue.Title, Status: issue.Status, Relation: relation}
}

// IssuePrerequisitesBlockedReason explains why a requirement waiting for
// unmet cannot start a LOOP yet. It is empty when nothing is unmet.
func IssuePrerequisitesBlockedReason(unmet []IssuePrerequisite, lang locale.Language) string {
	var deps, children []string
	for _, p := range unmet {
		label := fmt.Sprintf("#%d %s%s", p.Number, shortIssueTitle(p.Title), lang.Text("（"+issueStatusText(p.Status, lang)+"）", " ("+issueStatusText(p.Status, lang)+")"))
		if p.Relation == IssuePrerequisiteChild {
			children = append(children, label)
		} else {
			deps = append(deps, label)
		}
	}
	sep := lang.Text("、", ", ")
	var parts []string
	if len(deps) > 0 {
		parts = append(parts, lang.Text("前置需求未完成：", "Prerequisites not completed: ")+strings.Join(deps, sep))
	}
	if len(children) > 0 {
		parts = append(parts, lang.Text("子需求未完成：", "Child requirements not completed: ")+strings.Join(children, sep))
	}
	return strings.Join(parts, lang.Text("；", "; "))
}

func shortIssueTitle(title string) string {
	runes := []rune(strings.TrimSpace(title))
	if len(runes) > 40 {
		return string(runes[:40]) + "…"
	}
	return string(runes)
}

func issueStatusText(status string, lang locale.Language) string {
	switch status {
	case "backlog":
		return lang.Text("待规划", "Backlog")
	case "todo":
		return lang.Text("待处理", "Todo")
	case "in_progress":
		return lang.Text("进行中", "In progress")
	case "in_review":
		return lang.Text("评审中", "In review")
	case "blocked":
		return lang.Text("已阻塞", "Blocked")
	case "cancelled":
		return lang.Text("已取消", "Cancelled")
	case "":
		return lang.Text("未开始", "Not started")
	}
	return status
}

// ValidateIssueRelations checks the parent and prerequisites of a
// normalized issue against the other requirements of its project.
// projectIssues may still hold the stored copy of issue; issue replaces it.
func ValidateIssueRelations(issue Issue, projectIssues []Issue, lang locale.Language) error {
	byID := make(map[string]Issue, len(projectIssues)+1)
	for _, other := range projectIssues {
		if other.ProjectID == issue.ProjectID {
			byID[other.ID] = other
		}
	}
	if issue.ID != "" {
		if stored, ok := byID[issue.ID]; ok && issue.Number == 0 {
			issue.Number = stored.Number
		}
		byID[issue.ID] = issue
	}
	if len(issue.DependsOn) > MaxIssueDependencies {
		return errors.New(lang.Text(fmt.Sprintf("前置需求最多 %d 条", MaxIssueDependencies), fmt.Sprintf("A requirement can list at most %d prerequisites", MaxIssueDependencies)))
	}
	if issue.ParentID != "" {
		if issue.ParentID == issue.ID {
			return errors.New(lang.Text("父需求不能是它自己", "A requirement cannot be its own parent"))
		}
		if _, ok := byID[issue.ParentID]; !ok {
			return errors.New(lang.Text("父需求不存在或不属于当前项目："+issue.ParentID, "The parent requirement does not exist in this project: "+issue.ParentID))
		}
		seen := map[string]bool{}
		for id := issue.ParentID; id != ""; id = strings.TrimSpace(byID[id].ParentID) {
			if id == issue.ID {
				return errors.New(lang.Text("不能把需求挂到它自己的子需求下面", "A requirement cannot be placed under one of its own children"))
			}
			if seen[id] {
				break
			}
			seen[id] = true
		}
	}
	for _, id := range issue.DependsOn {
		if id == issue.ID {
			return errors.New(lang.Text("需求不能依赖它自己", "A requirement cannot depend on itself"))
		}
		if _, ok := byID[id]; !ok {
			return errors.New(lang.Text("前置需求不存在或不属于当前项目："+id, "The prerequisite does not exist in this project: "+id))
		}
	}
	if cycle := issueWaitCycle(issue.ID, byID); len(cycle) > 0 {
		labels := make([]string, 0, len(cycle))
		for _, id := range cycle {
			labels = append(labels, fmt.Sprintf("#%d", byID[id].Number))
		}
		return errors.New(lang.Text("依赖会形成循环等待：", "The dependencies would wait on each other: ") + strings.Join(labels, " → "))
	}
	return nil
}

// issueWaitCycle returns a path start → … → start through the wait-for
// graph, where a requirement waits for its DependsOn and its children. Every
// edge an edit adds touches the edited requirement, so a new cycle passes
// through start.
func issueWaitCycle(start string, byID map[string]Issue) []string {
	if start == "" {
		return nil
	}
	children := map[string][]string{}
	for id, issue := range byID {
		if parent := strings.TrimSpace(issue.ParentID); parent != "" {
			children[parent] = append(children[parent], id)
		}
	}
	for _, ids := range children {
		sort.Strings(ids)
	}
	waits := func(id string) []string {
		return append(append([]string(nil), byID[id].DependsOn...), children[id]...)
	}
	visited := map[string]bool{}
	var path []string
	var walk func(id string) bool
	walk = func(id string) bool {
		for _, next := range waits(id) {
			if _, ok := byID[next]; !ok {
				continue
			}
			if next == start {
				path = append(path, next)
				return true
			}
			if visited[next] {
				continue
			}
			visited[next] = true
			path = append(path, next)
			if walk(next) {
				return true
			}
			path = path[:len(path)-1]
		}
		return false
	}
	path = []string{start}
	if walk(start) {
		return path
	}
	return nil
}

// DependencyStatus is the computed (never stored) evaluation of one DependsOn
// edge of an issue. Unlike UnmetIssuePrerequisites, which only asks whether a
// prerequisite completed, it also reads the prerequisite's delivery MRs so a
// dependency merged only to a baseline (not the default branch) still blocks.
// It is the shared shape for the scheduler, API views and the UI so none of
// them re-derive "is this dependency ready".
type DependencyStatus struct {
	IssueID string `json:"issueId"`
	Number  int    `json:"number,omitempty"`
	Title   string `json:"title,omitempty"`
	// State is one of the DependencyState* constants.
	State string `json:"state"`
	// SatisfiedBy explains how a satisfied dependency qualified: merged_mr (all
	// live delivery MRs reached the default branch) or status (completed without
	// an MR). Empty unless State is satisfied.
	SatisfiedBy string `json:"satisfiedBy,omitempty"`
	// Reason is a short human-facing note for the status chip / blocker list.
	Reason string `json:"reason,omitempty"`
}

// Dependency states. Only "satisfied" unblocks; every other state blocks.
const (
	DependencyStateSatisfied  = "satisfied"
	DependencyStatePending    = "pending"
	DependencyStateIntegrated = "integrated"
	DependencyStateCancelled  = "cancelled"
	DependencyStateMissing    = "missing"
	DependencyStateCycle      = "cycle"
)

// SatisfiedBy signals.
const (
	DependencySatisfiedByMergedMR = "merged_mr"
	DependencySatisfiedByStatus   = "status"
)

// EvaluateIssueDependencies computes the status of every DependsOn entry of
// issue in declared order, using lookup to resolve each dependency's current
// state. A dependency that leads back to issue through stored edges is marked
// as a cycle (defensive against hand-edited or legacy data). It returns nil
// when issue has no dependencies.
func EvaluateIssueDependencies(issue Issue, lookup func(id string) (Issue, bool), lang locale.Language) []DependencyStatus {
	deps := compactStrings(issue.DependsOn)
	if len(deps) == 0 {
		return nil
	}
	out := make([]DependencyStatus, 0, len(deps))
	for _, dep := range deps {
		out = append(out, evaluateOneDependency(dep, issue, lookup, lang))
	}
	return out
}

func evaluateOneDependency(dep string, issue Issue, lookup func(id string) (Issue, bool), lang locale.Language) DependencyStatus {
	status := DependencyStatus{IssueID: dep}

	// Defensive cycle detection first: if following dep's stored edges leads back
	// to issue, the stored data holds a cycle. Block without panicking.
	if dependencyReaches(dep, issue.ID, lookup) {
		status.State = DependencyStateCycle
		status.Reason = lang.Text("依赖形成循环，请修正依赖关系", "Dependency cycle — fix the dependency graph")
		if target, ok := lookupDependency(dep, lookup); ok {
			status.Number, status.Title = target.Number, target.Title
		}
		return status
	}

	target, ok := lookupDependency(dep, lookup)
	if !ok {
		status.State = DependencyStateMissing
		status.Reason = lang.Text("前置需求不存在，请移除或替换", "Dependency not found — remove or replace it")
		return status
	}
	status.Number, status.Title = target.Number, target.Title

	switch {
	case strings.EqualFold(strings.TrimSpace(target.Status), "cancelled"):
		status.State = DependencyStateCancelled
		status.Reason = lang.Text("前置需求已取消，请移除或替换", "Dependency cancelled — remove or replace it")
	case strings.EqualFold(strings.TrimSpace(target.DeliveryState), "reopened"):
		status.State = DependencyStatePending
		status.Reason = lang.Text("已重新打开，处理中", "Reopened and in progress")
	default:
		mrs := target.DeliveryMRList()
		if len(mrs) > 0 {
			switch AggregateDeliveryMRState(mrs) {
			case "merged":
				status.State = DependencyStateSatisfied
				status.SatisfiedBy = DependencySatisfiedByMergedMR
				status.Reason = lang.Text("交付 MR 已全部合入默认分支", "All delivery MRs merged to the default branch")
			case "integrated":
				status.State = DependencyStateIntegrated
				status.Reason = lang.Text("已合入基线，尚未合入默认分支", "Merged to baseline, not yet in the default branch")
			default:
				status.State = DependencyStatePending
				status.Reason = lang.Text("交付 MR 尚未合入", "Delivery MR not merged yet")
			}
		} else if target.Completed() {
			status.State = DependencyStateSatisfied
			status.SatisfiedBy = DependencySatisfiedByStatus
			status.Reason = lang.Text("已完成，无交付 MR", "Marked done without a delivery MR")
		} else {
			status.State = DependencyStatePending
			status.Reason = lang.Text("尚未完成", "Not completed yet")
		}
	}
	return status
}

func lookupDependency(id string, lookup func(id string) (Issue, bool)) (Issue, bool) {
	if lookup == nil {
		return Issue{}, false
	}
	return lookup(id)
}

// dependencyReaches reports whether target is reachable from start by following
// stored DependsOn edges. A visited set bounds the walk so an unrelated cycle in
// the stored data cannot make it loop forever.
func dependencyReaches(start, target string, lookup func(id string) (Issue, bool)) bool {
	if lookup == nil {
		return false
	}
	seen := map[string]bool{}
	var walk func(id string) bool
	walk = func(id string) bool {
		if id == target {
			return true
		}
		if seen[id] {
			return false
		}
		seen[id] = true
		node, ok := lookup(id)
		if !ok {
			return false
		}
		for _, next := range compactStrings(node.DependsOn) {
			if walk(next) {
				return true
			}
		}
		return false
	}
	return walk(start)
}

// DependenciesSatisfied reports whether every dependency is satisfied. No
// dependencies (nil/empty) counts as satisfied.
func DependenciesSatisfied(statuses []DependencyStatus) bool {
	for _, s := range statuses {
		if s.State != DependencyStateSatisfied {
			return false
		}
	}
	return true
}

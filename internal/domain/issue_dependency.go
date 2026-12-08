package domain

import (
	"errors"
	"fmt"
	"strings"
)

// MaxIssueDependencies is the hard cap on how many dependencies one issue may
// declare. It guards the JSON payload against runaway or junk data; a write
// above it is rejected with ErrDependencyTooMany.
const MaxIssueDependencies = 50

// DependencyStatus is the computed (never stored) evaluation of one dependency
// edge of an issue. It is the single shared shape used by the scheduler, the
// API views and the UI so none of them re-derive "is this dependency ready".
type DependencyStatus struct {
	IssueID string `json:"issueId"`
	Number  int    `json:"number,omitempty"`
	Title   string `json:"title,omitempty"`
	// State is one of the Dependency*State constants.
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

// Dependency validation errors. They are sentinels; a DependencyError wraps one
// and carries the offending id (or cycle path) so callers can both classify with
// errors.Is and report the specific violation.
var (
	ErrDependencySelf         = errors.New("issue cannot depend on itself")
	ErrDependencyNotFound     = errors.New("dependency issue not found")
	ErrDependencyCrossProject = errors.New("dependency issue belongs to another project")
	ErrDependencyCycle        = errors.New("dependency cycle detected")
	ErrDependencyTooMany      = errors.New("too many dependencies")
)

// DependencyError wraps a dependency sentinel with the specific offending id or,
// for a cycle, the path of issue IDs that form it. errors.Is(err, ErrDependency*)
// identifies the kind.
type DependencyError struct {
	// Kind is one of the ErrDependency* sentinels.
	Kind error
	// IssueID is the offending dependency id for self / not_found / cross_project.
	IssueID string
	// Path is the cycle of issue IDs for ErrDependencyCycle, e.g. [a, b, a].
	Path []string
	// Limit is the cap for ErrDependencyTooMany; Count is the attempted size.
	Limit int
	Count int
}

func (e *DependencyError) Error() string {
	switch {
	case errors.Is(e.Kind, ErrDependencyCycle):
		return fmt.Sprintf("dependency cycle detected: %s", strings.Join(e.Path, " -> "))
	case errors.Is(e.Kind, ErrDependencyTooMany):
		return fmt.Sprintf("too many dependencies: %d exceeds limit of %d", e.Count, e.Limit)
	case errors.Is(e.Kind, ErrDependencySelf):
		return "issue cannot depend on itself"
	case errors.Is(e.Kind, ErrDependencyNotFound):
		return fmt.Sprintf("dependency issue not found: %s", e.IssueID)
	case errors.Is(e.Kind, ErrDependencyCrossProject):
		return fmt.Sprintf("dependency issue belongs to another project: %s", e.IssueID)
	default:
		if e.Kind != nil {
			return e.Kind.Error()
		}
		return "invalid dependency"
	}
}

// Unwrap exposes the sentinel kind for errors.Is.
func (e *DependencyError) Unwrap() error { return e.Kind }

// NormalizeDependencyIDs trims each id, drops empties and duplicates, and keeps
// first-seen order. It returns nil when nothing remains so an all-blank input
// does not masquerade as an explicit empty list.
func NormalizeDependencyIDs(ids []string) []string {
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ValidateIssueDependencies checks the proposed dependency set of issue before
// it is stored. lookup resolves any issue by id (existence + project). projectIssues
// are the issues of issue's project, used to build the graph for cycle detection
// with issue's proposed edges applied. It returns a *DependencyError (wrapping a
// sentinel) on the first violation, or nil when the set is valid.
//
// Checks, in order: hard cap, self-reference, missing, cross-project, cycle.
func ValidateIssueDependencies(issue Issue, lookup func(id string) (Issue, bool), projectIssues []Issue) error {
	deps := NormalizeDependencyIDs(issue.DependsOnIssueIDs)
	if len(deps) == 0 {
		return nil
	}
	if len(deps) > MaxIssueDependencies {
		return &DependencyError{Kind: ErrDependencyTooMany, Limit: MaxIssueDependencies, Count: len(deps)}
	}
	for _, dep := range deps {
		if dep == issue.ID {
			return &DependencyError{Kind: ErrDependencySelf, IssueID: dep}
		}
		target, ok := resolveDependency(dep, issue, lookup)
		if !ok {
			return &DependencyError{Kind: ErrDependencyNotFound, IssueID: dep}
		}
		if strings.TrimSpace(target.ProjectID) != strings.TrimSpace(issue.ProjectID) {
			return &DependencyError{Kind: ErrDependencyCrossProject, IssueID: dep}
		}
	}

	// Build the dependency graph of the project with issue's proposed edges
	// applied, then look for a cycle reachable from issue.
	adj := make(map[string][]string, len(projectIssues)+1)
	for _, pi := range projectIssues {
		id := strings.TrimSpace(pi.ID)
		if id == "" {
			continue
		}
		adj[id] = NormalizeDependencyIDs(pi.DependsOnIssueIDs)
	}
	adj[issue.ID] = deps

	const (
		white = 0
		gray  = 1
		black = 2
	)
	color := make(map[string]int, len(adj))
	var stack []string
	var cycle []string
	var dfs func(id string) bool
	dfs = func(id string) bool {
		color[id] = gray
		stack = append(stack, id)
		for _, next := range adj[id] {
			switch color[next] {
			case gray:
				// Back-edge: the cycle runs from next's position on the stack to
				// the end, closing back on next.
				for idx := range stack {
					if stack[idx] == next {
						cycle = append(append([]string(nil), stack[idx:]...), next)
						break
					}
				}
				return true
			case white:
				if dfs(next) {
					return true
				}
			}
		}
		stack = stack[:len(stack)-1]
		color[id] = black
		return false
	}
	if dfs(issue.ID) {
		return &DependencyError{Kind: ErrDependencyCycle, Path: cycle}
	}
	return nil
}

// resolveDependency resolves a dependency id, preferring issue itself so an
// in-flight (not yet stored) issue validates against its own identity.
func resolveDependency(id string, issue Issue, lookup func(id string) (Issue, bool)) (Issue, bool) {
	if id == issue.ID {
		return issue, true
	}
	if lookup == nil {
		return Issue{}, false
	}
	return lookup(id)
}

// EvaluateIssueDependencies computes the status of every dependency of issue in
// declared order, using lookup to resolve each dependency's current state. It
// applies the shared "dependency satisfied" rules and marks a dependency that
// leads back to issue through stored edges as a cycle (defensive against
// hand-edited or legacy data). It returns nil when issue has no dependencies.
func EvaluateIssueDependencies(issue Issue, lookup func(id string) (Issue, bool)) []DependencyStatus {
	deps := NormalizeDependencyIDs(issue.DependsOnIssueIDs)
	if len(deps) == 0 {
		return nil
	}
	out := make([]DependencyStatus, 0, len(deps))
	for _, dep := range deps {
		out = append(out, evaluateOneDependency(dep, issue, lookup))
	}
	return out
}

func evaluateOneDependency(dep string, issue Issue, lookup func(id string) (Issue, bool)) DependencyStatus {
	status := DependencyStatus{IssueID: dep}

	// Defensive cycle detection first: if following dep's stored edges leads back
	// to issue, the stored data holds a cycle. Block without panicking.
	if dependencyReaches(dep, issue.ID, lookup) {
		status.State = DependencyStateCycle
		status.Reason = "Dependency cycle — fix the dependency graph"
		if target, ok := lookupDependency(dep, lookup); ok {
			status.Number, status.Title = target.Number, target.Title
		}
		return status
	}

	target, ok := lookupDependency(dep, lookup)
	if !ok {
		status.State = DependencyStateMissing
		status.Reason = "Dependency not found — remove or replace it"
		return status
	}
	status.Number, status.Title = target.Number, target.Title

	switch {
	case strings.EqualFold(strings.TrimSpace(target.Status), "cancelled"):
		status.State = DependencyStateCancelled
		status.Reason = "Dependency cancelled — remove or replace it"
	case strings.EqualFold(strings.TrimSpace(target.DeliveryState), "reopened"):
		status.State = DependencyStatePending
		status.Reason = "Reopened and in progress"
	default:
		mrs := target.DeliveryMRList()
		if len(mrs) > 0 {
			switch AggregateDeliveryMRState(mrs) {
			case "merged":
				status.State = DependencyStateSatisfied
				status.SatisfiedBy = DependencySatisfiedByMergedMR
				status.Reason = "All delivery MRs merged to the default branch"
			case "integrated":
				status.State = DependencyStateIntegrated
				status.Reason = "Merged to baseline, not yet in the default branch"
			default:
				status.State = DependencyStatePending
				status.Reason = "Delivery MR not merged yet"
			}
		} else if target.Completed() {
			status.State = DependencyStateSatisfied
			status.SatisfiedBy = DependencySatisfiedByStatus
			status.Reason = "Marked done without a delivery MR"
		} else {
			status.State = DependencyStatePending
			status.Reason = "Not completed yet"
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
// stored DependsOnIssueIDs edges. A visited set bounds the walk so an unrelated
// cycle in the stored data cannot make it loop forever.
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
		for _, next := range NormalizeDependencyIDs(node.DependsOnIssueIDs) {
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

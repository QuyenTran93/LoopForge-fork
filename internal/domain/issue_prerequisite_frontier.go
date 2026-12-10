package domain

import (
	"sort"
	"strings"
)

// FrontierStuck is an unfinished prerequisite that cannot be promoted, with
// the reason an operator reads.
type FrontierStuck struct {
	Issue  Issue  `json:"issue"`
	Reason string `json:"reason"`
}

// FrontierStuckCancelled is the reason reported for a cancelled prerequisite.
const FrontierStuckCancelled = "prerequisite is cancelled"

// PrerequisiteFrontier walks the unfinished prerequisites of issue
// recursively, through the same wait-for relation UnmetIssuePrerequisites uses
// (unfinished DependsOn entries and unfinished, non-cancelled children), and
// splits the ones that could start now:
//
//   - ready: prerequisites with no unfinished prerequisite of their own for
//     which promotable returns true;
//   - stuck: prerequisites with no unfinished prerequisite of their own that
//     cannot be promoted, with the reason. A cancelled prerequisite is always
//     stuck and its own prerequisites are not walked, since finishing them
//     cannot unblock it.
//
// Prerequisites that still wait for others appear in neither list; their own
// prerequisites do. Each issue appears at most once and issue itself never
// does, even through a cycle. Both lists are in topological order: deepest
// (longest wait-for path from issue) first, then by issue number. promotable
// may be nil, which treats every prerequisite as promotable. The function is
// pure and does no I/O.
func PrerequisiteFrontier(issue Issue, projectIssues []Issue, promotable func(Issue) (bool, string)) (ready []Issue, stuck []FrontierStuck) {
	byID := make(map[string]Issue, len(projectIssues))
	for _, other := range projectIssues {
		if other.ProjectID == issue.ProjectID {
			byID[other.ID] = other
		}
	}
	// Discover the reachable subgraph breadth-first, guarded by visited.
	edges := map[string][]string{}
	unmetCount := map[string]int{}
	depth := map[string]int{}
	visited := map[string]bool{issue.ID: true}
	var order []string
	queue := []Issue{issue}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		if current.ID != issue.ID && strings.EqualFold(strings.TrimSpace(current.Status), "cancelled") {
			continue
		}
		unmet := UnmetIssuePrerequisites(current, projectIssues)
		unmetCount[current.ID] = len(unmet)
		for _, p := range unmet {
			if p.ID == issue.ID {
				continue
			}
			edges[current.ID] = append(edges[current.ID], p.ID)
			if visited[p.ID] {
				continue
			}
			next, ok := byID[p.ID]
			if !ok {
				continue
			}
			visited[p.ID] = true
			depth[p.ID] = depth[current.ID] + 1
			order = append(order, p.ID)
			queue = append(queue, next)
		}
	}
	longestDepths(issue.ID, edges, depth)

	for _, id := range order {
		prerequisite := byID[id]
		if strings.EqualFold(strings.TrimSpace(prerequisite.Status), "cancelled") {
			stuck = append(stuck, FrontierStuck{Issue: prerequisite, Reason: FrontierStuckCancelled})
			continue
		}
		if unmetCount[id] > 0 {
			continue
		}
		ok, reason := true, ""
		if promotable != nil {
			ok, reason = promotable(prerequisite)
		}
		if ok {
			ready = append(ready, prerequisite)
		} else {
			stuck = append(stuck, FrontierStuck{Issue: prerequisite, Reason: strings.TrimSpace(reason)})
		}
	}
	less := func(a, b Issue) bool {
		if depth[a.ID] != depth[b.ID] {
			return depth[a.ID] > depth[b.ID]
		}
		if a.Number != b.Number {
			return a.Number < b.Number
		}
		return a.ID < b.ID
	}
	sort.SliceStable(ready, func(i, j int) bool { return less(ready[i], ready[j]) })
	sort.SliceStable(stuck, func(i, j int) bool { return less(stuck[i].Issue, stuck[j].Issue) })
	return ready, stuck
}

// longestDepths raises depth to the longest path from root over edges, so a
// prerequisite always sorts deeper than everything waiting for it. Nodes on a
// cycle (which ValidateIssueRelations normally prevents) keep their
// breadth-first depth.
func longestDepths(root string, edges map[string][]string, depth map[string]int) {
	indegree := map[string]int{}
	for _, targets := range edges {
		for _, to := range targets {
			indegree[to]++
		}
	}
	queue := []string{root}
	longest := map[string]int{root: 0}
	for len(queue) > 0 {
		from := queue[0]
		queue = queue[1:]
		for _, to := range edges[from] {
			if longest[from]+1 > longest[to] {
				longest[to] = longest[from] + 1
			}
			indegree[to]--
			if indegree[to] == 0 {
				queue = append(queue, to)
			}
		}
	}
	for id, d := range longest {
		if id != root && indegree[id] <= 0 && d > depth[id] {
			depth[id] = d
		}
	}
}

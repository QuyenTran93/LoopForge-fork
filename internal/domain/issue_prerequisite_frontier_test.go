package domain

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func frontierIssue(n int, status string, dependsOn ...string) Issue {
	return Issue{ID: frontierID(n), ProjectID: "p1", Number: n, Status: status, DependsOn: dependsOn}
}

func frontierID(n int) string { return "issue-" + string(rune('a'+n-1)) }

func frontierIDs(issues []Issue) []string {
	out := []string{}
	for _, issue := range issues {
		out = append(out, issue.ID)
	}
	return out
}

func stuckIDs(stuck []FrontierStuck) []string {
	out := []string{}
	for _, s := range stuck {
		out = append(out, s.Issue.ID+":"+s.Reason)
	}
	return out
}

func TestPrerequisiteFrontier(t *testing.T) {
	t.Parallel()
	a, b, c, d := frontierID(1), frontierID(2), frontierID(3), frontierID(4)
	child := func(n int, status, parent string) Issue {
		issue := frontierIssue(n, status)
		issue.ParentID = parent
		return issue
	}
	notPromotable := func(id, reason string) func(Issue) (bool, string) {
		return func(issue Issue) (bool, string) {
			if issue.ID == id {
				return false, reason
			}
			return true, ""
		}
	}
	cases := []struct {
		name       string
		issues     []Issue
		promotable func(Issue) (bool, string)
		wantReady  []string
		wantStuck  []string
	}{
		{
			name:      "chain A→B→C only C ready",
			issues:    []Issue{frontierIssue(1, "todo", b), frontierIssue(2, "todo", c), frontierIssue(3, "todo")},
			wantReady: []string{c},
			wantStuck: []string{},
		},
		{
			name:      "diamond A→{B,C}→D lists D once",
			issues:    []Issue{frontierIssue(1, "todo", b, c), frontierIssue(2, "todo", d), frontierIssue(3, "todo", d), frontierIssue(4, "todo")},
			wantReady: []string{d},
			wantStuck: []string{},
		},
		{
			name:      "cancelled B is stuck",
			issues:    []Issue{frontierIssue(1, "todo", b), frontierIssue(2, "cancelled", c), frontierIssue(3, "todo")},
			wantReady: []string{},
			wantStuck: []string{b + ":" + FrontierStuckCancelled},
		},
		{
			name:      "completed B is skipped",
			issues:    []Issue{frontierIssue(1, "todo", b, c), frontierIssue(2, "done", d), frontierIssue(3, "todo"), frontierIssue(4, "todo")},
			wantReady: []string{c},
			wantStuck: []string{},
		},
		{
			name:      "unfinished children of A",
			issues:    []Issue{frontierIssue(1, "todo"), child(3, "todo", a), child(2, "in_progress", a), child(4, "done", a)},
			wantReady: []string{b, c},
			wantStuck: []string{},
		},
		{
			name:      "cancelled child left the parent scope",
			issues:    []Issue{frontierIssue(1, "todo"), child(2, "cancelled", a)},
			wantReady: []string{},
			wantStuck: []string{},
		},
		{
			name:      "no prerequisite is empty",
			issues:    []Issue{frontierIssue(1, "todo"), frontierIssue(2, "todo")},
			wantReady: []string{},
			wantStuck: []string{},
		},
		{
			name:       "not promotable is stuck with reason",
			issues:     []Issue{frontierIssue(1, "todo", b, c), frontierIssue(2, "todo"), frontierIssue(3, "todo")},
			promotable: notPromotable(b, "task is running"),
			wantReady:  []string{c},
			wantStuck:  []string{b + ":task is running"},
		},
		{
			name: "deepest first then number",
			// A→B, A→D, D→C: C is depth 2, B and D(D waits) depth 1.
			issues:    []Issue{frontierIssue(1, "todo", b, d), frontierIssue(2, "todo"), frontierIssue(3, "todo"), frontierIssue(4, "todo", c)},
			wantReady: []string{c, b},
			wantStuck: []string{},
		},
		{
			name: "longest path decides depth",
			// A→B→C and A→C: C sorts deeper than B's sibling E.
			issues:    []Issue{frontierIssue(1, "todo", c, frontierID(5), b), frontierIssue(2, "todo", c), frontierIssue(3, "todo"), frontierIssue(5, "todo")},
			wantReady: []string{c, frontierID(5)},
			wantStuck: []string{},
		},
		{
			name:      "cycle back to A is ignored",
			issues:    []Issue{frontierIssue(1, "todo", b), frontierIssue(2, "todo", a, c), frontierIssue(3, "todo")},
			wantReady: []string{c},
			wantStuck: []string{},
		},
		{
			name: "other project is ignored",
			issues: []Issue{frontierIssue(1, "todo", b), func() Issue {
				other := frontierIssue(2, "todo")
				other.ProjectID = "p2"
				return other
			}()},
			wantReady: []string{},
			wantStuck: []string{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ready, stuck := PrerequisiteFrontier(tc.issues[0], tc.issues, tc.promotable)
			if got := frontierIDs(ready); !reflect.DeepEqual(got, tc.wantReady) {
				t.Fatalf("ready=%v want %v", got, tc.wantReady)
			}
			if got := stuckIDs(stuck); !reflect.DeepEqual(got, tc.wantStuck) {
				t.Fatalf("stuck=%v want %v", got, tc.wantStuck)
			}
		})
	}
}

func TestRunnerSupportsGateDefer(t *testing.T) {
	t.Parallel()
	if (Runner{RunnerVersion: "0.13.6"}).SupportsGateDefer() {
		t.Fatal("0.13.6 must not support defer")
	}
	if !(Runner{RunnerVersion: RunnerVersionGateDefer}).SupportsGateDefer() {
		t.Fatal("RunnerVersionGateDefer must support defer")
	}
}

func TestRunDeferralJSON(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(Run{ID: "run-1"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "deferral") {
		t.Fatalf("empty deferral serialized: %s", raw)
	}
	raw, err = json.Marshal(Run{ID: "run-1", Deferral: &RunDeferral{NodeID: "implement", Reason: "wait", WaitFor: []string{"issue-b"}, WorkBranches: map[string]string{"repo-1": "feature/x"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"deferral":{`, `"nodeId":"implement"`, `"waitFor":["issue-b"]`, `"workBranches":{"repo-1":"feature/x"}`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("missing %s in %s", want, raw)
		}
	}
}

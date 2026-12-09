package domain

import (
	"strings"
	"testing"

	"agentflow/internal/locale"
)

func dependencyFixture() []Issue {
	return []Issue{
		{ID: "sys", ProjectID: "p", Number: 1, Title: "订单系统", Status: "backlog"},
		{ID: "login", ProjectID: "p", Number: 2, Title: "登录", Status: "in_progress", ParentID: "sys"},
		{ID: "menu", ProjectID: "p", Number: 3, Title: "菜单权限", Status: "done", ParentID: "sys"},
		{ID: "orders", ProjectID: "p", Number: 4, Title: "订单模块", Status: "todo", ParentID: "sys", DependsOn: []string{"login", "menu", "deleted"}},
		{ID: "dropped", ProjectID: "p", Number: 5, Title: "报表", Status: "cancelled", ParentID: "sys"},
		{ID: "other", ProjectID: "q", Number: 1, Title: "别的项目", Status: "todo"},
	}
}

func TestUnmetIssuePrerequisitesListsUnfinishedDependenciesThenChildren(t *testing.T) {
	all := dependencyFixture()
	orders := all[3]
	unmet := UnmetIssuePrerequisites(orders, all)
	if len(unmet) != 1 || unmet[0].ID != "login" || unmet[0].Relation != IssuePrerequisiteDependency {
		t.Fatalf("orders unmet = %+v, want only the unfinished login dependency", unmet)
	}
	reason := IssuePrerequisitesBlockedReason(unmet, locale.Chinese)
	if reason != "前置需求未完成：#2 登录（进行中）" {
		t.Fatalf("reason = %q", reason)
	}

	parent := UnmetIssuePrerequisites(all[0], all)
	if len(parent) != 2 || parent[0].ID != "login" || parent[1].ID != "orders" || parent[0].Relation != IssuePrerequisiteChild {
		t.Fatalf("parent unmet = %+v, want the unfinished children by number without the cancelled one", parent)
	}
	if got := IssuePrerequisitesBlockedReason(parent, locale.English); !strings.HasPrefix(got, "Child requirements not completed: #2 登录 (In progress), #4") {
		t.Fatalf("english reason = %q", got)
	}

	all[1].Status = "done"
	if unmet := UnmetIssuePrerequisites(orders, all); len(unmet) != 0 {
		t.Fatalf("orders still waits for %+v after login finished", unmet)
	}
}

func TestCancelledDependencyStillBlocks(t *testing.T) {
	all := dependencyFixture()
	next := Issue{ID: "next", ProjectID: "p", Number: 6, DependsOn: []string{"dropped"}}
	if unmet := UnmetIssuePrerequisites(next, all); len(unmet) != 1 || unmet[0].ID != "dropped" {
		t.Fatalf("unmet = %+v, want the cancelled dependency", unmet)
	}
}

func TestValidateIssueRelations(t *testing.T) {
	all := dependencyFixture()
	cases := []struct {
		name  string
		issue Issue
		want  string
	}{
		{"standalone", Issue{ID: "new", ProjectID: "p"}, ""},
		{"valid child with dependency", Issue{ID: "new", ProjectID: "p", ParentID: "sys", DependsOn: []string{"orders"}}, ""},
		{"self parent", Issue{ID: "sys", ProjectID: "p", ParentID: "sys"}, "父需求不能是它自己"},
		{"missing parent", Issue{ID: "new", ProjectID: "p", ParentID: "nope"}, "父需求不存在"},
		{"parent in another project", Issue{ID: "new", ProjectID: "p", ParentID: "other"}, "父需求不存在"},
		{"under own child", Issue{ID: "sys", ProjectID: "p", ParentID: "login"}, "不能把需求挂到它自己的子需求下面"},
		{"self dependency", Issue{ID: "login", ProjectID: "p", ParentID: "sys", DependsOn: []string{"login"}}, "需求不能依赖它自己"},
		{"dependency in another project", Issue{ID: "new", ProjectID: "p", DependsOn: []string{"other"}}, "前置需求不存在"},
		{"dependency cycle", Issue{ID: "login", ProjectID: "p", ParentID: "sys", DependsOn: []string{"orders"}}, "依赖会形成循环等待：#2 → #4 → #2"},
		{"child waits for its parent", Issue{ID: "menu", ProjectID: "p", ParentID: "sys", Status: "done", DependsOn: []string{"sys"}}, "依赖会形成循环等待：#3 → #1 → #3"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			NormalizeIssueRelations(&tc.issue)
			err := ValidateIssueRelations(tc.issue, all, locale.Chinese)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestValidateIssueRelationsBoundsPrerequisites(t *testing.T) {
	all := []Issue{{ID: "a", ProjectID: "p"}}
	issue := Issue{ID: "b", ProjectID: "p"}
	for i := 0; i <= MaxIssueDependencies; i++ {
		issue.DependsOn = append(issue.DependsOn, "a")
	}
	if err := ValidateIssueRelations(issue, all, locale.Chinese); err == nil {
		t.Fatal("too many prerequisites accepted")
	}
	NormalizeIssueRelations(&issue)
	if len(issue.DependsOn) != 1 {
		t.Fatalf("normalize kept %v", issue.DependsOn)
	}
}

// lookupFrom builds a lookup over a fixed set of issues keyed by ID.
func lookupFrom(issues ...Issue) func(string) (Issue, bool) {
	index := make(map[string]Issue, len(issues))
	for _, iss := range issues {
		index[iss.ID] = iss
	}
	return func(id string) (Issue, bool) {
		iss, ok := index[id]
		return iss, ok
	}
}

// mrIssue builds an issue carrying the given delivery MR states.
func mrIssue(id string, states ...string) Issue {
	iss := Issue{ID: id, ProjectID: "p", Number: 10, Title: id}
	mrs := make([]DeliveryMR, len(states))
	for i, s := range states {
		mrs[i] = DeliveryMR{URL: GongfengMRURL("g/r", i+1), State: s}
	}
	iss.SetDeliveryMRs(mrs)
	return iss
}

func TestEvaluateIssueDependencies(t *testing.T) {
	cases := []struct {
		name        string
		dep         Issue
		wantState   string
		wantBy      string
		expectFound bool // dep present in lookup
	}{
		{
			name:        "missing",
			dep:         Issue{ID: "absent"},
			wantState:   DependencyStateMissing,
			expectFound: false,
		},
		{
			name:        "cancelled blocks",
			dep:         Issue{ID: "d", ProjectID: "p", Status: "cancelled"},
			wantState:   DependencyStateCancelled,
			expectFound: true,
		},
		{
			name:        "cancelled blocks even with merged MR",
			dep:         func() Issue { i := mrIssue("d", "merged"); i.Status = "cancelled"; return i }(),
			wantState:   DependencyStateCancelled,
			expectFound: true,
		},
		{
			name:        "reopened is pending",
			dep:         Issue{ID: "d", ProjectID: "p", Status: "in_progress", DeliveryState: "reopened"},
			wantState:   DependencyStatePending,
			expectFound: true,
		},
		{
			name:        "reopened blocks even with merged MR",
			dep:         func() Issue { i := mrIssue("d", "merged"); i.DeliveryState = "reopened"; return i }(),
			wantState:   DependencyStatePending,
			expectFound: true,
		},
		{
			name:        "merged MR satisfied",
			dep:         mrIssue("d", "merged"),
			wantState:   DependencyStateSatisfied,
			wantBy:      DependencySatisfiedByMergedMR,
			expectFound: true,
		},
		{
			name:        "all MRs merged satisfied",
			dep:         mrIssue("d", "merged", "merged"),
			wantState:   DependencyStateSatisfied,
			wantBy:      DependencySatisfiedByMergedMR,
			expectFound: true,
		},
		{
			name:        "integrated blocks",
			dep:         mrIssue("d", "integrated"),
			wantState:   DependencyStateIntegrated,
			expectFound: true,
		},
		{
			name:        "multi MR one merged one integrated is integrated",
			dep:         mrIssue("d", "merged", "integrated"),
			wantState:   DependencyStateIntegrated,
			expectFound: true,
		},
		{
			name:        "open MR pending",
			dep:         mrIssue("d", "opened"),
			wantState:   DependencyStatePending,
			expectFound: true,
		},
		{
			name:        "no MR done satisfied by status",
			dep:         Issue{ID: "d", ProjectID: "p", Status: "done"},
			wantState:   DependencyStateSatisfied,
			wantBy:      DependencySatisfiedByStatus,
			expectFound: true,
		},
		{
			name:        "no MR closed satisfied by status",
			dep:         Issue{ID: "d", ProjectID: "p", Status: "closed"},
			wantState:   DependencyStateSatisfied,
			wantBy:      DependencySatisfiedByStatus,
			expectFound: true,
		},
		{
			name:        "no MR in progress pending",
			dep:         Issue{ID: "d", ProjectID: "p", Status: "in_progress"},
			wantState:   DependencyStatePending,
			expectFound: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			issue := Issue{ID: "root", ProjectID: "p", DependsOn: []string{tc.dep.ID}}
			var lookup func(string) (Issue, bool)
			if tc.expectFound {
				lookup = lookupFrom(tc.dep)
			} else {
				lookup = lookupFrom()
			}
			got := EvaluateIssueDependencies(issue, lookup, locale.English)
			if len(got) != 1 {
				t.Fatalf("want 1 status, got %d (%+v)", len(got), got)
			}
			if got[0].State != tc.wantState {
				t.Fatalf("state = %q, want %q", got[0].State, tc.wantState)
			}
			if got[0].SatisfiedBy != tc.wantBy {
				t.Fatalf("satisfiedBy = %q, want %q", got[0].SatisfiedBy, tc.wantBy)
			}
			if got[0].IssueID != tc.dep.ID {
				t.Fatalf("issueId = %q, want %q", got[0].IssueID, tc.dep.ID)
			}
			if got[0].Reason == "" {
				t.Fatalf("expected a human reason for state %q", got[0].State)
			}
		})
	}
}

func TestEvaluateIssueDependenciesEmpty(t *testing.T) {
	if got := EvaluateIssueDependencies(Issue{ID: "root"}, lookupFrom(), locale.English); got != nil {
		t.Fatalf("expected nil for no deps, got %#v", got)
	}
}

func TestEvaluateIssueDependenciesCycle(t *testing.T) {
	t.Run("two vertex", func(t *testing.T) {
		a := Issue{ID: "a", ProjectID: "p", Number: 1, Title: "A", DependsOn: []string{"b"}}
		b := Issue{ID: "b", ProjectID: "p", Number: 2, Title: "B", DependsOn: []string{"a"}}
		got := EvaluateIssueDependencies(a, lookupFrom(a, b), locale.English)
		if len(got) != 1 || got[0].State != DependencyStateCycle {
			t.Fatalf("want cycle, got %+v", got)
		}
		if got[0].Number != 2 || got[0].Title != "B" {
			t.Fatalf("cycle status should carry dep identity: %+v", got[0])
		}
	})
	t.Run("three vertex", func(t *testing.T) {
		a := Issue{ID: "a", ProjectID: "p", DependsOn: []string{"b"}}
		b := Issue{ID: "b", ProjectID: "p", DependsOn: []string{"c"}}
		c := Issue{ID: "c", ProjectID: "p", DependsOn: []string{"a"}}
		got := EvaluateIssueDependencies(a, lookupFrom(a, b, c), locale.English)
		if len(got) != 1 || got[0].State != DependencyStateCycle {
			t.Fatalf("want cycle, got %+v", got)
		}
	})
	t.Run("self loop", func(t *testing.T) {
		a := Issue{ID: "a", ProjectID: "p", DependsOn: []string{"a"}}
		got := EvaluateIssueDependencies(a, lookupFrom(a), locale.English)
		if len(got) != 1 || got[0].State != DependencyStateCycle {
			t.Fatalf("want cycle for self loop, got %+v", got)
		}
	})
	t.Run("unrelated cycle does not loop forever", func(t *testing.T) {
		// root depends on b; b<->c form a cycle not involving root.
		root := Issue{ID: "root", ProjectID: "p", DependsOn: []string{"b"}}
		b := Issue{ID: "b", ProjectID: "p", Status: "done", DependsOn: []string{"c"}}
		c := Issue{ID: "c", ProjectID: "p", DependsOn: []string{"b"}}
		got := EvaluateIssueDependencies(root, lookupFrom(root, b, c), locale.English)
		// b is reachable-from-root but does not reach root, so it is not a cycle
		// with root; it evaluates normally (done => satisfied by status).
		if len(got) != 1 || got[0].State != DependencyStateSatisfied {
			t.Fatalf("want satisfied, got %+v", got)
		}
	})
}

func TestDependenciesSatisfied(t *testing.T) {
	cases := []struct {
		name string
		in   []DependencyStatus
		want bool
	}{
		{"nil is satisfied", nil, true},
		{"empty is satisfied", []DependencyStatus{}, true},
		{"all satisfied", []DependencyStatus{{State: DependencyStateSatisfied}, {State: DependencyStateSatisfied}}, true},
		{"one pending blocks", []DependencyStatus{{State: DependencyStateSatisfied}, {State: DependencyStatePending}}, false},
		{"integrated blocks", []DependencyStatus{{State: DependencyStateIntegrated}}, false},
		{"missing blocks", []DependencyStatus{{State: DependencyStateMissing}}, false},
		{"cancelled blocks", []DependencyStatus{{State: DependencyStateCancelled}}, false},
		{"cycle blocks", []DependencyStatus{{State: DependencyStateCycle}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DependenciesSatisfied(tc.in); got != tc.want {
				t.Fatalf("DependenciesSatisfied(%+v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestEvaluateIssueDependenciesMultiple(t *testing.T) {
	// Order preserved; mixed states; DependenciesSatisfied reflects the blockers.
	done := Issue{ID: "done", ProjectID: "p", Status: "done"}
	pending := Issue{ID: "pending", ProjectID: "p", Status: "in_progress"}
	root := Issue{ID: "root", ProjectID: "p", DependsOn: []string{"done", "pending", "ghost"}}
	got := EvaluateIssueDependencies(root, lookupFrom(done, pending), locale.English)
	if len(got) != 3 {
		t.Fatalf("want 3 statuses, got %d", len(got))
	}
	if got[0].IssueID != "done" || got[1].IssueID != "pending" || got[2].IssueID != "ghost" {
		t.Fatalf("order not preserved: %+v", got)
	}
	if got[0].State != DependencyStateSatisfied || got[1].State != DependencyStatePending || got[2].State != DependencyStateMissing {
		t.Fatalf("states = %q,%q,%q", got[0].State, got[1].State, got[2].State)
	}
	if DependenciesSatisfied(got) {
		t.Fatal("mixed set must not be satisfied")
	}
}

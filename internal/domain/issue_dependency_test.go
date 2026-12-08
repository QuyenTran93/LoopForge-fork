package domain

import (
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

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

func TestIssueDependsOnIssueIDsJSON(t *testing.T) {
	// Older payloads without the field unmarshal to nil.
	var old Issue
	if err := json.Unmarshal([]byte(`{"id":"i1","projectId":"p"}`), &old); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if old.DependsOnIssueIDs != nil {
		t.Fatalf("expected nil deps, got %#v", old.DependsOnIssueIDs)
	}

	// Empty deps omit the key (omitempty); set deps round-trip.
	emptyOut, _ := json.Marshal(Issue{ID: "i1"})
	if got := string(emptyOut); strings.Contains(got, "dependsOnIssueIds") {
		t.Fatalf("empty deps must omit key: %s", got)
	}
	withDeps := Issue{ID: "i1", DependsOnIssueIDs: []string{"a", "b"}}
	out, _ := json.Marshal(withDeps)
	var back Issue
	if err := json.Unmarshal(out, &back); err != nil {
		t.Fatalf("round-trip: %v", err)
	}
	if !reflect.DeepEqual(back.DependsOnIssueIDs, []string{"a", "b"}) {
		t.Fatalf("round-trip deps = %#v", back.DependsOnIssueIDs)
	}
}

func TestNormalizeDependencyIDs(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"nil", nil, nil},
		{"all blank", []string{"", "  ", "\t"}, nil},
		{"trim", []string{"  a ", "b"}, []string{"a", "b"}},
		{"dedupe keeps first order", []string{"b", "a", "b", "a"}, []string{"b", "a"}},
		{"mix", []string{" a", "", "a", "c ", "c"}, []string{"a", "c"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeDependencyIDs(tc.in); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("NormalizeDependencyIDs(%#v) = %#v, want %#v", tc.in, got, tc.want)
			}
		})
	}
}

func TestValidateIssueDependencies(t *testing.T) {
	a := Issue{ID: "a", ProjectID: "p"}
	b := Issue{ID: "b", ProjectID: "p"}
	c := Issue{ID: "c", ProjectID: "p"}
	other := Issue{ID: "x", ProjectID: "q"}

	t.Run("empty is valid", func(t *testing.T) {
		if err := ValidateIssueDependencies(Issue{ID: "a", ProjectID: "p"}, lookupFrom(a, b), nil); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("valid set", func(t *testing.T) {
		issue := Issue{ID: "a", ProjectID: "p", DependsOnIssueIDs: []string{"b", "c"}}
		if err := ValidateIssueDependencies(issue, lookupFrom(a, b, c), []Issue{a, b, c}); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("self reference", func(t *testing.T) {
		issue := Issue{ID: "a", ProjectID: "p", DependsOnIssueIDs: []string{"a"}}
		err := ValidateIssueDependencies(issue, lookupFrom(a), []Issue{a})
		if !errors.Is(err, ErrDependencySelf) {
			t.Fatalf("want ErrDependencySelf, got %v", err)
		}
	})

	t.Run("not found", func(t *testing.T) {
		issue := Issue{ID: "a", ProjectID: "p", DependsOnIssueIDs: []string{"ghost"}}
		err := ValidateIssueDependencies(issue, lookupFrom(a, b), []Issue{a, b})
		if !errors.Is(err, ErrDependencyNotFound) {
			t.Fatalf("want ErrDependencyNotFound, got %v", err)
		}
		var de *DependencyError
		if !errors.As(err, &de) || de.IssueID != "ghost" {
			t.Fatalf("expected offending id ghost, got %+v", de)
		}
	})

	t.Run("cross project", func(t *testing.T) {
		issue := Issue{ID: "a", ProjectID: "p", DependsOnIssueIDs: []string{"x"}}
		err := ValidateIssueDependencies(issue, lookupFrom(a, other), []Issue{a})
		if !errors.Is(err, ErrDependencyCrossProject) {
			t.Fatalf("want ErrDependencyCrossProject, got %v", err)
		}
	})

	t.Run("too many", func(t *testing.T) {
		ids := make([]string, MaxIssueDependencies+1)
		known := []Issue{}
		for i := range ids {
			ids[i] = "d" + strconv.Itoa(i)
			known = append(known, Issue{ID: ids[i], ProjectID: "p"})
		}
		issue := Issue{ID: "a", ProjectID: "p", DependsOnIssueIDs: ids}
		err := ValidateIssueDependencies(issue, lookupFrom(known...), known)
		if !errors.Is(err, ErrDependencyTooMany) {
			t.Fatalf("want ErrDependencyTooMany, got %v", err)
		}
	})

	t.Run("cycle two vertices", func(t *testing.T) {
		// b already depends on a; saving a->b closes a 2-cycle.
		bDepA := Issue{ID: "b", ProjectID: "p", DependsOnIssueIDs: []string{"a"}}
		issue := Issue{ID: "a", ProjectID: "p", DependsOnIssueIDs: []string{"b"}}
		err := ValidateIssueDependencies(issue, lookupFrom(a, bDepA), []Issue{a, bDepA})
		if !errors.Is(err, ErrDependencyCycle) {
			t.Fatalf("want ErrDependencyCycle, got %v", err)
		}
		var de *DependencyError
		errors.As(err, &de)
		if len(de.Path) < 2 || de.Path[0] != de.Path[len(de.Path)-1] {
			t.Fatalf("cycle path must close on itself: %#v", de.Path)
		}
	})

	t.Run("cycle three vertices", func(t *testing.T) {
		// b->c, c->a already stored; saving a->b closes a 3-cycle.
		bDepC := Issue{ID: "b", ProjectID: "p", DependsOnIssueIDs: []string{"c"}}
		cDepA := Issue{ID: "c", ProjectID: "p", DependsOnIssueIDs: []string{"a"}}
		issue := Issue{ID: "a", ProjectID: "p", DependsOnIssueIDs: []string{"b"}}
		err := ValidateIssueDependencies(issue, lookupFrom(a, bDepC, cDepA), []Issue{a, bDepC, cDepA})
		if !errors.Is(err, ErrDependencyCycle) {
			t.Fatalf("want ErrDependencyCycle, got %v", err)
		}
	})

	t.Run("new issue not yet stored", func(t *testing.T) {
		// Issue "new" is not in lookup/projectIssues yet; depending on stored b is fine.
		issue := Issue{ID: "new", ProjectID: "p", DependsOnIssueIDs: []string{"b"}}
		if err := ValidateIssueDependencies(issue, lookupFrom(a, b), []Issue{a, b}); err != nil {
			t.Fatalf("unexpected error for new issue: %v", err)
		}
	})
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
			issue := Issue{ID: "root", ProjectID: "p", DependsOnIssueIDs: []string{tc.dep.ID}}
			var lookup func(string) (Issue, bool)
			if tc.expectFound {
				lookup = lookupFrom(tc.dep)
			} else {
				lookup = lookupFrom()
			}
			got := EvaluateIssueDependencies(issue, lookup)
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
	if got := EvaluateIssueDependencies(Issue{ID: "root"}, lookupFrom()); got != nil {
		t.Fatalf("expected nil for no deps, got %#v", got)
	}
}

func TestEvaluateIssueDependenciesCycle(t *testing.T) {
	t.Run("two vertex", func(t *testing.T) {
		a := Issue{ID: "a", ProjectID: "p", Number: 1, Title: "A", DependsOnIssueIDs: []string{"b"}}
		b := Issue{ID: "b", ProjectID: "p", Number: 2, Title: "B", DependsOnIssueIDs: []string{"a"}}
		got := EvaluateIssueDependencies(a, lookupFrom(a, b))
		if len(got) != 1 || got[0].State != DependencyStateCycle {
			t.Fatalf("want cycle, got %+v", got)
		}
		if got[0].Number != 2 || got[0].Title != "B" {
			t.Fatalf("cycle status should carry dep identity: %+v", got[0])
		}
	})
	t.Run("three vertex", func(t *testing.T) {
		a := Issue{ID: "a", ProjectID: "p", DependsOnIssueIDs: []string{"b"}}
		b := Issue{ID: "b", ProjectID: "p", DependsOnIssueIDs: []string{"c"}}
		c := Issue{ID: "c", ProjectID: "p", DependsOnIssueIDs: []string{"a"}}
		got := EvaluateIssueDependencies(a, lookupFrom(a, b, c))
		if len(got) != 1 || got[0].State != DependencyStateCycle {
			t.Fatalf("want cycle, got %+v", got)
		}
	})
	t.Run("self loop", func(t *testing.T) {
		a := Issue{ID: "a", ProjectID: "p", DependsOnIssueIDs: []string{"a"}}
		got := EvaluateIssueDependencies(a, lookupFrom(a))
		if len(got) != 1 || got[0].State != DependencyStateCycle {
			t.Fatalf("want cycle for self loop, got %+v", got)
		}
	})
	t.Run("unrelated cycle does not loop forever", func(t *testing.T) {
		// root depends on b; b<->c form a cycle not involving root.
		root := Issue{ID: "root", ProjectID: "p", DependsOnIssueIDs: []string{"b"}}
		b := Issue{ID: "b", ProjectID: "p", Status: "done", DependsOnIssueIDs: []string{"c"}}
		c := Issue{ID: "c", ProjectID: "p", DependsOnIssueIDs: []string{"b"}}
		got := EvaluateIssueDependencies(root, lookupFrom(root, b, c))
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
	root := Issue{ID: "root", ProjectID: "p", DependsOnIssueIDs: []string{"done", "pending", "ghost"}}
	got := EvaluateIssueDependencies(root, lookupFrom(done, pending))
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

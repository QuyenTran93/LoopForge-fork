package domain

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestIssueTargetBranchForRepository(t *testing.T) {
	issue := Issue{
		RepositoryIDs:      []string{"api", "web"},
		RepositoryBranches: map[string]string{"api": "feature/api"},
		TargetBranches:     map[string]string{"api": " release/1.2 ", "web": ""},
	}
	if got := issue.TargetBranchForRepository("api"); got != "release/1.2" {
		t.Fatalf("api target = %q", got)
	}
	if got := issue.TargetBranchForRepository(" api "); got != "release/1.2" {
		t.Fatalf("trimmed repository id target = %q", got)
	}
	for _, id := range []string{"web", "missing", ""} {
		if got := issue.TargetBranchForRepository(id); got != "" {
			t.Fatalf("%q target = %q, want the default branch", id, got)
		}
	}
	// The target is separate from the existing work branch.
	if got := issue.WorkBranchForRepository("api"); got != "feature/api" {
		t.Fatalf("work branch = %q", got)
	}
	if got := (Issue{}).TargetBranchForRepository("api"); got != "" {
		t.Fatalf("issue without targets = %q", got)
	}
}

func TestIssueTargetBranchesJSON(t *testing.T) {
	raw, err := json.Marshal(Issue{ID: "i", TargetBranches: map[string]string{"api": "release/1.2"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"targetBranches":{"api":"release/1.2"}`) {
		t.Fatalf("targetBranches not serialized: %s", raw)
	}
	raw, err = json.Marshal(Issue{ID: "i"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "targetBranches") {
		t.Fatalf("empty targetBranches must be omitted: %s", raw)
	}
}

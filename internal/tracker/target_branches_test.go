package tracker

import (
	"maps"
	"testing"

	"agentflow/internal/domain"
)

// Tracker sync rebuilds an issue from the remote; the MR target branches are a
// platform-only choice and must survive it.
func TestApplyExistingIssueKeepsTargetBranches(t *testing.T) {
	existing := domain.Issue{ID: "i", RepositoryIDs: []string{"r"}, TargetBranches: map[string]string{"r": "release/1.2"}}
	dst := domain.Issue{ID: "i"}
	applyExistingIssue(&dst, existing)
	if !maps.Equal(dst.TargetBranches, existing.TargetBranches) {
		t.Fatalf("target branches = %+v", dst.TargetBranches)
	}
	dst.TargetBranches["r"] = "changed"
	if existing.TargetBranches["r"] != "release/1.2" {
		t.Fatal("target branches must be cloned, not shared")
	}
}

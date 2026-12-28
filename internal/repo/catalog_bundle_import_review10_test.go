package repo

import (
	"testing"

	"agentflow/internal/domain"
)

func mustBundleTargetState(t *testing.T, s *Store, refs []domain.BundleItemRef, opts BundleTargetOptions) domain.BundleTargetState {
	t.Helper()
	state, err := s.BundleTargetState(refs, opts)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

// Review 893f45a1 F9: a failed read is an error, not an absent asset.
func TestBundleTargetStateReturnsReadErrors(t *testing.T) {
	for _, tc := range []struct {
		table string
		ref   domain.BundleItemRef
	}{
		{"rules", domain.BundleItemRef{Type: domain.BundleAssetRule, ID: "r1"}},
		{"agents", domain.BundleItemRef{Type: domain.BundleAssetAgent, ID: "a1"}},
		{"workflows", domain.BundleItemRef{Type: domain.BundleAssetWorkflow, ID: "wf"}},
		{"mcp_servers", domain.BundleItemRef{Type: domain.BundleAssetMCP, ID: "gh"}},
		{"executors", domain.BundleItemRef{Type: domain.BundleAssetRule, ID: "r1"}},
	} {
		t.Run(tc.table, func(t *testing.T) {
			s := importTestStore(t)
			if err := s.DB.Exec("DROP TABLE " + tc.table).Error; err != nil {
				t.Fatal(err)
			}
			if _, err := s.BundleTargetState([]domain.BundleItemRef{tc.ref}, BundleTargetOptions{ProjectID: "pB", MCPScope: domain.BundleMCPScopeProject}); err == nil {
				t.Fatalf("no error with table %s missing", tc.table)
			}
		})
	}
}

// Review 893f45a1 F4: the sharing helpers read the dependency rows they write
// back (locked on MySQL) and fail on a failed read instead of skipping it.
func TestShareAgentAssetsReturnsReadErrors(t *testing.T) {
	s := importTestStore(t)
	if err := s.PutRule(domain.RuleDefinition{ID: "r1", Name: "Rule", ProjectID: "pB", Content: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := s.ShareAgentAssets(domain.AgentDefinition{ID: "a1", ProjectID: "pB", Rules: []string{"r1"}}); err != nil {
		t.Fatal(err)
	}
	if v, _ := s.Rule("r1"); !v.Shared {
		t.Fatal("rule not shared")
	}
	if err := s.DB.Exec("DROP TABLE skills").Error; err != nil {
		t.Fatal(err)
	}
	if err := s.ShareAgentAssets(domain.AgentDefinition{ID: "a1", ProjectID: "pB", Skills: []string{"s1"}}); err == nil {
		t.Fatal("no error with the skills table missing")
	}
}

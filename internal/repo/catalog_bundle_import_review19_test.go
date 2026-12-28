package repo

import (
	"strings"
	"testing"

	"agentflow/internal/domain"
)

// A failed rule write on an overwrite fails the import and rolls back the
// revision snapshot (f-002): the PutRule error must not be dropped.
func TestImportBundleRuleOverwriteReturnsWriteError(t *testing.T) {
	s := importTestStore(t)
	if err := s.PutRule(domain.RuleDefinition{ID: "r1", Name: "Rule v1", ProjectID: "pB", Content: "old"}); err != nil {
		t.Fatal(err)
	}
	decisions := map[string]domain.BundleImportDecision{"rule/r1": {Action: domain.BundleActionOverwrite}}
	plan := planImport(t, s, importTestBundle(t, nil), decisions, nil)
	if !plan.OK {
		t.Fatalf("plan = %+v", plan.Items)
	}
	if err := s.DB.Exec("CREATE TRIGGER rules_no_update BEFORE UPDATE ON rules BEGIN SELECT RAISE(ABORT, 'rule write failed'); END").Error; err != nil {
		t.Fatal(err)
	}
	before := countRows(t, s, "definition_revisions")
	_, err := s.ImportBundle(plan.Writes)
	if err == nil || !strings.Contains(err.Error(), "rule write failed") {
		t.Fatalf("import err = %v, want the rule write error", err)
	}
	if after := countRows(t, s, "definition_revisions"); after != before {
		t.Fatalf("revisions %d -> %d, want rollback", before, after)
	}
	if rule, _ := s.Rule("r1"); rule.Content != "old" {
		t.Fatalf("rule = %+v", rule)
	}
}

// A computed MCP install ID taken outside the target scope reports the first
// free alternate (f-003).
func TestBundleTargetStatePicksFreeMCPAlternate(t *testing.T) {
	s := importTestStore(t)
	for _, v := range []domain.MCPServerDefinition{
		{ID: "taken-id", Key: "other", Name: "O", Scope: "project", ProjectID: "pX", Transport: "http", URL: "https://o"},
		{ID: "alt-1", Key: "other2", Name: "O2", Scope: "project", ProjectID: "pX", Transport: "http", URL: "https://o2"},
	} {
		if err := s.PutMCPServer(v); err != nil {
			t.Fatal(err)
		}
	}
	state := mustBundleTargetState(t, s, []domain.BundleItemRef{{Type: "mcp", ID: "gh"}}, BundleTargetOptions{
		ProjectID: "pB", MCPScope: domain.BundleMCPScopeProject, UserID: 7,
		MCPIDs:          map[string]string{"taken-id": "gh", "planned-id": "jira"},
		MCPIDAlternates: map[string][]string{"taken-id": {"alt-1", "planned-id", "alt-2", "alt-3"}},
	})
	if !state.MCPIDTaken["taken-id"] || state.MCPIDAlternates["taken-id"] != "alt-2" {
		t.Fatalf("taken = %v alternates = %v", state.MCPIDTaken, state.MCPIDAlternates)
	}
}

func countRows(t *testing.T, s *Store, table string) int64 {
	t.Helper()
	var n int64
	if err := s.DB.Table(table).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

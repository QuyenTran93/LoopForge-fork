package repo

import (
	"os"
	"strings"
	"testing"

	"gorm.io/gorm"
)

// The queries the scheduler and the claim loop poll every few seconds must be
// able to read an index instead of scanning issues or run history
// (docs/plans/2026-12-19-urgent-issue-priority.md). The test asserts the
// index is usable (possible_keys); on the tiny tables of a test database the
// optimizer may still prefer a scan, which production-sized tables do not.
func TestMySQLPriorityPollingQueriesUseIndexes(t *testing.T) {
	dsn := os.Getenv("AGENTFLOW_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("MySQL required")
	}
	s, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	cases := []struct {
		name  string
		index string
		query func(*gorm.DB) *gorm.DB
	}{
		{"OpenUrgentIssues", "idx_issues_priority_status", func(tx *gorm.DB) *gorm.DB {
			return openUrgentIssuesScope(tx).Find(&[]issueRow{})
		}},
		{"PendingYieldRequests", "idx_runs_status", func(tx *gorm.DB) *gorm.DB {
			return pendingYieldRequestsScope(tx).Find(&[]runRow{})
		}},
	}
	for _, c := range cases {
		sql := s.DB.ToSQL(c.query)
		var plan []map[string]any
		if err := s.DB.Raw("EXPLAIN " + sql).Scan(&plan).Error; err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(plan) != 1 {
			t.Fatalf("%s: plan %v", c.name, plan)
		}
		keys := strings.Split(explainText(plan[0]["possible_keys"]), ",")
		if !explainHasKey(keys, c.index) {
			t.Fatalf("%s: %s cannot use %s (type=%s possible_keys=%v)", c.name, sql, c.index, explainText(plan[0]["type"]), keys)
		}
	}
}

func explainText(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case []byte:
		return string(v)
	case string:
		return v
	}
	return ""
}

func explainHasKey(list []string, want string) bool {
	for _, v := range list {
		if strings.TrimSpace(v) == want {
			return true
		}
	}
	return false
}

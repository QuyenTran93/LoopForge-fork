package repo

import (
	"strings"
	"testing"

	"agentflow/internal/domain"

	"gorm.io/gorm"
)

// Review 893f45a1 F11: a shared LOOP save shares all its private roles at
// once and reads (locks) every rule and skill of them before any role row it
// writes back, the lock order of an import.
func TestSharedLOOPSaveLocksAllRulesAndSkillsBeforeRoles(t *testing.T) {
	s := importTestStore(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"1", "2"} {
		must(s.PutRule(domain.RuleDefinition{ID: "r" + n, Name: "Rule " + n, ProjectID: "pB", Content: "x"}))
		must(s.PutSkill(domain.SkillDefinition{ID: "s" + n, Name: "Skill " + n, ProjectID: "pB", Content: "y"}))
		must(s.PutAgent(domain.AgentDefinition{ID: "a" + n, Name: "Role " + n, ProjectID: "pB", ExecutorID: "mock", Prompt: "p",
			Rules: []string{"r" + n}, Skills: []string{"s" + n}}))
	}
	var order []string
	record := func(db *gorm.DB) {
		sql := db.Statement.SQL.String()
		for _, table := range []string{"agents", "rules", "skills"} {
			if db.Statement.Table == table || strings.Contains(sql, "FROM `"+table+"`") || strings.Contains(sql, "FROM "+table+" ") || strings.Contains(sql, `FROM "`+table+`"`) {
				order = append(order, table)
				return
			}
		}
	}
	must(s.DB.Callback().Query().After("gorm:query").Register("test:loop-share-order", record))
	must(s.DB.Callback().Raw().After("gorm:raw").Register("test:loop-share-order-raw", record))
	err := s.ShareAgents([]string{"a1", "a2"})
	_ = s.DB.Callback().Query().Remove("test:loop-share-order")
	_ = s.DB.Callback().Raw().Remove("test:loop-share-order-raw")
	must(err)
	// The first two agent reads find the roles to share; after the first
	// rule read no role is read until the last rule or skill.
	firstAsset, lastAsset, firstRoleAfter := -1, -1, -1
	for i, table := range order {
		if table == "rules" || table == "skills" {
			if firstAsset < 0 {
				firstAsset = i
			}
			lastAsset = i
		}
	}
	for i := firstAsset; i >= 0 && i < len(order); i++ {
		if order[i] == "agents" {
			firstRoleAfter = i
			break
		}
	}
	if firstAsset < 0 || firstRoleAfter < 0 || firstRoleAfter < lastAsset {
		t.Fatalf("read order %v: a role was read between the rules and skills", order)
	}
	for _, id := range []string{"a1", "a2"} {
		if v, _ := s.Agent(id); !v.Shared {
			t.Fatalf("role %s not shared", id)
		}
	}
	for _, id := range []string{"r1", "r2"} {
		if v, _ := s.Rule(id); !v.Shared {
			t.Fatalf("rule %s not shared", id)
		}
	}
	for _, id := range []string{"s1", "s2"} {
		if v, _ := s.Skill(id); !v.Shared {
			t.Fatalf("skill %s not shared", id)
		}
	}
}

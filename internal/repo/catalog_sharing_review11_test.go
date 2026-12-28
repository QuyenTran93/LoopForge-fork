package repo

import (
	"strings"
	"testing"

	"agentflow/internal/domain"

	"gorm.io/gorm"
)

// Review 893f45a1 F11: ShareAgent shares the role's rules and skills before it
// reads the role row it writes back (FOR UPDATE on MySQL), the lock order of a
// role save and of an import, so the two cannot deadlock on each other. A
// role save that lands while the rules and skills are shared is kept.
func TestShareAgentReadsRoleAfterRulesAndSkills(t *testing.T) {
	s := importTestStore(t)
	role := domain.AgentDefinition{ID: "a1", Name: "Role", ProjectID: "pB", ExecutorID: "mock", Prompt: "p", Rules: []string{"r1"}, Skills: []string{"s1"}}
	for _, err := range []error{
		s.PutRule(domain.RuleDefinition{ID: "r1", Name: "Rule", ProjectID: "pB", Content: "x"}),
		s.PutSkill(domain.SkillDefinition{ID: "s1", Name: "Skill", ProjectID: "pB", Content: "y"}),
		s.PutAgent(role),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	// A role save right after ShareAgent reads the skill: on MySQL the role
	// row is not locked yet, so it may commit; the role written back must
	// carry it.
	saved := false
	record := func(db *gorm.DB) {
		if saved || !strings.Contains(db.Statement.SQL.String(), "skills") && db.Statement.Table != "skills" {
			return
		}
		saved = true
		renamed := role
		renamed.Name = "Renamed"
		if err := s.PutAgent(renamed); err != nil {
			t.Error(err)
		}
	}
	if err := s.DB.Callback().Query().After("gorm:query").Register("test:share-order", record); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Callback().Raw().After("gorm:raw").Register("test:share-order-raw", record); err != nil {
		t.Fatal(err)
	}
	err := s.ShareAgent("a1")
	_ = s.DB.Callback().Query().Remove("test:share-order")
	_ = s.DB.Callback().Raw().Remove("test:share-order-raw")
	if err != nil {
		t.Fatal(err)
	}
	if !saved {
		t.Fatal("the skill was not read")
	}
	agent, _ := s.Agent("a1")
	rule, _ := s.Rule("r1")
	skill, _ := s.Skill("s1")
	if !agent.Shared || !rule.Shared || !skill.Shared {
		t.Fatalf("shared: role=%v rule=%v skill=%v", agent.Shared, rule.Shared, skill.Shared)
	}
	if agent.Name != "Renamed" {
		t.Fatalf("role name = %q: the role was read before its rules and skills were shared", agent.Name)
	}
	if err := s.ShareAgent("a1"); err != nil {
		t.Fatalf("already shared: %v", err)
	}
}

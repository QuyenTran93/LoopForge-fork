package domain

import (
	"strings"
	"testing"
)

func TestMarkMCPUnavailableKeepsOneRule(t *testing.T) {
	original := AgentAssetBundle{Rules: []RuleDefinition{{ID: "role-rule"}}}
	b := original
	b.MarkMCPUnavailable("review-auto", "not configured")
	b.MarkMCPUnavailable("agentflow-platform", "HTTP 401")
	b.MarkMCPUnavailable("review-auto", "another reason")

	if len(original.Rules) != 1 || len(original.MissingMCPServers) != 0 {
		t.Fatalf("original bundle modified: %#v", original)
	}
	if strings.Join(b.MissingMCPServers, ",") != "review-auto,agentflow-platform" {
		t.Fatalf("missing = %v", b.MissingMCPServers)
	}
	var rules []RuleDefinition
	for _, rule := range b.Rules {
		if rule.ID == MissingMCPRuleID {
			rules = append(rules, rule)
		}
	}
	if len(rules) != 1 || len(b.Rules) != 2 {
		t.Fatalf("rules = %#v", b.Rules)
	}
	for _, want := range []string{"review-auto (not configured)", "agentflow-platform (HTTP 401)", "Do not search for", "role's instructions"} {
		if !strings.Contains(rules[0].Content, want) {
			t.Fatalf("rule lacks %q: %s", want, rules[0].Content)
		}
	}
}

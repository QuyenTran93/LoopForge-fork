package repo

import (
	"testing"

	"agentflow/internal/domain"
)

func TestBundleRoleMCPVisibleMirrorsEngineScopes(t *testing.T) {
	cases := []struct {
		name   string
		server domain.MCPServerDefinition
		want   bool
	}{
		{"no scope", domain.MCPServerDefinition{}, false},
		{"same project", domain.MCPServerDefinition{Scope: "project", ProjectID: "p1"}, true},
		{"other project", domain.MCPServerDefinition{Scope: "project", ProjectID: "p2"}, false},
		{"own personal", domain.MCPServerDefinition{Scope: "personal", OwnerUserID: 7}, true},
		{"own personal market install", domain.MCPServerDefinition{Scope: "personal", OwnerUserID: 7, MarketID: "m"}, false},
		{"foreign personal", domain.MCPServerDefinition{Scope: "personal", OwnerUserID: 8}, false},
		{"global", domain.MCPServerDefinition{Scope: "global"}, true},
	}
	for _, tc := range cases {
		if got := bundleRoleMCPVisible(tc.server, "p1", 7); got != tc.want {
			t.Errorf("%s: visible = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestBundleMarketMCPMatchesByIDOrURLSuffix(t *testing.T) {
	cases := []struct {
		name   string
		server domain.MCPServerDefinition
		ref    string
		want   bool
	}{
		{"empty ref", domain.MCPServerDefinition{MarketID: "gh"}, "", false},
		{"not a market install", domain.MCPServerDefinition{URL: "https://x/gh"}, "gh", false},
		{"market id", domain.MCPServerDefinition{MarketID: "GitHub"}, "github", true},
		{"url suffix", domain.MCPServerDefinition{MarketID: "m1", URL: "https://mcp.example/Servers/GitHub/"}, "github", true},
		{"no match", domain.MCPServerDefinition{MarketID: "m1", URL: "https://mcp.example/servers/jira"}, "github", false},
	}
	for _, tc := range cases {
		if got := bundleMarketMCPMatches(tc.server, tc.ref); got != tc.want {
			t.Errorf("%s: match = %v, want %v", tc.name, got, tc.want)
		}
	}
}

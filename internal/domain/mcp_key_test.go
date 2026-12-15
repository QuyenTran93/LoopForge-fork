package domain

import "testing"

func TestMCPServerKey(t *testing.T) {
	cases := []struct {
		name   string
		server MCPServerDefinition
		want   string
	}{
		{"explicit key wins", MCPServerDefinition{ID: "mcp-custom-x-personal-2", Key: "Review-Auto", Scope: "personal", OwnerUserID: 2}, "review-auto"},
		{"market id", MCPServerDefinition{ID: "mcp-github-project-p1", MarketID: "github", Scope: "project", ProjectID: "p1"}, "github"},
		{"custom personal", MCPServerDefinition{ID: "mcp-custom-review-auto-personal-2", Scope: "personal", OwnerUserID: 2}, "review-auto"},
		{"custom project", MCPServerDefinition{ID: "mcp-custom-review-auto-project-dockfleet", Scope: "project", ProjectID: "dockfleet"}, "review-auto"},
		{"custom with collision hash", MCPServerDefinition{ID: "mcp-custom-review-auto-3f2a9b1c0d4e-personal-3", Scope: "personal", OwnerUserID: 3}, "review-auto"},
		{"hashed long id", MCPServerDefinition{ID: "mcp-custom-a-very-long-identifier-0123456789abcdef0123456789abcdef", Scope: "project", ProjectID: "p1"}, ""},
		{"plain id", MCPServerDefinition{ID: "legacy", Scope: "project", ProjectID: "p1"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MCPServerKey(tc.server); got != tc.want {
				t.Fatalf("MCPServerKey() = %q, want %q", got, tc.want)
			}
		})
	}
}

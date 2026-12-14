package httpapi

import (
	"slices"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestCloneAgentMCPServersKeepsKeys(t *testing.T) {
	s, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.PutMCPServer(domain.MCPServerDefinition{ID: "mcp-custom-review-auto-personal-3", Name: "review-auto", Scope: "personal", OwnerUserID: 3, Transport: "http", URL: "https://example.com/r"}); err != nil {
		t.Fatal(err)
	}
	server := &Server{deps: &deps{repo: s}}
	server.catalog = &catalogHandlers{deps: server.deps}
	ids, err := server.catalog.cloneAgentMCPServers([]string{"review-auto", "mcp-custom-review-auto-personal-3", "mcp-custom-deleted-personal-9", "unknown-key"}, "target", 2, func(string) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	// The key stays once (another user's copy maps to the same key); a dangling asset ID and a key no MCP carries are dropped.
	if !slices.Equal(ids, []string{"review-auto"}) {
		t.Fatalf("cloned refs = %#v", ids)
	}
}

package engine

import (
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func mcpKeyTestEngine(t *testing.T, servers ...domain.MCPServerDefinition) *Engine {
	t.Helper()
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	for _, server := range servers {
		server.Name, server.Transport, server.URL = server.ID, "http", "https://example.com/"+server.ID
		if err := st.PutMCPServer(server); err != nil {
			t.Fatal(err)
		}
	}
	return &Engine{repo: st}
}

func mcpIDs(bundle domain.AgentAssetBundle) []string {
	var ids []string
	for _, server := range bundle.MCPServers {
		ids = append(ids, server.ID)
	}
	return ids
}

func TestRoleMCPResolvesByKeyProjectThenPersonal(t *testing.T) {
	t.Parallel()
	e := mcpKeyTestEngine(t,
		domain.MCPServerDefinition{ID: "mcp-custom-review-auto-personal-2", Key: "review-auto", Scope: "personal", OwnerUserID: 2},
		domain.MCPServerDefinition{ID: "mcp-custom-review-auto-personal-3", Key: "review-auto", Scope: "personal", OwnerUserID: 3},
		domain.MCPServerDefinition{ID: "mcp-custom-review-auto-project-p1", Key: "review-auto", Scope: "project", ProjectID: "p1"},
	)
	role := domain.AgentDefinition{MCPServers: []string{"review-auto"}}

	// Project copy wins over the user's personal copy.
	if got := mcpIDs(e.resolveAssets(role, "p1", "", 2)); len(got) != 1 || got[0] != "mcp-custom-review-auto-project-p1" {
		t.Fatalf("project p1, user 2: %v", got)
	}
	// No project copy: each user gets their own personal copy.
	if got := mcpIDs(e.resolveAssets(role, "p2", "", 3)); len(got) != 1 || got[0] != "mcp-custom-review-auto-personal-3" {
		t.Fatalf("project p2, user 3: %v", got)
	}
	// Nobody configured it: skipped, reported, agent told.
	bundle := e.resolveAssets(role, "p2", "", 9)
	if len(bundle.MCPServers) != 0 || len(bundle.MissingMCPServers) != 1 || bundle.MissingMCPServers[0] != "review-auto" {
		t.Fatalf("user 9: servers=%v missing=%v", mcpIDs(bundle), bundle.MissingMCPServers)
	}
	var told bool
	for _, rule := range bundle.Rules {
		told = told || (rule.ID == domain.MissingMCPRuleID && strings.Contains(rule.Content, "review-auto"))
	}
	if !told {
		t.Fatalf("missing-MCP rule not injected: %#v", bundle.Rules)
	}
}

func TestRoleMCPLegacyIDMapsToKeyAndDedupes(t *testing.T) {
	t.Parallel()
	// Key not stored: recovered from the custom install ID.
	e := mcpKeyTestEngine(t,
		domain.MCPServerDefinition{ID: "mcp-custom-review-auto-personal-2", Scope: "personal", OwnerUserID: 2},
		domain.MCPServerDefinition{ID: "mcp-custom-review-auto-personal-3", Scope: "personal", OwnerUserID: 3},
	)
	// A role that lists two users' personal asset IDs (today's workaround).
	role := domain.AgentDefinition{MCPServers: []string{"mcp-custom-review-auto-personal-2", "mcp-custom-review-auto-personal-3"}}
	for user, want := range map[int64]string{2: "mcp-custom-review-auto-personal-2", 3: "mcp-custom-review-auto-personal-3"} {
		bundle := e.resolveAssets(role, "p1", "", user)
		if got := mcpIDs(bundle); len(got) != 1 || got[0] != want || len(bundle.MissingMCPServers) != 0 {
			t.Fatalf("user %d: servers=%v missing=%v", user, got, bundle.MissingMCPServers)
		}
	}
	// A third user with their own copy is served without editing the role.
	e2 := mcpKeyTestEngine(t,
		domain.MCPServerDefinition{ID: "mcp-custom-review-auto-personal-2", Scope: "personal", OwnerUserID: 2},
		domain.MCPServerDefinition{ID: "mcp-custom-review-auto-personal-4", Scope: "personal", OwnerUserID: 4},
	)
	legacy := domain.AgentDefinition{MCPServers: []string{"mcp-custom-review-auto-personal-2"}}
	if got := mcpIDs(e2.resolveAssets(legacy, "p1", "", 4)); len(got) != 1 || got[0] != "mcp-custom-review-auto-personal-4" {
		t.Fatalf("user 4 via legacy role ref: %v", got)
	}
}

func TestRoleMCPNeverUsesAnotherUsersPersonalCopy(t *testing.T) {
	t.Parallel()
	e := mcpKeyTestEngine(t,
		domain.MCPServerDefinition{ID: "mcp-custom-review-auto-personal-2", Key: "review-auto", Scope: "personal", OwnerUserID: 2},
		domain.MCPServerDefinition{ID: "mcp-custom-review-auto-project-p2", Key: "review-auto", Scope: "project", ProjectID: "p2"},
	)
	role := domain.AgentDefinition{MCPServers: []string{"mcp-custom-review-auto-personal-2"}}
	bundle := e.resolveAssets(role, "p1", "", 5)
	if len(bundle.MCPServers) != 0 || len(bundle.MissingMCPServers) != 1 {
		t.Fatalf("user 5 in p1 must get nothing: servers=%v missing=%v", mcpIDs(bundle), bundle.MissingMCPServers)
	}
}

func TestRoleMCPPlainForeignIDIsSilentlySkipped(t *testing.T) {
	t.Parallel()
	e := mcpKeyTestEngine(t,
		domain.MCPServerDefinition{ID: "source-tool", Scope: "project", ProjectID: "source"},
		domain.MCPServerDefinition{ID: "target-tool", Scope: "project", ProjectID: "target"},
	)
	role := domain.AgentDefinition{MCPServers: []string{"source-tool", "target-tool"}}
	bundle := e.resolveAssets(role, "target", "", 1)
	if got := mcpIDs(bundle); len(got) != 1 || got[0] != "target-tool" || len(bundle.MissingMCPServers) != 0 || len(bundle.Rules) != 0 {
		t.Fatalf("servers=%v missing=%v rules=%d", got, bundle.MissingMCPServers, len(bundle.Rules))
	}
}

func TestRoleMCPMissingKeyReportedOnceByKey(t *testing.T) {
	t.Parallel()
	e := mcpKeyTestEngine(t,
		domain.MCPServerDefinition{ID: "mcp-custom-review-auto-personal-2", Scope: "personal", OwnerUserID: 2},
		domain.MCPServerDefinition{ID: "mcp-custom-review-auto-personal-3", Scope: "personal", OwnerUserID: 3},
	)
	role := domain.AgentDefinition{MCPServers: []string{"mcp-custom-review-auto-personal-2", "mcp-custom-review-auto-personal-3", "review-auto"}}
	bundle := e.resolveAssets(role, "p1", "", 9)
	if len(bundle.MissingMCPServers) != 1 || bundle.MissingMCPServers[0] != "review-auto" {
		t.Fatalf("missing = %v, want [review-auto]", bundle.MissingMCPServers)
	}
}

func TestPreflightRequirementUsesKeyResolution(t *testing.T) {
	t.Parallel()
	e := mcpKeyTestEngine(t,
		domain.MCPServerDefinition{ID: "mcp-custom-gongfeng-personal-2", Scope: "personal", OwnerUserID: 2},
	)
	if err := e.repo.PutAgent(domain.AgentDefinition{ID: "dev", Name: "Dev", ProjectID: "p1", MCPServers: []string{"gongfeng"}}); err != nil {
		t.Fatal(err)
	}
	wf := domain.WorkflowDefinition{ID: "wf", ProjectID: "p1",
		Nodes:        []domain.WorkflowNode{{ID: "n", Type: "agent", AgentID: "dev"}},
		Requirements: []domain.WorkflowRequirement{{Key: repo.RequirementGongfengMCP, NodeID: "n"}}}
	for user, want := range map[int64]string{2: "configured", 5: "missing"} {
		checks := e.preflightSOPRequirements(wf, domain.TelemetryContext{ProjectID: "p1", ResponsibleUserID: user}, "")
		if len(checks) != 1 || checks[0].Status != want {
			t.Fatalf("user %d: checks = %+v, want %s", user, checks, want)
		}
	}
}

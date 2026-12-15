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

// mcpIDs lists the stored assets behind the attached servers.
func mcpIDs(bundle domain.AgentAssetBundle) []string {
	var ids []string
	for _, server := range bundle.MCPServers {
		ids = append(ids, server.StoredMCPID())
	}
	return ids
}

// mcpNames lists the server names the agent's CLI sees.
func mcpNames(bundle domain.AgentAssetBundle) []string {
	var names []string
	for _, server := range bundle.MCPServers {
		names = append(names, server.ID)
	}
	return names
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

func TestRoleMCPAttachedUnderRoleKey(t *testing.T) {
	t.Parallel()
	e := mcpKeyTestEngine(t,
		domain.MCPServerDefinition{ID: "mcp-custom-review-auto-project-p1", Scope: "project", ProjectID: "p1"},
		domain.MCPServerDefinition{ID: "mcp-custom-review-auto-personal-3", Scope: "personal", OwnerUserID: 3},
	)
	role := domain.AgentDefinition{MCPServers: []string{"review-auto"}}
	// Whichever copy serves the run, the agent sees the same server name.
	for _, c := range []struct {
		project string
		user    int64
		asset   string
	}{{"p1", 2, "mcp-custom-review-auto-project-p1"}, {"p2", 3, "mcp-custom-review-auto-personal-3"}} {
		bundle := e.resolveAssets(role, c.project, "", c.user)
		if names, ids := mcpNames(bundle), mcpIDs(bundle); len(names) != 1 || names[0] != "review-auto" || ids[0] != c.asset {
			t.Fatalf("%s/%d: names=%v assets=%v", c.project, c.user, names, ids)
		}
	}
	// A reserved runtime name is never taken by a role key.
	server := attachUnderRoleKey(domain.MCPServerDefinition{ID: "x"}, "agentflow-gate")
	if server.ID != "x" || server.AssetID != "" {
		t.Fatalf("reserved name taken: %+v", server)
	}
}

// Order per reference: project (key, then URL), personal (key, then URL),
// then the role's own asset.
func TestRoleMCPProjectThenPersonalThenRole(t *testing.T) {
	t.Parallel()
	const url = "https://loop.example/mcp"
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	put := func(s domain.MCPServerDefinition) {
		s.Name, s.Transport = s.ID, "http"
		if err := st.PutMCPServer(s); err != nil {
			t.Fatal(err)
		}
	}
	// The role was built by user 2, whose copy has key lfg-agentflow.
	put(domain.MCPServerDefinition{ID: "mcp-custom-lfg-agentflow-personal-2", Scope: "personal", OwnerUserID: 2, URL: url})
	// Same endpoint saved under other keys by the project and by user 4.
	put(domain.MCPServerDefinition{ID: "mcp-custom-agentflow-platform-project-web-forge", Scope: "project", ProjectID: "web-forge", URL: url})
	put(domain.MCPServerDefinition{ID: "mcp-custom-loopforge-personal-4", Scope: "personal", OwnerUserID: 4, URL: url + "/"})
	e := &Engine{repo: st}
	role := domain.AgentDefinition{MCPServers: []string{"mcp-custom-lfg-agentflow-personal-2"}}

	check := func(project string, user int64, wantAsset string) {
		t.Helper()
		bundle := e.resolveAssets(role, project, "", user)
		if names, ids := mcpNames(bundle), mcpIDs(bundle); len(ids) != 1 || ids[0] != wantAsset || names[0] != "lfg-agentflow" || len(bundle.MissingMCPServers) != 0 {
			t.Fatalf("%s/%d: names=%v assets=%v missing=%v", project, user, names, ids, bundle.MissingMCPServers)
		}
	}
	check("web-forge", 4, "mcp-custom-agentflow-platform-project-web-forge") // project by URL
	check("other", 4, "mcp-custom-loopforge-personal-4")                     // personal by URL
	check("other", 2, "mcp-custom-lfg-agentflow-personal-2")                 // user 2's own by key
	if bundle := e.resolveAssets(role, "other", "", 9); len(bundle.MCPServers) != 0 || len(bundle.MissingMCPServers) != 1 {
		t.Fatalf("user 9: servers=%v missing=%v", mcpIDs(bundle), bundle.MissingMCPServers)
	}
}

// run-1797239200050559247: a shared role listed user 2's and user 4's copies
// of the platform MCP and enabled platformMcp. The reserved server came
// without a token, answered 401 and the agent kept asking for a sign-in.
// The project's copy now serves both references once, and the reserved
// server is not added next to it.
func TestPlatformMCPNotDuplicatedByRoleCopy(t *testing.T) {
	t.Parallel()
	const url = "https://lfg.example/mcp"
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	for _, s := range []domain.MCPServerDefinition{
		{ID: "mcp-custom-lfg-agentflow-personal-2", Scope: "personal", OwnerUserID: 2, URL: url},
		{ID: "mcp-custom-agentflow-platform-personal-4", Scope: "personal", OwnerUserID: 4, URL: url},
		{ID: "mcp-custom-agentflow-platform-project-web-forge", Scope: "project", ProjectID: "web-forge", URL: url},
	} {
		s.Name, s.Transport = s.ID, "http"
		if err := st.PutMCPServer(s); err != nil {
			t.Fatal(err)
		}
	}
	e := &Engine{repo: st}
	e.ConfigurePlatformMCP("https://lfg.example", "")
	role := domain.AgentDefinition{PlatformMCP: true, MCPServers: []string{"mcp-custom-agentflow-platform-personal-4", "mcp-custom-lfg-agentflow-personal-2"}}
	bundle := e.resolveAssets(role, "web-forge", "", 4)
	if names, ids := mcpNames(bundle), mcpIDs(bundle); len(ids) != 1 || ids[0] != "mcp-custom-agentflow-platform-project-web-forge" || names[0] != domain.PlatformMCPServerID || len(bundle.MissingMCPServers) != 0 {
		t.Fatalf("names=%v assets=%v missing=%v", names, ids, bundle.MissingMCPServers)
	}
	// The run's real order: user 2's copy (key lfg-agentflow) comes first and
	// finds the project's copy by URL. It is still named agentflow-platform,
	// the asset's own key that the role also names, and covers the platform.
	role.MCPServers = []string{"mcp-custom-lfg-agentflow-personal-2", "mcp-custom-agentflow-platform-personal-4"}
	bundle = e.resolveAssets(role, "web-forge", "", 4)
	if names, ids := mcpNames(bundle), mcpIDs(bundle); len(ids) != 1 || ids[0] != "mcp-custom-agentflow-platform-project-web-forge" || names[0] != domain.PlatformMCPServerID || len(bundle.MissingMCPServers) != 0 {
		t.Fatalf("real order: names=%v assets=%v missing=%v", names, ids, bundle.MissingMCPServers)
	}
	// The platform base differs from the copy's URL (internal address): the
	// asset's key alone still marks the platform as covered.
	e.ConfigurePlatformMCP("http://loopforge-platform:8080", "")
	if names := mcpNames(e.resolveAssets(role, "web-forge", "", 4)); len(names) != 1 || names[0] != domain.PlatformMCPServerID {
		t.Fatalf("internal base: names = %v", names)
	}
	e.ConfigurePlatformMCP("https://lfg.example", "")
	// Covered by URL alone (copy under another key): still not duplicated.
	role.MCPServers = []string{"mcp-custom-lfg-agentflow-personal-2"}
	if names := mcpNames(e.resolveAssets(role, "web-forge", "", 4)); len(names) != 1 || names[0] != "lfg-agentflow" {
		t.Fatalf("names = %v", names)
	}
	// Nothing in the role serves the platform: the reserved server is added.
	if names := mcpNames(e.resolveAssets(domain.AgentDefinition{PlatformMCP: true}, "web-forge", "", 4)); len(names) != 1 || names[0] != domain.PlatformMCPServerID {
		t.Fatalf("names = %v", names)
	}
}

// A role key never takes the name of another attached server: the CLI config
// is keyed by name, so one of them would silently disappear.
func TestRoleMCPKeyNameNeverCollides(t *testing.T) {
	t.Parallel()
	e := mcpKeyTestEngine(t,
		domain.MCPServerDefinition{ID: "review-auto", Scope: "project", ProjectID: "p1"},
		domain.MCPServerDefinition{ID: "mcp-custom-review-auto-project-p1", Scope: "project", ProjectID: "p1"},
		domain.MCPServerDefinition{ID: "mcp-custom-review-auto-personal-2", Scope: "personal", OwnerUserID: 2},
	)
	for _, refs := range [][]string{
		{"review-auto", "mcp-custom-review-auto-personal-2"},
		{"mcp-custom-review-auto-personal-2", "review-auto"},
	} {
		bundle := e.resolveAssets(domain.AgentDefinition{MCPServers: refs}, "p1", "", 2)
		names := mcpNames(bundle)
		seen := map[string]bool{}
		for _, name := range names {
			if seen[name] {
				t.Fatalf("refs %v: duplicate server name in %v", refs, names)
			}
			seen[name] = true
		}
	}
}

package repo

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"gorm.io/gorm"
)

func bundleTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"p1", "p2"} {
		must(s.PutProject(domain.Project{ID: p, Name: p}))
	}
	must(s.PutRule(domain.RuleDefinition{ID: "r1", Name: "R1", ProjectID: "p1", Content: "be careful"}))
	must(s.PutRule(domain.RuleDefinition{ID: "g1", Name: "Global", ProjectID: "p1", Content: "global", Global: true, WorkflowIDs: []string{"child", "elsewhere"}}))
	must(s.PutRule(domain.RuleDefinition{ID: "g-other", Name: "Other project", ProjectID: "p2", Content: "x", Global: true, WorkflowIDs: []string{"child"}}))
	must(s.PutSkill(domain.SkillDefinition{ID: "sk1", Name: "Skill", ProjectID: "p1", Content: "skill"}))
	must(s.PutSkillFiles("sk1", []SkillFileInput{{Path: "bin/run.sh", Content: []byte("#!/bin/sh\necho hi\n"), Mode: 0o755}}))
	must(s.PutMCPServer(domain.MCPServerDefinition{ID: "mcp-custom-gh-project-p1", Key: "gh", Name: "GH p1", Scope: "project", ProjectID: "p1", Transport: "http", URL: "https://p1.example/mcp"}))
	must(s.PutMCPServer(domain.MCPServerDefinition{ID: "mcp-custom-gh-project-p2", Key: "gh", Name: "GH p2", Scope: "project", ProjectID: "p2", Transport: "http", URL: "https://p2.example/mcp"}))
	must(s.PutAgent(domain.AgentDefinition{ID: "dev", Name: "Dev", ProjectID: "p1", Rules: []string{"r1", "missing-rule"}, Skills: []string{"sk1"}, MCPServers: []string{"gh"}}))
	must(s.PutAgent(domain.AgentDefinition{ID: "qa", Name: "QA", ProjectID: "p1"}))
	must(s.PutWorkflow(domain.WorkflowDefinition{ID: "child", Name: "Child", ProjectID: "p1", Version: 1, Nodes: []domain.WorkflowNode{
		{ID: "q", Name: "Q", Type: "agent", AgentID: "qa", MaxAttempts: 1},
	}}))
	must(s.PutWorkflow(domain.WorkflowDefinition{ID: "parent", Name: "Parent", ProjectID: "p1", Version: 1, Nodes: []domain.WorkflowNode{
		{ID: "a", Name: "A", Type: "agent", AgentID: "dev", MaxAttempts: 1},
		{ID: "b", Name: "B", Type: "agent", AgentID: "dev", MaxAttempts: 1},
		{ID: "s", Name: "S", Type: "sop", SOPWorkflowID: "child", MaxAttempts: 1},
	}}))
	return s
}

func bundleIDs(src domain.BundleSources) []string {
	var out []string
	for _, v := range src.Workflows {
		out = append(out, "workflow/"+v.ID)
	}
	for _, v := range src.Agents {
		out = append(out, "agent/"+v.ID)
	}
	for _, v := range src.Rules {
		out = append(out, "rule/"+v.ID)
	}
	for _, v := range src.Skills {
		out = append(out, "skill/"+v.ID)
	}
	for _, v := range src.MCPServers {
		out = append(out, "mcp/"+domain.BundleMCPID(v)+"@"+v.ProjectID)
	}
	slices.Sort(out)
	return out
}

func TestBundleClosureFollowsNestedLOOPsAgentsAndAssets(t *testing.T) {
	s := bundleTestStore(t)
	src, err := s.BundleClosure([]domain.BundleItemRef{{Type: "workflow", ID: "parent"}}, BundleClosureOptions{IncludeDependencies: true})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"agent/dev", "agent/qa", "mcp/gh@p1", "rule/g1", "rule/r1", "skill/sk1", "workflow/child", "workflow/parent"}
	if got := bundleIDs(src); !slices.Equal(got, want) {
		t.Fatalf("closure = %v\nwant %v", got, want)
	}
	if deps := src.DependsOn[domain.BundleItemRef{Type: "workflow", ID: "parent"}]; len(deps) != 2 || deps[0].ID != "dev" || deps[1].ID != "child" {
		t.Fatalf("parent deps = %+v", deps)
	}
	devDeps := src.DependsOn[domain.BundleItemRef{Type: "agent", ID: "dev"}]
	if !slices.Contains(devDeps, domain.BundleDependency{Type: "rule", ID: "missing-rule", External: true}) || !slices.Contains(devDeps, domain.BundleDependency{Type: "mcp", ID: "gh"}) {
		t.Fatalf("dev deps = %+v", devDeps)
	}
	if len(src.Files) != 0 {
		t.Fatalf("closure must not read file contents: %v", src.Files)
	}
	if got, err := s.BundleFileBytes(src); err != nil || got != 24 {
		t.Fatalf("bundle file bytes = %d, %v", got, err)
	}
	if err := s.LoadBundleFiles(&src, domain.BundleMaxBytes); err != nil {
		t.Fatal(err)
	}
	if string(src.Files[domain.BundleItemRef{Type: "skill", ID: "sk1"}]["bin/run.sh"]) != "#!/bin/sh\necho hi\n" {
		t.Fatalf("skill files = %v", src.Files)
	}
	if src.MCPAliases["dev"]["gh"] != "gh" {
		t.Fatalf("aliases = %v", src.MCPAliases)
	}
}

func TestBundleClosureStopsOnSOPCycles(t *testing.T) {
	s := bundleTestStore(t)
	// A cycle cannot be saved through PutWorkflow validation everywhere, so
	// write the back reference straight into the stored payload.
	child, _ := s.Workflow("child")
	child.Nodes = append(child.Nodes, domain.WorkflowNode{ID: "back", Name: "Back", Type: "sop", SOPWorkflowID: "parent", MaxAttempts: 1})
	if err := s.DB.Table("workflows").Where("id = ?", "child").Update("payload", mustJSON(child)).Error; err != nil {
		t.Fatal(err)
	}
	src, err := s.BundleClosure([]domain.BundleItemRef{{Type: "workflow", ID: "parent"}}, BundleClosureOptions{IncludeDependencies: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(src.Workflows) != 2 {
		t.Fatalf("workflows = %d", len(src.Workflows))
	}
	if deps := src.DependsOn[domain.BundleItemRef{Type: "workflow", ID: "child"}]; !slices.Contains(deps, domain.BundleDependency{Type: "workflow", ID: "parent"}) {
		t.Fatalf("child deps = %+v", deps)
	}
}

func TestBundleClosureWithoutDependencies(t *testing.T) {
	s := bundleTestStore(t)
	src, err := s.BundleClosure([]domain.BundleItemRef{{Type: "workflow", ID: "parent"}, {Type: "mcp", ID: "mcp-custom-gh-project-p2"}}, BundleClosureOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := bundleIDs(src); !slices.Equal(got, []string{"mcp/gh@p2", "workflow/parent"}) {
		t.Fatalf("closure = %v", got)
	}
	if deps := src.DependsOn[domain.BundleItemRef{Type: "workflow", ID: "parent"}]; len(deps) != 2 {
		t.Fatalf("deps = %+v", deps)
	}
}

func TestBundleClosureMCPKeyHonoursVisibility(t *testing.T) {
	s := bundleTestStore(t)
	// The role runs in p1, so its "gh" binds to p1's server. A caller who
	// cannot see that server gets an external reference, never another
	// project's server under the same key.
	onlyP2 := func(m domain.MCPServerDefinition) bool { return m.ProjectID == "p2" }
	src, err := s.BundleClosure([]domain.BundleItemRef{{Type: "agent", ID: "dev"}}, BundleClosureOptions{IncludeDependencies: true, MCPVisible: onlyP2})
	if err != nil {
		t.Fatal(err)
	}
	ghExternal := domain.BundleDependency{Type: "mcp", ID: "gh", External: true}
	if len(src.MCPServers) != 0 || !slices.Contains(src.DependsOn[domain.BundleItemRef{Type: "agent", ID: "dev"}], ghExternal) {
		t.Fatalf("p2 server must not stand in for p1's: mcp = %+v deps = %+v", src.MCPServers, src.DependsOn)
	}
	none := func(domain.MCPServerDefinition) bool { return false }
	src, err = s.BundleClosure([]domain.BundleItemRef{{Type: "agent", ID: "dev"}}, BundleClosureOptions{IncludeDependencies: true, MCPVisible: none})
	if err != nil {
		t.Fatal(err)
	}
	if len(src.MCPServers) != 0 || !slices.Contains(src.DependsOn[domain.BundleItemRef{Type: "agent", ID: "dev"}], ghExternal) {
		t.Fatalf("unresolved mcp should be external: %+v", src.DependsOn)
	}
}

// Role MCP references bind in the engine's order (resolveRoleMCPServers):
// the run project's server by key, then by the referenced asset's URL, then
// the caller's personal server, then the referenced asset itself when it is
// visible in the project.
func TestBundleClosureMCPFollowsEngineBinding(t *testing.T) {
	s := bundleTestStore(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.PutMCPServer(domain.MCPServerDefinition{ID: "mcp-custom-gh-personal-7", Key: "gh", Name: "GH mine", Scope: "personal", OwnerUserID: 7, Transport: "http", URL: "https://me.example/mcp"}))
	must(s.PutMCPServer(domain.MCPServerDefinition{ID: "mcp-custom-docs-personal-7", Key: "docs", Name: "Docs mine", Scope: "personal", OwnerUserID: 7, Transport: "http", URL: "https://docs.example/mcp"}))
	must(s.PutMCPServer(domain.MCPServerDefinition{ID: "mcp-custom-wiki-project-p1", Key: "wiki", Name: "Wiki p1", Scope: "project", ProjectID: "p1", Transport: "http", URL: "https://p2.example/mcp/"}))
	must(s.PutMCPServer(domain.MCPServerDefinition{ID: "mcp-custom-only-project-p2", Key: "only", Name: "Only p2", Scope: "project", ProjectID: "p2", Transport: "http", URL: "https://only.example/mcp"}))
	// Explicit asset IDs: the p2 gh asset (p1 has a gh by key), the p2 wiki
	// URL twin (p1 has it by URL), a personal key with no project copy, and a
	// p2-only asset that is not visible in p1.
	must(s.PutAgent(domain.AgentDefinition{ID: "binder", Name: "Binder", ProjectID: "p1",
		MCPServers: []string{"mcp-custom-gh-project-p2", "docs", "mcp-custom-only-project-p2"}}))
	must(s.PutAgent(domain.AgentDefinition{ID: "url", Name: "URL", ProjectID: "p1", MCPServers: []string{"mcp-custom-gh-project-p2"}}))
	src, err := s.BundleClosure([]domain.BundleItemRef{{Type: "agent", ID: "binder"}}, BundleClosureOptions{IncludeDependencies: true, UserID: 7})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range src.MCPServers {
		got = append(got, v.ID)
	}
	slices.Sort(got)
	if want := []string{"mcp-custom-docs-personal-7", "mcp-custom-gh-project-p1"}; !slices.Equal(got, want) {
		t.Fatalf("mcp = %v, want %v", got, want)
	}
	if !slices.Contains(src.DependsOn[domain.BundleItemRef{Type: "agent", ID: "binder"}], domain.BundleDependency{Type: "mcp", ID: "only", External: true}) {
		t.Fatalf("p2-only asset should be external in p1: %+v", src.DependsOn)
	}
	// Another user's personal server never binds.
	src, err = s.BundleClosure([]domain.BundleItemRef{{Type: "agent", ID: "binder"}}, BundleClosureOptions{IncludeDependencies: true, UserID: 8})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range src.MCPServers {
		if v.Scope == "personal" {
			t.Fatalf("personal server of another user bound: %+v", v)
		}
	}
	// Without a key match, the project's server with the asset's URL wins.
	must(s.DeleteMCPServer("mcp-custom-gh-project-p1"))
	src, err = s.BundleClosure([]domain.BundleItemRef{{Type: "agent", ID: "url"}}, BundleClosureOptions{IncludeDependencies: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(src.MCPServers) != 1 || src.MCPServers[0].ID != "mcp-custom-wiki-project-p1" {
		t.Fatalf("url match = %+v", src.MCPServers)
	}
	// The engine attaches the URL match under the role's key, so its tools
	// are mcp__gh__*: the bundle carries it as "gh", not as "wiki".
	if id := domain.BundleMCPID(src.MCPServers[0]); id != "gh" {
		t.Fatalf("url match exported as %q, want the role key gh", id)
	}
	if alias := src.MCPAliases["url"]["mcp-custom-gh-project-p2"]; alias != "gh" {
		t.Fatalf("alias = %q, want gh", alias)
	}
	if deps := src.DependsOn[domain.BundleItemRef{Type: "agent", ID: "url"}]; !slices.Contains(deps, domain.BundleDependency{Type: "mcp", ID: "gh"}) {
		t.Fatalf("deps = %+v", deps)
	}
	b, err := domain.BuildBundle(src, domain.BuildBundleOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Assets.MCPServers) != 1 || b.Assets.MCPServers[0].ID != "gh" || b.Assets.MCPServers[0].Key != "gh" || !slices.Equal(b.Assets.Agents[0].MCPServers, []string{"gh"}) {
		t.Fatalf("bundle mcp = %+v agents = %+v", b.Assets.MCPServers, b.Assets.Agents)
	}
}

// MCP aliases are per role: the same raw entry can bind under different
// bundle IDs in two roles (here the URL match takes the role's own key when
// the role also lists it), which is not a conflict.
func TestBundleClosureMCPAliasesArePerRole(t *testing.T) {
	s := bundleTestStore(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.PutMCPServer(domain.MCPServerDefinition{ID: "mcp-custom-wiki-project-p1", Key: "wiki", Name: "Wiki p1", Scope: "project", ProjectID: "p1", Transport: "http", URL: "https://p2.example/mcp/"}))
	must(s.DeleteMCPServer("mcp-custom-gh-project-p1"))
	must(s.PutAgent(domain.AgentDefinition{ID: "both", Name: "Both", ProjectID: "p1", MCPServers: []string{"mcp-custom-gh-project-p2", "wiki"}}))
	must(s.PutAgent(domain.AgentDefinition{ID: "url", Name: "URL", ProjectID: "p1", MCPServers: []string{"mcp-custom-gh-project-p2"}}))
	for _, deps := range []bool{true, false} {
		src, err := s.BundleClosure([]domain.BundleItemRef{{Type: "agent", ID: "both"}, {Type: "agent", ID: "url"}}, BundleClosureOptions{IncludeDependencies: deps})
		if err != nil {
			t.Fatalf("includeDependencies=%v: %v", deps, err)
		}
		if got := src.MCPAliases["both"]["mcp-custom-gh-project-p2"]; got != "wiki" {
			t.Fatalf("both alias = %q, want wiki (%v)", got, src.MCPAliases)
		}
		if got := src.MCPAliases["url"]["mcp-custom-gh-project-p2"]; got != "gh" {
			t.Fatalf("url alias = %q, want gh (%v)", got, src.MCPAliases)
		}
		b, err := domain.BuildBundle(src, domain.BuildBundleOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range b.Assets.Agents {
			want := map[string][]string{"both": {"wiki"}, "url": {"gh"}}[a.ID]
			if !slices.Equal(a.MCPServers, want) {
				t.Fatalf("agent %s mcp = %v, want %v", a.ID, a.MCPServers, want)
			}
		}
	}
}

// When the project's server the engine binds is hidden from the caller, the
// role's MCP stays an external reference: the caller's personal server with
// the same key must not stand in for it.
func TestBundleClosureHiddenProjectMCPStaysExternal(t *testing.T) {
	s := bundleTestStore(t)
	if err := s.PutMCPServer(domain.MCPServerDefinition{ID: "mcp-custom-gh-personal-7", Key: "gh", Name: "GH mine", Scope: "personal", OwnerUserID: 7, Transport: "http", URL: "https://me.example/mcp"}); err != nil {
		t.Fatal(err)
	}
	notP1 := func(m domain.MCPServerDefinition) bool { return m.ProjectID != "p1" }
	src, err := s.BundleClosure([]domain.BundleItemRef{{Type: "agent", ID: "dev"}}, BundleClosureOptions{IncludeDependencies: true, UserID: 7, MCPVisible: notP1})
	if err != nil {
		t.Fatal(err)
	}
	if len(src.MCPServers) != 0 {
		t.Fatalf("a hidden project server was replaced: %+v", src.MCPServers)
	}
	if !slices.Contains(src.DependsOn[domain.BundleItemRef{Type: "agent", ID: "dev"}], domain.BundleDependency{Type: "mcp", ID: "gh", External: true}) {
		t.Fatalf("gh should be external: %+v", src.DependsOn)
	}
	// Visible, the project's server is exported, not the personal one.
	src, err = s.BundleClosure([]domain.BundleItemRef{{Type: "agent", ID: "dev"}}, BundleClosureOptions{IncludeDependencies: true, UserID: 7})
	if err != nil {
		t.Fatal(err)
	}
	if len(src.MCPServers) != 1 || src.MCPServers[0].ID != "mcp-custom-gh-project-p1" {
		t.Fatalf("mcp = %+v", src.MCPServers)
	}
}

func TestBundleClosureGenericTemplateAndMissingItem(t *testing.T) {
	s := bundleTestStore(t)
	if err := SeedTestGenericTemplates(s); err != nil {
		t.Fatal(err)
	}
	src, err := s.BundleClosure([]domain.BundleItemRef{{Type: "workflow", ID: GenericProductDeliveryWorkflowID}}, BundleClosureOptions{IncludeDependencies: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(src.Workflows) != 1 || !src.Workflows[0].Generic || len(src.Agents) != 1 || src.Agents[0].ID != GenericAgentProductPRD {
		t.Fatalf("generic closure = %v", bundleIDs(src))
	}
	_, err = s.BundleClosure([]domain.BundleItemRef{{Type: "agent", ID: "nope"}, {Type: "rule", ID: "r1"}}, BundleClosureOptions{})
	var be *domain.BundleError
	if !errors.As(err, &be) || be.Code != domain.BundleErrItemNotFound || len(be.Items) != 1 || be.Items[0].ID != "nope" {
		t.Fatalf("missing item err = %v", err)
	}
}

func TestBundleClosureGenericLOOPGlobalRulesStayInExportProject(t *testing.T) {
	s := bundleTestStore(t)
	if err := SeedTestGenericTemplates(s); err != nil {
		t.Fatal(err)
	}
	wfID := GenericProductDeliveryWorkflowID
	for _, rule := range []domain.RuleDefinition{
		{ID: "gen-p1", Name: "p1", ProjectID: "p1", Content: "x", Global: true, WorkflowIDs: []string{wfID}},
		{ID: "gen-p2", Name: "p2", ProjectID: "p2", Content: "x", Global: true, WorkflowIDs: []string{wfID}},
		{ID: "gen-shared", Name: "shared", ProjectID: "p2", Shared: true, Content: "x", Global: true, WorkflowIDs: []string{wfID}},
	} {
		if err := s.PutRule(rule); err != nil {
			t.Fatal(err)
		}
	}
	rules := func(project string) []string {
		src, err := s.BundleClosure([]domain.BundleItemRef{{Type: "workflow", ID: wfID}}, BundleClosureOptions{IncludeDependencies: true, ProjectID: project})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range src.Rules {
			if strings.HasPrefix(r.ID, "gen-") {
				out = append(out, r.ID)
			}
		}
		slices.Sort(out)
		return out
	}
	if got := rules("p1"); !slices.Equal(got, []string{"gen-p1", "gen-shared"}) {
		t.Fatalf("p1 rules = %v", got)
	}
	if got := rules(""); !slices.Equal(got, []string{"gen-shared"}) {
		t.Fatalf("no-project rules = %v", got)
	}
}

func TestBundleClosureRejectsConflictingDefinitions(t *testing.T) {
	s := bundleTestStore(t)
	// An agent in p2 uses MCP key "gh", which resolves to the p2 server,
	// while the p1 agent "dev" resolves the same key to the p1 server.
	if err := s.PutAgent(domain.AgentDefinition{ID: "ops", Name: "Ops", ProjectID: "p2", MCPServers: []string{"gh"}}); err != nil {
		t.Fatal(err)
	}
	_, err := s.BundleClosure([]domain.BundleItemRef{{Type: "agent", ID: "dev"}, {Type: "agent", ID: "ops"}}, BundleClosureOptions{IncludeDependencies: true})
	var be *domain.BundleError
	if !errors.As(err, &be) || be.Code != domain.BundleErrConflict || len(be.Items) != 1 || be.Items[0] != (domain.BundleItemRef{Type: "mcp", ID: "gh"}) {
		t.Fatalf("mcp conflict err = %v", err)
	}
	// A root rule resolved by ID and the same ID resolved as a template rule
	// for a role in another project are different definitions.
	if err := SeedTestGenericTemplates(s); err != nil {
		t.Fatal(err)
	}
	templates := s.GenericTemplates()
	var templateRule string
	for _, tpl := range templates {
		if len(tpl.Rules) > 0 {
			templateRule = tpl.Rules[0].ID
			break
		}
	}
	if templateRule == "" {
		t.Skip("no template rule in seeded templates")
	}
	if err := s.PutRule(domain.RuleDefinition{ID: templateRule, Name: "Shadow", ProjectID: "p1", Content: "project copy"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutAgent(domain.AgentDefinition{ID: "p2role", Name: "P2", ProjectID: "p2", Rules: []string{templateRule}}); err != nil {
		t.Fatal(err)
	}
	_, err = s.BundleClosure([]domain.BundleItemRef{{Type: "rule", ID: templateRule}, {Type: "agent", ID: "p2role"}}, BundleClosureOptions{IncludeDependencies: true})
	if !errors.As(err, &be) || be.Code != domain.BundleErrConflict {
		t.Fatalf("rule conflict err = %v", err)
	}
	// The same definition reached twice is not a conflict.
	if _, err := s.BundleClosure([]domain.BundleItemRef{{Type: "rule", ID: "r1"}, {Type: "agent", ID: "dev"}}, BundleClosureOptions{IncludeDependencies: true}); err != nil {
		t.Fatalf("same definition twice: %v", err)
	}
}

// Role rules and skills bind like the engine's resolveAssets: only a stored
// asset of the role's project or a shared one. A platform-wide or other
// project copy does not bind inside a project and the reference is external
// unless a template asset with that ID exists.
func TestBundleClosureRoleAssetsFollowEngineVisibility(t *testing.T) {
	s := bundleTestStore(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.PutRule(domain.RuleDefinition{ID: "r-platform", Name: "Platform", Content: "platform"}))
	must(s.PutRule(domain.RuleDefinition{ID: "r-p2", Name: "P2", ProjectID: "p2", Content: "p2"}))
	must(s.PutRule(domain.RuleDefinition{ID: "r-shared", Name: "Shared", ProjectID: "p2", Shared: true, Content: "shared"}))
	must(s.PutSkill(domain.SkillDefinition{ID: "s-platform", Name: "Platform", Content: "platform"}))
	must(s.PutSkill(domain.SkillDefinition{ID: "s-p2", Name: "P2", ProjectID: "p2", Content: "p2"}))
	must(s.PutAgent(domain.AgentDefinition{ID: "role", Name: "Role", ProjectID: "p1",
		Rules: []string{"r1", "r-platform", "r-p2", "r-shared"}, Skills: []string{"sk1", "s-platform", "s-p2"}}))
	src, err := s.BundleClosure([]domain.BundleItemRef{{Type: "agent", ID: "role"}}, BundleClosureOptions{IncludeDependencies: true})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := bundleIDs(src), []string{"agent/role", "rule/r-shared", "rule/r1", "skill/sk1"}; !slices.Equal(got, want) {
		t.Fatalf("closure = %v\nwant %v", got, want)
	}
	deps := src.DependsOn[domain.BundleItemRef{Type: "agent", ID: "role"}]
	for _, d := range []domain.BundleDependency{
		{Type: "rule", ID: "r-platform", External: true}, {Type: "rule", ID: "r-p2", External: true},
		{Type: "skill", ID: "s-platform", External: true}, {Type: "skill", ID: "s-p2", External: true},
	} {
		if !slices.Contains(deps, d) {
			t.Fatalf("deps %+v missing %+v", deps, d)
		}
	}
	// Selected directly, the rule is exported whatever its project.
	src, err = s.BundleClosure([]domain.BundleItemRef{{Type: "rule", ID: "r-p2"}}, BundleClosureOptions{})
	if err != nil || len(src.Rules) != 1 || src.Rules[0].ProjectID != "p2" {
		t.Fatalf("root rule = %+v, %v", src.Rules, err)
	}
}

// The export size comes from the stored file rows, not the payload fileRefs,
// and loading stops once the limit is passed.
func TestBundleFileBytesUsesStoredRows(t *testing.T) {
	s := bundleTestStore(t)
	skill, _ := s.Skill("sk1")
	skill.FileRefs = nil
	src := domain.BundleSources{Skills: []domain.SkillDefinition{skill}}
	if got, err := s.BundleFileBytes(src); err != nil || got != 24 {
		t.Fatalf("bundle file bytes = %d, %v", got, err)
	}
	if err := s.LoadBundleFiles(&src, 8); err == nil {
		t.Fatal("load over the limit should fail")
	} else {
		var be *domain.BundleError
		if !errors.As(err, &be) || be.Code != domain.BundleErrTooLarge {
			t.Fatalf("load err = %v", err)
		}
	}
	if err := s.LoadBundleFiles(&src, domain.BundleMaxBytes); err != nil || len(src.Files[domain.BundleItemRef{Type: "skill", ID: "sk1"}]) != 1 {
		t.Fatalf("files = %v, %v", src.Files, err)
	}
}

// A role skill that resolves to a template skill must not export the stored
// files of another project's skill that shares the template skill's ID.
func TestBundleTemplateSkillExportsNoStoredFiles(t *testing.T) {
	s := bundleTestStore(t)
	if err := SeedTestGenericTemplates(s); err != nil {
		t.Fatal(err)
	}
	id := GenericSkillClarifyRequirements
	if err := s.PutSkill(domain.SkillDefinition{ID: id, Name: "Shadow", ProjectID: "p2", Content: "private"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSkillFiles(id, []SkillFileInput{{Path: "secret.txt", Content: []byte("p2 only"), Mode: 0o644}}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutAgent(domain.AgentDefinition{ID: "tpl-user", Name: "T", ProjectID: "p1", Skills: []string{id}}); err != nil {
		t.Fatal(err)
	}
	src, err := s.BundleClosure([]domain.BundleItemRef{{Type: "agent", ID: "tpl-user"}}, BundleClosureOptions{IncludeDependencies: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(src.Skills) != 1 || src.Skills[0].ProjectID != "" || !src.TemplateSkills[id] {
		t.Fatalf("skills = %+v template = %v", src.Skills, src.TemplateSkills)
	}
	if n, err := s.BundleFileBytes(src); err != nil || n != 0 {
		t.Fatalf("template skill file bytes = %d, %v", n, err)
	}
	if err := s.LoadBundleFiles(&src, domain.BundleMaxBytes); err != nil || len(src.Files) != 0 {
		t.Fatalf("template skill files = %v, %v", src.Files, err)
	}
	// Selected directly, the stored skill keeps its files.
	src, err = s.BundleClosure([]domain.BundleItemRef{{Type: "skill", ID: id}}, BundleClosureOptions{})
	if err != nil || src.TemplateSkills[id] {
		t.Fatalf("stored root = %v, %v", src.TemplateSkills, err)
	}
	if err := s.LoadBundleFiles(&src, domain.BundleMaxBytes); err != nil || len(src.Files[domain.BundleItemRef{Type: "skill", ID: id}]) != 1 {
		t.Fatalf("stored skill files = %v, %v", src.Files, err)
	}
}

// breakTable renames a table so every query on it fails like a DB outage.
func breakTable(t *testing.T, s *Store, table string) {
	t.Helper()
	if err := s.DB.Migrator().RenameTable(table, table+"_gone"); err != nil {
		t.Fatal(err)
	}
}

// A failed file read must surface as an error, never as "no files".
func TestBundleFileReadersReturnDBErrors(t *testing.T) {
	s := bundleTestStore(t)
	if err := s.PutMCPFiles("mcp-custom-gh-project-p1", []SkillFileInput{{Path: "server.js", Content: []byte("x"), Mode: 0o755}}); err != nil {
		t.Fatal(err)
	}
	if n, err := s.MCPFileCount("mcp-custom-gh-project-p1"); err != nil || n != 1 {
		t.Fatalf("count = %d, %v", n, err)
	}
	if n, err := s.MCPFileCount("mcp-custom-gh-project-p2"); err != nil || n != 0 {
		t.Fatalf("empty count = %d, %v", n, err)
	}
	breakTable(t, s, "mcp_files")
	breakTable(t, s, "skill_files")
	if refs, err := s.MCPFileRefs("mcp-custom-gh-project-p1"); err == nil {
		t.Fatalf("MCPFileRefs on a failing DB = %v, nil", refs)
	}
	if _, err := s.MCPFileCount("mcp-custom-gh-project-p1"); err == nil {
		t.Fatal("MCPFileCount on a failing DB returned no error")
	}
	if files, err := s.MCPFileContents("mcp-custom-gh-project-p1"); err == nil {
		t.Fatalf("MCPFileContents on a failing DB = %v, nil", files)
	}
	if files, err := s.SkillFileContents("sk1"); err == nil {
		t.Fatalf("SkillFileContents on a failing DB = %v, nil", files)
	}
}

// LoadBundleFiles aborts the export when a file read fails instead of
// building a bundle without the files.
func TestLoadBundleFilesAbortsOnReadError(t *testing.T) {
	for _, table := range []string{"skill_files", "mcp_files"} {
		t.Run(table, func(t *testing.T) {
			s := bundleTestStore(t)
			src, err := s.BundleClosure([]domain.BundleItemRef{{Type: "workflow", ID: "parent"}}, BundleClosureOptions{IncludeDependencies: true})
			if err != nil || len(src.Skills) == 0 || len(src.MCPServers) == 0 {
				t.Fatalf("closure = %+v, %v", src, err)
			}
			breakTable(t, s, table)
			err = s.LoadBundleFiles(&src, domain.BundleMaxBytes)
			var be *domain.BundleError
			if err == nil || errors.As(err, &be) {
				t.Fatalf("load err = %v, want a storage error", err)
			}
		})
	}
}

// Listing and counting MCP program files never reads the content blobs.
func TestMCPFileMetadataQueriesSkipContent(t *testing.T) {
	s := bundleTestStore(t)
	if err := s.PutMCPFiles("mcp-custom-gh-project-p1", []SkillFileInput{{Path: "server.js", Content: []byte("program"), Mode: 0o755}}); err != nil {
		t.Fatal(err)
	}
	var queries []string
	if err := s.DB.Callback().Query().After("gorm:query").Register("test:capture_mcp_files", func(db *gorm.DB) {
		if db.Statement.Table == "mcp_files" {
			queries = append(queries, db.Statement.SQL.String())
		}
	}); err != nil {
		t.Fatal(err)
	}
	refs, err := s.MCPFileRefs("mcp-custom-gh-project-p1")
	if err != nil || len(refs) != 1 || refs[0].Path != "server.js" || refs[0].Size != 7 || refs[0].SHA256 == "" || refs[0].Mode != 0o755 || refs[0].UpdatedAt.IsZero() {
		t.Fatalf("refs = %+v, %v", refs, err)
	}
	if n, err := s.MCPFileCount("mcp-custom-gh-project-p1"); err != nil || n != 1 {
		t.Fatalf("count = %d, %v", n, err)
	}
	if len(queries) != 2 {
		t.Fatalf("captured queries = %q", queries)
	}
	for _, q := range queries {
		if strings.Contains(strings.ToLower(q), "content") || strings.Contains(q, "*") && !strings.Contains(strings.ToLower(q), "count(") {
			t.Fatalf("metadata query reads content: %s", q)
		}
	}
}

package repo

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"agentflow/internal/domain"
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
	if src.MCPAliases["gh"] != "gh" {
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
	onlyP2 := func(m domain.MCPServerDefinition) bool { return m.ProjectID == "p2" }
	src, err := s.BundleClosure([]domain.BundleItemRef{{Type: "agent", ID: "dev"}}, BundleClosureOptions{IncludeDependencies: true, MCPVisible: onlyP2})
	if err != nil {
		t.Fatal(err)
	}
	if len(src.MCPServers) != 1 || src.MCPServers[0].ProjectID != "p2" {
		t.Fatalf("mcp = %+v", src.MCPServers)
	}
	none := func(domain.MCPServerDefinition) bool { return false }
	src, err = s.BundleClosure([]domain.BundleItemRef{{Type: "agent", ID: "dev"}}, BundleClosureOptions{IncludeDependencies: true, MCPVisible: none})
	if err != nil {
		t.Fatal(err)
	}
	if len(src.MCPServers) != 0 || !slices.Contains(src.DependsOn[domain.BundleItemRef{Type: "agent", ID: "dev"}], domain.BundleDependency{Type: "mcp", ID: "gh", External: true}) {
		t.Fatalf("unresolved mcp should be external: %+v", src.DependsOn)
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

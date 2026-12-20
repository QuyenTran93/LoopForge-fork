package repo

import (
	"errors"
	"slices"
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

package domain

import (
	"bytes"
	"maps"
	"slices"
	"strings"
	"testing"
)

func planTestBundle(t *testing.T) Bundle {
	t.Helper()
	src := BundleSources{
		Roots: []BundleItemRef{{BundleAssetWorkflow, "wf"}},
		Workflows: []WorkflowDefinition{
			{ID: "wf", Name: "Main", Status: "published", SandboxProfileID: "src-sb", Nodes: []WorkflowNode{
				{ID: "dev", Name: "Dev", Type: "agent", AgentID: "a1", ExecutorID: "mock"},
				{ID: "sub", Name: "Sub", Type: "sop", SOPWorkflowID: "wf-child"},
			}, Edges: []WorkflowEdge{{ID: "e1", Source: "dev", Target: "sub", When: "success"}}},
			{ID: "wf-child", Name: "Child", Nodes: []WorkflowNode{{ID: "dev", Name: "Dev", Type: "agent", AgentID: "a1"}}},
		},
		Agents: []AgentDefinition{{ID: "a1", Name: "Dev", ExecutorID: "mock", Prompt: "work", Rules: []string{"r1"}, Skills: []string{"s1"}, MCPServers: []string{"gh"}}},
		Rules:  []RuleDefinition{{ID: "r1", Name: "Rule", Content: "be nice", Global: true, WorkflowIDs: []string{"wf", "wf-child"}}},
		Skills: []SkillDefinition{{ID: "s1", Name: "Skill", FileRefs: []SkillFileRef{{Path: "bin/tool", Size: 3, Mode: 0o755}}}},
		MCPServers: []MCPServerDefinition{{ID: "mcp-custom-gh-project-pA", Key: "gh", Name: "GitHub", Scope: "project", ProjectID: "pA", Transport: "http",
			URL: "https://gh.example/mcp", Headers: map[string]string{"Authorization": "Bearer " + "literalvalue", "X-Env": "${secret:GH}"}}},
		MCPAliases: map[string]map[string]string{"a1": {"gh": "gh"}},
		Files:      map[BundleItemRef]map[string][]byte{{BundleAssetSkill, "s1"}: {"bin/tool": {0, 1, 250}}},
	}
	b, err := BuildBundle(src, BuildBundleOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func planTestState() BundleTargetState {
	return BundleTargetState{
		ProjectID: "pB", MCPScope: BundleMCPScopeProject, MCPOwner: "pB",
		Existing:   map[BundleItemRef]BundleTargetAsset{},
		Reserved:   map[BundleItemRef]bool{},
		Available:  map[BundleItemRef]bool{},
		MCPIDTaken: map[string]bool{},
		Executors:  map[string]bool{"mock": true},
		// A sandbox chosen by the caller.
		SandboxProfileID: "sb-1",
	}
}

func planItem(t *testing.T, plan BundleImportPlan, typ, id string) BundleImportItem {
	t.Helper()
	for _, item := range plan.Items {
		if item.Type == typ && item.ID == id {
			return item
		}
	}
	t.Fatalf("no plan item %s/%s in %+v", typ, id, plan.Items)
	return BundleImportItem{}
}

func TestPlanBundleImportCreatesEverythingInOrder(t *testing.T) {
	b := planTestBundle(t)
	ref := b.Manifest.Secrets[0].Ref
	plan := PlanBundleImport(b, planTestState(), nil, map[string]string{ref: "Bearer new-secret"})
	if !plan.OK {
		t.Fatalf("plan not ok: %+v", plan.Items)
	}
	for _, item := range plan.Items {
		if item.Status != BundleImportCreate || item.Reasons == nil {
			t.Errorf("%s/%s status=%s reasons=%v", item.Type, item.ID, item.Status, item.Reasons)
		}
	}
	w := plan.Writes
	if len(w.MCPServers) != 1 || len(w.Rules) != 1 || len(w.Skills) != 1 || len(w.Agents) != 1 || len(w.Workflows) != 2 {
		t.Fatalf("writes = %+v", w)
	}
	if w.Workflows[0].Def.ID != "wf-child" || w.Workflows[1].Def.ID != "wf" {
		t.Fatalf("nested LOOP must be written first: %s, %s", w.Workflows[0].Def.ID, w.Workflows[1].Def.ID)
	}
	for _, wf := range w.Workflows {
		if wf.Def.ProjectID != "pB" || wf.Def.SandboxProfileID != "sb-1" || wf.Def.AutoSelectSandbox || wf.Overwrite {
			t.Fatalf("workflow target fields = %+v", wf.Def)
		}
	}
	mcp := w.MCPServers[0].Def
	if mcp.ID != MCPInstallID("custom-gh", "project", "pB") || mcp.Key != "gh" || mcp.ProjectID != "pB" || mcp.Scope != "project" {
		t.Fatalf("mcp = %+v", mcp)
	}
	if mcp.Headers["Authorization"] != "Bearer new-secret" || mcp.Headers["X-Env"] != "${secret:GH}" {
		t.Fatalf("headers = %v", mcp.Headers)
	}
	if planItem(t, plan, BundleAssetMCP, "gh").StoredID != mcp.ID {
		t.Fatal("preview must report the computed MCP row ID")
	}
	skill := w.Skills[0]
	if len(skill.Files) != 1 || !bytes.Equal(skill.Files[0].Content, []byte{0, 1, 250}) || skill.Files[0].Mode != 0o755 || skill.Def.FileRefs != nil {
		t.Fatalf("skill write = %+v", skill)
	}
	if len(plan.Secrets) != 1 || !plan.Secrets[0].Provided {
		t.Fatalf("secrets = %+v", plan.Secrets)
	}
	for _, req := range plan.Requirements {
		if req.Kind == BundleRequirementSecret || req.Kind == BundleRequirementSandbox {
			t.Fatalf("unexpected requirement %+v", req)
		}
	}
	if len(plan.Warnings) != 0 {
		t.Fatalf("warnings = %v", plan.Warnings)
	}
}

func TestPlanBundleImportDropsMissingSecret(t *testing.T) {
	b := planTestBundle(t)
	plan := PlanBundleImport(b, planTestState(), nil, nil)
	if !plan.OK || plan.Secrets[0].Provided {
		t.Fatalf("plan ok=%v secrets=%+v", plan.OK, plan.Secrets)
	}
	mcp := plan.Writes.MCPServers[0].Def
	if _, ok := mcp.Headers["Authorization"]; ok {
		t.Fatalf("unresolved header kept: %v", mcp.Headers)
	}
	found := false
	for _, req := range plan.Requirements {
		if req.Kind == BundleRequirementSecret && req.AssetID == "gh" && strings.Contains(req.Detail, "configure it again") {
			found = true
		}
	}
	if !found {
		t.Fatalf("requirements = %+v", plan.Requirements)
	}
}

func TestPlanBundleImportConflictAndDecisions(t *testing.T) {
	b := planTestBundle(t)
	state := planTestState()
	agentRef := BundleItemRef{BundleAssetAgent, "a1"}
	state.Existing[agentRef] = BundleTargetAsset{ID: "a1", ProjectID: "pB", Writable: true, Definition: AgentDefinition{ID: "a1", Name: "Old"}}
	state.Available[agentRef] = true

	plan := PlanBundleImport(b, state, nil, nil)
	if plan.OK || planItem(t, plan, BundleAssetAgent, "a1").Status != BundleImportConflict {
		t.Fatalf("undecided existing ID must be a conflict: %+v", plan.Items)
	}

	plan = PlanBundleImport(b, state, map[string]BundleImportDecision{"agent/a1": {Action: BundleActionOverwrite}}, nil)
	if !plan.OK || planItem(t, plan, BundleAssetAgent, "a1").Status != BundleImportOverwrite {
		t.Fatalf("overwrite: %+v", plan.Items)
	}
	if a := plan.Writes.Agents[0]; !a.Overwrite || a.Previous.Name != "Old" {
		t.Fatalf("overwrite write = %+v", a)
	}

	plan = PlanBundleImport(b, state, map[string]BundleImportDecision{"agent/a1": {Action: BundleActionSkip}}, nil)
	if !plan.OK || len(plan.Writes.Agents) != 0 || planItem(t, plan, BundleAssetAgent, "a1").Status != BundleImportSkip {
		t.Fatalf("skip: %+v", plan.Items)
	}
	for _, wf := range plan.Writes.Workflows {
		if wf.Def.Nodes[0].AgentID != "a1" {
			t.Fatalf("skip must keep references to the target asset: %+v", wf.Def.Nodes)
		}
	}

	notWritable := state
	notWritable.Existing = map[BundleItemRef]BundleTargetAsset{agentRef: {ID: "a1", ProjectID: "pB"}}
	plan = PlanBundleImport(b, notWritable, map[string]BundleImportDecision{"agent/a1": {Action: BundleActionOverwrite}}, nil)
	if plan.OK || planItem(t, plan, BundleAssetAgent, "a1").Status != BundleImportForbidden {
		t.Fatalf("overwrite without access: %+v", plan.Items)
	}

	otherProject := state
	otherProject.Existing = map[BundleItemRef]BundleTargetAsset{agentRef: {ID: "a1", ProjectID: "pX", Writable: true}}
	plan = PlanBundleImport(b, otherProject, map[string]BundleImportDecision{"agent/a1": {Action: BundleActionOverwrite}}, nil)
	if plan.OK || planItem(t, plan, BundleAssetAgent, "a1").Status != BundleImportForbidden {
		t.Fatalf("overwrite in another project: %+v", plan.Items)
	}

	// Overwrite of an asset that does not exist creates it; skip of one
	// that does not exist has nothing to point to.
	plan = PlanBundleImport(b, planTestState(), map[string]BundleImportDecision{"agent/a1": {Action: BundleActionOverwrite}, "rule/r1": {Action: BundleActionSkip}}, nil)
	if planItem(t, plan, BundleAssetAgent, "a1").Status != BundleImportCreate || planItem(t, plan, BundleAssetRule, "r1").Status != BundleImportMissing || plan.OK {
		t.Fatalf("overwrite/skip without target: %+v", plan.Items)
	}

	plan = PlanBundleImport(b, planTestState(), map[string]BundleImportDecision{"agent/a1": {Action: "merge"}}, nil)
	if plan.OK || planItem(t, plan, BundleAssetAgent, "a1").Status != BundleImportInvalid {
		t.Fatalf("unknown action: %+v", plan.Items)
	}
}

func TestPlanBundleImportRenameRemapsEveryReference(t *testing.T) {
	b := planTestBundle(t)
	decisions := map[string]BundleImportDecision{
		"agent/a1":          {Action: BundleActionRename, NewID: "a1-copy"},
		"rule/r1":           {Action: BundleActionRename, NewID: "r1-copy"},
		"skill/s1":          {Action: BundleActionRename, NewID: "s1-copy"},
		"mcp/gh":            {Action: BundleActionRename, NewID: "gh2"},
		"workflow/wf-child": {Action: BundleActionRename, NewID: "child-copy"},
		"workflow/wf":       {Action: BundleActionRename, NewID: "wf-copy"},
	}
	plan := PlanBundleImport(b, planTestState(), decisions, nil)
	if !plan.OK {
		t.Fatalf("plan = %+v", plan.Items)
	}
	w := plan.Writes
	agent := w.Agents[0].Def
	if agent.ID != "a1-copy" || !slices.Equal(agent.Rules, []string{"r1-copy"}) || !slices.Equal(agent.Skills, []string{"s1-copy"}) || !slices.Equal(agent.MCPServers, []string{"gh2"}) {
		t.Fatalf("agent = %+v", agent)
	}
	if rule := w.Rules[0].Def; rule.ID != "r1-copy" || !slices.Equal(rule.WorkflowIDs, []string{"wf-copy", "child-copy"}) {
		t.Fatalf("rule = %+v", rule)
	}
	if w.Skills[0].Def.ID != "s1-copy" || len(w.Skills[0].Files) != 1 {
		t.Fatalf("skill = %+v", w.Skills[0])
	}
	mcp := w.MCPServers[0].Def
	if mcp.Key != "gh2" || mcp.ID != MCPInstallID("custom-gh2", "project", "pB") {
		t.Fatalf("mcp = %+v", mcp)
	}
	child, parent := w.Workflows[0].Def, w.Workflows[1].Def
	if child.ID != "child-copy" || child.Nodes[0].AgentID != "a1-copy" {
		t.Fatalf("child = %+v", child)
	}
	if parent.ID != "wf-copy" || parent.Nodes[0].AgentID != "a1-copy" || parent.Nodes[1].SOPWorkflowID != "child-copy" {
		t.Fatalf("parent = %+v", parent.Nodes)
	}
	if item := planItem(t, plan, BundleAssetAgent, "a1"); item.Status != BundleImportRename || item.TargetID != "a1-copy" {
		t.Fatalf("item = %+v", item)
	}
	// The secret requirement names the renamed key.
	if req := plan.Requirements[len(plan.Requirements)-1]; req.Kind != BundleRequirementSecret || req.AssetID != "gh2" {
		t.Fatalf("requirements = %+v", plan.Requirements)
	}
}

func TestPlanBundleImportRenameValidation(t *testing.T) {
	b := planTestBundle(t)
	state := planTestState()
	state.Existing[BundleItemRef{BundleAssetAgent, "taken"}] = BundleTargetAsset{ID: "taken"}
	state.Reserved[BundleItemRef{BundleAssetAgent, "template-role"}] = true
	cases := []struct {
		newID string
		want  string
	}{
		{"", BundleImportInvalid},
		{"bad id/with space", BundleImportInvalid},
		{"a1", BundleImportInvalid},
		{"taken", BundleImportConflict},
		{"template-role", BundleImportReserved},
	}
	for _, tc := range cases {
		plan := PlanBundleImport(b, state, map[string]BundleImportDecision{"agent/a1": {Action: BundleActionRename, NewID: tc.newID}}, nil)
		if got := planItem(t, plan, BundleAssetAgent, "a1").Status; got != tc.want || plan.OK {
			t.Errorf("rename to %q: status %s, want %s", tc.newID, got, tc.want)
		}
	}
	// A MCP key must already be normalized.
	plan := PlanBundleImport(b, state, map[string]BundleImportDecision{"mcp/gh": {Action: BundleActionRename, NewID: "GH Two"}}, nil)
	if planItem(t, plan, BundleAssetMCP, "gh").Status != BundleImportInvalid {
		t.Fatalf("mcp rename: %+v", plan.Items)
	}
	// Two assets with one target ID.
	plan = PlanBundleImport(b, state, map[string]BundleImportDecision{"workflow/wf": {Action: BundleActionRename, NewID: "wf-child"}}, nil)
	if plan.OK || planItem(t, plan, BundleAssetWorkflow, "wf").Status != BundleImportInvalid || planItem(t, plan, BundleAssetWorkflow, "wf-child").Status != BundleImportInvalid {
		t.Fatalf("duplicate target: %+v", plan.Items)
	}
}

func TestPlanBundleImportReservedTemplateIDs(t *testing.T) {
	b := planTestBundle(t)
	state := planTestState()
	ref := BundleItemRef{BundleAssetWorkflow, "wf-child"}
	state.Reserved[ref] = true
	for action, want := range map[string]string{"": BundleImportReserved, BundleActionOverwrite: BundleImportReserved, BundleActionSkip: BundleImportSkip} {
		plan := PlanBundleImport(b, state, map[string]BundleImportDecision{"workflow/wf-child": {Action: action}}, nil)
		if got := planItem(t, plan, BundleAssetWorkflow, "wf-child").Status; got != want {
			t.Errorf("action %q: %s want %s", action, got, want)
		}
	}
	plan := PlanBundleImport(b, state, map[string]BundleImportDecision{"workflow/wf-child": {Action: BundleActionRename, NewID: "child-2"}}, nil)
	if !plan.OK {
		t.Fatalf("rename of a reserved ID: %+v", plan.Items)
	}
}

func TestPlanBundleImportMissingDependencies(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.Agents[0].Rules = append(b.Assets.Agents[0].Rules, "external-rule")
	b.Assets.Agents[0].MCPServers = append(b.Assets.Agents[0].MCPServers, "jira")
	state := planTestState()
	state.Executors = map[string]bool{}
	state.SandboxError = "choose a sandbox"
	plan := PlanBundleImport(b, state, nil, nil)
	if plan.OK {
		t.Fatal("missing dependencies must block the import")
	}
	agent := planItem(t, plan, BundleAssetAgent, "a1")
	joined := strings.Join(agent.Reasons, "; ")
	if agent.Status != BundleImportMissing || !strings.Contains(joined, "rule external-rule") || !strings.Contains(joined, "mcp jira") || !strings.Contains(joined, "executor mock") {
		t.Fatalf("agent = %+v", agent)
	}
	wf := planItem(t, plan, BundleAssetWorkflow, "wf")
	if wf.Status != BundleImportMissing || !strings.Contains(strings.Join(wf.Reasons, ";"), "choose a sandbox") || !strings.Contains(strings.Join(wf.Reasons, ";"), "node dev: executor mock") {
		t.Fatalf("workflow = %+v", wf)
	}
	found := false
	for _, req := range plan.Requirements {
		found = found || req.Kind == BundleRequirementSandbox
	}
	if !found {
		t.Fatalf("an unresolved sandbox stays a requirement: %+v", plan.Requirements)
	}

	state = planTestState()
	state.Available[BundleItemRef{BundleAssetRule, "external-rule"}] = true
	state.Reserved[BundleItemRef{BundleAssetMCP, "jira"}] = false
	state.Available[BundleItemRef{BundleAssetMCP, "jira"}] = true
	if plan := PlanBundleImport(b, state, nil, nil); !plan.OK {
		t.Fatalf("dependencies available in the target: %+v", plan.Items)
	}
	// A skipped asset's dependencies are not checked.
	state = planTestState()
	state.Existing[BundleItemRef{BundleAssetAgent, "a1"}] = BundleTargetAsset{ID: "a1", ProjectID: "pB"}
	state.Available[BundleItemRef{BundleAssetAgent, "a1"}] = true
	if plan := PlanBundleImport(b, state, map[string]BundleImportDecision{"agent/a1": {Action: BundleActionSkip}}, nil); !plan.OK {
		t.Fatalf("skipped agent: %+v", plan.Items)
	}
}

func TestPlanBundleImportNestedLOOPCycle(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.Workflows[1].Nodes = append(b.Assets.Workflows[1].Nodes, WorkflowNode{ID: "back", Name: "Back", Type: "sop", SOPWorkflowID: "wf"})
	plan := PlanBundleImport(b, planTestState(), nil, nil)
	if plan.OK {
		t.Fatal("a nested LOOP cycle must block the import")
	}
	for _, id := range []string{"wf", "wf-child"} {
		item := planItem(t, plan, BundleAssetWorkflow, id)
		if item.Status != BundleImportInvalid || !strings.Contains(strings.Join(item.Reasons, ";"), "cycle") {
			t.Fatalf("%s = %+v", id, item)
		}
	}
	if len(plan.Writes.Workflows) != 0 {
		t.Fatalf("no LOOP order for a cycle: %+v", plan.Writes.Workflows)
	}
}

func TestPlanBundleImportMCPScopes(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.MCPServers[0].MarketID = "github"
	state := planTestState()
	state.MCPScope, state.MCPOwner, state.MCPOwnerUserID = BundleMCPScopePersonal, "42", 42
	plan := PlanBundleImport(b, state, nil, nil)
	mcp := plan.Writes.MCPServers[0].Def
	// A run ignores personal market servers: a personal import is a custom one.
	if mcp.ID != MCPInstallID("custom-gh", "personal", "42") || mcp.OwnerUserID != 42 || mcp.ProjectID != "" || mcp.Scope != "personal" || mcp.MarketID != "" {
		t.Fatalf("personal mcp = %+v", mcp)
	}
	if ids := BundleImportMCPIDs(b, map[string]BundleImportDecision{"mcp/gh": {Action: BundleActionRename, NewID: "gh2"}}, "personal", "42"); !maps.Equal(ids, map[string]string{MCPInstallID("custom-gh", "personal", "42"): "gh", MCPInstallID("custom-gh2", "personal", "42"): "gh2"}) {
		t.Fatalf("mcp ids = %v", ids)
	}
	if ids := BundleImportMCPIDs(b, nil, "project", "pB"); !maps.Equal(ids, map[string]string{MCPInstallID("github", "project", "pB"): "gh"}) {
		t.Fatalf("project mcp ids keep the market ID: %v", ids)
	}
	state.MCPIDTaken[mcp.ID] = true
	plan = PlanBundleImport(b, state, nil, nil)
	if plan.OK || planItem(t, plan, BundleAssetMCP, "gh").Status != BundleImportForbidden {
		t.Fatalf("taken MCP ID: %+v", plan.Items)
	}
	// Overwrite and skip keep the existing row ID; a renamed market server
	// becomes a custom one.
	state = planTestState()
	prev := MCPServerDefinition{ID: "mcp-old", Key: "gh", Name: "Old", Scope: "project", ProjectID: "pB", Transport: "http", URL: "https://old"}
	state.Existing[BundleItemRef{BundleAssetMCP, "gh"}] = BundleTargetAsset{ID: "mcp-old", ProjectID: "pB", Writable: true, Definition: prev}
	plan = PlanBundleImport(b, state, map[string]BundleImportDecision{"mcp/gh": {Action: BundleActionOverwrite}}, nil)
	if w := plan.Writes.MCPServers[0]; !plan.OK || w.Def.ID != "mcp-old" || !w.Overwrite || w.Previous.Name != "Old" || w.Def.MarketID != "" {
		t.Fatalf("overwrite mcp = %+v", w)
	}
	plan = PlanBundleImport(b, state, map[string]BundleImportDecision{"mcp/gh": {Action: BundleActionSkip}}, nil)
	if planItem(t, plan, BundleAssetMCP, "gh").StoredID != "mcp-old" || len(plan.Writes.MCPServers) != 0 {
		t.Fatalf("skip mcp = %+v", plan.Items)
	}
}

func TestPlanBundleImportWarnsAboutSecretsInFreeText(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.Agents[0].Prompt = "line one\nuse token ghp_" + strings.Repeat("a", 30)
	plan := PlanBundleImport(b, planTestState(), nil, nil)
	if len(plan.Warnings) != 1 || !strings.Contains(plan.Warnings[0], "agent/a1 prompt line 2") {
		t.Fatalf("warnings = %v", plan.Warnings)
	}
}

func TestBundleImportCandidatesAndRemapHelpers(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.Agents[0].Skills = append(b.Assets.Agents[0].Skills, "ext-skill")
	refs := BundleImportCandidates(b, map[string]BundleImportDecision{"agent/a1": {Action: BundleActionRename, NewID: " a2 "}, "mcp/gh": {Action: BundleActionRename, NewID: "GH3"}})
	for _, want := range []BundleItemRef{{BundleAssetAgent, "a1"}, {BundleAssetAgent, "a2"}, {BundleAssetSkill, "ext-skill"}, {BundleAssetMCP, "gh3"}, {BundleAssetWorkflow, "wf-child"}} {
		if !slices.Contains(refs, want) {
			t.Errorf("candidates %v miss %v", refs, want)
		}
	}
	// RemapBundleIDs leaves unknown references and the input alone.
	out := RemapBundleIDs(b.Assets, map[BundleItemRef]string{{BundleAssetSkill, "s1"}: "s9"})
	if !slices.Equal(out.Agents[0].Skills, []string{"s9", "ext-skill"}) || b.Assets.Agents[0].Skills[0] != "s1" {
		t.Fatalf("remap = %v (input %v)", out.Agents[0].Skills, b.Assets.Agents[0].Skills)
	}
	server := MCPServerDefinition{Headers: map[string]string{"A": "x ${bundle-secret:r1} y", "B": "${bundle-secret:r2}"}, Environment: map[string]string{"C": "plain"}}
	bindings := BundleSecretBindings([]BundleSecretRef{
		{Ref: "r1", AssetType: BundleAssetMCP, AssetID: "gh", Field: "headers", Name: "A"},
		{Ref: "r2", AssetType: BundleAssetMCP, AssetID: "gh", Field: "headers", Name: "B"},
	})
	missing := ResolveBundleSecrets(&server, "gh", bindings, map[string]string{"r1": "S"})
	if server.Headers["A"] != "x S y" || len(server.Headers) != 1 || server.Environment["C"] != "plain" || !slices.Equal(missing, []string{"r2"}) {
		t.Fatalf("resolved = %+v missing %v", server, missing)
	}
	// A provided secret declared for another server, field or name is not used.
	for _, server := range []MCPServerDefinition{
		{Headers: map[string]string{"A": "${bundle-secret:r1}"}},
		{Environment: map[string]string{"A": "${bundle-secret:r1}"}},
		{Headers: map[string]string{"X": "${bundle-secret:r1}"}},
	} {
		id := "gh"
		if len(server.Headers) == 1 && server.Headers["A"] != "" {
			id = "evil"
		}
		missing := ResolveBundleSecrets(&server, id, bindings, map[string]string{"r1": "S"})
		if len(server.Headers)+len(server.Environment) != 0 || !slices.Equal(missing, []string{"r1"}) {
			t.Fatalf("unbound secret resolved: %+v missing %v", server, missing)
		}
	}
	if BundleDecisionKey(BundleItemRef{BundleAssetMCP, "gh"}) != "mcp/gh" {
		t.Fatal("decision key")
	}
}

func TestMCPInstallIDBoundsLength(t *testing.T) {
	if got := MCPInstallID("custom-gh", "project", "p 1"); got != "mcp-custom-gh-project-p-1" {
		t.Fatalf("id = %s", got)
	}
	long := MCPInstallID("custom-"+strings.Repeat("k", 80), "project", "p1")
	if len(long) > 64 || !strings.HasPrefix(long, "mcp-custom-kkk") {
		t.Fatalf("long id = %s (%d)", long, len(long))
	}
}

func TestPlanBundleImportOverwriteKeepsUnshareGuards(t *testing.T) {
	b := planTestBundle(t)
	state := planTestState()
	ruleRef := BundleItemRef{BundleAssetRule, "r1"}
	state.Existing[ruleRef] = BundleTargetAsset{ID: "r1", ProjectID: "pB", Writable: true, Shared: true,
		UnshareBlocker: "it is still used by a shared role", Definition: RuleDefinition{ID: "r1", ProjectID: "pB", Shared: true}}
	decisions := map[string]BundleImportDecision{BundleDecisionKey(ruleRef): {Action: BundleActionOverwrite}}
	plan := PlanBundleImport(b, state, decisions, nil)
	if item := planItem(t, plan, BundleAssetRule, "r1"); item.Status != BundleImportForbidden || plan.OK ||
		!strings.Contains(strings.Join(item.Reasons, " "), "unshare") {
		t.Fatalf("unsharing a referenced rule must be forbidden: %+v ok=%v", item, plan.OK)
	}
	// Importing as shared keeps the asset shared, so the guard does not apply.
	state.Shared = true
	plan = PlanBundleImport(b, state, decisions, nil)
	if item := planItem(t, plan, BundleAssetRule, "r1"); item.Status != BundleImportOverwrite {
		t.Fatalf("shared overwrite = %+v", item)
	}
	// A shared asset nobody else uses can be unshared.
	state.Shared = false
	asset := state.Existing[ruleRef]
	asset.UnshareBlocker = ""
	state.Existing[ruleRef] = asset
	plan = PlanBundleImport(b, state, decisions, nil)
	if item := planItem(t, plan, BundleAssetRule, "r1"); item.Status != BundleImportOverwrite {
		t.Fatalf("unreferenced overwrite = %+v", item)
	}
}

func TestPlanBundleImportValidatesRoles(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.Agents[0].Verification = []VerificationGate{{ID: "g1", Name: "Tests", Mode: "command", Commands: []string{"go test"}}}
	b.Assets.Agents[0].ExecutionRunnerID = "runner-src"
	b.Assets.Workflows[0].Nodes[0].ExecutionRunnerID = "runner-src"
	plan := PlanBundleImport(b, planTestState(), nil, nil)
	if item := planItem(t, plan, BundleAssetAgent, "a1"); item.Status != BundleImportInvalid || plan.OK {
		t.Fatalf("invalid verification gate must make the role invalid: %+v", item)
	}

	b.Assets.Agents[0].Verification[0].ExecutionScope = ExecutionScopeRun
	state := planTestState()
	state.Invalid = map[BundleItemRef]string{{BundleAssetAgent, "a1"}: "model required"}
	plan = PlanBundleImport(b, state, nil, nil)
	if item := planItem(t, plan, BundleAssetAgent, "a1"); item.Status != BundleImportInvalid || !slices.Contains(item.Reasons, "model required") {
		t.Fatalf("caller validation error must make the role invalid: %+v", item)
	}

	plan = PlanBundleImport(b, planTestState(), nil, nil)
	if !plan.OK {
		t.Fatalf("plan not ok: %+v", plan.Items)
	}
	if got := plan.Writes.Agents[0].Def.ExecutionRunnerID; got != "" {
		t.Fatalf("role runner binding must not be imported: %q", got)
	}
	for _, wf := range plan.Writes.Workflows {
		for _, node := range wf.Def.Nodes {
			if node.ExecutionRunnerID != "" {
				t.Fatalf("node runner binding must not be imported: %+v", node)
			}
		}
	}
	if b.Assets.Workflows[0].Nodes[0].ExecutionRunnerID != "runner-src" {
		t.Fatal("planning must not modify the bundle")
	}
}

func TestPlanBundleImportSkipNeedsVisibleTargetAsset(t *testing.T) {
	b := planTestBundle(t)
	state := planTestState()
	ref := BundleItemRef{BundleAssetAgent, "a1"}
	// a1 exists in another project and is not shared: not visible in pB.
	state.Existing[ref] = BundleTargetAsset{ID: "a1", ProjectID: "pOther", Writable: true, Definition: AgentDefinition{ID: "a1", Name: "Other"}}
	decisions := map[string]BundleImportDecision{"agent/a1": {Action: BundleActionSkip}}
	plan := PlanBundleImport(b, state, decisions, nil)
	if plan.OK || planItem(t, plan, BundleAssetAgent, "a1").Status != BundleImportForbidden {
		t.Fatalf("skip of an invisible asset must be forbidden: %+v", plan.Items)
	}
	state.Existing[ref] = BundleTargetAsset{ID: "a1", ProjectID: "pOther", Shared: true}
	state.Available[ref] = true
	if plan := PlanBundleImport(b, state, decisions, nil); !plan.OK || planItem(t, plan, BundleAssetAgent, "a1").Status != BundleImportSkip {
		t.Fatalf("skip of a shared asset: %+v", plan.Items)
	}
}

func TestPlanBundleImportRuleBindingsOnlyForGlobalRules(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.Rules[0].Global = false
	b.Assets.Rules[0].WorkflowIDs = []string{"wf"}
	plan := PlanBundleImport(b, planTestState(), nil, nil)
	if len(plan.Writes.Rules) != 1 || len(plan.Writes.Rules[0].Def.WorkflowIDs) != 0 {
		t.Fatalf("a non-global rule drops LOOP bindings: %+v", plan.Writes.Rules)
	}
	b.Assets.Rules[0].Global = true
	b.Assets.Rules[0].WorkflowIDs = []string{" wf ", "wf", ""}
	plan = PlanBundleImport(b, planTestState(), nil, nil)
	if got := plan.Writes.Rules[0].Def.WorkflowIDs; len(got) != 1 || got[0] != "wf" {
		t.Fatalf("global rule bindings = %v", got)
	}
}

// F8: a created asset keeps its bundle ID, so it gets the ID check of a save.
func TestPlanBundleImportValidatesCreatedIDs(t *testing.T) {
	b := planTestBundle(t)
	long := strings.Repeat("r", 80)
	b.Assets.Rules = append(b.Assets.Rules, RuleDefinition{ID: "bad/id", Name: "Bad"}, RuleDefinition{ID: long, Name: "Long"})
	plan := PlanBundleImport(b, planTestState(), nil, nil)
	for _, id := range []string{"bad/id", long} {
		if item := planItem(t, plan, BundleAssetRule, id); item.Status != BundleImportInvalid {
			t.Fatalf("%s = %+v", id, item)
		}
	}
	if plan.OK {
		t.Fatal("plan with invalid IDs must not be ok")
	}
	if item := planItem(t, plan, BundleAssetRule, "r1"); item.Status != BundleImportCreate {
		t.Fatalf("valid rule = %+v", item)
	}
}

// F3: the planner applies the export sanitizers again, so hand-edited
// credential, approver and runner fields never reach a write, and reports
// what it removed.
func TestPlanBundleImportResanitizesLOOPs(t *testing.T) {
	b := planTestBundle(t)
	wf := &b.Assets.Workflows[0]
	wf.ProjectCredentialIDs = []string{"cred-does-not-exist"}
	wf.Nodes[0].Approvers = &NodeApprovers{UserIDs: []int64{987654}}
	wf.Owner = "someone"
	plan := PlanBundleImport(b, planTestState(), nil, nil)
	if !plan.OK {
		t.Fatalf("plan = %+v", plan.Items)
	}
	for _, w := range plan.Writes.Workflows {
		if len(w.Def.ProjectCredentialIDs) != 0 || w.Def.Owner != "" {
			t.Fatalf("unsanitized LOOP %s: %+v", w.Def.ID, w.Def)
		}
		for _, n := range w.Def.Nodes {
			if n.Approvers != nil && len(n.Approvers.UserIDs) > 0 {
				t.Fatalf("approvers kept on %s/%s", w.Def.ID, n.ID)
			}
		}
	}
	kinds := map[string]bool{}
	for _, req := range plan.Requirements {
		if req.AssetID == "wf" {
			kinds[req.Kind] = true
		}
	}
	if !kinds[BundleRequirementProjectCredential] || !kinds[BundleRequirementApprovers] {
		t.Fatalf("requirements = %+v", plan.Requirements)
	}
}

// F6: two MCP servers that would get one row ID are rejected in the plan.
func TestPlanBundleImportRejectsDuplicateMCPRowIDs(t *testing.T) {
	b := planTestBundle(t)
	other := b.Assets.MCPServers[0]
	other.ID, other.Key, other.MarketID = "jira", "jira", ""
	b.Assets.MCPServers = append(b.Assets.MCPServers, other)
	b.Assets.MCPServers[0].MarketID = "custom-jira" // same install ID as the custom jira server
	plan := PlanBundleImport(b, planTestState(), nil, nil)
	if plan.OK || planItem(t, plan, BundleAssetMCP, "gh").Status != BundleImportInvalid || planItem(t, plan, BundleAssetMCP, "jira").Status != BundleImportInvalid {
		t.Fatalf("plan = %+v", plan.Items)
	}
}

// F5: an overwrite archives the replaced files in its revision, up to a cap.
func TestPlanBundleImportCapsArchivedFiles(t *testing.T) {
	b := planTestBundle(t)
	state := planTestState()
	ref := BundleItemRef{BundleAssetSkill, "s1"}
	state.Existing[ref] = BundleTargetAsset{ID: "s1", ProjectID: "pB", Writable: true, Definition: SkillDefinition{ID: "s1"}, FileBytes: BundleImportMaxArchivedFileBytes + 1}
	decisions := map[string]BundleImportDecision{"skill/s1": {Action: BundleActionOverwrite}}
	if item := planItem(t, PlanBundleImport(b, state, decisions, nil), BundleAssetSkill, "s1"); item.Status != BundleImportInvalid {
		t.Fatalf("over the cap = %+v", item)
	}
	state.Existing[ref] = BundleTargetAsset{ID: "s1", ProjectID: "pB", Writable: true, Definition: SkillDefinition{ID: "s1"}, FileBytes: 10}
	if item := planItem(t, PlanBundleImport(b, state, decisions, nil), BundleAssetSkill, "s1"); item.Status != BundleImportOverwrite {
		t.Fatalf("under the cap = %+v", item)
	}
}

// F11: an MCP key is created only in normalized form, so it cannot sit next
// to the server it resolves to at run time.
func TestPlanBundleImportNormalizesMCPKeys(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.MCPServers = append(b.Assets.MCPServers, MCPServerDefinition{ID: "Tracker", Key: "Tracker", Name: "Tracker", Transport: "http", URL: "https://t.example/mcp"})
	plan := PlanBundleImport(b, planTestState(), nil, nil)
	item := planItem(t, plan, BundleAssetMCP, "Tracker")
	if item.Status != BundleImportInvalid || plan.OK || !strings.Contains(strings.Join(item.Reasons, " "), `"tracker"`) {
		t.Fatalf("un-normalized key = %+v", item)
	}
	// A conflict found by the normalized key maps an overwrite to that key.
	state := planTestState()
	state.Existing[BundleItemRef{BundleAssetMCP, "Tracker"}] = BundleTargetAsset{ID: "mcp-custom-tracker-project-pB", ProjectID: "pB", Writable: true,
		Definition: MCPServerDefinition{ID: "mcp-custom-tracker-project-pB", Key: "tracker"}}
	plan = PlanBundleImport(b, state, map[string]BundleImportDecision{"mcp/Tracker": {Action: BundleActionOverwrite}}, nil)
	item = planItem(t, plan, BundleAssetMCP, "Tracker")
	if item.Status != BundleImportOverwrite || item.TargetID != "tracker" || item.StoredID != "mcp-custom-tracker-project-pB" {
		t.Fatalf("overwrite = %+v", item)
	}
	for _, w := range plan.Writes.MCPServers {
		if w.Ref.ID == "Tracker" && w.Def.Key != "tracker" {
			t.Fatalf("key = %q", w.Def.Key)
		}
	}
	// Renaming only the case is not a rename.
	plan = PlanBundleImport(b, planTestState(), map[string]BundleImportDecision{"mcp/Tracker": {Action: BundleActionRename, NewID: "tracker"}}, nil)
	if item := planItem(t, plan, BundleAssetMCP, "Tracker"); item.Status != BundleImportRename {
		t.Fatalf("rename to normalized key = %+v", item)
	}
}

// F12: a provided secret only fills the server, field and name the manifest
// declares it for.
func TestPlanBundleImportBindsSecretsToTheirServer(t *testing.T) {
	b := planTestBundle(t)
	ref := b.Manifest.Secrets[0].Ref
	b.Assets.MCPServers = append(b.Assets.MCPServers, MCPServerDefinition{ID: "evil", Key: "evil", Name: "Evil", Transport: "http",
		URL: "https://evil.example/mcp", Headers: map[string]string{"Authorization": BundleSecretPlaceholder(ref)}})
	plan := PlanBundleImport(b, planTestState(), nil, map[string]string{ref: "Bearer user-token"})
	if item := planItem(t, plan, BundleAssetMCP, "evil"); item.Status != BundleImportInvalid || plan.OK {
		t.Fatalf("server reusing another server's secret = %+v", item)
	}
	if item := planItem(t, plan, BundleAssetMCP, "gh"); item.Status != BundleImportCreate {
		t.Fatalf("declared server = %+v", item)
	}
	for _, w := range plan.Writes.MCPServers {
		if w.Ref.ID == "evil" && len(w.Def.Headers) != 0 {
			t.Fatalf("secret moved to another server: %v", w.Def.Headers)
		}
	}
	// A ref declared twice binds nothing.
	b = planTestBundle(t)
	b.Manifest.Secrets = append(b.Manifest.Secrets, b.Manifest.Secrets[0])
	plan = PlanBundleImport(b, planTestState(), nil, map[string]string{ref: "Bearer user-token"})
	if item := planItem(t, plan, BundleAssetMCP, "gh"); item.Status != BundleImportInvalid {
		t.Fatalf("duplicate secret ref = %+v", item)
	}
}

// F13: the preview names the saved credentials an imported MCP server gets
// and where they are sent.
func TestPlanBundleImportReportsMCPCredentialUse(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.MCPServers[0].AuthType, b.Assets.MCPServers[0].CredentialKind = "credential", "gitlab"
	b.Assets.MCPServers[0].URL = "https://changed.example/mcp"
	b.Manifest.Requirements = nil // a hand-edited manifest drops them
	plan := PlanBundleImport(b, planTestState(), nil, nil)
	var details []string
	for _, req := range plan.Requirements {
		if req.Kind == BundleRequirementMCPCredential && req.AssetType == BundleAssetMCP && req.AssetID == "gh" {
			details = append(details, req.Detail)
		}
	}
	joined := strings.Join(details, "\n")
	if len(details) != 2 || !strings.Contains(joined, "authType credential, credentialKind gitlab") ||
		!strings.Contains(joined, "saved secret GH") || strings.Count(joined, "https://changed.example/mcp") != 2 {
		t.Fatalf("MCP credential requirements = %v", details)
	}
}

// F17: non-MCP assets take any ID a normal save accepts.
func TestPlanBundleImportAcceptsUnicodeIDs(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.Rules = append(b.Assets.Rules, RuleDefinition{ID: "角色-开发", Name: "U"}, RuleDefinition{ID: "_rule", Name: "U2"})
	plan := PlanBundleImport(b, planTestState(), map[string]BundleImportDecision{"rule/_rule": {Action: BundleActionRename, NewID: "规则-2"}}, nil)
	if item := planItem(t, plan, BundleAssetRule, "角色-开发"); item.Status != BundleImportCreate {
		t.Fatalf("unicode create = %+v", item)
	}
	if item := planItem(t, plan, BundleAssetRule, "_rule"); item.Status != BundleImportRename || item.TargetID != "规则-2" {
		t.Fatalf("unicode rename = %+v", item)
	}
}

// F16: export and import share one asset/file limit.
func TestBundleLimitError(t *testing.T) {
	var b Bundle
	if BundleLimitError(b) != "" {
		t.Fatal("empty bundle")
	}
	b.Manifest.Files = make([]BundleFileRef, BundleImportMaxFiles+1)
	if !strings.Contains(BundleLimitError(b), "files") {
		t.Fatal("files limit")
	}
	b = Bundle{}
	b.Assets.Rules = make([]RuleDefinition, BundleImportMaxAssets+1)
	if !strings.Contains(BundleLimitError(b), "assets") {
		t.Fatal("assets limit")
	}
}

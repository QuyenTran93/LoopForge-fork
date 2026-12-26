package repo

import (
	"bytes"
	"errors"
	"testing"

	"agentflow/internal/domain"
)

// importTestBundle exports-like bundle: LOOP wf (published) -> agent a1 and
// nested LOOP wf-child; a1 binds rule r1, skill s1 (binary file) and MCP gh.
func importTestBundle(t *testing.T, mutate func(*domain.BundleSources)) domain.Bundle {
	t.Helper()
	src := domain.BundleSources{
		Roots: []domain.BundleItemRef{{Type: domain.BundleAssetWorkflow, ID: "wf"}},
		Workflows: []domain.WorkflowDefinition{
			{ID: "wf", Name: "Main v2", Status: "published", Nodes: []domain.WorkflowNode{
				{ID: "dev", Name: "Dev", Type: "agent", AgentID: "a1", MaxAttempts: 1},
				{ID: "sub", Name: "Sub", Type: "sop", SOPWorkflowID: "wf-child", MaxAttempts: 1},
			}, Edges: []domain.WorkflowEdge{{ID: "e1", Source: "dev", Target: "sub", When: "success"}}},
			{ID: "wf-child", Name: "Child", Nodes: []domain.WorkflowNode{{ID: "dev", Name: "Dev", Type: "agent", AgentID: "a1", MaxAttempts: 1}}},
		},
		Agents:     []domain.AgentDefinition{{ID: "a1", Name: "Dev v2", ExecutorID: "mock", Prompt: "new prompt", Rules: []string{"r1"}, Skills: []string{"s1"}, MCPServers: []string{"gh"}}},
		Rules:      []domain.RuleDefinition{{ID: "r1", Name: "Rule v2", Content: "new rule"}},
		Skills:     []domain.SkillDefinition{{ID: "s1", Name: "Skill v2", FileRefs: []domain.SkillFileRef{{Path: "bin/tool", Size: 3}}}},
		MCPServers: []domain.MCPServerDefinition{{ID: "gh", Key: "gh", Name: "GH v2", Scope: "project", Transport: "http", URL: "https://new.example/mcp", Headers: map[string]string{"Authorization": "Bearer " + "newliteral"}}},
		Files: map[domain.BundleItemRef]map[string][]byte{
			{Type: domain.BundleAssetSkill, ID: "s1"}: {"bin/tool": {0, 7, 255}},
		},
	}
	if mutate != nil {
		mutate(&src)
	}
	b, err := domain.BuildBundle(src, domain.BuildBundleOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func importTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.PutProject(domain.Project{ID: "pB", Name: "B"}); err != nil {
		t.Fatal(err)
	}
	return s
}

func planImport(t *testing.T, s *Store, b domain.Bundle, decisions map[string]domain.BundleImportDecision, secrets map[string]string) domain.BundleImportPlan {
	t.Helper()
	opts := BundleTargetOptions{ProjectID: "pB", MCPScope: domain.BundleMCPScopeProject}
	opts.MCPIDs = domain.BundleImportMCPIDs(b, decisions, opts.MCPScope, "pB")
	state := mustBundleTargetState(t, s, domain.BundleImportCandidates(b, decisions), opts)
	for ref, asset := range state.Existing {
		asset.Writable = true
		state.Existing[ref] = asset
	}
	state.SandboxProfileID = TestNativeSandboxID
	return domain.PlanBundleImport(b, state, decisions, secrets)
}

func importTableCounts(t *testing.T, s *Store) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	for _, table := range []string{"agents", "rules", "skills", "skill_files", "mcp_servers", "mcp_files", "workflows", "definition_revisions"} {
		var n int64
		if err := s.DB.Table(table).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		out[table] = n
	}
	return out
}

func TestImportBundleCreatesAssetsWithFilesAndSecrets(t *testing.T) {
	s := importTestStore(t)
	b := importTestBundle(t, nil)
	plan := planImport(t, s, b, nil, map[string]string{b.Manifest.Secrets[0].Ref: "Bearer fresh"})
	if !plan.OK {
		t.Fatalf("plan = %+v", plan.Items)
	}
	result, err := s.ImportBundle(plan.Writes)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Created) != 6 || len(result.Overwritten) != 0 {
		t.Fatalf("result = %+v", result)
	}
	wf, ok := s.Workflow("wf")
	if !ok || wf.Status != "published" || wf.PublishedRevision != wf.Revision || wf.ProjectID != "pB" || wf.SandboxProfileID != TestNativeSandboxID {
		t.Fatalf("workflow = %+v", wf)
	}
	if child, _ := s.Workflow("wf-child"); child.Status != "draft" {
		t.Fatalf("draft LOOP keeps its status: %q", child.Status)
	}
	files, err := s.SkillFileContents("s1")
	if err != nil || !bytes.Equal(files["bin/tool"], []byte{0, 7, 255}) {
		t.Fatalf("skill files = %v %v", files, err)
	}
	if skill, _ := s.Skill("s1"); len(skill.FileRefs) != 1 || skill.ProjectID != "pB" {
		t.Fatalf("skill = %+v", skill)
	}
	mcpID := domain.MCPInstallID("custom-gh", "project", "pB")
	mcp, ok := s.MCPServer(mcpID)
	if !ok || mcp.Headers["Authorization"] != "Bearer fresh" || mcp.ProjectID != "pB" || mcp.Key != "gh" {
		t.Fatalf("mcp = %+v", mcp)
	}
	if result.Created[0].StoredID != mcpID {
		t.Fatalf("created = %+v", result.Created)
	}
}

func TestImportBundleOverwriteSnapshotsEveryKind(t *testing.T) {
	s := importTestStore(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	mcpID := domain.MCPInstallID("custom-gh", "project", "pB")
	must(s.PutRule(domain.RuleDefinition{ID: "r1", Name: "Rule v1", ProjectID: "pB", Content: "old rule"}))
	must(s.PutSkill(domain.SkillDefinition{ID: "s1", Name: "Skill v1", ProjectID: "pB"}))
	must(s.PutSkillFiles("s1", []SkillFileInput{{Path: "old.txt", Content: []byte("old")}}))
	must(s.PutMCPServer(domain.MCPServerDefinition{ID: mcpID, Key: "gh", Name: "GH v1", Scope: "project", ProjectID: "pB", Transport: "stdio", Command: "run.sh"}))
	must(s.PutMCPFiles(mcpID, []SkillFileInput{{Path: "run.sh", Content: []byte("echo")}}))
	must(s.PutAgent(domain.AgentDefinition{ID: "a1", Name: "Dev v1", ProjectID: "pB", Prompt: "old prompt"}))
	must(s.PutWorkflow(domain.WorkflowDefinition{ID: "wf", Name: "Main v1", ProjectID: "pB", SandboxProfileID: TestNativeSandboxID, Nodes: []domain.WorkflowNode{{ID: "dev", Name: "Dev", Type: "agent", AgentID: "a1", MaxAttempts: 1}}}))
	if _, err := s.PublishWorkflow("wf"); err != nil {
		t.Fatal(err)
	}
	// A second save so the stored revision is not 1.
	wf, _ := s.Workflow("wf")
	wf.Description = "edited"
	must(s.PutWorkflow(wf))
	before := map[string]int{}
	for kind, id := range map[string]string{"rule": "r1", "skill": "s1", "mcp": mcpID, "agent": "a1", "workflow": "wf"} {
		before[kind] = len(s.Revisions(kind, id))
	}
	decisions := map[string]domain.BundleImportDecision{}
	for _, key := range []string{"workflow/wf", "agent/a1", "rule/r1", "skill/s1", "mcp/gh"} {
		decisions[key] = domain.BundleImportDecision{Action: domain.BundleActionOverwrite}
	}
	plan := planImport(t, s, importTestBundle(t, nil), decisions, nil)
	if !plan.OK {
		t.Fatalf("plan = %+v", plan.Items)
	}
	result, err := s.ImportBundle(plan.Writes)
	if err != nil {
		t.Fatalf("overwrite must not hit a revision conflict: %v", err)
	}
	if len(result.Overwritten) != 5 || len(result.Created) != 1 {
		t.Fatalf("result = %+v", result)
	}
	ids := map[string]string{"rule": "r1", "skill": "s1", "mcp": mcpID, "agent": "a1", "workflow": "wf"}
	for _, item := range result.Overwritten {
		// F18: the ID of the revision the overwrite archived.
		if revs := s.Revisions(item.Type, ids[item.Type]); item.RevisionID == "" || len(revs) == 0 || item.RevisionID != revs[0].ID {
			t.Errorf("%s/%s revision id = %q", item.Type, item.ID, item.RevisionID)
		}
	}
	oldNames := map[string]string{"rule": "Rule v1", "skill": "Skill v1", "mcp": "GH v1", "agent": "Dev v1", "workflow": "Main v1"}
	for kind, id := range map[string]string{"rule": "r1", "skill": "s1", "mcp": mcpID, "agent": "a1", "workflow": "wf"} {
		revs := s.Revisions(kind, id)
		if len(revs) != before[kind]+1 || revs[0].Name != oldNames[kind] {
			t.Errorf("%s revisions = %d (before %d), latest %q", kind, len(revs), before[kind], revs[0].Name)
		}
	}
	if r, _ := s.Rule("r1"); r.Content != "new rule" {
		t.Fatalf("rule = %+v", r)
	}
	if files, _ := s.SkillFileContents("s1"); len(files) != 1 || !bytes.Equal(files["bin/tool"], []byte{0, 7, 255}) {
		t.Fatalf("skill files replaced: %v", files)
	}
	if n, _ := s.MCPFileCount(mcpID); n != 0 {
		t.Fatalf("an MCP without files in the bundle drops the old files, got %d", n)
	}
	if mcp, _ := s.MCPServer(mcpID); mcp.Name != "GH v2" || mcp.Transport != "http" || len(mcp.Headers) != 0 {
		t.Fatalf("mcp = %+v", mcp)
	}
	if got, _ := s.Workflow("wf"); got.Name != "Main v2" || got.Status != "published" || got.Version != 2 || got.PublishedRevision != got.Revision {
		t.Fatalf("workflow = %+v", got)
	}
}

func TestImportBundleRollsBackWhenTheLastAssetFails(t *testing.T) {
	s := importTestStore(t)
	// The parent LOOP (written last) is published with an edge to a missing node.
	b := importTestBundle(t, func(src *domain.BundleSources) {
		src.Workflows[0].Edges = append(src.Workflows[0].Edges, domain.WorkflowEdge{ID: "bad", Source: "sub", Target: "ghost", When: "success"})
	})
	plan := planImport(t, s, b, nil, nil)
	if !plan.OK || plan.Writes.Workflows[len(plan.Writes.Workflows)-1].Def.ID != "wf" {
		t.Fatalf("plan = %+v", plan.Items)
	}
	before := importTableCounts(t, s)
	_, err := s.ImportBundle(plan.Writes)
	var be *domain.BundleError
	if !errors.As(err, &be) || be.Code != domain.BundleErrImportInvalid || be.Items[0].ID != "wf" {
		t.Fatalf("err = %v", err)
	}
	after := importTableCounts(t, s)
	for table, n := range before {
		if after[table] != n {
			t.Errorf("%s rows %d -> %d after a failed import", table, n, after[table])
		}
	}
}

func TestImportBundleRejectsTargetChangedAfterPlan(t *testing.T) {
	s := importTestStore(t)
	plan := planImport(t, s, importTestBundle(t, nil), nil, nil)
	if err := s.PutRule(domain.RuleDefinition{ID: "r1", Name: "Racing", ProjectID: "pB"}); err != nil {
		t.Fatal(err)
	}
	_, err := s.ImportBundle(plan.Writes)
	var be *domain.BundleError
	if !errors.As(err, &be) || be.Code != domain.BundleErrConflict {
		t.Fatalf("err = %v", err)
	}
	if _, ok := s.MCPServer(domain.MCPInstallID("custom-gh", "project", "pB")); ok {
		t.Fatal("MCP written before the conflict must be rolled back")
	}
	if err := bundleImportError(domain.BundleItemRef{Type: "mcp", ID: "gh"}, ErrMCPServerChanged); !errors.As(err, &be) || be.Code != domain.BundleErrConflict {
		t.Fatalf("MCP race = %v", err)
	}
}

func TestImportBundleSharedLOOPNeedsSharedSandbox(t *testing.T) {
	s := importTestStore(t)
	b := importTestBundle(t, nil)
	opts := BundleTargetOptions{ProjectID: "pB", Shared: true, MCPScope: domain.BundleMCPScopeProject}
	state := mustBundleTargetState(t, s, domain.BundleImportCandidates(b, nil), opts)
	state.SandboxProfileID = "skillhub-native" // a private sandbox
	plan := domain.PlanBundleImport(b, state, nil, nil)
	if !plan.OK || !plan.Writes.Agents[0].Def.Shared {
		t.Fatalf("plan = %+v", plan.Items)
	}
	_, err := s.ImportBundle(plan.Writes)
	var be *domain.BundleError
	if !errors.As(err, &be) || be.Code != domain.BundleErrImportInvalid {
		t.Fatalf("a shared LOOP on a private sandbox must fail validation: %v", err)
	}
	if _, ok := s.Agent("a1"); ok {
		t.Fatal("rolled back")
	}
}

func TestBundleTargetStateReadsTarget(t *testing.T) {
	s := importTestStore(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.PutProject(domain.Project{ID: "pX", Name: "X"}))
	must(s.PutAgent(domain.AgentDefinition{ID: "a1", Name: "Other", ProjectID: "pX"}))
	must(s.PutRule(domain.RuleDefinition{ID: "shared-rule", Name: "S", ProjectID: "pX", Shared: true}))
	must(s.PutSkill(domain.SkillDefinition{ID: "s1", Name: "S", ProjectID: "pB"}))
	must(s.PutMCPServer(domain.MCPServerDefinition{ID: "mcp-gh-b", Key: "gh", Name: "GH", Scope: "project", ProjectID: "pB", Transport: "http", URL: "https://b"}))
	must(s.PutMCPServer(domain.MCPServerDefinition{ID: "mcp-jira-me", Key: "jira", Name: "Jira", Scope: "personal", OwnerUserID: 7, Transport: "http", URL: "https://j"}))
	must(s.PutMCPServer(domain.MCPServerDefinition{ID: "mcp-tracker-b", Key: "tracker", Name: "T", Scope: "project", ProjectID: "pB", Transport: "http", URL: "https://t"}))
	must(s.PutMCPServer(domain.MCPServerDefinition{ID: "taken-id", Key: "other", Name: "O", Scope: "project", ProjectID: "pX", Transport: "http", URL: "https://o"}))
	must(s.PutWorkflow(domain.WorkflowDefinition{ID: "wf-b", Name: "B", ProjectID: "pB", SandboxProfileID: TestNativeSandboxID}))
	must(s.PutGenericTemplate(GenericTemplate{
		Workflow: domain.WorkflowDefinition{ID: "tpl-loop", Name: "T", SandboxProfileID: TestNativeSandboxID},
		Agents:   []domain.AgentDefinition{{ID: "tpl-role", Name: "R"}},
		Rules:    []domain.RuleDefinition{{ID: "tpl-rule", Name: "R"}},
		Skills:   []domain.SkillDefinition{{ID: "tpl-skill", Name: "S"}},
	}))
	refs := []domain.BundleItemRef{
		{Type: "agent", ID: "a1"}, {Type: "agent", ID: "tpl-role"}, {Type: "rule", ID: "shared-rule"}, {Type: "rule", ID: "tpl-rule"},
		{Type: "skill", ID: "s1"}, {Type: "skill", ID: "tpl-skill"}, {Type: "workflow", ID: "wf-b"}, {Type: "workflow", ID: "tpl-loop"},
		{Type: "mcp", ID: "gh"}, {Type: "mcp", ID: "jira"},
	}
	state := mustBundleTargetState(t, s, refs, BundleTargetOptions{ProjectID: "pB", MCPScope: domain.BundleMCPScopeProject, UserID: 7, MCPIDs: map[string]string{"taken-id": "x", "mcp-gh-b": "gh", "free-id": "y", "mcp-tracker-b": "jira"}})
	if a := state.Existing[domain.BundleItemRef{Type: "agent", ID: "a1"}]; a.ProjectID != "pX" || state.Available[domain.BundleItemRef{Type: "agent", ID: "a1"}] {
		t.Fatalf("agent of another project collides but is not available: %+v", a)
	}
	for _, ref := range []domain.BundleItemRef{{Type: "agent", ID: "tpl-role"}, {Type: "rule", ID: "tpl-rule"}, {Type: "skill", ID: "tpl-skill"}, {Type: "workflow", ID: "tpl-loop"}} {
		if !state.Reserved[ref] {
			t.Errorf("%v should be reserved", ref)
		}
	}
	for _, ref := range []domain.BundleItemRef{{Type: "rule", ID: "shared-rule"}, {Type: "skill", ID: "s1"}, {Type: "workflow", ID: "wf-b"}, {Type: "workflow", ID: "tpl-loop"}, {Type: "mcp", ID: "gh"}, {Type: "mcp", ID: "jira"}} {
		if !state.Available[ref] {
			t.Errorf("%v should be available", ref)
		}
	}
	if gh := state.Existing[domain.BundleItemRef{Type: "mcp", ID: "gh"}]; gh.ID != "mcp-gh-b" {
		t.Fatalf("mcp gh = %+v", gh)
	}
	if _, ok := state.Existing[domain.BundleItemRef{Type: "mcp", ID: "jira"}]; ok {
		t.Fatal("a personal MCP is outside the project scope")
	}
	// An in-scope row ID stored for another key is taken too (F6).
	if !state.MCPIDTaken["mcp-tracker-b"] {
		t.Fatal("in-scope row ID with another key should be taken")
	}
	if !state.MCPIDTaken["taken-id"] || state.MCPIDTaken["mcp-gh-b"] || state.MCPIDTaken["free-id"] {
		t.Fatalf("taken = %v", state.MCPIDTaken)
	}
	if !state.Executors["mock"] || !state.Executors["claude"] {
		t.Fatalf("executors = %v", state.Executors)
	}
	personal := mustBundleTargetState(t, s, []domain.BundleItemRef{{Type: "mcp", ID: "jira"}}, BundleTargetOptions{ProjectID: "pB", MCPScope: domain.BundleMCPScopePersonal, UserID: 7})
	if personal.MCPOwner != "7" || personal.Existing[domain.BundleItemRef{Type: "mcp", ID: "jira"}].ID != "mcp-jira-me" {
		t.Fatalf("personal = %+v", personal)
	}
}

// Storage failures are not validation errors: they stay plain errors so the
// handler answers 500, and nothing is written.
func TestImportBundleStorageFailureIsNotAValidationError(t *testing.T) {
	s := importTestStore(t)
	plan := planImport(t, s, importTestBundle(t, nil), nil, nil)
	if !plan.OK {
		t.Fatalf("plan = %+v", plan.Items)
	}
	if err := s.DB.Exec("DROP TABLE skills").Error; err != nil {
		t.Fatal(err)
	}
	_, err := s.ImportBundle(plan.Writes)
	var be *domain.BundleError
	if err == nil || errors.As(err, &be) {
		t.Fatalf("storage failure = %v (%+v)", err, be)
	}
	if _, ok := s.Rule("r1"); ok {
		t.Fatal("rules written before the failure must be rolled back")
	}
	if err := bundleImportError(domain.BundleItemRef{Type: "rule", ID: "r1"}, errors.New("rules write: disk full")); errors.As(err, &be) {
		t.Fatalf("plain write error mapped to %+v", be)
	}
}

// A global rule may only bind LOOPs its project can run, as on a rule save.
func TestImportBundleValidatesGlobalRuleBindings(t *testing.T) {
	s := importTestStore(t)
	if err := s.PutProject(domain.Project{ID: "pX", Name: "X"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutWorkflow(domain.WorkflowDefinition{ID: "wf-private", Name: "P", ProjectID: "pX", SandboxProfileID: TestNativeSandboxID}); err != nil {
		t.Fatal(err)
	}
	// Export keeps only bindings inside the bundle; a hand-edited bundle can
	// carry others. The planner reports them missing; the transaction still
	// refuses to write them.
	b := importTestBundle(t, nil)
	b.Assets.Rules[0].Global = true
	b.Assets.Rules[0].WorkflowIDs = []string{"wf", "wf-private"}
	plan := planImport(t, s, b, nil, nil)
	if plan.OK {
		t.Fatalf("plan = %+v", plan.Items)
	}
	before := importTableCounts(t, s)
	_, err := s.ImportBundle(plan.Writes)
	var be *domain.BundleError
	if !errors.As(err, &be) || be.Code != domain.BundleErrImportInvalid || be.Items[0].ID != "r1" {
		t.Fatalf("err = %v", err)
	}
	after := importTableCounts(t, s)
	for table, n := range before {
		if after[table] != n {
			t.Errorf("%s rows %d -> %d after a failed import", table, n, after[table])
		}
	}
	if err := s.ValidateRuleWorkflowBindings(domain.RuleDefinition{ID: "r", ProjectID: "pB", Global: true, WorkflowIDs: []string{"wf-private"}}); err == nil {
		t.Fatal("a private LOOP of another project must be rejected")
	}
	if err := s.PutWorkflow(domain.WorkflowDefinition{ID: "wf-private", Name: "P", ProjectID: "pX", Shared: true, SandboxProfileID: TestNativeSandboxID, Revision: 1}); err != nil {
		t.Fatal(err)
	}
	if err := s.ValidateRuleWorkflowBindings(domain.RuleDefinition{ID: "r", ProjectID: "pB", Global: true, WorkflowIDs: []string{"wf-private"}}); err != nil {
		t.Fatalf("a shared LOOP may be bound: %v", err)
	}
}

// An MCP definition that fails the MCP save validation inside the transaction
// is a validation error naming the asset (4xx), and nothing is written.
func TestImportBundleInvalidMCPIsAValidationError(t *testing.T) {
	s := importTestStore(t)
	b := importTestBundle(t, func(src *domain.BundleSources) {
		src.MCPServers[0].URL = "ftp://new.example/mcp"
	})
	plan := planImport(t, s, b, nil, nil)
	if err := ValidateBundleMCPWrite(plan.Writes.MCPServers[0]); err == nil {
		t.Fatal("preview check must reject the MCP definition")
	}
	before := importTableCounts(t, s)
	_, err := s.ImportBundle(plan.Writes)
	var be *domain.BundleError
	if !errors.As(err, &be) || be.Code != domain.BundleErrImportInvalid || be.Items[0].ID != "gh" {
		t.Fatalf("err = %v", err)
	}
	after := importTableCounts(t, s)
	for table, n := range before {
		if after[table] != n {
			t.Errorf("%s rows %d -> %d after a failed import", table, n, after[table])
		}
	}
}

// F18: skill and MCP revisions carry file contents, so fewer are kept.
func TestImportBundleCapsFileRevisions(t *testing.T) {
	s := importTestStore(t)
	if err := s.PutSkill(domain.SkillDefinition{ID: "s1", Name: "Skill v1", ProjectID: "pB"}); err != nil {
		t.Fatal(err)
	}
	b := importTestBundle(t, func(src *domain.BundleSources) {
		src.Roots = []domain.BundleItemRef{{Type: domain.BundleAssetSkill, ID: "s1"}}
		src.Workflows, src.Agents, src.Rules, src.MCPServers = nil, nil, nil, nil
	})
	decisions := map[string]domain.BundleImportDecision{"skill/s1": {Action: domain.BundleActionOverwrite}}
	for i := 0; i < maxFileRevisionsPerEntity+2; i++ {
		plan := planImport(t, s, b, decisions, nil)
		if !plan.OK {
			t.Fatalf("plan = %+v", plan.Items)
		}
		if _, err := s.ImportBundle(plan.Writes); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(s.Revisions("skill", "s1")); n != maxFileRevisionsPerEntity {
		t.Fatalf("skill revisions = %d, want %d", n, maxFileRevisionsPerEntity)
	}
}

// F11: the target MCP is found by normalized key, as a role resolves it.
func TestBundleTargetStateMatchesMCPKeysNormalized(t *testing.T) {
	s := importTestStore(t)
	if err := s.PutMCPServer(domain.MCPServerDefinition{ID: "mcp-custom-tracker-project-pB", Key: "tracker", Name: "T", Scope: "project", ProjectID: "pB", Transport: "http", URL: "https://t"}); err != nil {
		t.Fatal(err)
	}
	ref := domain.BundleItemRef{Type: domain.BundleAssetMCP, ID: "Tracker"}
	state := mustBundleTargetState(t, s, []domain.BundleItemRef{ref}, BundleTargetOptions{ProjectID: "pB", MCPScope: domain.BundleMCPScopeProject,
		MCPIDs: map[string]string{"mcp-custom-tracker-project-pB": "Tracker"}})
	if state.Existing[ref].ID != "mcp-custom-tracker-project-pB" || !state.Available[ref] {
		t.Fatalf("existing = %+v available = %v", state.Existing[ref], state.Available[ref])
	}
	if state.MCPIDTaken["mcp-custom-tracker-project-pB"] {
		t.Fatal("the row of the same normalized key is not taken by another key")
	}
}

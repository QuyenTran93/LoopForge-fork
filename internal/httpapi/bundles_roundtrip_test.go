package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os/exec"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

// nativeSandboxUsable reports whether this host can start the native (bwrap)
// sandbox LOOP runs use on Linux: bwrap installed and user namespaces allowed.
func nativeSandboxUsable() (bool, string) {
	if goruntime.GOOS != "linux" {
		return true, ""
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		return false, "bwrap not installed"
	}
	if out, err := exec.Command("bwrap", "--ro-bind", "/", "/", "--unshare-user", "--unshare-pid", "--dev", "/dev", "--proc", "/proc", "true").CombinedOutput(); err != nil {
		return false, "bwrap cannot create a sandbox: " + strings.TrimSpace(string(out))
	}
	return true, ""
}

// AC8: a LOOP with two mock-executor role nodes (role with a rule, a skill
// with a binary file and an HTTP MCP with a literal Bearer header) exported
// from project A imports into an empty project B with the secret provided
// again, and a run of the imported LOOP in B finishes every node.
func TestBundleRoundTripLOOPRunsInEmptyProject(t *testing.T) {
	env := newBundleTestEnv(t)
	env.importTargetProject("proj-rt-b")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const literal = "Bearer rtLITERALsecret0123456789"
	must(env.s.PutMCPServer(domain.MCPServerDefinition{
		ID: "mcp-custom-rt-api-project-proj-confidential", Key: "rt-api", Name: "RT API", Scope: "project", ProjectID: "proj-confidential",
		Transport: "http", URL: "http://127.0.0.1:1/mcp", Headers: map[string]string{"Authorization": literal},
	}))
	for _, id := range []string{"rt-dev", "rt-qa"} {
		must(env.s.PutAgent(domain.AgentDefinition{ID: id, Name: id, ProjectID: "proj-confidential", ExecutorID: "mock", Prompt: "Do the " + id + " step.",
			Rules: []string{"rule-style"}, Skills: []string{"skill-tool"}, MCPServers: []string{"rt-api"}}))
	}
	must(env.s.PutWorkflow(domain.WorkflowDefinition{ID: "wf-rt", Name: "Round trip", ProjectID: "proj-confidential", SandboxProfileID: repo.TestNativeSandboxID,
		Nodes: []domain.WorkflowNode{
			{ID: "dev", Name: "Dev", Type: "agent", AgentID: "rt-dev", MaxAttempts: 1},
			{ID: "qa", Name: "QA", Type: "agent", AgentID: "rt-qa", MaxAttempts: 1},
		},
		Edges: []domain.WorkflowEdge{{ID: "e1", Source: "dev", Target: "qa", When: "success"}},
	}))
	if _, err := env.s.PublishWorkflow("wf-rt"); err != nil {
		t.Fatal(err)
	}
	sourceFiles, err := env.s.SkillFileContents("skill-tool")
	must(err)

	w := env.export("owner", `{"items":[{"type":"workflow","id":"wf-rt"}]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("export: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "rtLITERALsecret") {
		t.Fatal("the bundle carries the literal Bearer token")
	}
	var b domain.Bundle
	must(json.Unmarshal(w.Body.Bytes(), &b))

	// The IDs of A's roles, rule, skill and LOOP are taken on this instance,
	// so they are renamed; the MCP key is free in project B.
	decisions := map[string]domain.BundleImportDecision{
		"workflow/wf-rt":   {Action: domain.BundleActionRename, NewID: "wf-rt-b"},
		"agent/rt-dev":     {Action: domain.BundleActionRename, NewID: "rt-dev-b"},
		"agent/rt-qa":      {Action: domain.BundleActionRename, NewID: "rt-qa-b"},
		"rule/rule-style":  {Action: domain.BundleActionRename, NewID: "rule-style-b"},
		"skill/skill-tool": {Action: domain.BundleActionRename, NewID: "skill-tool-b"},
	}
	secrets := map[string]string{"rt-api.headers.Authorization": "Bearer new-b-secret"}
	target := domain.BundleImportTarget{ProjectID: "proj-rt-b", SandboxProfileID: repo.TestNativeSandboxID}
	body := importBody(t, b, target, decisions, secrets)
	plan := decodePlan(t, env.post("owner", "/api/bundles/import/preview", body))
	if !plan.OK {
		t.Fatalf("preview = %+v", plan.Items)
	}
	w = env.post("owner", "/api/bundles/import", body)
	if w.Code != http.StatusOK {
		t.Fatalf("import: %d %s", w.Code, w.Body.String())
	}

	files, err := env.s.SkillFileContents("skill-tool-b")
	must(err)
	if len(files) != len(sourceFiles) || !bytes.Equal(files["bin/tool"], sourceFiles["bin/tool"]) {
		t.Fatalf("skill files differ: %v vs %v", files, sourceFiles)
	}
	server, ok := env.s.MCPServer(domain.MCPInstallID("custom-rt-api", "project", "proj-rt-b"))
	if !ok || server.Headers["Authorization"] != "Bearer new-b-secret" || server.ProjectID != "proj-rt-b" {
		t.Fatalf("MCP in B = %+v", server)
	}
	for _, id := range []string{"rt-dev-b", "rt-qa-b"} {
		agent, _ := env.s.Agent(id)
		if agent.ProjectID != "proj-rt-b" || agent.Rules[0] != "rule-style-b" || agent.Skills[0] != "skill-tool-b" || agent.MCPServers[0] != "rt-api" {
			t.Fatalf("agent %s = %+v", id, agent)
		}
	}
	wf, ok := env.s.Workflow("wf-rt-b")
	if !ok || wf.Status != "published" || wf.ProjectID != "proj-rt-b" || wf.Nodes[0].AgentID != "rt-dev-b" || wf.Nodes[1].AgentID != "rt-qa-b" {
		t.Fatalf("LOOP in B = %+v", wf)
	}

	if usable, why := nativeSandboxUsable(); !usable {
		t.Skipf("run dispatch needs the native sandbox: %s", why)
	}
	run, err := env.e.StartWithExecutionContext("wf-rt-b", "round trip", domain.RepositoryContext{}, domain.TelemetryContext{ProjectID: "proj-rt-b"})
	must(err)
	t.Cleanup(func() { _ = env.e.Cancel(run.ID) })
	// Two sandboxed nodes run in sequence: give slow or -race CI time.
	final := waitRunStatusWithin(t, env.s, run.ID, "succeeded", 90*time.Second)
	for _, id := range []string{"dev", "qa"} {
		if node := final.Nodes[id]; node == nil || node.Status != "succeeded" {
			t.Fatalf("node %s = %+v", id, node)
		}
	}
}

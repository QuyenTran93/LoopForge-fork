package domain

import (
	"strings"
	"testing"
	"time"
)

func TestSanitizeWorkflowForBundleDropsInstanceFields(t *testing.T) {
	now := time.Now()
	src := WorkflowDefinition{
		ID: "wf", Name: "LOOP", ProjectID: "p1", Shared: true, Sharing: &WorkflowSharing{By: "alice"}, Owner: "alice",
		Revision: 7, PublishedRevision: 6, SandboxProfileID: "sb-1", ProjectCredentialIDs: []string{"cred-1"},
		Notifications: []NotificationBinding{{BotID: "bot"}}, TaskTitle: "t", CollaborationMode: "group", GroupMembers: []string{"x"},
		Generic: true, CreatedAt: now, UpdatedAt: now,
		Nodes: []WorkflowNode{{
			ID: "n1", Type: "approval", ExecutorID: "codex", ExecutionRunnerID: "runner-1",
			Approvers:     &NodeApprovers{UserIDs: []int64{424242}, Roles: []string{ApproverRoleOwner}},
			KnowledgeRefs: []KnowledgeRef{{ConnectorID: "k"}}, Notifications: []NodeNotification{{BotID: "bot"}},
			CredentialEnv: map[string]string{"GH_TOKEN": "github"}, RequestedBy: "bob", PlanItemID: "D1",
		}},
	}
	wf, reqs := SanitizeWorkflowForBundle(src)
	if wf.ProjectID != "" || wf.Shared || wf.Sharing != nil || wf.Owner != "" || wf.Revision != 0 || wf.PublishedRevision != 0 ||
		wf.SandboxProfileID != "" || wf.ProjectCredentialIDs != nil || wf.Notifications != nil || wf.TaskTitle != "" ||
		wf.CollaborationMode != "" || wf.GroupMembers != nil || wf.Generic || !wf.CreatedAt.IsZero() || !wf.UpdatedAt.IsZero() {
		t.Fatalf("workflow not sanitized: %+v", wf)
	}
	n := wf.Nodes[0]
	if n.ExecutionRunnerID != "" || n.KnowledgeRefs != nil || n.Notifications != nil || n.RequestedBy != "" || n.PlanItemID != "" {
		t.Fatalf("node not sanitized: %+v", n)
	}
	if n.Approvers == nil || len(n.Approvers.UserIDs) != 0 || n.Approvers.Roles[0] != ApproverRoleOwner {
		t.Fatalf("approvers = %+v", n.Approvers)
	}
	if n.CredentialEnv["GH_TOKEN"] != "github" {
		t.Fatal("credentialEnv should stay (it names credentials, not values)")
	}
	kinds := map[string]bool{}
	for _, r := range reqs {
		kinds[r.Kind] = true
		if strings.Contains(r.Detail, "424242") || strings.Contains(r.Detail, "cred-1") {
			t.Fatalf("requirement leaks ids: %+v", r)
		}
	}
	for _, k := range []string{BundleRequirementSandbox, BundleRequirementProjectCredential, BundleRequirementExecutor, BundleRequirementCredentialEnv, BundleRequirementApprovers, BundleRequirementKnowledge, BundleRequirementNotifications} {
		if !kinds[k] {
			t.Errorf("missing requirement %s in %+v", k, reqs)
		}
	}
	if src.ProjectID != "p1" || src.Nodes[0].Approvers.UserIDs[0] != 424242 {
		t.Fatal("source was modified")
	}
}

func TestSanitizeAgentRuleSkill(t *testing.T) {
	agent, reqs := SanitizeAgentForBundle(AgentDefinition{ID: "a", ProjectID: "p", Shared: true, ExecutionRunnerID: "r", ExecutorID: "codex", MCPServers: []string{"mcp-x-p", "key", "mcp-x-p"}, UpdatedAt: time.Now()}, map[string]string{"mcp-x-p": "x"})
	if agent.ProjectID != "" || agent.Shared || agent.ExecutionRunnerID != "" || !agent.UpdatedAt.IsZero() {
		t.Fatalf("agent = %+v", agent)
	}
	if strings.Join(agent.MCPServers, ",") != "x,key" {
		t.Fatalf("mcp = %v", agent.MCPServers)
	}
	if len(reqs) != 1 || reqs[0].Kind != BundleRequirementExecutor {
		t.Fatalf("reqs = %+v", reqs)
	}
	rule := SanitizeRuleForBundle(RuleDefinition{ID: "r", ProjectID: "p", Shared: true, Global: true, WorkflowIDs: []string{"in", "out"}}, func(id string) bool { return id == "in" })
	if rule.ProjectID != "" || rule.Shared || strings.Join(rule.WorkflowIDs, ",") != "in" || !rule.Global {
		t.Fatalf("rule = %+v", rule)
	}
	skill := SanitizeSkillForBundle(SkillDefinition{ID: "s", ProjectID: "p", Shared: true, FileRefs: []SkillFileRef{{Path: "a", UpdatedAt: time.Now()}}})
	if skill.ProjectID != "" || skill.Shared || !skill.FileRefs[0].UpdatedAt.IsZero() {
		t.Fatalf("skill = %+v", skill)
	}
}

func TestSanitizeMCPForBundleUsesPlaceholders(t *testing.T) {
	src := MCPServerDefinition{
		ID: "mcp-custom-gh-personal-987654", Key: "gh", Scope: "personal", OwnerUserID: 987654, ProjectID: "", Transport: "http",
		Headers:     map[string]string{"Authorization": "Bearer " + "abc123456789", "X-Platform": "Bearer ${secret:GH_TOKEN}", "X-Empty": ""},
		Environment: map[string]string{"API_KEY": "sk-" + "live-1234567890abcdef", "REF": "${secret:API}"},
		AuthType:    "credential", CredentialKind: "github",
	}
	server, secrets, reqs := SanitizeMCPForBundle(src)
	if server.ID != "gh" || server.Key != "gh" || server.Scope != "" || server.OwnerUserID != 0 {
		t.Fatalf("server identity = %+v", server)
	}
	if server.Headers["Authorization"] != "${bundle-secret:gh.headers.Authorization}" || server.Headers["X-Platform"] != "Bearer ${secret:GH_TOKEN}" || server.Headers["X-Empty"] != "" {
		t.Fatalf("headers = %v", server.Headers)
	}
	if server.Environment["API_KEY"] != "${bundle-secret:gh.environment.API_KEY}" || server.Environment["REF"] != "${secret:API}" {
		t.Fatalf("env = %v", server.Environment)
	}
	if len(secrets) != 2 || secrets[0].Ref != "gh.headers.Authorization" || secrets[0].Hint != "Bearer token" || secrets[1].Field != "environment" {
		t.Fatalf("secrets = %+v", secrets)
	}
	if len(reqs) != 1 || reqs[0].Kind != BundleRequirementMCPCredential || !strings.Contains(reqs[0].Detail, "credentialKind github") {
		t.Fatalf("reqs = %+v", reqs)
	}
	if src.Headers["Authorization"] != "Bearer "+"abc123456789" {
		t.Fatal("source was modified")
	}
}

func TestScanBundleSecrets(t *testing.T) {
	positives := []string{
		"push with ghp_" + "abcdefghijklmnopqrstuvwxyz0123",
		"github_pat_" + "11ABCDEFG0123456789_abcdefghij",
		"glpat" + "-abcdefghijklmnopqrstu",
		"key sk-" + "ant-api03-abcdefghijklmnopqrstuv",
		"AKIA" + "ABCDEFGHIJKLMNOP",
		"-----BEGIN RSA " + "PRIVATE KEY-----",
		"xoxb" + "-1234567890-abcdef",
		"curl -H 'Authorization: " + "Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6',",
		"password=" + "hunter2hunter2",
		"https://api.example.com/v1?access_token=" + "abcd1234efgh5678",
		"run --client_secret=" + "s3cr3tvalue99",
		"auth_token: " + "abcd1234efgh",
		`{"apiKey": "` + `k3y-1234567890"}`,
		"git clone https://user:" + "p4ssw0rd1234@git.example.com/repo.git",
	}
	for _, text := range positives {
		if got := scanBundleText(BundleItemRef{"agent", "a"}, "prompt", text); len(got) != 1 {
			t.Errorf("expected a finding for %q, got %+v", text, got)
		}
	}
	negatives := []string{
		"Read the token from ${secret:GH_TOKEN} and never print it.",
		"Authorization: Bearer ${bundle-secret:gh.headers.Authorization}",
		"password: required",
		"token=${{ secrets.GITHUB_TOKEN }}",
		"Use the GitHub API to list issues.",
		"sk-short",
		"https://user:${secret:GIT_PASSWORD}@git.example.com/repo.git",
		"http://localhost:8080/path@v2",
		"max_tokens: 100000000",
		"https://api.example.com/v1?access_token=${secret:API_TOKEN}",
	}
	for _, text := range negatives {
		if got := scanBundleText(BundleItemRef{"agent", "a"}, "prompt", text); len(got) != 0 {
			t.Errorf("unexpected finding for %q: %+v", text, got)
		}
	}
	got := scanBundleText(BundleItemRef{"rule", "r"}, "content", "line one\nexport TOKEN=ghp_"+"abcdefghijklmnopqrstuvwxyz0123\n")
	if len(got) != 1 || got[0].Line != 2 || got[0].Kind != "github-token" {
		t.Fatalf("line finding = %+v", got)
	}
}

func TestScanBundleSecretsCoversFilesAndNestedFields(t *testing.T) {
	src := testBundleSources()
	src.Workflows[0].Nodes[0].NodePrompt = "AKIA" + "ABCDEFGHIJKLMNOP"
	src.Files[BundleItemRef{BundleAssetSkill, "sk"}]["README.md"] = []byte("token: glpat" + "-abcdefghijklmnopqrstu\n")
	_, err := BuildBundle(src, BuildBundleOptions{})
	be, ok := err.(*BundleError)
	if !ok || len(be.Findings) != 2 {
		t.Fatalf("err = %v", err)
	}
	fields := be.Findings[0].Field + "|" + be.Findings[1].Field
	if !strings.Contains(fields, "nodes[0].nodePrompt") || !strings.Contains(fields, "files/README.md") {
		t.Fatalf("fields = %s", fields)
	}
}

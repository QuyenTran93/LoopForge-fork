package domain

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// legacyBundleAssets is BundleAssets as format v1 had it before plan D4
// added sandboxes.
type legacyBundleAssets struct {
	Agents     []AgentDefinition     `json:"agents"`
	Workflows  []WorkflowDefinition  `json:"workflows"`
	Rules      []RuleDefinition      `json:"rules"`
	Skills     []SkillDefinition     `json:"skills"`
	MCPServers []MCPServerDefinition `json:"mcpServers"`
}

// AC7: a bundle without sandboxes encodes and hashes exactly as before the
// sandbox type existed, so bundles exported by older instances still verify.
func TestBundleWithoutSandboxesKeepsLegacyChecksum(t *testing.T) {
	b := planTestBundle(t)
	raw, err := json.Marshal(struct {
		FormatVersion int                `json:"formatVersion"`
		Kind          string             `json:"kind"`
		Manifest      BundleManifest     `json:"manifest"`
		Assets        legacyBundleAssets `json:"assets"`
		Files         map[string]string  `json:"files"`
	}{b.FormatVersion, b.Kind, b.Manifest, legacyBundleAssets{b.Assets.Agents, b.Assets.Workflows, b.Assets.Rules, b.Assets.Skills, b.Assets.MCPServers}, b.Files})
	if err != nil {
		t.Fatal(err)
	}
	if got := sha256Hex(raw); got != b.Checksum {
		t.Fatalf("checksum %s differs from the legacy encoding %s", b.Checksum, got)
	}
	encoded, _ := json.Marshal(b)
	if strings.Contains(string(encoded), `"sandboxes"`) {
		t.Fatal("an empty sandboxes list must be omitted")
	}
	// A legacy file (no sandboxes key) decodes, verifies and plans.
	var legacy Bundle
	if err := json.Unmarshal(encoded, &legacy); err != nil {
		t.Fatal(err)
	}
	if err := VerifyBundle(legacy); err != nil {
		t.Fatal(err)
	}
	if plan := PlanBundleImport(legacy, planTestState(), nil, map[string]string{"gh.headers.Authorization": "x"}); !plan.OK {
		t.Fatalf("legacy plan = %+v", plan.Items)
	}
}

func TestSanitizeSandboxForBundle(t *testing.T) {
	docker := SandboxProfile{ID: " sb ", Name: "Docker", ProjectID: "pA", Shared: true, Driver: SandboxDriverDocker, DockerfileID: "x", Privileged: true,
		CPUMillicores: 500, Dockerfile: &SandboxDockerfile{Content: "FROM alpine", Files: map[string]string{"a.sh": "echo"}},
		Environment: map[string]string{"PATH": "/usr/bin", "REF": "${secret:TOKEN}", "EMPTY": ""}}
	got, secrets, reqs := SanitizeSandboxForBundle(docker)
	if got.ID != "sb" || got.ProjectID != "" || got.Shared || got.DockerfileID != "" || got.Dockerfile.Content != "FROM alpine" || got.Dockerfile.Files["a.sh"] != "echo" {
		t.Fatalf("docker = %+v", got)
	}
	if got.Environment["PATH"] != BundleSecretPlaceholder("sandbox.sb.environment.PATH") || got.Environment["REF"] != "${secret:TOKEN}" || got.Environment["EMPTY"] != "" {
		t.Fatalf("environment = %+v", got.Environment)
	}
	if len(secrets) != 1 || secrets[0] != (BundleSecretRef{Ref: "sandbox.sb.environment.PATH", AssetType: BundleAssetSandbox, AssetID: "sb", Field: "environment", Name: "PATH"}) {
		t.Fatalf("secrets = %+v", secrets)
	}
	if len(reqs) != 2 || reqs[0].Kind != BundleRequirementSandbox || reqs[0].AssetType != BundleAssetSandbox {
		t.Fatalf("requirements = %+v", reqs)
	}
	if docker.Environment["PATH"] != "/usr/bin" || docker.ProjectID != "pA" {
		t.Fatal("the source profile was modified")
	}
	native, _, reqs := SanitizeSandboxForBundle(SandboxProfile{ID: "n", Name: "N", Driver: SandboxDriverNative, Dockerfile: &SandboxDockerfile{Content: "stale"}})
	if native.Dockerfile != nil || len(reqs) != 0 {
		t.Fatalf("native = %+v %+v", native, reqs)
	}
}

func sandboxPlanBundle(t *testing.T) Bundle {
	t.Helper()
	b, err := BuildBundle(BundleSources{
		Roots: []BundleItemRef{{BundleAssetWorkflow, "wf"}},
		Workflows: []WorkflowDefinition{
			{ID: "wf", Name: "Main", SandboxProfileID: "sb", Nodes: []WorkflowNode{{ID: "dev", Name: "Dev", Type: "agent", AgentID: "a1"}}},
			{ID: "wf-other", Name: "Other", SandboxProfileID: "elsewhere", Nodes: []WorkflowNode{{ID: "dev", Name: "Dev", Type: "agent", AgentID: "a1"}}},
		},
		Agents:    []AgentDefinition{{ID: "a1", Name: "Dev", Prompt: "work"}},
		Sandboxes: []SandboxProfile{{ID: "sb", Name: "SB", Driver: SandboxDriverNative, Environment: map[string]string{"K": "v"}}},
	}, BuildBundleOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A LOOP keeps its sandbox reference only when the sandbox is in the bundle;
// a rename remaps it, and the LOOP does not need a target sandbox.
func TestPlanBundleImportSandboxRemapsLOOP(t *testing.T) {
	b := sandboxPlanBundle(t)
	if b.Assets.Workflows[0].SandboxProfileID != "sb" || b.Assets.Workflows[1].SandboxProfileID != "" {
		t.Fatalf("LOOP sandbox refs = %q %q", b.Assets.Workflows[0].SandboxProfileID, b.Assets.Workflows[1].SandboxProfileID)
	}
	state := planTestState()
	state.SandboxProfileID, state.SandboxError = "", "choose a sandbox"
	decisions := map[string]BundleImportDecision{"sandbox/sb": {Action: BundleActionRename, NewID: "sb-2"}}
	plan := PlanBundleImport(b, state, decisions, map[string]string{"sandbox.sb.environment.K": "target"})
	if planItem(t, plan, BundleAssetWorkflow, "wf").Status != BundleImportCreate || planItem(t, plan, BundleAssetSandbox, "sb").Status != BundleImportRename {
		t.Fatalf("items = %+v", plan.Items)
	}
	// The other LOOP has no bundled sandbox: the missing choice blocks it.
	if planItem(t, plan, BundleAssetWorkflow, "wf-other").Status != BundleImportMissing {
		t.Fatalf("items = %+v", plan.Items)
	}
	if len(plan.Writes.Sandboxes) != 1 {
		t.Fatalf("sandbox writes = %+v", plan.Writes.Sandboxes)
	}
	sb := plan.Writes.Sandboxes[0].Def
	if sb.ID != "sb-2" || sb.ProjectID != "pB" || sb.Environment["K"] != "target" {
		t.Fatalf("sandbox write = %+v", sb)
	}
	for _, w := range plan.Writes.Workflows {
		if w.Def.ID == "wf" && (w.Def.SandboxProfileID != "sb-2" || w.Def.AutoSelectSandbox) {
			t.Fatalf("LOOP write = %+v", w.Def)
		}
	}
	// A sandbox chosen for the import wins over the bundled one.
	state.SandboxProfileID, state.SandboxError = "chosen", ""
	plan = PlanBundleImport(b, state, decisions, nil)
	for _, w := range plan.Writes.Workflows {
		if w.Def.SandboxProfileID != "chosen" {
			t.Fatalf("LOOP write = %+v", w.Def)
		}
	}
	if !hasPlanRequirement(plan, BundleRequirementSecret, BundleAssetSandbox, "sb-2") {
		t.Fatalf("requirements = %+v", plan.Requirements)
	}
}

func hasPlanRequirement(plan BundleImportPlan, kind, typ, id string) bool {
	for _, r := range plan.Requirements {
		if r.Kind == kind && r.AssetType == typ && r.AssetID == id {
			return true
		}
	}
	return false
}

// A hand-edited bundle: an environment placeholder the manifest does not
// declare for the sandbox, an invalid driver and an oversized build-context
// file are refused.
func TestPlanBundleImportSandboxValidation(t *testing.T) {
	b := sandboxPlanBundle(t)
	b.Assets.Sandboxes[0].Environment["OTHER"] = BundleSecretPlaceholder("gh.headers.Authorization")
	b.Assets.Sandboxes[0].Driver = "local"
	plan := PlanBundleImport(b, planTestState(), nil, nil)
	item := planItem(t, plan, BundleAssetSandbox, "sb")
	if item.Status != BundleImportInvalid || !strings.Contains(strings.Join(item.Reasons, ";"), "does not declare") {
		t.Fatalf("item = %+v", item)
	}
	big := SandboxProfile{ID: "sb", Driver: SandboxDriverDocker, Dockerfile: &SandboxDockerfile{Content: "FROM a",
		Files: map[string]string{"f": strings.Repeat("x", BundleSandboxMaxFileBytes+1)}}}
	if msg := BundleSandboxSizeError(big); !strings.Contains(msg, "build-context file") {
		t.Fatalf("size error = %q", msg)
	}
	total := SandboxProfile{ID: "sb", Driver: SandboxDriverDocker, Dockerfile: &SandboxDockerfile{Content: "FROM a", Files: map[string]string{}}}
	for i := range 9 {
		total.Dockerfile.Files[strings.Repeat("d", i+1)] = strings.Repeat("x", BundleSandboxMaxFileBytes)
	}
	if msg := BundleSandboxSizeError(total); !strings.Contains(msg, "in total") {
		t.Fatalf("total error = %q", msg)
	}
	if l := BundleSandboxSizeLimit(big); l == nil || *l != (BundleSandboxLimit{SandboxID: "sb", Kind: BundleSandboxLimitFile, Path: "f", Limit: BundleSandboxMaxFileBytes}) {
		t.Fatalf("size limit = %+v", l)
	}
	if l := BundleSandboxSizeLimit(total); l == nil || *l != (BundleSandboxLimit{SandboxID: "sb", Kind: BundleSandboxLimitTotal, Limit: BundleSandboxMaxBytes}) {
		t.Fatalf("total limit = %+v", l)
	}
	if l := BundleSandboxSizeLimit(SandboxProfile{ID: "sb", Driver: SandboxDriverNative, Environment: map[string]string{"A": "b"}}); l != nil {
		t.Fatalf("small sandbox limit = %+v", l)
	}
	withSandbox := sandboxPlanBundle(t)
	withSandbox.Assets.Sandboxes[0] = big
	if msg, tooLarge := BundleImportCheck(withSandbox); msg == "" || !tooLarge {
		t.Fatalf("import check = %q %v", msg, tooLarge)
	}
}

// A reserved (platform default) sandbox ID can only be skipped to.
func TestPlanBundleImportSandboxReserved(t *testing.T) {
	b := sandboxPlanBundle(t)
	state := planTestState()
	state.SandboxProfileID = ""
	ref := BundleItemRef{BundleAssetSandbox, "sb"}
	state.Reserved[ref], state.Available[ref] = true, true
	state.TemplateIDs = map[BundleItemRef]string{ref: "generic-docker"}
	if item := planItem(t, PlanBundleImport(b, state, nil, nil), BundleAssetSandbox, "sb"); item.Status != BundleImportReserved {
		t.Fatalf("item = %+v", item)
	}
	plan := PlanBundleImport(b, state, map[string]BundleImportDecision{"sandbox/sb": {Action: BundleActionSkip}}, nil)
	if item := planItem(t, plan, BundleAssetSandbox, "sb"); item.Status != BundleImportSkip || item.TargetID != "generic-docker" {
		t.Fatalf("item = %+v", item)
	}
	for _, w := range plan.Writes.Workflows {
		if w.Def.ID == "wf" && w.Def.SandboxProfileID != "generic-docker" {
			t.Fatalf("LOOP write = %+v", w.Def)
		}
	}
}

// F2: a sandbox and an MCP server sharing a bundle ID and an environment
// variable name get distinct secret refs, so the export imports cleanly.
func TestBundleSandboxSecretRefDoesNotCollideWithMCP(t *testing.T) {
	b, err := BuildBundle(BundleSources{
		Roots: []BundleItemRef{{BundleAssetWorkflow, "wf"}},
		Workflows: []WorkflowDefinition{{ID: "wf", Name: "Main", SandboxProfileID: "github",
			Nodes: []WorkflowNode{{ID: "dev", Name: "Dev", Type: "agent", AgentID: "a1"}}}},
		Agents: []AgentDefinition{{ID: "a1", Name: "Dev", Prompt: "work", MCPServers: []string{"github"}}},
		MCPServers: []MCPServerDefinition{{ID: "mcp-custom-github-project-pA", Key: "github", Name: "GitHub", Scope: "project", ProjectID: "pA", Transport: "http",
			URL: "https://gh.example/mcp", Environment: map[string]string{"TOKEN": "mcp-value"}}},
		MCPAliases: map[string]map[string]string{"a1": {"github": "github"}},
		Sandboxes:  []SandboxProfile{{ID: "github", Name: "SB", Driver: SandboxDriverNative, Environment: map[string]string{"TOKEN": "sb-value"}}},
	}, BuildBundleOptions{})
	if err != nil {
		t.Fatal(err)
	}
	refs := map[string]BundleSecretRef{}
	for _, s := range b.Manifest.Secrets {
		if _, dup := refs[s.Ref]; dup {
			t.Fatalf("secret ref %s declared twice: %+v", s.Ref, b.Manifest.Secrets)
		}
		refs[s.Ref] = s
	}
	if refs["github.environment.TOKEN"].AssetType != BundleAssetMCP || refs["sandbox.github.environment.TOKEN"].AssetType != BundleAssetSandbox {
		t.Fatalf("secrets = %+v", b.Manifest.Secrets)
	}
	plan := PlanBundleImport(b, planTestState(), nil, map[string]string{"github.environment.TOKEN": "m", "sandbox.github.environment.TOKEN": "s"})
	if !plan.OK {
		t.Fatalf("plan = %+v", plan.Items)
	}
	if sb := plan.Writes.Sandboxes[0].Def; sb.Environment["TOKEN"] != "s" {
		t.Fatalf("sandbox write = %+v", sb)
	}
	if mcp := plan.Writes.MCPServers[0].Def; mcp.Environment["TOKEN"] != "m" {
		t.Fatalf("MCP write = %+v", mcp)
	}
}

// F3: with KeepBundledSandbox the chosen sandbox only applies to the LOOPs
// without a bundled sandbox; the bundled LOOP keeps its own.
func TestPlanBundleImportSandboxKeepBundledForMixedBundle(t *testing.T) {
	b := sandboxPlanBundle(t)
	state := planTestState()
	state.SandboxProfileID, state.KeepBundledSandbox = "chosen", true
	plan := PlanBundleImport(b, state, nil, map[string]string{"sandbox.sb.environment.K": "v"})
	if !plan.OK {
		t.Fatalf("plan = %+v", plan.Items)
	}
	got := map[string]string{}
	for _, w := range plan.Writes.Workflows {
		got[w.Def.ID] = w.Def.SandboxProfileID
	}
	if got["wf"] != "sb" || got["wf-other"] != "chosen" {
		t.Fatalf("LOOP sandboxes = %+v", got)
	}
	state.SandboxProfileID, state.AutoSelectSandbox = "", true
	plan = PlanBundleImport(b, state, nil, nil)
	for _, w := range plan.Writes.Workflows {
		switch w.Def.ID {
		case "wf":
			if w.Def.SandboxProfileID != "sb" || w.Def.AutoSelectSandbox {
				t.Fatalf("bundled LOOP write = %+v", w.Def)
			}
		case "wf-other":
			if w.Def.SandboxProfileID != "" || !w.Def.AutoSelectSandbox {
				t.Fatalf("other LOOP write = %+v", w.Def)
			}
		}
	}
}

// F4: a chosen target sandbox that is unavailable blocks also the LOOP whose
// sandbox travels in the bundle; "nothing chosen" does not.
func TestPlanBundleImportSandboxUnavailableChoiceBlocksBundledLOOP(t *testing.T) {
	b := sandboxPlanBundle(t)
	state := planTestState()
	state.SandboxProfileID, state.SandboxError, state.SandboxUnavailable = "", "sandbox profile does-not-exist is not available in the target project", true
	plan := PlanBundleImport(b, state, nil, nil)
	item := planItem(t, plan, BundleAssetWorkflow, "wf")
	if plan.OK || item.Status != BundleImportMissing || !strings.Contains(strings.Join(item.Reasons, ";"), "does-not-exist") {
		t.Fatalf("item = %+v", item)
	}
	state.SandboxUnavailable, state.SandboxError = false, "choose a sandbox"
	if item := planItem(t, PlanBundleImport(b, state, nil, nil), BundleAssetWorkflow, "wf"); item.Status == BundleImportMissing {
		t.Fatalf("item = %+v", item)
	}
}

// F12/F13 (and review 4d816afc F14/F15): the Dockerfile ENV scan joins continuation lines, catches
// SECRET_KEY= style names, and only runs on Dockerfiles with credential names.
func TestBundleDockerfileEnvSecretScan(t *testing.T) {
	sandbox := func(content string, files map[string]string) Bundle {
		var b Bundle
		b.Assets.Sandboxes = []SandboxProfile{{ID: "sb", Driver: SandboxDriverDocker,
			Dockerfile: &SandboxDockerfile{Content: content, Files: files}}}
		return b
	}
	secret := []struct{ name, content string }{
		{"key suffix", "FROM alpine\nENV SECRET_KEY=9f8e7d6c5b4a3210\n"},
		{"key suffix colon", "FROM alpine\nRUN echo 'secret_key: 9f8e7d6c5b4a3210'\n"},
		{"space form", "FROM alpine\nENV API_TOKEN 9f8e7d6c5b4a3210\n"},
		{"space form key suffix", "FROM alpine\nENV DJANGO_SECRET_KEY 9f8e7d6c5b4a3210\n"},
		{"continued name and value", "FROM alpine\nENV \\\n    API_TOKEN \\\n    9f8e7d6c5b4a3210\n"},
		{"continued with comment", "FROM alpine\nENV \\\n# the token\n  DB_PASSWORD 9f8e7d6c5b4a3210\n"},
		{"continued key=value", "FROM alpine\nENV A=1 \\\n    SECRET_KEY=9f8e7d6c5b4a3210\n"},
		// Review 4d816afc F14: a comment ending in a backslash does not
		// continue onto the next line, so the ENV after it is still read.
		{"after backslash comment", "FROM alpine\n# set the token \\\nENV API_TOKEN 9f8e7d6c5b4a3210\n"},
		{"backslash comment inside continuation", "FROM alpine\nENV \\\n# the token \\\n  DB_PASSWORD 9f8e7d6c5b4a3210\n"},
		{"onbuild", "FROM alpine\nONBUILD ENV API_TOKEN 9f8e7d6c5b4a3210\n"},
		// Review 4d816afc F12: a value continued on the line after NAME=\.
		{"value after NAME= continuation", "FROM alpine\nENV API_TOKEN=\\\n    9f8e7d6c5b4a3210\n"},
		{"onbuild value after NAME= continuation", "FROM alpine\nONBUILD ENV SECRET_KEY=\\\n  9f8e7d6c5b4a3210\n"},
		{"arg value after NAME= continuation", "FROM alpine\nARG DB_PASSWORD=\\\n  9f8e7d6c5b4a3210\n"},
		// Review 4d816afc F15: a rejected first match does not hide a later
		// literal on the same line.
		{"prose then literal", "FROM alpine\nRUN echo token=required; echo password=9f8e7d6c5b4a3210\n"},
		{"placeholder then literal", "FROM alpine\nRUN echo token=${bundle-secret:x} password=9f8e7d6c5b4a3210\n"},
		// Review 4d816afc F18: an empty NAME= does not hide a credential in
		// the next assignment.
		{"empty token then literal password", "FROM alpine\nENV API_TOKEN= \\\n    DB_PASSWORD=9f8e7d6c5b4a3210\n"},
		{"empty token then literal password on one line", "FROM alpine\nENV API_TOKEN= DB_PASSWORD=9f8e7d6c5b4a3210\n"},
		// Review 4d816afc F20: a quoted credential after an empty NAME= on
		// the same line.
		{"empty token then quoted password", "FROM alpine\nENV API_TOKEN= DB_PASSWORD=\"9f8e7d6c5b4a3210\"\n"},
		{"empty token then single-quoted password", "FROM alpine\nENV API_TOKEN= DB_PASSWORD='9f8e7d6c5b4a3210'\n"},
		// Review 4d816afc F19: a padded base64 value is not an empty NAME=.
		{"spaced base64 key", "FROM alpine\nRUN echo API_KEY = c2VjcmV0MTIzNDU2Nzg5MA==\n"},
		// Review 4d816afc F22: a quoted value holding = after NAME= and a
		// space is that NAME's value, not the next assignment.
		{"quoted value with = after empty-looking NAME=", "FROM alpine\nENV API_TOKEN= \"abc=def12345678\"\n"},
		{"single-quoted value with = after NAME=", "FROM alpine\nRUN echo API_TOKEN= 'abc=def12345678'\n"},
		// Review 4d816afc F23: two empty variables do not hide a literal
		// in the assignment after them.
		{"two empty variables then literal", "FROM alpine\nENV API_TOKEN= DB_PASSWORD2= SECRET_KEY=9f8e7d6c5b4a3210\n"},
		// Review 4d816afc F24: Docker joins continuation lines with no
		// space, so a value split over two lines is one value.
		{"value split across continuation", "FROM alpine\nENV API_TOKEN=abcd\\\nef123456\n"},
		{"space-form value split across continuation", "FROM alpine\nENV API_TOKEN abcd\\\nef123456\n"},
		// Review 4d816afc F23: an empty last variable is only read as one
		// when its name looks like an environment variable, so a padded
		// base64 value with lowercase letters is still a literal.
		{"single-padded base64 after NAME= and a space", "FROM alpine\nRUN echo API_KEY= YWJjZGVmZ2gxMjM0NTY3=\n"},
	}
	for _, c := range secret {
		got := ScanBundleSecrets(sandbox(c.content, nil), nil)
		if len(got) != 1 || got[0].Field != "dockerfile.content" || got[0].Line < 2 {
			t.Fatalf("%s: findings = %+v, want one on dockerfile.content", c.name, got)
		}
	}
	if got := ScanBundleSecrets(sandbox("FROM alpine\n", map[string]string{"docker/Dockerfile.dev": "FROM alpine\nENV \\\n API_TOKEN 9f8e7d6c5b4a3210\n"}), nil); len(got) != 1 || got[0].Line != 2 {
		t.Fatalf("build-context Dockerfile: findings = %+v, want one on line 2", got)
	}
	clean := []string{
		"FROM alpine\nENV PASSWORD_MIN_LENGTH 12345678\n",
		"FROM alpine\nENV TOKEN_TTL_SECONDS 86400000\n",
		"FROM alpine\nARG API_TOKEN\nENV API_TOKEN $API_TOKEN\n",
		"FROM alpine\nENV \\\n  API_TOKEN \\\n  ${API_TOKEN}\n",
		"FROM alpine\nENV API_TOKEN=\\\n  ${API_TOKEN}\n",
		"FROM alpine\nRUN echo API_TOKEN 9f8e7d6c5b4a3210\n",
		"FROM alpine\n# ENV API_TOKEN 9f8e7d6c5b4a3210 \\\nRUN true\n",
		"FROM alpine\nRUN echo token=required password=alsorequired\n",
		// Review 4d816afc F18: NAME= followed by whitespace is empty; the
		// next variable is not its value.
		"FROM alpine\nENV API_TOKEN= \\\n    OTHER_VAR=somevalue123\n",
		"FROM alpine\nENV API_TOKEN= OTHER_VAR=somevalue123\n",
		"FROM alpine\nARG DB_PASSWORD= \\\n  APP_VERSION=1.2.3456789\n",
		// Review 4d816afc F23: two empty variables in one ENV.
		"FROM alpine\nENV API_TOKEN= DB_PASSWORD2= OTHER=x\n",
		"FROM alpine\nENV API_TOKEN= DB_PASSWORD2= \\\n    OTHER_VAR=somevalue123\n",
		// Review 4d816afc F23: an empty last variable after an empty
		// credential, on one line or after a continuation.
		"FROM alpine\nENV API_TOKEN= DB_PASSWORD2=\n",
		"FROM alpine\nENV API_TOKEN= LAST_VAR_2=   \n",
		"FROM alpine\nARG DB_PASSWORD= \\\n    BUILD_ID_2=\n",
		"FROM alpine\nENV API_TOKEN= DB_PASSWORD2= LAST_VAR_3=\n",
	}
	for _, content := range clean {
		if got := ScanBundleSecrets(sandbox(content, nil), nil); len(got) != 0 {
			t.Fatalf("%q: findings = %+v, want none", content, got)
		}
	}
	// Review 4d816afc F19: KEY = <padded base64> in a rule or any text is a
	// literal value, not an empty assignment followed by another one.
	for _, content := range []string{
		"API_KEY = c2VjcmV0MTIzNDU2Nzg5MA==",
		"API_KEY = YWJjZGVmZ2gxMjM0NTY3=",
		"secret_token: dGVzdHNlY3JldDEyMw==",
		"API_KEY= dGVzdHNlY3JldDEyMw==",
		"API_KEY= YWJjZGVmZ2gxMjM0NTY3=",
		"API_TOKEN= OTHER=\"x\" DB_PASSWORD=\"9f8e7d6c5b4a3210\"",
		// Review 4d816afc F25: the empty NAME= rule is Dockerfile syntax;
		// outside a Dockerfile, NAME= then a space and a=b is a value.
		"token= ab=cd123456",
		"API_TOKEN= OTHER_VAR2=",
	} {
		var b Bundle
		b.Assets.Rules = []RuleDefinition{{ID: "r1", Content: "Example:\n" + content + "\n"}}
		if got := ScanBundleSecrets(b, nil); len(got) != 1 || got[0].Line != 2 {
			t.Fatalf("rule %q: findings = %+v, want one on line 2", content, got)
		}
	}
	// Outside a Dockerfile, "ENV NAME value" is prose: a rule or a
	// non-Dockerfile build-context file is not blocked by it.
	var rule Bundle
	rule.Assets.Rules = []RuleDefinition{{ID: "r1", Content: "Example:\nENV API_TOKEN 9f8e7d6c5b4a3210\n"}}
	if got := ScanBundleSecrets(rule, nil); len(got) != 0 {
		t.Fatalf("rule text: findings = %+v, want none", got)
	}
	if got := ScanBundleSecrets(sandbox("FROM alpine\n", map[string]string{"README.md": "ENV API_TOKEN 9f8e7d6c5b4a3210\n"}), nil); len(got) != 0 {
		t.Fatalf("README in build context: findings = %+v, want none", got)
	}
}

// Review 4d816afc F21: a run of empty assignments is scanned in linear time
// (it used to double with each repeat) and a cancelled scan stops.
func TestBundleSecretScanRepeatedEmptyAssignments(t *testing.T) {
	line := strings.Repeat("A_TOKEN= A_TOKEN=x ", 5000)
	start := time.Now()
	if got := scanBundleText(BundleItemRef{BundleAssetRule, "r"}, "content", line); len(got) != 0 {
		t.Fatalf("findings = %+v, want none", got)
	}
	if found := bundleScanTextMatch(bundleCredentialAssignment, line+"API_TOKEN=9f8e7d6c5b4a3210"); !found {
		t.Fatal("literal after a run of empty assignments not found")
	}
	empties := strings.Repeat("A_TOKEN= ", 20000) + "B=x"
	if bundleScanTextMatch(bundleCredentialAssignment, empties) {
		t.Fatal("run of empty assignments reported as a secret")
	}
	// The empty-assignment walk only runs on Dockerfile text.
	if found, _ := bundleScanTextMatchCtx(context.Background(), bundleCredentialAssignment, empties, true); found {
		t.Fatal("run of empty assignments in a Dockerfile reported as a secret")
	}
	if found, _ := bundleScanTextMatchCtx(context.Background(), bundleCredentialAssignment, line+"API_TOKEN=9f8e7d6c5b4a3210", true); !found {
		t.Fatal("literal after a run of empty assignments in a Dockerfile not found")
	}
	if kind := scanBundleTextMode(context.Background(), BundleItemRef{BundleAssetSandbox, "s"}, "dockerfile.content", line, 0, true); len(kind) != 0 {
		t.Fatalf("Dockerfile findings = %+v, want none", kind)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("scan took %v, want linear time", d)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if found, cancelled := bundleScanTextMatchCtx(ctx, bundleCredentialAssignment, line, true); found || !cancelled {
		t.Fatalf("cancelled scan: found=%v cancelled=%v, want cancelled", found, cancelled)
	}
	if kind, cancelled := bundleScanLine(ctx, line, true); kind != "" || !cancelled {
		t.Fatalf("cancelled line scan: kind=%q cancelled=%v, want cancelled", kind, cancelled)
	}
}

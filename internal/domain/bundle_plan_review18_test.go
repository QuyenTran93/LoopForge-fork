package domain

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// Review e661c869 F6: a hook matcher is capped by the field size check, and
// the matcher note reads each matcher once, whatever the number of renames.
func TestBundleHookMatcherScanIsBounded(t *testing.T) {
	b := planTestBundle(t)
	b.Assets.Agents[0].Hooks = []AgentHook{{ID: "h", Event: "PreToolUse", Matcher: "mcp__" + strings.Repeat("x", BundleImportMaxHookMatcherBytes)}}
	if msg := BundleFieldSizeError(b); !strings.Contains(msg, "hook matcher") {
		t.Fatalf("over-long matcher: %q", msg)
	}
	b.Assets.Agents[0].Hooks[0].Matcher = "mcp__" + strings.Repeat("x", BundleImportMaxHookMatcherBytes-len("mcp__"))
	if msg := BundleFieldSizeError(b); msg != "" {
		t.Fatalf("matcher at the limit: %q", msg)
	}

	// 250 renamed keys and many large matchers: one pass per matcher.
	agent := AgentDefinition{ID: "a"}
	ids := map[BundleItemRef]string{}
	for i := range 250 {
		key := fmt.Sprintf("k%d", i)
		agent.MCPServers = append(agent.MCPServers, key)
		ids[BundleItemRef{BundleAssetMCP, key}] = key + "-copy"
	}
	matcher := strings.Repeat("mcp__z.", BundleImportMaxHookMatcherBytes/len("mcp__z."))
	for i := range 2000 {
		agent.Hooks = append(agent.Hooks, AgentHook{ID: fmt.Sprint(i), Matcher: matcher})
	}
	start := time.Now()
	if note := bundleHookMatcherNote(agent, ids); note != "" {
		t.Fatalf("note = %q", note)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("matcher scan took %v", d)
	}
}

// Review e661c869 F8: only the server segment between mcp__ and the next "__"
// is compared, and a single '_' is part of a key.
func TestBundleHookMatcherNoteComparesServerSegment(t *testing.T) {
	renames := map[string]string{"gh": "gh2", "jira": "jira2"}
	for matcher, want := range map[string]string{
		"mcp__jira__jira_get_issue":    "",
		"mcp__my_gh__x":                "",
		"mcp__other__gh":               "",
		"mcp__ghost__x":                "",
		"mcp__gh__create_issue":        "",
		"mcp__(gh|jira)__.*":           "gh,jira",
		"mcp__gh.*":                    "gh",
		"mcp__gh":                      "gh",
		"Bash|mcp__x__y|mcp__(gh)__.*": "gh",
	} {
		if got := strings.Join(bundleMatcherUnremappedKeys(matcher, renames), ","); got != want {
			t.Errorf("%q: got %q, want %q", matcher, got, want)
		}
	}
}

// Review e661c869 F7: over the credential text cap a stdio server with an
// install script keeps a line naming its command.
func TestCappedCredentialLinesKeepInstallScriptDestination(t *testing.T) {
	var creds []BundleRequirement
	for s := range 400 {
		env := map[string]string{}
		for l := range 30 {
			env[fmt.Sprintf("SECRET_%02d_%s", l, strings.Repeat("n", 60))] = fmt.Sprintf("${secret:S%d_%s}", l, strings.Repeat("v", 60))
		}
		creds = append(creds, bundleMCPCredentialRequirements(MCPServerDefinition{ID: fmt.Sprintf("srv-%d", s), Transport: "stdio",
			Command: fmt.Sprintf("server-cmd-%d", s), Environment: env, InstallScript: "npm i -g thing"})...)
	}
	capped := capCredentialLines(creds)
	if len(capped) >= len(creds) {
		t.Fatalf("lines were not capped: %d", len(capped))
	}
	named := map[string]bool{}
	for _, req := range capped {
		if strings.HasPrefix(req.Detail, "installScript runs") {
			if want := "the command server-cmd-" + strings.TrimPrefix(req.AssetID, "srv-") + ":"; strings.Contains(req.Detail, want) {
				named[req.AssetID] = true
			}
		}
	}
	if len(named) != 400 {
		t.Fatalf("servers whose kept line names the command = %d", len(named))
	}
}

// Review e661c869 F9: a long install script is quoted with its total length
// and a pointer to the full script in the bundle.
func TestInstallScriptExcerptStatesOmission(t *testing.T) {
	short := "echo hi"
	if got := bundleInstallScriptExcerpt(short); got != short {
		t.Fatalf("short script: %q", got)
	}
	long := strings.Repeat("é", 450)
	got := bundleInstallScriptExcerpt(long)
	if !strings.Contains(got, "only the first 200 of 450 characters are shown") || !strings.Contains(got, "review the full installScript in the bundle") ||
		strings.Count(got, "é") != 200 {
		t.Fatalf("long script: %q", got)
	}
}

// A taken MCP install ID uses the caller's free alternate instead of failing
// the import (f-003); without one it stays forbidden.
func TestPlanBundleImportUsesMCPAlternateID(t *testing.T) {
	b := planTestBundle(t)
	state := planTestState()
	id := MCPInstallID("custom-gh", "project", "pB")
	if bases := BundleImportMCPBases(b, nil, "project", "pB"); bases[id] != "custom-gh" || len(bases) != 1 {
		t.Fatalf("bases = %v", bases)
	}
	state.MCPIDTaken[id] = true
	state.MCPIDAlternates = map[string]string{id: "mcp-custom-gh-alt-project-pB"}
	plan := PlanBundleImport(b, state, nil, nil)
	if item := planItem(t, plan, BundleAssetMCP, "gh"); !plan.OK || item.Status != BundleImportCreate || item.StoredID != "mcp-custom-gh-alt-project-pB" {
		t.Fatalf("plan ok=%v item = %+v", plan.OK, item)
	}
	if w := plan.Writes.MCPServers[0]; w.Def.ID != "mcp-custom-gh-alt-project-pB" {
		t.Fatalf("write = %+v", w.Def)
	}
	state.MCPIDTaken["mcp-custom-gh-alt-project-pB"] = true
	plan = PlanBundleImport(b, state, nil, nil)
	if plan.OK || planItem(t, plan, BundleAssetMCP, "gh").Status != BundleImportForbidden {
		t.Fatalf("taken alternate: %+v", plan.Items)
	}
}

package httpapi

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// Host-side agents keep Read/Grep/Glob for the workspace, but must not read the
// process environment, system configuration or credential files.
var requiredHostPathDenies = []string{
	"Read(//proc/**)", "Grep(//proc/**)", "Glob(//proc/**)",
	"Read(//sys/**)", "Read(//etc/**)", "Read(//run/secrets/**)", "Read(//var/run/secrets/**)",
	"Read(~/.ssh/**)", "Read(~/.git-credentials)", "Read(~/.codebuddy/**)",
}

func assertHostPathDenies(t *testing.T, where string, rules []string) {
	t.Helper()
	for _, rule := range requiredHostPathDenies {
		if !slices.Contains(rules, rule) {
			t.Fatalf("%s misses %s: %q", where, rule, rules)
		}
	}
	for _, rule := range rules {
		if rule == "Read" || rule == "Grep" || rule == "Glob" {
			t.Fatalf("%s denies %s entirely: %q", where, rule, rules)
		}
	}
}

func TestNativeToolSettingsDenyHostSecretPaths(t *testing.T) {
	files, err := writeAgentToolFiles(t.TempDir(), strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(files.Cleanup)
	raw, err := os.ReadFile(files.Settings)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Permissions struct {
			Deny []string `json:"deny"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	assertHostPathDenies(t, "settings.json", doc.Permissions.Deny)
	if !slices.Contains(doc.Permissions.Deny, "Bash") {
		t.Fatalf("settings.json lost tool denies: %q", doc.Permissions.Deny)
	}
}

func TestHostSideCommandsDenySecretPaths(t *testing.T) {
	files, err := writeAgentToolFiles(t.TempDir(), strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(files.Cleanup)
	assistant, err := prepareAssistantCommand(assistantCommandOpts{Bin: "codebuddy", Config: files.MCPConfig, Settings: files.Settings, Prompt: "hi", Native: true})
	if err != nil {
		t.Fatal(err)
	}
	denied, _ := argvFlagValue(assistant.Argv, "--disallowedTools")
	assertHostPathDenies(t, "assistant argv", strings.Split(denied, ","))

	report, err := prepareAssistantCommand(assistantCommandOpts{Bin: "codebuddy", Config: files.MCPConfig, Settings: files.Settings, Prompt: "hi", Native: true, ReportOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	denied, _ = argvFlagValue(report.Argv, "--disallowedTools")
	if !slices.Contains(strings.Split(denied, ","), "Read") || !slices.Contains(strings.Split(denied, ","), "Read(//proc/**)") {
		t.Fatalf("report deny = %q", denied)
	}

	clarify, err := prepareClarifyCommandWith(clarifyCommandOpts{Bin: "codebuddy", Model: "m", Prompt: "hi", Native: true, MCPConfig: files.MCPConfig, Settings: files.Settings})
	if err != nil {
		t.Fatal(err)
	}
	denied, _ = argvFlagValue(clarify.Argv, "--disallowedTools")
	assertHostPathDenies(t, "clarify argv", strings.Split(denied, ","))
}

func TestClaudeAssistantDeniesHostSecretPaths(t *testing.T) {
	root := t.TempDir()
	mcpPath := root + "/mcp.json"
	if err := os.WriteFile(mcpPath, []byte(`{"mcpServers":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	inv, err := prepareAssistantClaudeInvocation(assistantEngineInvocationOpts{Bin: "claude", Root: root, Config: mcpPath, Prompt: "hi", Model: "claude-haiku-4-5", SessionID: "s-1"})
	if err != nil {
		t.Fatal(err)
	}
	denied, _ := argvFlagValue(inv.command.Argv, "--disallowedTools")
	assertHostPathDenies(t, "claude argv", strings.Split(denied, ","))
	raw, err := os.ReadFile(root + "/claude-settings.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range requiredHostPathDenies {
		if !strings.Contains(string(raw), rule) {
			t.Fatalf("claude settings miss %s: %s", rule, raw)
		}
	}
}

package web

import (
	"encoding/json"
	"io/fs"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
	"unicode"
)

func hasHan(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return unicode.Is(unicode.Han, r) })
}

// The MCP guide keeps the Chinese original; English and Vietnamese are
// embedded translations served by request language.
func TestMCPSetupTranslationsAreEmbedded(t *testing.T) {
	zh, err := fs.ReadFile(Files, "mcp-setup.txt")
	if err != nil {
		t.Fatal(err)
	}
	if !hasHan(string(zh)) {
		t.Fatal("mcp-setup.txt must stay the Chinese original")
	}
	codeBlock := regexp.MustCompile("(?s)```[a-z]*\n.*?```")
	for _, name := range []string{"mcp-setup.en.txt", "mcp-setup.vi.txt"} {
		raw, err := fs.ReadFile(Files, name)
		if err != nil {
			t.Fatalf("%s is not embedded: %v", name, err)
		}
		text := string(raw)
		if hasHan(text) {
			t.Fatalf("%s contains Chinese text", name)
		}
		for _, want := range []string{"Cursor", "Claude Code", "CodeBuddy", "Codex", "API_TOKEN", "ENDPOINT", "tools/list", "Streamable HTTP", "agentflow"} {
			if !strings.Contains(text, want) {
				t.Fatalf("%s is missing %q", name, want)
			}
		}
		if got, want := codeBlock.FindAllString(text, -1), codeBlock.FindAllString(string(zh), -1); strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("%s must keep the commands and config snippets of mcp-setup.txt verbatim", name)
		}
	}
}

// Command titles follow VS Code NLS: %key% in package.json, Chinese moved to
// package.nls.zh-cn.json, English default and Vietnamese next to it.
func TestWorkspaceExtensionCommandTitlesUseNLS(t *testing.T) {
	dir := "extensions/agentflow-workspace/"
	raw, err := os.ReadFile(dir + "package.json")
	if err != nil {
		t.Fatal(err)
	}
	var pkg struct {
		Contributes struct {
			Commands []struct{ Command, Title string } `json:"commands"`
		} `json:"contributes"`
	}
	if err := json.Unmarshal(raw, &pkg); err != nil {
		t.Fatal(err)
	}
	if hasHan(string(raw)) {
		t.Fatal("package.json must not carry Chinese titles; use %key% and package.nls.zh-cn.json")
	}
	var keys []string
	for _, c := range pkg.Contributes.Commands {
		if !strings.HasPrefix(c.Title, "%") || !strings.HasSuffix(c.Title, "%") {
			t.Fatalf("command %s title %q is not an NLS key", c.Command, c.Title)
		}
		keys = append(keys, strings.Trim(c.Title, "%"))
	}
	sort.Strings(keys)
	bundles := map[string]map[string]string{}
	for _, name := range []string{"package.nls.json", "package.nls.vi.json", "package.nls.zh-cn.json"} {
		body, err := os.ReadFile(dir + name)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]string{}
		if err := json.Unmarshal(body, &m); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var got []string
		for k, v := range m {
			if strings.TrimSpace(v) == "" {
				t.Fatalf("%s: empty value for %s", name, k)
			}
			got = append(got, k)
		}
		sort.Strings(got)
		if strings.Join(got, ",") != strings.Join(keys, ",") {
			t.Fatalf("%s keys %v do not match package.json %v", name, got, keys)
		}
		bundles[name] = m
	}
	if got := bundles["package.nls.zh-cn.json"]["agentflow.newTerminal.title"]; got != "新建任务终端" {
		t.Fatalf("the Chinese title must move verbatim, got %q", got)
	}
	for _, name := range []string{"package.nls.json", "package.nls.vi.json"} {
		for k, v := range bundles[name] {
			if hasHan(v) {
				t.Fatalf("%s %s contains Chinese: %q", name, k, v)
			}
		}
	}
}

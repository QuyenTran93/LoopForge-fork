package domain

import "testing"

// Renaming an MCP server rewrites the role hook matchers that name its tools
// (mcp__<key>__...), so the hooks keep matching; other matchers are kept.
func TestRemapBundleIDsRewritesHookMatchersOnMCPRename(t *testing.T) {
	a := BundleAssets{
		Agents: []AgentDefinition{{ID: "a1", MCPServers: []string{"gh", "jira"}, Hooks: []AgentHook{
			{ID: "h1", Event: "PreToolUse", Matcher: "mcp__gh__create_issue"},
			{ID: "h2", Event: "PreToolUse", Matcher: "Bash|mcp__gh__.*|mcp__jira__search"},
			{ID: "h3", Event: "PreToolUse", Matcher: "mcp__ghost__x"},
		}}},
		MCPServers: []MCPServerDefinition{{ID: "gh", Key: "gh"}, {ID: "jira", Key: "jira"}},
	}
	out := RemapBundleIDs(a, map[BundleItemRef]string{{Type: BundleAssetMCP, ID: "gh"}: "gh-copy"})
	hooks := out.Agents[0].Hooks
	if hooks[0].Matcher != "mcp__gh-copy__create_issue" || hooks[1].Matcher != "Bash|mcp__gh-copy__.*|mcp__jira__search" || hooks[2].Matcher != "mcp__ghost__x" {
		t.Fatalf("matchers = %q, %q, %q", hooks[0].Matcher, hooks[1].Matcher, hooks[2].Matcher)
	}
	if out.Agents[0].MCPServers[0] != "gh-copy" || a.Agents[0].Hooks[0].Matcher != "mcp__gh__create_issue" {
		t.Fatalf("remap must update the reference and leave the input alone: %+v %+v", out.Agents[0], a.Agents[0])
	}

	// Swapping two keys does not chain one rename into the other.
	swap := RemapBundleIDs(a, map[BundleItemRef]string{{Type: BundleAssetMCP, ID: "gh"}: "jira", {Type: BundleAssetMCP, ID: "jira"}: "gh"})
	if m := swap.Agents[0].Hooks[1].Matcher; m != "Bash|mcp__jira__.*|mcp__gh__search" {
		t.Fatalf("swap matcher = %q", m)
	}
}

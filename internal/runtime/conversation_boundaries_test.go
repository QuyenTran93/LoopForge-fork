package runtime

import (
	"context"
	"net"
	"strings"
	"testing"
)

func TestConversationAssetDirectoryOnlyWalksAssetAncestors(t *testing.T) {
	for _, rel := range []string{
		".", "home", "home/.claude", "home/.claude/skills", "home/.claude/skills/review",
		"home/.claude/skills/review/projects", "home/.agents/skills/sessions/tmp",
		"attachments", "attachments/a",
		// Ancestors of generated config files are walked so the file is reached.
		"home/.cursor", "home/.zcode/cli", "home/.gemini/config",
	} {
		if !ConversationAssetDirectory(rel) {
			t.Errorf("asset directory %q skipped", rel)
		}
	}
	for _, rel := range []string{
		"home/.claude/projects", "home/.codex/sessions", "home/.cache", "tmp",
		"home/.claude/skillset", "attachmentsx", "home/.zcode/cli/logs", "home/.cursor/chats",
		// A name prefix of a generated file is not its ancestor.
		"current", "home/.cursor/mc",
	} {
		if ConversationAssetDirectory(rel) {
			t.Errorf("native directory %q walked", rel)
		}
	}
}

func TestConversationAssetFilesAndRewrites(t *testing.T) {
	for _, c := range []struct {
		rel              string
		allowed, rewrite bool
	}{
		{"home/.claude/skills/review/SKILL.md", true, false},
		{"attachments/a/source.pdf", true, false},
		{"current-mcp.json", true, true},
		{"home/.zcode/cli/config.json", true, true},
		{"codebuddy-system.md", true, true},
		{"nested/codebuddy-system.md", false, false},
		{"home/.claude/skills", false, false},
		{"home/.claude/projects/journal.jsonl", false, false},
		{"home/.zcode/cli/credentials.json", false, false},
		{"attachments", false, false},
	} {
		allowed, rewrite := ConversationAsset(c.rel)
		if allowed != c.allowed || rewrite != c.rewrite {
			t.Errorf("ConversationAsset(%q) = %v/%v, want %v/%v", c.rel, allowed, rewrite, c.allowed, c.rewrite)
		}
	}
}

func TestConversationDockerAccessRejectsUnsafeOverrides(t *testing.T) {
	for _, c := range []struct{ host, network string }{
		{"evil/host", "net"},
		{`evil\host`, "net"},
		{"host\nx", "net"},
		{"host", "ne\rt"},
	} {
		t.Setenv("AGENTFLOW_CONVERSATION_RELAY_HOST", c.host)
		t.Setenv("AGENTFLOW_CONVERSATION_DOCKER_NETWORK", c.network)
		if _, _, err := conversationDockerAccess(context.Background()); err == nil {
			t.Errorf("host %q network %q accepted", c.host, c.network)
		}
	}
	t.Setenv("AGENTFLOW_CONVERSATION_RELAY_HOST", " relay.internal ")
	t.Setenv("AGENTFLOW_CONVERSATION_DOCKER_NETWORK", " loopforge ")
	host, network, err := conversationDockerAccess(context.Background())
	if err != nil || host != "relay.internal" || network != "loopforge" {
		t.Fatalf("explicit overrides = %q %q %v", host, network, err)
	}
}

func TestConversationSetupOutputKeepsTail(t *testing.T) {
	if got := conversationSetupOutput([]byte("  short failure \n")); got != "short failure" {
		t.Fatalf("short output = %q", got)
	}
	long := strings.Repeat("a", 5000) + strings.Repeat("b", 2990) + " tail-error"
	got := conversationSetupOutput([]byte(long))
	if len(got) != 3000 || !strings.HasSuffix(got, "tail-error") || !strings.HasPrefix(got, "bbb") {
		t.Fatalf("long output kept %d bytes: %q…", len(got), got[:20])
	}
}

func TestConversationCommandForCarriesCommandSpec(t *testing.T) {
	command := CommandSpec{Argv: []string{"cli", "--model", "m"}, Provider: "codebuddy", AgentCLI: AgentCLIOptions{Model: "m"}}
	credentials := RunCredentials{}
	wire := ConversationCommandFor(command, credentials)
	if strings.Join(wire.Argv, " ") != "cli --model m" || wire.Provider != "codebuddy" || wire.AgentCLI.Model != "m" || wire.Interactive {
		t.Fatalf("wire command = %+v", wire)
	}
	command.Stdin = strings.NewReader("prompt")
	if !ConversationCommandFor(command, credentials).Interactive {
		t.Fatal("stdin command not marked interactive")
	}
}

// stubConversationHostNetwork pins the platform to the host (not a container)
// and fixes the default route address; an empty relayIP means no route.
func stubConversationHostNetwork(t *testing.T, relayIP string, probed *bool) {
	t.Helper()
	previousContainer, previousRoute := conversationPlatformInContainer, conversationDefaultRouteIPv4
	conversationPlatformInContainer = func() bool { return false }
	conversationDefaultRouteIPv4 = func() net.IP {
		if probed != nil {
			*probed = true
		}
		return net.ParseIP(relayIP)
	}
	t.Cleanup(func() {
		conversationPlatformInContainer, conversationDefaultRouteIPv4 = previousContainer, previousRoute
	})
}

func TestConversationDockerAccessRootlessHost(t *testing.T) {
	for _, tc := range []struct {
		name       string
		rootless   bool
		override   string
		relayIP    string
		wantHost   string
		wantError  bool
		wantProbed bool
	}{
		{name: "rootless honours explicit relay host", rootless: true, override: "relay.internal", relayIP: "192.168.1.20", wantHost: "relay.internal"},
		{name: "rootless advertises the default route address", rootless: true, relayIP: "192.168.1.20", wantHost: "192.168.1.20", wantProbed: true},
		{name: "rootless without a default route fails clearly", rootless: true, wantError: true, wantProbed: true},
		{name: "rootful keeps host.docker.internal", relayIP: "192.168.1.20", wantHost: "host.docker.internal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubDockerDaemonRootless(t, tc.rootless)
			probed := false
			stubConversationHostNetwork(t, tc.relayIP, &probed)
			t.Setenv("AGENTFLOW_CONVERSATION_RELAY_HOST", tc.override)
			t.Setenv("AGENTFLOW_CONVERSATION_DOCKER_NETWORK", "")
			host, network, err := conversationDockerAccess(t.Context())
			if probed != tc.wantProbed {
				t.Fatalf("default route probed = %v, want %v", probed, tc.wantProbed)
			}
			if tc.wantError {
				if err == nil || !strings.Contains(err.Error(), "AGENTFLOW_CONVERSATION_RELAY_HOST") {
					t.Fatalf("error = %v, want one naming AGENTFLOW_CONVERSATION_RELAY_HOST (host %q)", err, host)
				}
				return
			}
			if err != nil || host != tc.wantHost || network != "" {
				t.Fatalf("conversationDockerAccess = %q %q %v, want %q", host, network, err, tc.wantHost)
			}
		})
	}
}

func TestRootlessRelayIPv4AcceptsOnlyGlobalUnicastIPv4(t *testing.T) {
	for _, tc := range []struct {
		ip   net.IP
		want string
	}{
		{net.ParseIP("192.168.1.20"), "192.168.1.20"},
		{net.ParseIP("10.0.0.5"), "10.0.0.5"},
		{net.ParseIP("127.0.0.1"), ""},
		{net.ParseIP("169.254.1.1"), ""},
		{net.ParseIP("0.0.0.0"), ""},
		{net.ParseIP("2001:db8::1"), ""},
		{nil, ""},
	} {
		got, err := rootlessRelayIPv4(tc.ip)
		if got != tc.want || (tc.want == "") != (err != nil) {
			t.Errorf("rootlessRelayIPv4(%v) = %q %v, want %q", tc.ip, got, err, tc.want)
		}
	}
}

package runtime

import (
	"slices"
	"strings"
	"testing"
)

func TestControlledBaseEnvironmentDropsControlPlaneSecrets(t *testing.T) {
	base := []string{
		"PATH=/bin",
		"HOME=/home/agentflow",
		"AGENTFLOW_SOURCE_ROOT=/src",
		"AGENTFLOW_MANAGED_CLI_ROOT=/cli",
		"AGENTFLOW_SESSION_SECRET=s",
		"AGENTFLOW_MYSQL_DSN=user:pass@tcp(db)/agentflow",
		"AGENTFLOW_IDENTITY_HEADER_SECRET=h",
		"AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN=b",
		"LOOPFORGE_KNOWLEDGE_SECRET_KEY=k",
		"AGENTFLOW_CREDENTIAL_KEYS=v1:a2V5",
		"LOOPFORGE_OTHER_KEYS=v1:b3RoZXI=",
		"AGENTFLOW_CONTROL_TOKEN=c",
		"AGENTFLOW_GIT_HTTP_PASSWORD=p",
		"AGENTFLOW_GONGFENG_OAUTH_CLIENT_SECRET=o",
		"LOOPFORGE_OAUTH_TENCENT_DOCS_CLIENT_SECRET=o",
		"AGENTFLOW_CLI_API_KEY=a",
		"AGENTFLOW_SOME_CREDENTIALS=c",
		"agentflow_lower_token=l",
		"OTHER_SERVICE_TOKEN=kept",
	}
	got := controlledBaseEnvironment(base)
	want := []string{"PATH=/bin", "HOME=/home/agentflow", "AGENTFLOW_SOURCE_ROOT=/src", "AGENTFLOW_MANAGED_CLI_ROOT=/cli", "OTHER_SERVICE_TOKEN=kept"}
	if !slices.Equal(got, want) {
		t.Fatalf("controlledBaseEnvironment = %q, want %q", got, want)
	}
}

func TestIsSecretEnvKey(t *testing.T) {
	for key, want := range map[string]bool{
		"AGENTFLOW_SESSION_SECRET":       true,
		"AGENTFLOW_MYSQL_DSN":            true,
		"LOOPFORGE_KNOWLEDGE_SECRET_KEY": true,
		"AGENTFLOW_MCP_TOKEN":            true,
		"AGENTFLOW_ADMIN_PASSWORD":       true,
		"AGENTFLOW_CREDENTIAL_KEYS":      true,
		"AGENTFLOW_SOURCE_ROOT":          false,
		"AGENTFLOW_TOKEN_TTL":            false,
		"LOOPFORGE_KNOWLEDGE_DIR":        false,
		"GITHUB_TOKEN":                   false,
		"":                               false,
	} {
		if got := isSecretEnvKey(key); got != want {
			t.Errorf("isSecretEnvKey(%q) = %v, want %v", key, got, want)
		}
	}
}

// Overlays are applied after the base filter, so a secret the runtime hands to
// the child on purpose still arrives.
func TestAppendEnvironmentKeepsOverlaySecrets(t *testing.T) {
	env := appendEnvironment(controlledBaseEnvironment([]string{"PATH=/bin", "AGENTFLOW_MCP_TOKEN=parent"}), map[string]string{"AGENTFLOW_MCP_TOKEN": "session"})
	if !slices.Contains(env, "AGENTFLOW_MCP_TOKEN=session") || slices.Contains(env, "AGENTFLOW_MCP_TOKEN=parent") {
		t.Fatalf("env=%q", env)
	}
	if !strings.Contains(strings.Join(env, "\n"), "PATH=/bin") {
		t.Fatalf("env=%q", env)
	}
}

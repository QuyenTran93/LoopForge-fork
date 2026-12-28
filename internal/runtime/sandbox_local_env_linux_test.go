//go:build linux

package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A host-side agent reading /proc/self/environ must not see control plane
// secrets inherited from the platform process.
func TestLocalSandboxExecHidesParentSecrets(t *testing.T) {
	secrets := map[string]string{
		"AGENTFLOW_SESSION_SECRET":         "session-secret-value",
		"AGENTFLOW_MYSQL_DSN":              "user:dsn-secret@tcp(db)/agentflow",
		"AGENTFLOW_IDENTITY_HEADER_SECRET": "identity-secret-value",
		"AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN": "bootstrap-secret-value",
		"LOOPFORGE_KNOWLEDGE_SECRET_KEY":   "knowledge-secret-value",
		"AGENTFLOW_CREDENTIAL_KEYS":        "v1:credential-master-key-value",
	}
	for key, value := range secrets {
		t.Setenv(key, value)
	}
	t.Setenv("AGENTFLOW_SOURCE_ROOT", "/kept-source-root")
	workspace := t.TempDir()
	sandbox := &localSandbox{id: "local-env", workspace: workspace, environment: map[string]string{"AGENTFLOW_MCP_TOKEN": "overlay-token"}}
	script := `tr '\0' '\n' < /proc/self/environ > environ.txt; env > env.txt`
	if _, err := sandbox.Exec(context.Background(), CommandSpec{Argv: []string{"/bin/sh", "-c", script}}, nil); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"environ.txt", "env.txt"} {
		raw, err := os.ReadFile(filepath.Join(workspace, name))
		if err != nil {
			t.Fatal(err)
		}
		got := string(raw)
		for key, value := range secrets {
			if strings.Contains(got, key+"=") || strings.Contains(got, value) {
				t.Fatalf("%s leaks %s:\n%s", name, key, got)
			}
		}
		if !strings.Contains(got, "AGENTFLOW_SOURCE_ROOT=/kept-source-root") || !strings.Contains(got, "AGENTFLOW_MCP_TOKEN=overlay-token") {
			t.Fatalf("%s lost expected variables:\n%s", name, got)
		}
	}
}

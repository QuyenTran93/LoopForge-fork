package httpapi

import (
	"os"
	"testing"

	"agentflow/internal/repo"
	"agentflow/internal/testutil/dockercache"
)

// Tests isolate assistant state by pointing AGENTFLOW_ASSISTANT_SESSION_DIR at
// a temporary directory. Conversation roots follow it only while
// AGENTFLOW_CONVERSATION_DIR is unset, so a value from the shell would send
// them to a real directory shared by every test.
func TestMain(m *testing.M) {
	os.Unsetenv("AGENTFLOW_CONVERSATION_DIR")
	cleanup := repo.UseSandboxVisibleTempDir()
	temp := os.TempDir()
	code := m.Run()
	cleanup()
	// Tests build cache images for Managers rooted in t.TempDir; their
	// namespaces are orphaned once the package temporary directory is gone.
	dockercache.SweepAfterMain(temp)
	os.Exit(code)
}

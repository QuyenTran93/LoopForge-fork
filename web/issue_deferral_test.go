package web

import (
	"os"
	"os/exec"
	"testing"
)

func TestIssueDeferral(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("node is required in CI")
		}
		t.Skip("node not installed")
	}
	if out, err := exec.Command(node, "issue_deferral_test.js", appBundlePath(t)).CombinedOutput(); err != nil {
		t.Fatalf("issue deferral: %v\n%s", err, out)
	}
}

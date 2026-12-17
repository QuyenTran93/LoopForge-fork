package web

import (
	"os/exec"
	"testing"
)

func TestApprovalReworkLimitCard(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	if out, err := exec.Command(node, "approval_rework_limit_test.js", appBundlePath(t)).CombinedOutput(); err != nil {
		t.Fatalf("approval rework limit card: %v\n%s", err, out)
	}
}

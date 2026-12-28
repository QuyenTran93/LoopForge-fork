package web

import (
	"os/exec"
	"testing"
)

func TestIssueTargetBranchForm(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	if out, err := exec.Command(node, "issue_target_branch_test.js", appBundlePath(t)).CombinedOutput(); err != nil {
		t.Fatalf("issue target branch form: %v\n%s", err, out)
	}
}

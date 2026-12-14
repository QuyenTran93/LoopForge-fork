package web

import (
	"os/exec"
	"testing"
)

func TestRefreshSOPRewindDialog(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	if out, err := exec.Command(node, "refresh_sop_rewind_test.js", appBundlePath(t)).CombinedOutput(); err != nil {
		t.Fatalf("refresh SOP rewind dialog: %v\n%s", err, out)
	}
}

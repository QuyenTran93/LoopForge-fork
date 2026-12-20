package web

import (
	"os/exec"
	"testing"
)

func TestBundleExportDialog(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	if out, err := exec.Command(node, "bundles_export_test.js").CombinedOutput(); err != nil {
		t.Fatalf("bundle export dialog: %v\n%s", err, out)
	}
}

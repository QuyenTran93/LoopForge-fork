package web

import (
	"os/exec"
	"testing"
)

func TestBundleImportWizard(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	if out, err := exec.Command(node, "bundles_import_test.js").CombinedOutput(); err != nil {
		t.Fatalf("bundle import wizard: %v\n%s", err, out)
	}
}

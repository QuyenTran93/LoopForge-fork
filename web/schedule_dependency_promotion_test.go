package web

import (
	"os"
	"os/exec"
	"testing"
)

func TestScheduleDependencyPromotion(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("node is required in CI")
		}
		t.Skip("node not installed")
	}
	if out, err := exec.Command(node, "schedule_dependency_promotion_test.js", appBundlePath(t)).CombinedOutput(); err != nil {
		t.Fatalf("schedule dependency promotion: %v\n%s", err, out)
	}
}

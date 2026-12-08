//go:build !linux

package runner

import "os/exec"

// processIdentity records a PID and its boot-relative start time so we can
// detect PID reuse after the original process has exited. On non-Linux
// platforms this type exists only for API compatibility.
type processIdentity struct {
	pid       int
	startTime string
}

// captureProcessIdentity is a no-op on non-Linux platforms.
func captureProcessIdentity(_ int) *processIdentity { return nil }

// snapshotDescendantPIDs is a no-op on non-Linux platforms.
func snapshotDescendantPIDs(_ int) map[int]string { return nil }

// killDescendantSnapshot is a no-op on non-Linux platforms.
func killDescendantSnapshot(_ *processIdentity, _ map[int]string) {}

// killDescendants is a no-op on non-Linux platforms. On Linux, this function
// walks /proc to find processes that escaped the PGID-based kill via
// setsid(); other platforms either use PID namespaces (bwrap/Docker) or do
// not support /proc-based tree walking.
func killDescendants(_ *exec.Cmd) {}

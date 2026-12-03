//go:build !linux

package runner

import "os/exec"

// killDescendants is a no-op on non-Linux platforms. On Linux, this function
// walks /proc to find processes that escaped the PGID-based kill via
// setsid(); other platforms either use PID namespaces (bwrap/Docker) or do
// not support /proc-based tree walking.
func killDescendants(_ *exec.Cmd) {}

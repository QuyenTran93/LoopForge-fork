//go:build !linux

package runner

// descendantProc holds the PID and start time of a process found during a
// /proc tree walk. On non-Linux platforms this type exists for compilation
// but the functions are no-ops.
type descendantProc struct {
	pid       int
	startTime uint64
}

// snapshotDescendants is a no-op on non-Linux platforms; /proc is not available.
func snapshotDescendants(_ int) []descendantProc { return nil }

// killDescendants is a no-op on non-Linux platforms.
func killDescendants(_ []descendantProc) {}

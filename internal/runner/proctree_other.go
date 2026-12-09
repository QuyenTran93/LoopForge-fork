//go:build !linux

package runner

// descendantTracker is a no-op on non-Linux platforms; /proc is not available,
// so there is no process tree to walk. macOS and Windows descendant cleanup
// are explicitly out of scope (see plan §1).
type descendantTracker struct{}

// newDescendantTracker returns an inert tracker on non-Linux platforms.
func newDescendantTracker(_ int) *descendantTracker { return &descendantTracker{} }

// start is a no-op on non-Linux platforms.
func (t *descendantTracker) start(_ <-chan struct{}) {}

// snapshotNow is a no-op on non-Linux platforms.
func (t *descendantTracker) snapshotNow() {}

// killAll is a no-op on non-Linux platforms.
func (t *descendantTracker) killAll() {}

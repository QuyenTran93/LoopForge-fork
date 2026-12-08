//go:build unix

package runner

import "syscall"

// mkfifoForTest creates a named pipe (FIFO) at path on unix-like systems so the
// gate reader hardening test can verify a FIFO is rejected rather than blocked on.
func mkfifoForTest(path string) error {
	return syscall.Mkfifo(path, 0o644)
}

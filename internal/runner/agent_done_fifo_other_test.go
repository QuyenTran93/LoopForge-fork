//go:build !unix

package runner

import "errors"

// mkfifoForTest is unsupported off unix; the caller skips the FIFO case.
func mkfifoForTest(string) error {
	return errors.New("mkfifo not supported on this platform")
}

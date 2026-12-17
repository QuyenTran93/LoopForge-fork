// Package dockercache keeps real-Docker tests from leaking agentflow-cache
// tags. Every runtime.Manager root owns a cache namespace; a test root is
// deleted when the test ends, so its tags would otherwise never be reclaimed.
package dockercache

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"agentflow/internal/runtime"
)

// IsolateTempDir creates a temporary directory under base (the current
// directory when empty), points TMPDIR at it and removes it after the test.
// Cache tags built for Managers rooted inside it are removed afterwards with a
// plain `docker rmi <tag>`. Local Docker VMs such as Colima share the checkout
// but may not share the OS temporary directory, hence the configurable base.
func IsolateTempDir(t testing.TB, base, pattern string) string {
	t.Helper()
	if base == "" {
		base = "."
	}
	base, err := filepath.Abs(base)
	if err != nil {
		t.Fatal(err)
	}
	temp, err := os.MkdirTemp(base, pattern)
	if err != nil {
		t.Fatal(err)
	}
	// Cleanups run last-in first-out: the sweep is registered first so it runs
	// after the directory (and every t.TempDir below it) has been deleted.
	RemoveTagsUnder(t, temp)
	t.Cleanup(func() { _ = os.RemoveAll(temp) })
	t.Setenv("TMPDIR", temp)
	return temp
}

// RemoveTagsUnder registers a cleanup that removes cache tags whose namespace
// root was under dir and no longer exists. Register it before the cleanup that
// deletes dir. Tags still used by a container are kept.
func RemoveTagsUnder(t testing.TB, dir string) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		result, err := runtime.SweepOrphanedCacheImages(ctx, runtime.CacheSweepOptions{AllowedRoots: []string{dir}})
		if err != nil {
			t.Logf("remove test Docker cache tags: %v", err)
		}
		if len(result.Removed) > 0 {
			t.Logf("removed test Docker cache tags: %v", result.Removed)
		}
	})
}

// SweepAfterMain removes cache tags whose namespace root was under dir and no
// longer exists. TestMain calls it after m.Run and after the package temporary
// directory has been deleted, so tags built by any test of the package (also
// those not using IsolateTempDir, such as engine fixtures rooted in
// t.TempDir) are reclaimed. Tags still used by a container are kept.
func SweepAfterMain(dir string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	result, err := runtime.SweepOrphanedCacheImages(ctx, runtime.CacheSweepOptions{AllowedRoots: []string{dir}})
	if err != nil {
		fmt.Fprintf(os.Stderr, "remove test Docker cache tags: %v\n", err)
	}
	if len(result.Removed) > 0 {
		fmt.Fprintf(os.Stderr, "removed %d test Docker cache tags (%d bytes)\n", len(result.Removed), result.ReclaimedBytes)
	}
}

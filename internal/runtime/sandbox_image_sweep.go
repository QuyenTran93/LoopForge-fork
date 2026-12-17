package runtime

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Labels written by every cache build. They let a sweep recognise LoopForge
// cache tags and find the root that owned the namespace.
const (
	dockerCacheLabel          = "io.loopforge.cache"
	dockerCacheNamespaceLabel = "io.loopforge.cache.ns"
	dockerCacheRootLabel      = "io.loopforge.cache.root"
	dockerCacheHostLabel      = "io.loopforge.cache.host"
)

// CacheSweepOptions bounds which orphaned namespaces a sweep may remove.
type CacheSweepOptions struct {
	// AllowedRoots lists directories on this host. Only tags whose labelled
	// root lies at or below one of them are candidates; an empty list removes
	// nothing. This keeps a sweep away from namespaces of platforms whose
	// workspace lives elsewhere (or on another host sharing the daemon).
	AllowedRoots []string
	// Host overrides the host name compared with the build's host label.
	Host string
}

// CacheSweepResult reports one sweep.
type CacheSweepResult struct {
	// Labelled is the number of LoopForge cache tags inspected.
	Labelled int
	// Removed lists the tags removed with a plain `docker rmi <tag>`.
	Removed []string
	// ReclaimedBytes sums the sizes of images whose last tag was removed. It is
	// an upper bound: layers shared with other images stay on disk.
	ReclaimedBytes int64
}

type dockerCacheTag struct {
	root string
	host string
	size int64
}

// SweepOrphanedCacheImages removes LoopForge cache tags whose owning root no
// longer exists. A tag is removed only when it carries the cache labels, was
// built on this host, its root is under an allowed directory and is gone, no
// container (running or stopped) uses it, and no build in this process holds
// it. Each tag is removed individually without force; nothing is pruned.
func SweepOrphanedCacheImages(ctx context.Context, opts CacheSweepOptions) (CacheSweepResult, error) {
	var result CacheSweepResult
	allowed := sweepAllowedRoots(opts.AllowedRoots)
	if len(allowed) == 0 {
		return result, nil
	}
	if _, err := exec.LookPath("docker"); err != nil {
		return result, nil
	}
	host := opts.Host
	if host == "" {
		host, _ = os.Hostname()
	}
	out, err := exec.CommandContext(ctx, "docker", "images", "--format", "{{.Repository}}", "--filter", "label="+dockerCacheLabel+"=1").Output()
	if err != nil {
		return result, fmt.Errorf("docker images for cache sweep: %w", err)
	}
	seen := make(map[string]struct{})
	var failures []error
	for _, image := range strings.Fields(string(out)) {
		if _, ok := seen[image]; ok || !sweepableCacheTag(image) {
			continue
		}
		seen[image] = struct{}{}
		result.Labelled++
		tag, err := inspectDockerCacheTag(ctx, image)
		if err != nil {
			failures = append(failures, err)
			if ctx.Err() != nil {
				break
			}
			continue
		}
		if tag.host == "" || tag.host != host || !orphanedCacheRoot(tag.root, allowed) {
			continue
		}
		deleted, removed, err := removeOrphanedCacheTag(ctx, image, tag.root)
		if err != nil {
			failures = append(failures, err)
			if ctx.Err() != nil {
				break
			}
			continue
		}
		if removed {
			result.Removed = append(result.Removed, image)
			if deleted {
				result.ReclaimedBytes += tag.size
			}
		}
	}
	return result, errors.Join(failures...)
}

// Only names the cache builds itself: agentflow-cache-<ns>-<digest>, both
// 16 hex digits. The Runner's fixed namespace has no root and is never
// orphaned.
func sweepableCacheTag(image string) bool {
	rest, ok := strings.CutPrefix(image, dockerImageCachePrefix)
	if !ok || len(rest) != 33 || rest[16] != '-' {
		return false
	}
	_, nsErr := hex.DecodeString(rest[:16])
	_, digestErr := hex.DecodeString(rest[17:])
	return nsErr == nil && digestErr == nil
}

func inspectDockerCacheTag(ctx context.Context, image string) (dockerCacheTag, error) {
	format := fmt.Sprintf(`{{index .Config.Labels %q}}|{{index .Config.Labels %q}}|{{.Size}}`, dockerCacheRootLabel, dockerCacheHostLabel)
	out, err := exec.CommandContext(ctx, "docker", "image", "inspect", "--format", format, image).Output()
	if err != nil {
		return dockerCacheTag{}, fmt.Errorf("docker image inspect %s: %w", image, err)
	}
	fields := strings.Split(strings.TrimSpace(string(out)), "|")
	if len(fields) != 3 {
		return dockerCacheTag{}, fmt.Errorf("docker image inspect %s: unexpected output %q", image, out)
	}
	clean := func(v string) string {
		v = strings.TrimSpace(v)
		if v == "<no value>" {
			return ""
		}
		return v
	}
	size, _ := strconv.ParseInt(strings.TrimSpace(fields[2]), 10, 64)
	return dockerCacheTag{root: clean(fields[0]), host: clean(fields[1]), size: size}, nil
}

func sweepAllowedRoots(roots []string) []string {
	var allowed []string
	for _, root := range roots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		abs, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		allowed = append(allowed, abs)
		if resolved, err := filepath.EvalSymlinks(abs); err == nil && resolved != abs {
			allowed = append(allowed, resolved)
		}
	}
	return allowed
}

// orphanedCacheRoot reports whether root is an absolute path under an allowed
// directory that no longer exists. Any other stat error keeps the tag.
func orphanedCacheRoot(root string, allowed []string) bool {
	if root == "" || !filepath.IsAbs(root) {
		return false
	}
	root = filepath.Clean(root)
	under := false
	for _, base := range allowed {
		rel, err := filepath.Rel(base, root)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			under = true
			break
		}
	}
	if !under {
		return false
	}
	_, err := os.Lstat(root)
	return errors.Is(err, os.ErrNotExist)
}

// removeOrphanedCacheTag returns whether the image itself was deleted and
// whether the tag was removed. The lock directory lived under the deleted
// root, so the only lock that can still be held is an in-process build.
func removeOrphanedCacheTag(ctx context.Context, image, root string) (deleted, removed bool, err error) {
	dockerImageLocks.Lock()
	busy := dockerImageLocks.active[image] != nil
	dockerImageLocks.Unlock()
	if busy {
		return false, false, nil
	}
	out, err := exec.CommandContext(ctx, "docker", "ps", "-aq", "--filter", "ancestor="+image).Output()
	if err != nil {
		return false, false, fmt.Errorf("docker ps for %s: %w", image, err)
	}
	if strings.TrimSpace(string(out)) != "" {
		return false, false, nil
	}
	// The root may have been recreated since the listing.
	if _, statErr := os.Lstat(root); !errors.Is(statErr, os.ErrNotExist) {
		return false, false, nil
	}
	out, err = exec.CommandContext(ctx, "docker", "rmi", image).CombinedOutput()
	if err != nil {
		if strings.Contains(strings.ToLower(string(out)), "no such image") {
			return false, false, nil
		}
		return false, false, fmt.Errorf("docker rmi %s: %w: %s", image, err, strings.TrimSpace(string(out)))
	}
	return strings.Contains(string(out), "Deleted:"), true, nil
}

package runtime

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

// installSweepFakeDocker serves `docker images`, `image inspect`, `ps` and
// `rmi` from files so a sweep can be exercised without a daemon.
//   - tags: the labelled repositories `docker images` lists
//   - inspect/<tag>: the `image inspect` output for a tag
//   - busy: tags used by a container
//   - shared: tags whose image still has another tag (rmi only untags)
func installSweepFakeDocker(t *testing.T) (dir, logFile string) {
	t.Helper()
	dir = t.TempDir()
	bin := t.TempDir()
	logFile = filepath.Join(dir, "docker.log")
	script := `#!/bin/sh
dir="` + dir + `"
printf '%s\n' "$*" >> "$dir/docker.log"
case "$1" in
images) cat "$dir/tags" 2>/dev/null; exit 0 ;;
image) eval "tag=\${$#}"; cat "$dir/inspect/$tag" 2>/dev/null || { echo "Error: No such image: $tag" >&2; exit 1; }; exit 0 ;;
ps) tag="${4#ancestor=}"; if grep -qx "$tag" "$dir/busy" 2>/dev/null; then echo c1; fi; exit 0 ;;
rmi)
  if [ "$#" -ne 2 ]; then echo "unexpected rmi flags" >&2; exit 2; fi
  echo "Untagged: $2:latest"
  if ! grep -qx "$2" "$dir/shared" 2>/dev/null; then echo "Deleted: sha256:0123"; fi
  exit 0 ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "inspect"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir, logFile
}

type sweepFakeImage struct {
	tag, root, host, size string
	busy, shared          bool
}

func writeSweepFakeImages(t *testing.T, dir string, images []sweepFakeImage) {
	t.Helper()
	var tags, busy, shared []string
	for _, image := range images {
		tags = append(tags, image.tag)
		root, host := image.root, image.host
		if root == "" {
			root = "<no value>"
		}
		if host == "" {
			host = "<no value>"
		}
		if err := os.WriteFile(filepath.Join(dir, "inspect", image.tag), []byte(root+"|"+host+"|"+image.size+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if image.busy {
			busy = append(busy, image.tag)
		}
		if image.shared {
			shared = append(shared, image.tag)
		}
	}
	for name, lines := range map[string][]string{"tags": tags, "busy": busy, "shared": shared} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSweepOrphanedCacheImagesRemovesOnlyOrphanedNamespaces(t *testing.T) {
	dir, logFile := installSweepFakeDocker(t)
	allowed := t.TempDir()
	live := filepath.Join(allowed, "live")
	if err := os.Mkdir(live, 0o700); err != nil {
		t.Fatal(err)
	}
	gone := func(name string) string { return filepath.Join(allowed, name) }
	host, _ := os.Hostname()
	tag := func(ns string) string { return dockerImageCachePrefix + ns + "-8e28bb4331aaf02d" }
	orphan, orphanShared := tag("0000000000000001"), tag("0000000000000002")
	locked := tag("0000000000000009")
	writeSweepFakeImages(t, dir, []sweepFakeImage{
		{tag: orphan, root: gone("a"), host: host, size: "100"},
		{tag: orphanShared, root: gone("b"), host: host, size: "70", shared: true},
		{tag: tag("0000000000000003"), root: gone("c"), host: host, size: "1", busy: true},
		{tag: tag("0000000000000004"), root: live, host: host, size: "1"},
		{tag: tag("0000000000000005"), root: "/elsewhere/platform", host: host, size: "1"},
		{tag: tag("0000000000000006"), root: gone("d"), host: "another-host", size: "1"},
		{tag: tag("0000000000000007"), host: host, size: "1"},
		{tag: tag("0000000000000008"), root: gone("e"), size: "1"},
		{tag: locked, root: gone("f"), host: host, size: "1"},
		{tag: runnerDockerImagePrefix + "8e28bb4331aaf02d", host: host, size: "1"},
		{tag: legacyDockerImagePrefix + "8e28bb4331aaf02d", root: gone("g"), host: host, size: "1"},
		{tag: "unrelated-app", root: gone("h"), host: host, size: "1"},
	})
	unlock, err := lockDockerImage(t.Context(), locked)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	result, err := SweepOrphanedCacheImages(t.Context(), CacheSweepOptions{AllowedRoots: []string{allowed}})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(result.Removed)
	if !slices.Equal(result.Removed, []string{orphan, orphanShared}) {
		t.Fatalf("removed %v", result.Removed)
	}
	if result.ReclaimedBytes != 100 || result.Labelled != 9 {
		t.Fatalf("result = %+v", result)
	}
	logged, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logged), "images --format {{.Repository}} --filter label=io.loopforge.cache=1\n") {
		t.Fatalf("unexpected listing:\n%s", logged)
	}
	if got := regexp.MustCompile(`(?m)^rmi .*$`).FindAllString(string(logged), -1); len(got) != 2 || slices.ContainsFunc(got, func(line string) bool { return strings.Contains(line, "-f") }) {
		t.Fatalf("unexpected removals: %v", got)
	}
	if strings.Contains(string(logged), "prune") {
		t.Fatalf("sweep must never prune:\n%s", logged)
	}
}

func TestSweepOrphanedCacheImagesNeedsAllowedRoots(t *testing.T) {
	dir, logFile := installSweepFakeDocker(t)
	host, _ := os.Hostname()
	writeSweepFakeImages(t, dir, []sweepFakeImage{{tag: dockerImageCachePrefix + "0000000000000001-8e28bb4331aaf02d", root: "/gone/root", host: host, size: "1"}})
	result, err := SweepOrphanedCacheImages(context.Background(), CacheSweepOptions{})
	if err != nil || len(result.Removed) != 0 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if _, err := os.Stat(logFile); !os.IsNotExist(err) {
		t.Fatal("a sweep without allowed roots must not call Docker")
	}
}

func TestDockerImageCacheBuildLabels(t *testing.T) {
	root := t.TempDir()
	cache := newDockerImageCache(root, "")
	labels := cache.buildLabels()
	ns := strings.TrimSuffix(strings.TrimPrefix(cache.prefix, dockerImageCachePrefix), "-")
	for _, want := range []string{"io.loopforge.cache=1", "io.loopforge.cache.ns=" + ns, "io.loopforge.cache.root=" + root} {
		if !slices.Contains(labels, want) {
			t.Fatalf("labels %v lack %s", labels, want)
		}
	}
	if host, err := os.Hostname(); err == nil && !slices.Contains(labels, "io.loopforge.cache.host="+host) {
		t.Fatalf("labels %v lack host", labels)
	}
	runner := dockerImageCache{}.buildLabels()
	if !slices.Contains(runner, "io.loopforge.cache.ns=runner") || slices.ContainsFunc(runner, func(l string) bool { return strings.HasPrefix(l, dockerCacheRootLabel+"=") }) {
		t.Fatalf("runner labels = %v", runner)
	}
	args := dockerBuildArgs("img", "/ctx", labels...)
	if args[0] != "build" || args[2] != "img" || args[len(args)-1] != "/ctx" || !slices.Contains(args, "--label") {
		t.Fatalf("build args = %v", args)
	}
	if !sweepableCacheTag(cache.prefix+dockerImageDigest(domain.DockerfileDefinition{Content: "FROM scratch"})) || sweepableCacheTag(runnerDockerImagePrefix+"0123456789abcdef") {
		t.Fatal("sweepable tag detection")
	}
}

// Runners share machines with other workloads: no code path may prune Docker
// objects, and forced removal is reserved for a run's own ephemeral image.
func TestNoBroadDockerImageRemoval(t *testing.T) {
	prune := regexp.MustCompile(`"prune"`)
	forced := regexp.MustCompile(`"rmi",\s*"-f"`)
	guard := regexp.MustCompile(`ephemeralDockerImage\(|"agentflow-tmp-rt-"`)
	for _, root := range []string{"..", "../../cmd"} {
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if prune.Match(raw) {
				t.Errorf("%s runs a Docker prune", path)
			}
			lines := strings.Split(string(raw), "\n")
			for i, line := range lines {
				if !forced.MatchString(line) {
					continue
				}
				context := strings.Join(lines[max(0, i-3):i+1], "\n")
				if !guard.MatchString(context) {
					t.Errorf("%s:%d forces removal of an image that is not ephemeral", path, i+1)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

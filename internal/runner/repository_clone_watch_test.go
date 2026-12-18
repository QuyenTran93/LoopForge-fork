package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
	"agentflow/internal/procwatch"
)

// installFakeRunnerClone puts a git first on PATH whose `clone` runs
// cloneScript; every other git command goes to the real git.
func installFakeRunnerClone(t *testing.T, cloneScript string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\nfor a in \"$@\"; do\n  if [ \"$a\" = clone ]; then\n" + cloneScript + "\n  fi\ndone\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// Issue #124 on an execution machine: the clone ran with --quiet and a fixed
// 10 minute limit, so a hung transfer held preparation for the full 10 minutes
// and the error said only "signal: killed".
func TestRunnerCloneStopsAStalledTransferAndKeepsItsLastOutput(t *testing.T) {
	t.Setenv(gitwork.CloneStallEnv, "2s")
	const token = "tok-runner-secret"
	installFakeRunnerClone(t, `    echo "Receiving objects:  27% (270/1000), 2.70 MiB | 30.00 KiB/s https://x:`+token+`@github.com/a.git" >&2
    exec sleep 60`)
	repo := &domain.RunnerRepository{Name: "web", CloneURL: "https://git.example.invalid/team/web.git", GitToken: token}
	started := time.Now()
	err := cloneRepository(context.Background(), t.TempDir(), repo)
	if elapsed := time.Since(started); elapsed > 6*time.Second {
		t.Fatalf("stalled clone held preparation for %s", elapsed)
	}
	if !procwatch.Stopped(err) || !strings.Contains(err.Error(), "克隆仓库 web produced no output for 2s") || !strings.Contains(err.Error(), gitwork.CloneStallEnv) {
		t.Fatalf("stall not explained: %v", err)
	}
	if !strings.Contains(err.Error(), "Receiving objects:  27%") {
		t.Fatalf("error lacks git's last output: %v", err)
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("error leaked the token: %v", err)
	}
}

func TestRunnerCloneKeepsItsTotalLimitConfigurable(t *testing.T) {
	got := runnerCloneWatch(&domain.RunnerRepository{CloneURL: "https://github.com/Tencent/LoopForge.git"})
	if got.Timeout != 10*time.Minute || got.Stall != 5*time.Minute || got.Label != "克隆仓库 LoopForge" ||
		!got.ExtendOnOutput || got.MaxTimeout != 2*time.Hour || got.MaxTimeoutEnv != gitwork.CloneMaxTimeoutEnv {
		t.Fatalf("defaults = %+v", got)
	}
	// A transfer that keeps printing outlives its window but not the hard limit.
	t.Setenv(gitwork.CloneTimeoutEnv, "200ms")
	t.Setenv(gitwork.CloneMaxTimeoutEnv, "700ms")
	installFakeRunnerClone(t, `    while :; do echo "Receiving objects: 1%" >&2; sleep 0.05; done`)
	started := time.Now()
	err := cloneRepository(context.Background(), t.TempDir(), &domain.RunnerRepository{Name: "web", CloneURL: "https://git.example.invalid/team/web.git"})
	if elapsed := time.Since(started); elapsed < 600*time.Millisecond {
		t.Fatalf("progressing clone stopped after %s, before the hard limit", elapsed)
	}
	if !procwatch.Stopped(err) || !strings.Contains(err.Error(), "reached the 700ms hard limit") || !strings.Contains(err.Error(), gitwork.CloneMaxTimeoutEnv) {
		t.Fatalf("err = %v", err)
	}
}

// Issue: a clone over a slow link was killed at 10m0s while git was still
// receiving objects. The window now renews while progress (redrawn with \r)
// keeps arriving, so the clone finishes.
func TestRunnerCloneExtendsItsTimeoutWhileTheTransferProgresses(t *testing.T) {
	remote := bareRemoteWithBaseline(t)
	t.Setenv(gitwork.CloneTimeoutEnv, "200ms")
	installFakeRunnerClone(t, `    i=0; while [ $i -lt 12 ]; do printf "Receiving objects: %d%%\r" $((i*8)) >&2; sleep 0.05; i=$((i+1)); done
    break`)
	workspace := t.TempDir()
	if err := cloneRepository(context.Background(), workspace, &domain.RunnerRepository{CloneURL: remote, Ref: "master"}); err != nil {
		t.Fatalf("slow but progressing clone was stopped: %v", err)
	}
	if head := runGitT(t, workspace, "rev-parse", "--abbrev-ref", "HEAD"); head != "master" {
		t.Fatalf("HEAD = %s", head)
	}
}

func TestRunnerCloneFallsBackWhenDepthIsUnsupported(t *testing.T) {
	remote := bareRemoteWithBaseline(t)
	installFakeRunnerClone(t, `    for flag in "$@"; do
      if [ "$flag" = "--depth=1" ]; then
        echo "fatal: dumb http transport does not support shallow capabilities" >&2
        exit 128
      fi
    done
    break`)
	workspace := t.TempDir()
	repository := &domain.RunnerRepository{CloneURL: remote, Ref: "master", WorkBranch: "feature/generated", ShallowClone: true}
	if err := cloneRepository(t.Context(), workspace, repository); err != nil {
		t.Fatal(err)
	}
	if shallow := runGitT(t, workspace, "rev-parse", "--is-shallow-repository"); shallow != "false" {
		t.Fatalf("fallback checkout should have full history: %s", shallow)
	}
}

func TestRunnerRepositoryCacheDoesNotRetryAStoppedTransfer(t *testing.T) {
	t.Setenv(gitwork.CloneTimeoutEnv, "500ms")
	calls := filepath.Join(t.TempDir(), "clone-calls")
	t.Setenv("LOOPFORGE_TEST_CLONE_CALLS", calls)
	installFakeRunnerClone(t, `    echo clone >>"$LOOPFORGE_TEST_CLONE_CALLS"
    exec sleep 60`)
	ctx := gitwork.WithRepositoryCache(context.Background(), t.TempDir())
	repo := &domain.RunnerRepository{RepositoryID: "web", Ref: "main", CloneURL: "https://git.example.invalid/team/web.git"}
	err := cloneRepository(ctx, t.TempDir(), repo)
	if !procwatch.Stopped(err) {
		t.Fatalf("want stopped clone, got %v", err)
	}
	got, err := os.ReadFile(calls)
	if err != nil || string(got) != "clone\n" {
		t.Fatalf("clone calls = %q, err = %v", got, err)
	}
}

package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func TestEngineEnsureRemoteBranch(t *testing.T) {
	st, err := repo.OpenTest()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	e := &Engine{repo: st}
	tmp := t.TempDir()
	remote := filepath.Join(tmp, "remote.git")
	work := filepath.Join(tmp, "work")
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	for _, dir := range []string{remote, work} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	git(remote, "init", "-q", "--bare", "-b", "trunk")
	git(work, "init", "-q", "-b", "trunk")
	if err := os.WriteFile(filepath.Join(work, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(work, "add", "a.txt")
	git(work, "commit", "-q", "-m", "init")
	git(work, "push", "-q", remote, "trunk")

	repository := domain.Repository{ID: "r1", Name: "svc", LocalPath: remote, DefaultBranch: "trunk"}
	created, err := e.EnsureRemoteBranch(context.Background(), 0, repository, "feature/epic-3", "trunk")
	if err != nil || !created {
		t.Fatalf("EnsureRemoteBranch = %v, %v", created, err)
	}
	if git(remote, "rev-parse", "refs/heads/feature/epic-3") != git(remote, "rev-parse", "refs/heads/trunk") {
		t.Fatal("epic branch is not at the default branch tip")
	}
	if _, err := e.EnsureRemoteBranch(context.Background(), 0, domain.Repository{Name: "empty", DefaultBranch: "main"}, "feature/epic-3", "main"); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("repository without remote must fail naming it, got %v", err)
	}
}

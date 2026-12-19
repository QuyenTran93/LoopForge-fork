package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"agentflow/internal/domain"
)

func TestDockerSecurityOptionsRootless(t *testing.T) {
	cases := []struct {
		name   string
		output string
		want   bool
	}{
		{"rootless json", `["name=seccomp,profile=builtin","name=rootless","name=cgroupns"]`, true},
		{"rootless plain", "name=seccomp,profile=builtin\nname=rootless\n", true},
		{"rootful", `["name=apparmor","name=seccomp,profile=builtin","name=cgroupns"]`, false},
		{"empty", "", false},
		{"null", "null", false},
		{"similar name", `["name=rootlesskit"]`, false},
	}
	for _, tc := range cases {
		if got := dockerSecurityOptionsRootless(tc.output); got != tc.want {
			t.Errorf("%s: dockerSecurityOptionsRootless(%q) = %v, want %v", tc.name, tc.output, got, tc.want)
		}
	}
}

func TestDockerSandboxUserSpec(t *testing.T) {
	cases := []struct {
		name      string
		imageUser string
		euid      int
		rootless  bool
		want      string
	}{
		{"rootful default image", "", 1000, false, "1000:1001"},
		{"rootful root image", "root:root", 1000, false, "1000:1001"},
		{"rootful uid 0 image", "0", 1000, false, "1000:1001"},
		{"rootful explicit user", "node", 1000, false, ""},
		{"rootless default image", "", 1000, true, ""},
		{"rootless root image", "root", 1000, true, ""},
		{"rootless explicit user", "node", 1000, true, ""},
		{"root service", "", 0, false, ""},
	}
	for _, tc := range cases {
		if got := dockerSandboxUserSpec(tc.imageUser, tc.euid, 1001, tc.rootless); got != tc.want {
			t.Errorf("%s: dockerSandboxUserSpec = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// fakeDockerInfo installs a docker stub on PATH that answers `docker info`
// with the given SecurityOptions output.
func fakeDockerInfo(t *testing.T, output string, exitCode int) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1\" = info ]; then printf '%s' '" + output + "'; exit " + string(rune('0'+exitCode)) + "; fi\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestProbeDockerDaemonRootless(t *testing.T) {
	fakeDockerInfo(t, `["name=seccomp,profile=builtin","name=rootless"]`, 0)
	if !probeDockerDaemonRootless(context.Background()) {
		t.Fatal("rootless daemon not detected")
	}
}

func TestProbeDockerDaemonRootlessRootful(t *testing.T) {
	fakeDockerInfo(t, `["name=apparmor","name=seccomp,profile=builtin"]`, 0)
	if probeDockerDaemonRootless(context.Background()) {
		t.Fatal("rootful daemon detected as rootless")
	}
}

func TestProbeDockerDaemonRootlessFallsBackOnError(t *testing.T) {
	fakeDockerInfo(t, `name=rootless`, 1)
	if probeDockerDaemonRootless(context.Background()) {
		t.Fatal("failed docker info must fall back to rootful behaviour")
	}
}

func TestDockerSecurityOptionsRootlessIgnoresWhitespace(t *testing.T) {
	if !dockerSecurityOptionsRootless(strings.Repeat(" ", 3) + "[\"name=rootless\"]\n") {
		t.Fatal("rootless marker with surrounding whitespace not detected")
	}
}

func stubDockerDaemonRootless(t *testing.T, rootless bool) {
	t.Helper()
	previous := dockerDaemonRootless
	dockerDaemonRootless = func(context.Context) bool { return rootless }
	t.Cleanup(func() { dockerDaemonRootless = previous })
}

func TestDockerSandboxRootlessSkipsUserMapping(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("user mapping only applies to non-root services")
	}
	for _, rootless := range []bool{true, false} {
		name := "rootful"
		if rootless {
			name = "rootless"
		}
		t.Run(name, func(t *testing.T) {
			stubDockerDaemonRootless(t, rootless)
			workspace := t.TempDir()
			cvRInstallFakeDocker(t, workspace)
			argsFile := filepath.Join(t.TempDir(), "create-args")
			t.Setenv("CVR_DOCKER_CREATE_ARGS", argsFile)
			sb := &dockerSandbox{
				name:       "new-box",
				workspace:  workspace,
				profile:    domain.SandboxProfile{Driver: "docker"},
				dockerfile: domain.DockerfileDefinition{Content: "FROM scratch"},
			}
			if err := sb.BindWorkspace(t.Context()); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(argsFile)
			if err != nil {
				t.Fatalf("expected docker create: %v", err)
			}
			args := strings.Split(strings.TrimSpace(string(data)), "\n")
			hasUser := slices.Contains(args, "--user")
			hasPasswd := strings.Contains(string(data), "dst=/etc/passwd")
			if rootless && (hasUser || hasPasswd) {
				t.Fatalf("rootless Docker must not map the service user: %q", args)
			}
			if !rootless && !hasUser {
				t.Fatalf("rootful Docker must map the default image user: %q", args)
			}
		})
	}
}

func TestDockerNetworkIsolatedRunRootlessSkipsUser(t *testing.T) {
	stubDockerDaemonRootless(t, true)
	args := dockerNetworkIsolatedRunArgs("gate", t.TempDir(), "image", domain.SandboxProfile{}, dockerSandboxLimits{}, false,
		dockerSandboxUserSpec("", 1000, 1000, dockerDaemonRootless(t.Context())), CommandSpec{Argv: []string{"true"}})
	if slices.Contains(args, "--user") {
		t.Fatalf("rootless gate run must not pass --user: %q", args)
	}
}

func TestDockerSandboxRootlessReusesContainerWithoutUser(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("user mapping only applies to non-root services")
	}
	stubDockerDaemonRootless(t, true)
	workspace := t.TempDir()
	cvRInstallFakeDocker(t, workspace)
	argsFile := filepath.Join(t.TempDir(), "create-args")
	t.Setenv("CVR_DOCKER_CREATE_ARGS", argsFile)
	sb := &dockerSandbox{
		name:       "box",
		workspace:  workspace,
		profile:    domain.SandboxProfile{Driver: "docker"},
		dockerfile: domain.DockerfileDefinition{Content: "FROM scratch"},
	}
	if err := sb.BindWorkspace(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(argsFile); err == nil {
		t.Fatal("rootless Docker recreated a container that has no mapped user")
	}
	if !sb.mappedUserReady {
		t.Fatal("rootless Docker must not require a mapped passwd entry")
	}
}

func TestDockerRootlessContainerHasMappedUser(t *testing.T) {
	cases := []struct {
		name          string
		containerUser string
		imageUser     string
		euid          int
		want          bool
	}{
		{"mapped onto default image", "1000:1001", "", 1000, true},
		{"mapped onto root image", "1000:1001", "root", 1000, true},
		{"mapped onto uid 0 image", "1000:1001", "0:0", 1000, true},
		{"image declares service uid", "1000:1001", "1000:1001", 1000, false},
		{"image declares service uid only", "1000:1001", "1000", 1000, false},
		{"image declares named user", "1000:1001", "node", 1000, false},
		{"container keeps image user", "node", "node", 1000, false},
		{"container without user", "", "", 1000, false},
		{"root service", "0:1001", "", 0, false},
	}
	for _, tc := range cases {
		if got := dockerRootlessContainerHasMappedUser(tc.containerUser, tc.imageUser, tc.euid, 1001); got != tc.want {
			t.Errorf("%s: dockerRootlessContainerHasMappedUser = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestDockerSandboxRootlessExistingServiceUser(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("user mapping only applies to non-root services")
	}
	serviceUser := fmt.Sprintf("%d:%d", os.Geteuid(), os.Getegid())
	cases := []struct {
		name         string
		imageUser    string
		wantRecreate bool
	}{
		{"image declares service user", serviceUser, false},
		{"default image mapped with --user", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubDockerDaemonRootless(t, true)
			workspace := t.TempDir()
			cvRInstallFakeDocker(t, workspace)
			argsFile := filepath.Join(t.TempDir(), "create-args")
			t.Setenv("CVR_DOCKER_CREATE_ARGS", argsFile)
			t.Setenv("CVR_DOCKER_EXISTING_USER", serviceUser)
			t.Setenv("CVR_DOCKER_IMAGE_USER", tc.imageUser)
			sb := &dockerSandbox{
				name:       "box",
				workspace:  workspace,
				profile:    domain.SandboxProfile{Driver: "docker"},
				dockerfile: domain.DockerfileDefinition{Content: "FROM scratch"},
			}
			if err := sb.BindWorkspace(t.Context()); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(argsFile)
			recreated := err == nil
			if recreated != tc.wantRecreate {
				t.Fatalf("recreated = %v, want %v", recreated, tc.wantRecreate)
			}
			if recreated && slices.Contains(strings.Split(strings.TrimSpace(string(data)), "\n"), "--user") {
				t.Fatalf("rootless recreate must not pass --user: %s", data)
			}
		})
	}
}

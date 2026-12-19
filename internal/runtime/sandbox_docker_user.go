package runtime

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
)

const dockerMappedPasswd = "sandbox-passwd"

func macDockerMappedUser() string {
	if goruntime.GOOS != "darwin" || os.Geteuid() == 0 {
		return ""
	}
	return fmt.Sprintf("%d:%d", os.Geteuid(), os.Getegid())
}

// OpenSSH calls getpwuid before it reads its configuration. A Docker image
// running as the mapped Mac UID needs a matching passwd entry even if HOME is set.
func prepareDockerMappedPasswd(ctx context.Context, image, root string) (string, error) {
	args := []string{"run", "--rm", "--pull=never", "--network", "none", "--read-only", "--cap-drop=ALL",
		"--security-opt", "no-new-privileges", "--user", "0:0", "--workdir", "/", "--entrypoint", "sh",
		image, "-c", "if [ -r /etc/passwd ]; then cat /etc/passwd; fi"}
	output, err := exec.CommandContext(ctx, "docker", args...).Output()
	if err != nil {
		return "", fmt.Errorf("read Docker image user accounts: %w", err)
	}
	passwd, missing := dockerPasswdWithUser(string(output), os.Geteuid(), os.Getegid())
	if !missing {
		return "", nil
	}
	path := filepath.Join(root, dockerMappedPasswd)
	if err := writeManagedFile(root, path, []byte(passwd), 0o644); err != nil {
		return "", fmt.Errorf("prepare Docker mapped user: %w", err)
	}
	return path, nil
}

func dockerMappedUserExists(ctx context.Context, name string) (bool, error) {
	output, err := exec.CommandContext(ctx, "docker", "exec", "--workdir", "/", name, "sh", "-c",
		"if [ -r /etc/passwd ]; then cat /etc/passwd; fi").Output()
	if err != nil {
		return false, fmt.Errorf("read Docker sandbox user accounts: %w", err)
	}
	_, missing := dockerPasswdWithUser(string(output), os.Geteuid(), os.Getegid())
	return !missing, nil
}

func dockerPasswdWithUser(passwd string, uid, gid int) (string, bool) {
	names := make(map[string]bool)
	for line := range strings.SplitSeq(passwd, "\n") {
		fields := strings.SplitN(line, ":", 7)
		if len(fields) != 7 {
			continue
		}
		if candidate, err := strconv.Atoi(fields[2]); err == nil && candidate == uid {
			return passwd, false
		}
		names[fields[0]] = true
	}
	name := "loopforge-cli-" + strconv.Itoa(uid)
	for names[name] {
		name += "_"
	}
	if passwd != "" && !strings.HasSuffix(passwd, "\n") {
		passwd += "\n"
	}
	return passwd + fmt.Sprintf("%s:!:%d:%d:LoopForge CLI:/tmp:/bin/false\n", name, uid, gid), true
}

// dockerDaemonRootless reports whether the Docker daemon runs rootless. A
// rootless daemon maps container root to the service user, so the workspace
// (0700, owned by the service user) is only readable as container root: a
// host UID passed with --user maps to an unprivileged subordinate UID instead.
// Detection failures fall back to the rootful behaviour. Tests may replace it.
var dockerDaemonRootless = probeDockerDaemonRootless

func probeDockerDaemonRootless(ctx context.Context) bool {
	infoCtx, cancel := context.WithTimeout(ctx, dockerDetectTimeout)
	defer cancel()
	output, err := exec.CommandContext(infoCtx, "docker", "info", "--format", "{{json .SecurityOptions}}").Output()
	if err != nil {
		return false
	}
	return dockerSecurityOptionsRootless(string(output))
}

// dockerSecurityOptionsRootless parses `docker info` SecurityOptions output
// (JSON array or plain text) for the rootless marker.
func dockerSecurityOptionsRootless(output string) bool {
	for field := range strings.FieldsFuncSeq(output, func(r rune) bool {
		return r == '[' || r == ']' || r == '"' || r == ' ' || r == '\n' || r == '\t' || r == '\r'
	}) {
		for _, entry := range strings.Split(field, ",") {
			if strings.TrimSpace(entry) == "name=rootless" {
				return true
			}
		}
	}
	return false
}

// dockerSandboxUserSpec returns the --user value for a sandbox container, or
// "" to keep the image user. Default/root images run as the service user so
// files stay owned by it, except on a rootless daemon where container root
// already is the service user.
func dockerSandboxUserSpec(imageUser string, euid, egid int, rootless bool) string {
	if euid == 0 || rootless {
		return ""
	}
	user, _, _ := strings.Cut(strings.TrimSpace(imageUser), ":")
	if user == "" || user == "root" || user == "0" {
		return fmt.Sprintf("%d:%d", euid, egid)
	}
	return ""
}

// dockerRootlessContainerHasMappedUser reports whether an existing container
// reporting containerUser was started with an explicit --user mapping to the
// service user, rather than inheriting the USER declared by its image.
// Only default/root images ever received --user, so a container whose image
// already declares a non-root user kept that user and needs no rebuild.
func dockerRootlessContainerHasMappedUser(containerUser, imageUser string, euid, egid int) bool {
	if euid == 0 || containerUser != fmt.Sprintf("%d:%d", euid, egid) {
		return false
	}
	return dockerSandboxUserSpec(imageUser, euid, egid, false) != ""
}

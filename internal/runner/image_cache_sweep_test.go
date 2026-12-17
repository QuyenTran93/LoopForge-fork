package runner

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Runner maintenance removes cache tags of namespaces whose root was deleted
// and leaves tags in use, of live roots or outside its roots alone.
func TestRunnerSweepsOrphanedImageCacheTags(t *testing.T) {
	state := t.TempDir()
	bin := t.TempDir()
	workspace := t.TempDir()
	live := filepath.Join(workspace, "live")
	if err := os.Mkdir(live, 0o700); err != nil {
		t.Fatal(err)
	}
	host, _ := os.Hostname()
	orphan := "agentflow-cache-0000000000000001-8e28bb4331aaf02d"
	busy := "agentflow-cache-0000000000000002-8e28bb4331aaf02d"
	alive := "agentflow-cache-0000000000000003-8e28bb4331aaf02d"
	foreign := "agentflow-cache-0000000000000004-8e28bb4331aaf02d"
	roots := map[string]string{
		orphan:  filepath.Join(workspace, "gone-a"),
		busy:    filepath.Join(workspace, "gone-b"),
		alive:   live,
		foreign: "/srv/other-platform",
	}
	inspect := ""
	for tag, root := range roots {
		inspect += "  " + tag + ") echo '" + root + "|" + host + "|2570000000' ;;\n"
	}
	script := `#!/bin/sh
printf '%s\n' "$*" >> "` + state + `/docker.log"
case "$1" in
images) printf '%s\n' ` + orphan + ` ` + busy + ` ` + alive + ` ` + foreign + `; exit 0 ;;
image) eval "tag=\${$#}"; case "$tag" in
` + inspect + `  esac; exit 0 ;;
ps) [ "$4" = "ancestor=` + busy + `" ] && echo c1; exit 0 ;;
rmi) echo "Untagged: $2:latest"; echo "Deleted: sha256:0"; exit 0 ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	d := &Daemon{cfg: Config{DefaultWorkspaceRoot: workspace}}
	result := d.sweepImageCache(t.Context())
	if len(result.Removed) != 1 || result.Removed[0] != orphan || result.ReclaimedBytes != 2570000000 || result.Labelled != 4 {
		t.Fatalf("sweep result = %+v", result)
	}
	raw, err := os.ReadFile(filepath.Join(state, "docker.log"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), "rmi ") != 1 || !strings.Contains(string(raw), "rmi "+orphan+"\n") {
		t.Fatalf("unexpected docker calls:\n%s", raw)
	}
	if !strings.Contains(logs.String(), "removed 1 of 4 labelled cache tags, reclaimed up to 2570000000 bytes") {
		t.Fatalf("sweep log = %q", logs.String())
	}
}

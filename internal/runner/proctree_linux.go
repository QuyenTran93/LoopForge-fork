//go:build linux

package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// procStatEntry holds the parent PID and start time parsed from
// /proc/<pid>/stat. The start time (field 22, clock ticks since boot)
// identifies a process even after the kernel reuses its PID.
type procStatEntry struct {
	ppid      int
	startTime string
}

// parseProcStat parses a /proc/<pid>/stat line and returns the parent PID
// and start time. The comm field (field 2) is enclosed in parentheses and may
// contain spaces or additional parentheses, so parsing splits on the last ')'.
// Returns nil on any parse error.
func parseProcStat(line string) *procStatEntry {
	idx := strings.LastIndex(line, ")")
	if idx < 0 || idx+1 >= len(line) {
		return nil
	}
	// Fields after the closing paren (0-indexed):
	//   0: state   1: ppid   ...   19: starttime
	fields := strings.Fields(line[idx+1:])
	if len(fields) < 20 {
		return nil
	}
	ppid, err := strconv.Atoi(fields[1])
	if err != nil {
		return nil
	}
	return &procStatEntry{ppid: ppid, startTime: fields[19]}
}

// readProcStat reads and parses /proc/<pid>/stat relative to root.
// Returns nil if the file cannot be read (the process may have already exited).
func readProcStat(root string, pid int) *procStatEntry {
	data, err := os.ReadFile(filepath.Join(root, strconv.Itoa(pid), "stat"))
	if err != nil {
		return nil
	}
	return parseProcStat(string(data))
}

// findDescendantPIDs walks the proc filesystem at root to build the full
// parent-child tree and returns the transitive closure of descendants from
// pid. The returned map is PID -> start-time for each descendant (the root
// pid itself is excluded).
func findDescendantPIDs(root string, pid int) map[int]string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}

	type procInfo struct {
		ppid      int
		startTime string
	}
	procs := make(map[int]procInfo)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		p, err := strconv.Atoi(entry.Name())
		if err != nil || p <= 0 {
			continue
		}
		stat := readProcStat(root, p)
		if stat == nil {
			continue
		}
		procs[p] = procInfo{ppid: stat.ppid, startTime: stat.startTime}
	}

	// Transitive closure: start from pid, iteratively add any process whose
	// parent is already in the owned set, until no new processes are found.
	owned := map[int]bool{pid: true}
	for {
		grown := false
		for p, info := range procs {
			if !owned[p] && owned[info.ppid] {
				owned[p] = true
				grown = true
			}
		}
		if !grown {
			break
		}
	}

	descendants := make(map[int]string, len(owned)-1)
	for p := range owned {
		if p != pid {
			descendants[p] = procs[p].startTime
		}
	}
	return descendants
}

// killDescendants walks /proc to find all transitive descendants of the
// process started by cmd and sends SIGKILL to each. This catches processes
// that escaped the PGID-based kill by calling setsid(). The function is
// best-effort: errors reading /proc entries are silently skipped because the
// target process may have already exited.
//
// PID-reuse protection: the start time (field 22 of /proc/<pid>/stat) is
// re-read and compared before sending the signal to avoid killing a recycled
// PID.
func killDescendants(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	descendants := findDescendantPIDs("/proc", cmd.Process.Pid)
	for pid, startTime := range descendants {
		// Re-read to verify the PID has not been recycled.
		current := readProcStat("/proc", pid)
		if current == nil || current.startTime != startTime {
			continue
		}
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

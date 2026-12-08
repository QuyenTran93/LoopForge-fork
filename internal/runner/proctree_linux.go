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

// processIdentity records a PID and its boot-relative start time so we can
// detect PID reuse after the original process has exited.
type processIdentity struct {
	pid       int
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

// captureProcessIdentity reads /proc/<pid>/stat to record the PID's start
// time. This should be called right after cmd.Start() so we can later verify
// the PID has not been recycled by the kernel. Returns nil if the stat file
// cannot be read (best-effort).
func captureProcessIdentity(pid int) *processIdentity {
	stat := readProcStat("/proc", pid)
	if stat == nil {
		return nil
	}
	return &processIdentity{pid: pid, startTime: stat.startTime}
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

// snapshotDescendantPIDs walks /proc to find all transitive descendants of
// pid. This should be called while the root process is still alive (after the
// PGID signal but before Wait) so that the ppid chain is intact for processes
// that called setsid(). After Wait reaps the root, orphans are reparented to
// init and the parent chain is broken.
func snapshotDescendantPIDs(pid int) map[int]string {
	return findDescendantPIDs("/proc", pid)
}

// killDescendantSnapshot sends SIGKILL to each PID in the snapshot after
// re-reading /proc/<pid>/stat to verify the start time still matches. This
// guards against killing a recycled PID. When rootIdentity is non-nil, the
// function first checks whether the root PID itself has been recycled (which
// would mean the entire snapshot is stale); if so, it skips the kill pass.
func killDescendantSnapshot(rootIdentity *processIdentity, snapshot map[int]string) {
	if len(snapshot) == 0 {
		return
	}

	// If we have a root identity, verify the root PID has not been recycled
	// since we captured it. A recycled root means the kernel already reaped
	// the entire subtree and the snapshot PIDs may now belong to unrelated
	// processes.
	if rootIdentity != nil {
		current := readProcStat("/proc", rootIdentity.pid)
		// If the root PID is still alive but with a different start time,
		// it has been recycled — skip everything.
		if current != nil && current.startTime != rootIdentity.startTime {
			return
		}
	}

	for pid, startTime := range snapshot {
		// Re-read to verify the PID has not been recycled.
		current := readProcStat("/proc", pid)
		if current == nil || current.startTime != startTime {
			continue
		}
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// killDescendants walks /proc to find all transitive descendants of the
// process started by cmd and sends SIGKILL to each. This catches processes
// that escaped the PGID-based kill by calling setsid(). The function is
// best-effort: errors reading /proc entries are silently skipped because the
// target process may have already exited.
//
// Note: for the most reliable cleanup, prefer the two-step approach used in
// executeHostCommand: call snapshotDescendantPIDs while the parent is alive
// (before Wait), then killDescendantSnapshot after Wait. This one-shot
// function is kept for simpler call sites where the parent may still be alive.
//
// PID-reuse protection: the start time (field 22 of /proc/<pid>/stat) is
// re-read and compared before sending the signal to avoid killing a recycled
// PID.
func killDescendants(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	descendants := findDescendantPIDs("/proc", cmd.Process.Pid)
	killDescendantSnapshot(nil, descendants)
}

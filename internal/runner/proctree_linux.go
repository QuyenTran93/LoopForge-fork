//go:build linux

package runner

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// descendantProc holds the PID and start time of a process discovered during
// a /proc tree walk. The start time (field 22 from /proc/<pid>/stat, in
// clock ticks since boot) is compared before signalling to guard against
// PID reuse.
type descendantProc struct {
	pid       int
	startTime uint64
}

const defaultProcRoot = "/proc"

// snapshotDescendants walks /proc to build the transitive descendant tree
// rooted at rootPID. It returns every descendant's PID and start time so
// that the caller can kill them later with PID-reuse protection. The root
// PID itself is excluded from the result. Errors reading individual /proc
// entries are silently skipped (the process may have already exited).
//
// This MUST be called while rootPID's /proc entry still exists (i.e. before
// cmd.Wait reaps it). After Wait, setsid'd children are reparented to
// init (PPID 1) and become unfindable by tree walk.
func snapshotDescendants(rootPID int) []descendantProc {
	return snapshotDescendantsFrom(defaultProcRoot, rootPID)
}

// snapshotDescendantsFrom is the testable core: it accepts a custom proc
// root so that unit tests can supply a mock /proc filesystem.
func snapshotDescendantsFrom(procRoot string, rootPID int) []descendantProc {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil
	}

	type procInfo struct {
		ppid      int
		startTime uint64
	}

	procs := make(map[int]procInfo)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		ppid, st, err := readProcStatFrom(procRoot, pid)
		if err != nil {
			continue // process may have already exited
		}
		procs[pid] = procInfo{ppid: ppid, startTime: st}
	}

	// Build transitive closure from rootPID. This follows the same
	// algorithm as the Docker conversation supervisor's Python
	// descendants() function (internal/runtime/conversation_docker_process.go).
	owned := map[int]bool{rootPID: true}
	for {
		changed := false
		for pid, info := range procs {
			if !owned[pid] && owned[info.ppid] {
				owned[pid] = true
				changed = true
			}
		}
		if !changed {
			break
		}
	}

	// Collect descendants (root itself is excluded).
	var result []descendantProc
	for pid := range owned {
		if pid == rootPID {
			continue
		}
		if info, ok := procs[pid]; ok {
			result = append(result, descendantProc{pid: pid, startTime: info.startTime})
		}
	}
	return result
}

// killDescendants sends SIGKILL to each process in a previously captured
// snapshot. Before signalling, it re-reads the process start time from /proc
// to guard against PID reuse. Errors are silently ignored (best-effort).
func killDescendants(descendants []descendantProc) {
	killDescendantsFrom(defaultProcRoot, descendants)
}

// killDescendantsFrom is the testable core of killDescendants.
func killDescendantsFrom(procRoot string, descendants []descendantProc) {
	for _, d := range descendants {
		_, currentStart, err := readProcStatFrom(procRoot, d.pid)
		if err != nil {
			continue // process already exited
		}
		if currentStart != d.startTime {
			continue // PID has been reused by a different process
		}
		_ = syscall.Kill(d.pid, syscall.SIGKILL)
	}
}

// readProcStatFrom reads /proc/<pid>/stat from a given proc root and returns
// the parent PID (field 4) and start time (field 22, clock ticks since boot).
func readProcStatFrom(procRoot string, pid int) (ppid int, startTime uint64, err error) {
	data, err := os.ReadFile(fmt.Sprintf("%s/%d/stat", procRoot, pid))
	if err != nil {
		return 0, 0, err
	}
	return parseProcStat(string(data))
}

// parseProcStat extracts PPID (field 4) and start time (field 22) from a
// /proc/<pid>/stat line. The comm field (field 2) is enclosed in parentheses
// and may contain spaces or other special characters, so we locate the last
// ')' to skip it reliably.
//
// Field layout after the comm (0-indexed from the character after ") "):
//
//	[0]=state  [1]=ppid  [2]=pgrp  ...  [19]=starttime  ...
func parseProcStat(stat string) (ppid int, startTime uint64, err error) {
	idx := strings.LastIndex(stat, ")")
	if idx < 0 || idx+2 >= len(stat) {
		return 0, 0, fmt.Errorf("malformed stat: no closing paren")
	}
	// Fields after ") " start at field 3; ppid is field 4 (index 1),
	// starttime is field 22 (index 19).
	rest := stat[idx+2:]
	fields := strings.Fields(rest)
	if len(fields) < 20 {
		return 0, 0, fmt.Errorf("malformed stat: need ≥20 fields after comm, got %d", len(fields))
	}
	ppid, err = strconv.Atoi(fields[1])
	if err != nil {
		return 0, 0, fmt.Errorf("parse ppid: %w", err)
	}
	startTime, err = strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("parse starttime: %w", err)
	}
	return ppid, startTime, nil
}

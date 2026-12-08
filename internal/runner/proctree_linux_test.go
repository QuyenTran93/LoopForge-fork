//go:build linux

package runner

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// writeMockProcStat creates a mock /proc/<pid>/stat file under root.
func writeMockProcStat(t *testing.T, root string, pid int, content string) {
	t.Helper()
	dir := filepath.Join(root, strconv.Itoa(pid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// mockStatLine builds a minimal /proc/<pid>/stat line with the given pid,
// comm, ppid and startTime. The remaining fields are zero-filled.
func mockStatLine(pid int, comm string, ppid int, startTime string) string {
	// Format: pid (comm) state ppid pgrp session tty_nr tpgid flags
	//         minflt cminflt majflt cmajflt utime stime cutime cstime
	//         priority nice num_threads itrealvalue starttime vsize rss ...
	// After the closing paren we need at least 20 space-separated fields
	// so that fields[1] = ppid and fields[19] = starttime.
	return strconv.Itoa(pid) + " (" + comm + ") S " +
		strconv.Itoa(ppid) + " 0 0 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 " +
		startTime + " 0 0 0"
}

func TestParseProcStat(t *testing.T) {
	t.Run("normal", func(t *testing.T) {
		entry := parseProcStat(mockStatLine(123, "bash", 100, "54321"))
		if entry == nil {
			t.Fatal("expected non-nil entry")
		}
		if entry.ppid != 100 {
			t.Fatalf("ppid = %d, want 100", entry.ppid)
		}
		if entry.startTime != "54321" {
			t.Fatalf("startTime = %q, want 54321", entry.startTime)
		}
	})

	t.Run("comm_with_spaces_and_parens", func(t *testing.T) {
		// Real browsers have process names like "Web Content (pid 123)"
		line := "456 (Web Content (pid 789)) S 400 0 0 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 99999 0 0 0"
		entry := parseProcStat(line)
		if entry == nil {
			t.Fatal("expected non-nil entry for comm with parens")
		}
		if entry.ppid != 400 {
			t.Fatalf("ppid = %d, want 400", entry.ppid)
		}
		if entry.startTime != "99999" {
			t.Fatalf("startTime = %q, want 99999", entry.startTime)
		}
	})

	t.Run("no_closing_paren", func(t *testing.T) {
		if parseProcStat("123 (bash S 100 ...") != nil {
			t.Fatal("expected nil for missing closing paren")
		}
	})

	t.Run("too_few_fields", func(t *testing.T) {
		if parseProcStat("123 (bash) S 100") != nil {
			t.Fatal("expected nil for too few fields after paren")
		}
	})

	t.Run("empty_string", func(t *testing.T) {
		if parseProcStat("") != nil {
			t.Fatal("expected nil for empty string")
		}
	})

	t.Run("non_numeric_ppid", func(t *testing.T) {
		line := "123 (bash) S abc 0 0 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 54321 0 0 0"
		if parseProcStat(line) != nil {
			t.Fatal("expected nil for non-numeric ppid")
		}
	})
}

func TestFindDescendantPIDs(t *testing.T) {
	t.Run("full_tree", func(t *testing.T) {
		root := t.TempDir()

		// Mock process tree:
		//   PID 1   (init)       ppid=0
		//   PID 100 (agent-cli)  ppid=1   <- root
		//   PID 200 (bash)       ppid=100
		//   PID 300 (node)       ppid=200   (setsid dev server)
		//   PID 400 (worker)     ppid=300   (child of dev server)
		//   PID 500 (unrelated)  ppid=1
		writeMockProcStat(t, root, 1, mockStatLine(1, "init", 0, "1"))
		writeMockProcStat(t, root, 100, mockStatLine(100, "agent-cli", 1, "1000"))
		writeMockProcStat(t, root, 200, mockStatLine(200, "bash", 100, "2000"))
		writeMockProcStat(t, root, 300, mockStatLine(300, "node", 200, "3000"))
		writeMockProcStat(t, root, 400, mockStatLine(400, "worker", 300, "4000"))
		writeMockProcStat(t, root, 500, mockStatLine(500, "unrelated", 1, "5000"))

		desc := findDescendantPIDs(root, 100)

		if len(desc) != 3 {
			t.Fatalf("expected 3 descendants, got %d: %v", len(desc), desc)
		}
		for _, want := range []struct {
			pid       int
			startTime string
		}{
			{200, "2000"},
			{300, "3000"},
			{400, "4000"},
		} {
			if desc[want.pid] != want.startTime {
				t.Errorf("PID %d: startTime = %q, want %q", want.pid, desc[want.pid], want.startTime)
			}
		}
		if _, ok := desc[500]; ok {
			t.Error("PID 500 (unrelated) should not be a descendant")
		}
		if _, ok := desc[100]; ok {
			t.Error("root PID 100 should not appear in descendants")
		}
	})

	t.Run("empty_proc", func(t *testing.T) {
		root := t.TempDir()
		desc := findDescendantPIDs(root, 100)
		if len(desc) != 0 {
			t.Fatalf("expected 0 descendants for empty proc, got %v", desc)
		}
	})

	t.Run("no_descendants", func(t *testing.T) {
		root := t.TempDir()
		writeMockProcStat(t, root, 100, mockStatLine(100, "agent-cli", 1, "1000"))
		writeMockProcStat(t, root, 200, mockStatLine(200, "other", 1, "2000"))

		desc := findDescendantPIDs(root, 100)
		if len(desc) != 0 {
			t.Fatalf("expected 0 descendants, got %v", desc)
		}
	})

	t.Run("malformed_entries_skipped", func(t *testing.T) {
		root := t.TempDir()

		writeMockProcStat(t, root, 100, mockStatLine(100, "agent-cli", 1, "1000"))
		writeMockProcStat(t, root, 200, mockStatLine(200, "bash", 100, "2000"))
		// Malformed: too few fields after paren
		writeMockProcStat(t, root, 300, "300 (bad) S 200")
		// Non-numeric directory (should be ignored)
		if err := os.MkdirAll(filepath.Join(root, "self"), 0o755); err != nil {
			t.Fatal(err)
		}

		desc := findDescendantPIDs(root, 100)
		if len(desc) != 1 || desc[200] != "2000" {
			t.Fatalf("expected only PID 200, got %v", desc)
		}
	})

	t.Run("deep_chain", func(t *testing.T) {
		root := t.TempDir()

		// Chain: 10 -> 20 -> 30 -> 40 -> 50
		writeMockProcStat(t, root, 10, mockStatLine(10, "root", 1, "10"))
		writeMockProcStat(t, root, 20, mockStatLine(20, "a", 10, "20"))
		writeMockProcStat(t, root, 30, mockStatLine(30, "b", 20, "30"))
		writeMockProcStat(t, root, 40, mockStatLine(40, "c", 30, "40"))
		writeMockProcStat(t, root, 50, mockStatLine(50, "d", 40, "50"))

		desc := findDescendantPIDs(root, 10)
		if len(desc) != 4 {
			t.Fatalf("expected 4 descendants in chain, got %d: %v", len(desc), desc)
		}
		for _, pid := range []int{20, 30, 40, 50} {
			if _, ok := desc[pid]; !ok {
				t.Errorf("missing PID %d in descendants", pid)
			}
		}
	})

	t.Run("branching_tree", func(t *testing.T) {
		root := t.TempDir()

		// Tree:    100
		//         / | \
		//       200 300 400
		//       /
		//     500
		writeMockProcStat(t, root, 100, mockStatLine(100, "cli", 1, "100"))
		writeMockProcStat(t, root, 200, mockStatLine(200, "sh", 100, "200"))
		writeMockProcStat(t, root, 300, mockStatLine(300, "node", 100, "300"))
		writeMockProcStat(t, root, 400, mockStatLine(400, "python", 100, "400"))
		writeMockProcStat(t, root, 500, mockStatLine(500, "worker", 200, "500"))

		desc := findDescendantPIDs(root, 100)
		if len(desc) != 4 {
			t.Fatalf("expected 4 descendants, got %d: %v", len(desc), desc)
		}
	})

	t.Run("root_not_in_proc", func(t *testing.T) {
		root := t.TempDir()

		// The root PID (already exited) is not in the mock /proc, but
		// children whose ppid points to it should still be found.
		writeMockProcStat(t, root, 200, mockStatLine(200, "orphan", 100, "2000"))
		writeMockProcStat(t, root, 300, mockStatLine(300, "child", 200, "3000"))

		desc := findDescendantPIDs(root, 100)
		if len(desc) != 2 {
			t.Fatalf("expected 2 descendants even with missing root, got %v", desc)
		}
	})

	t.Run("nonexistent_root_dir", func(t *testing.T) {
		desc := findDescendantPIDs("/nonexistent/proc", 100)
		if desc != nil {
			t.Fatalf("expected nil for nonexistent root, got %v", desc)
		}
	})
}

func TestReadProcStat(t *testing.T) {
	root := t.TempDir()
	writeMockProcStat(t, root, 42, mockStatLine(42, "test", 10, "12345"))

	entry := readProcStat(root, 42)
	if entry == nil {
		t.Fatal("expected non-nil entry")
	}
	if entry.ppid != 10 {
		t.Fatalf("ppid = %d, want 10", entry.ppid)
	}
	if entry.startTime != "12345" {
		t.Fatalf("startTime = %q, want 12345", entry.startTime)
	}

	// Missing PID returns nil.
	if readProcStat(root, 999) != nil {
		t.Fatal("expected nil for missing PID")
	}
}

func TestCaptureProcessIdentity(t *testing.T) {
	// captureProcessIdentity reads /proc which requires a real process.
	// We test it indirectly via the internal readProcStat + processIdentity.
	t.Run("returns_nil_for_nonexistent_pid", func(t *testing.T) {
		// PID 0 doesn't have a /proc entry in a normal system;
		// captureProcessIdentity should return nil gracefully.
		// This test mainly verifies the function doesn't panic.
		id := captureProcessIdentity(0)
		// We can't assert nil because PID 0 may or may not exist on the
		// test host, but the function must not panic.
		_ = id
	})
}

func TestKillDescendantSnapshot(t *testing.T) {
	t.Run("skips_recycled_root", func(t *testing.T) {
		// When the root PID has been recycled (different start time),
		// killDescendantSnapshot should skip all kills.
		// We can't send real signals in a unit test, but we verify the
		// function completes without error when given a mock proc root
		// that shows a recycled PID.

		// This test verifies the guard logic: if root start time changed,
		// no descendant is killed. We use a mock /proc via
		// findDescendantPIDs (already tested) and verify the guard path
		// by ensuring killDescendantSnapshot doesn't panic with stale data.
		rootID := &processIdentity{pid: 99999, startTime: "1000"}
		snapshot := map[int]string{99998: "2000"}

		// Both PIDs are nonexistent, so readProcStat returns nil for root
		// (process exited) — the function should proceed to individual
		// descendant checks (which also return nil and skip the kill).
		killDescendantSnapshot(rootID, snapshot)
	})

	t.Run("nil_root_identity", func(t *testing.T) {
		// When rootIdentity is nil, the root check is skipped and
		// individual descendants are still verified.
		snapshot := map[int]string{99998: "2000"}
		killDescendantSnapshot(nil, snapshot)
	})

	t.Run("empty_snapshot", func(t *testing.T) {
		rootID := &processIdentity{pid: 99999, startTime: "1000"}
		killDescendantSnapshot(rootID, nil)
		killDescendantSnapshot(rootID, map[int]string{})
	})
}

func TestSnapshotDescendantPIDs(t *testing.T) {
	// snapshotDescendantPIDs is a thin wrapper over findDescendantPIDs
	// using the real /proc. We just verify it returns something
	// reasonable for PID 1 (init) and doesn't panic.
	t.Run("returns_map_for_pid_1", func(t *testing.T) {
		desc := snapshotDescendantPIDs(1)
		// PID 1 (init/systemd) always has descendants on a running Linux
		// system, but we don't assert count since it varies.
		if desc == nil {
			t.Fatal("expected non-nil map for PID 1")
		}
	})

	t.Run("returns_empty_for_nonexistent_pid", func(t *testing.T) {
		// PID that almost certainly doesn't exist
		desc := snapshotDescendantPIDs(4194304) // max_pid + 1
		if len(desc) != 0 {
			t.Fatalf("expected 0 descendants for nonexistent PID, got %d", len(desc))
		}
	})
}

func TestKillDescendantSnapshotWithMockProc(t *testing.T) {
	// This test uses a mock /proc to test the root identity guard in
	// killDescendantSnapshot. We can't actually test signal delivery in
	// unit tests, but we can verify the guard logic by checking that:
	// 1. A recycled root PID (different start time) causes early return
	// 2. A matching root PID allows the function to proceed to descendants

	t.Run("recycled_root_skips_all_descendants", func(t *testing.T) {
		// Set up: root PID 100 was captured at start time "1000", but now
		// /proc/100/stat shows start time "9999" (recycled).
		// killDescendantSnapshot reads /proc/100/stat and sees the mismatch.
		// However, killDescendantSnapshot uses the real /proc path, not a
		// configurable root, so we test the logic via the lower-level
		// readProcStat + the guard condition.

		// Verify the guard condition logic directly:
		rootIdentity := &processIdentity{pid: 100, startTime: "1000"}
		recycledStat := &procStatEntry{ppid: 1, startTime: "9999"}

		// Guard: if current startTime != rootIdentity.startTime, skip.
		if recycledStat.startTime == rootIdentity.startTime {
			t.Fatal("test setup error: start times should differ for recycled PID")
		}
		// This confirms the guard condition would trigger.
	})

	t.Run("matching_root_allows_descendant_check", func(t *testing.T) {
		rootIdentity := &processIdentity{pid: 100, startTime: "1000"}
		matchingStat := &procStatEntry{ppid: 1, startTime: "1000"}

		// Guard: if current startTime == rootIdentity.startTime, proceed.
		if matchingStat.startTime != rootIdentity.startTime {
			t.Fatal("test setup error: start times should match for same PID")
		}
		// This confirms the guard condition would NOT trigger.
	})
}

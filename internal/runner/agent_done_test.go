package runner

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"agentflow/internal/domain"
)

// fakeDoneClock is a hand-driven clock + ticker for exercising the detector
// goroutine deterministically. tick() delivers one tick synchronously (the send
// only returns once the run loop has received it).
type fakeDoneClock struct {
	mu  sync.Mutex
	now time.Time
	ch  chan time.Time
}

func newFakeDoneClock(start time.Time) *fakeDoneClock {
	return &fakeDoneClock{now: start, ch: make(chan time.Time)}
}

func (c *fakeDoneClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeDoneClock) set(t time.Time) {
	c.mu.Lock()
	c.now = t
	c.mu.Unlock()
}

func (c *fakeDoneClock) NewTicker(time.Duration) doneTicker { return &fakeDoneTicker{ch: c.ch} }

func (c *fakeDoneClock) tick() { c.ch <- c.Now() }

type fakeDoneTicker struct{ ch chan time.Time }

func (t *fakeDoneTicker) C() <-chan time.Time { return t.ch }
func (t *fakeDoneTicker) Stop()               {}

func closedChan() <-chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

func validGate() *domain.GateResult {
	return &domain.GateResult{Decision: "pass", Reason: "ok"}
}

// baseConfig returns a config where all three conditions are satisfied at now,
// so individual tests can flip one field to assert a negative case.
func baseConfig(start, now time.Time) agentDoneConfig {
	return agentDoneConfig{
		completed:    closedChan(),
		lastActivity: func() time.Time { return start }, // quiet since start
		readGate:     func() (*domain.GateResult, time.Time, error) { return validGate(), start, nil },
		taskStart:    start,
		grace:        10 * time.Second,
	}
}

func TestAgentDoneEvaluateFiresWhenAllThreeHold(t *testing.T) {
	t.Parallel()
	start := time.Unix(1000, 0)
	now := start.Add(30 * time.Second) // idle 30s >= grace 10s
	d := &agentDoneDetector{cfg: baseConfig(start, now)}
	reason, ok := d.evaluate(now)
	if !ok {
		t.Fatal("expected detection when all three conditions hold")
	}
	if reason.gate == nil || reason.gate.Decision != "pass" {
		t.Fatalf("reason gate=%+v", reason.gate)
	}
	if reason.waited != 30*time.Second {
		t.Fatalf("waited=%v", reason.waited)
	}
}

func TestAgentDoneEvaluateNegatives(t *testing.T) {
	t.Parallel()
	start := time.Unix(1000, 0)
	now := start.Add(30 * time.Second)

	tests := map[string]func(c *agentDoneConfig){
		"no completed": func(c *agentDoneConfig) {
			c.completed = make(chan struct{}) // never closed
		},
		"completed but no gate": func(c *agentDoneConfig) {
			c.readGate = func() (*domain.GateResult, time.Time, error) { return nil, time.Time{}, nil }
		},
		"gate parse error / partial write": func(c *agentDoneConfig) {
			c.readGate = func() (*domain.GateResult, time.Time, error) {
				return nil, time.Time{}, errors.New("unexpected end of JSON input")
			}
		},
		"stale gate (mtime < taskStart)": func(c *agentDoneConfig) {
			c.readGate = func() (*domain.GateResult, time.Time, error) {
				return validGate(), start.Add(-time.Second), nil
			}
		},
		"recent activity within grace": func(c *agentDoneConfig) {
			c.lastActivity = func() time.Time { return now.Add(-2 * time.Second) } // idle 2s < grace 10s
		},
	}

	for name, mutate := range tests {
		cfg := baseConfig(start, now)
		mutate(&cfg)
		d := &agentDoneDetector{cfg: cfg}
		if _, ok := d.evaluate(now); ok {
			t.Fatalf("%s: expected no detection", name)
		}
	}
}

func TestAgentDoneGraceRestartsOnActivity(t *testing.T) {
	t.Parallel()
	start := time.Unix(1000, 0)
	cfg := baseConfig(start, start)
	// Activity keeps happening 1s before "now"; idle never reaches grace.
	activity := start
	cfg.lastActivity = func() time.Time { return activity }
	d := &agentDoneDetector{cfg: cfg}

	now := start.Add(5 * time.Second)
	activity = now.Add(-1 * time.Second) // new output just arrived
	if _, ok := d.evaluate(now); ok {
		t.Fatal("expected countdown to restart on fresh activity")
	}
	// Once activity stops and grace elapses, it fires.
	now = activity.Add(10 * time.Second)
	if _, ok := d.evaluate(now); !ok {
		t.Fatal("expected detection after grace elapsed without activity")
	}
}

func TestAgentDoneNoopWhenNoGatePath(t *testing.T) {
	t.Parallel()
	// A task with an empty GateResultPath wires no gate reader: no-op detector.
	d := newAgentDoneDetector(agentDoneConfig{completed: closedChan(), lastActivity: time.Now, readGate: nil})
	defer d.Stop()
	if !d.noop {
		t.Fatal("expected a no-op detector when readGate is nil")
	}
	select {
	case <-d.Done():
		t.Fatal("no-op detector must never fire")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestAgentDoneDetectorFiresAtMostOnce(t *testing.T) {
	t.Parallel()
	start := time.Unix(1000, 0)
	clock := newFakeDoneClock(start)
	cfg := baseConfig(start, start)
	cfg.clock = clock
	cfg.pollInterval = time.Second

	d := newAgentDoneDetector(cfg)
	defer d.Stop()

	// Advance past grace and tick: the detector should fire.
	clock.set(start.Add(30 * time.Second))
	clock.tick()

	select {
	case reason := <-d.Done():
		if reason.gate == nil {
			t.Fatal("expected gate in reason")
		}
	case <-time.After(time.Second):
		t.Fatal("detector did not fire when conditions held")
	}

	// The goroutine has returned; Done() must not fire again.
	select {
	case <-d.Done():
		t.Fatal("detector fired more than once")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestWorkspaceGateReader(t *testing.T) {
	t.Parallel()
	workspace := t.TempDir()
	rel := "gate/attempt-1.json"
	full := filepath.Join(workspace, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}

	read := newWorkspaceGateReader(workspace, rel)

	// Missing file: error, treated as "no gate yet".
	if gate, _, err := read(); err == nil || gate != nil {
		t.Fatalf("missing gate should error: gate=%+v err=%v", gate, err)
	}

	// Half-written / invalid JSON: error, no gate.
	if err := os.WriteFile(full, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if gate, _, err := read(); err == nil || gate != nil {
		t.Fatalf("partial write should error: gate=%+v err=%v", gate, err)
	}

	// Valid gate: parsed, with a real mtime.
	if err := os.WriteFile(full, []byte(`{"decision":"pass","reason":"ok"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	gate, mtime, err := read()
	if err != nil || gate == nil || gate.Decision != "pass" {
		t.Fatalf("valid gate rejected: gate=%+v err=%v", gate, err)
	}
	if mtime.IsZero() {
		t.Fatal("expected a non-zero mtime")
	}

	// Unsafe path: refused, never reads outside the workspace.
	if gate, _, err := newWorkspaceGateReader(workspace, "../escape.json")(); err == nil || gate != nil {
		t.Fatalf("unsafe path accepted: gate=%+v err=%v", gate, err)
	}
}

// TestWorkspaceGateReaderHardening covers the three vectors the reader must
// resist at the gate path: a symlink (must not be followed), a FIFO (must not
// block on read), and an oversized file (must be rejected before it is read into
// memory). Each case must surface as (nil, err) so the detector treats it as "no
// gate yet" and never fires on a hostile file.
func TestWorkspaceGateReaderHardening(t *testing.T) {
	t.Parallel()
	validGate := []byte(`{"decision":"pass","reason":"ok"}`)

	t.Run("symlink to in-workspace file is rejected", func(t *testing.T) {
		t.Parallel()
		workspace := t.TempDir()
		target := filepath.Join(workspace, "real.json")
		if err := os.WriteFile(target, validGate, 0o644); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(workspace, "gate.json")
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		if gate, _, err := newWorkspaceGateReader(workspace, "gate.json")(); err == nil || gate != nil {
			t.Fatalf("symlink gate path accepted: gate=%+v err=%v", gate, err)
		}
	})

	t.Run("symlink escaping workspace is rejected", func(t *testing.T) {
		t.Parallel()
		outside := t.TempDir()
		target := filepath.Join(outside, "secret.json")
		if err := os.WriteFile(target, validGate, 0o644); err != nil {
			t.Fatal(err)
		}
		workspace := t.TempDir()
		link := filepath.Join(workspace, "gate.json")
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		if gate, _, err := newWorkspaceGateReader(workspace, "gate.json")(); err == nil || gate != nil {
			t.Fatalf("escaping symlink accepted: gate=%+v err=%v", gate, err)
		}
	})

	t.Run("FIFO at gate path is rejected without blocking", func(t *testing.T) {
		t.Parallel()
		workspace := t.TempDir()
		fifo := filepath.Join(workspace, "gate.json")
		if err := mkfifoForTest(fifo); err != nil {
			t.Skipf("mkfifo unsupported: %v", err)
		}
		read := newWorkspaceGateReader(workspace, "gate.json")
		// A blocking open on a writer-less FIFO would hang forever; run with a
		// deadline so the test fails loudly instead of timing out silently.
		type res struct {
			gate *domain.GateResult
			err  error
		}
		ch := make(chan res, 1)
		go func() {
			gate, _, err := read()
			ch <- res{gate, err}
		}()
		select {
		case r := <-ch:
			if r.err == nil || r.gate != nil {
				t.Fatalf("FIFO gate path accepted: gate=%+v err=%v", r.gate, r.err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("reader blocked on FIFO instead of rejecting it")
		}
	})

	t.Run("oversized file is rejected", func(t *testing.T) {
		t.Parallel()
		workspace := t.TempDir()
		full := filepath.Join(workspace, "gate.json")
		big := make([]byte, maxGateResultBytes+1)
		for i := range big {
			big[i] = 'a'
		}
		if err := os.WriteFile(full, big, 0o644); err != nil {
			t.Fatal(err)
		}
		if gate, _, err := newWorkspaceGateReader(workspace, "gate.json")(); err == nil || gate != nil {
			t.Fatalf("oversized gate accepted: gate=%+v err=%v", gate, err)
		}
	})
}

func TestAgentDoneDetectorStopPreventsFire(t *testing.T) {
	t.Parallel()
	start := time.Unix(1000, 0)
	clock := newFakeDoneClock(start)
	cfg := baseConfig(start, start)
	cfg.clock = clock
	cfg.pollInterval = time.Second

	d := newAgentDoneDetector(cfg)
	d.Stop()
	d.Stop() // idempotent

	select {
	case <-d.Done():
		t.Fatal("stopped detector must not fire")
	case <-time.After(50 * time.Millisecond):
	}
}

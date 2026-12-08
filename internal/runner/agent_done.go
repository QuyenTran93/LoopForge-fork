package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"agentflow/internal/domain"
)

// defaultAgentDonePollInterval is how often the detector re-evaluates the
// "agent is done" conditions. Polling (rather than inotify) is a deliberate,
// documented trade-off in the plan: cheap and portable, revisited only if
// measurements show it costs CPU.
const defaultAgentDonePollInterval = time.Second

// agentDoneReason carries the outcome of a positive detection. The gate is the
// parsed, validated terminal decision found at the task's GateResultPath;
// waited is how long the detector observed the CLI stay idle before firing. The
// consumer (D4's executeHostCommand / D5's sandbox path) uses the gate decision
// and waited duration for its lifecycle observation and log line — it must not
// log reason/findings.
type agentDoneReason struct {
	gate   *domain.GateResult
	waited time.Duration
}

// doneClock abstracts time so the detector can be driven by a fake clock in
// tests. The real implementation (systemDoneClock) wraps the standard library.
type doneClock interface {
	Now() time.Time
	NewTicker(d time.Duration) doneTicker
}

// doneTicker mirrors the subset of time.Ticker the detector relies on.
type doneTicker interface {
	C() <-chan time.Time
	Stop()
}

type systemDoneClock struct{}

func (systemDoneClock) Now() time.Time { return time.Now() }

func (systemDoneClock) NewTicker(d time.Duration) doneTicker {
	return &systemDoneTicker{t: time.NewTicker(d)}
}

type systemDoneTicker struct{ t *time.Ticker }

func (s *systemDoneTicker) C() <-chan time.Time { return s.t.C }
func (s *systemDoneTicker) Stop()               { s.t.Stop() }

// newWorkspaceGateReader builds the real gate reader used in production: it
// reads exactly filepath.Join(workspace, relPath) and nothing else. relPath
// must be the task's Invocation.GateResultPath and must pass
// domain.SafeWorkspaceRelPath — there is deliberately no fallback to any other
// location, so a stale or foreign gate can never trigger the detector. A
// missing file, an unsafe path, or an unparseable (possibly half-written)
// payload is returned as (nil, zero, err); the detector treats that as "no gate
// yet" and retries. On success the returned time is the file's mtime, which the
// detector checks against taskStart to reject stale results.
func newWorkspaceGateReader(workspace, relPath string) func() (*domain.GateResult, time.Time, error) {
	return func() (*domain.GateResult, time.Time, error) {
		if !domain.SafeWorkspaceRelPath(relPath) {
			return nil, time.Time{}, fmt.Errorf("unsafe gate result path %q", relPath)
		}
		full := filepath.Join(workspace, filepath.FromSlash(relPath))
		info, err := os.Stat(full)
		if err != nil {
			return nil, time.Time{}, err
		}
		raw, err := os.ReadFile(full)
		if err != nil {
			return nil, time.Time{}, err
		}
		gate, err := domain.ParseGateResult(raw)
		if err != nil {
			return nil, time.Time{}, err
		}
		return gate, info.ModTime(), nil
	}
}

// agentDoneConfig configures a detector. Keeping the gate reader and activity
// source as plain function values (rather than a concrete runner type) keeps
// the detector a pure seam: it can be reused by the conversation runner or the
// runner-managed preview path without touching the select loop in exec.go.
type agentDoneConfig struct {
	// completed closes when the protocol stream emits a terminal result event
	// (ProtocolObserver.Completed). A nil channel makes the detector a no-op.
	completed <-chan struct{}
	// lastActivity returns the wall-clock time of the most recent stdout/stderr
	// line from the CLI (eventBatcher.LastActivityTime).
	lastActivity func() time.Time
	// readGate parses the gate file at the task's GateResultPath, returning the
	// validated result and its mtime. A nil reader (no gate path, e.g. terminal
	// or mock tasks) makes the detector a no-op. Parse errors or an in-progress
	// write are reported as an error and treated as "no gate yet".
	readGate func() (*domain.GateResult, time.Time, error)
	// taskStart is the moment the task began. A gate whose mtime predates it is
	// a stale result from an earlier run and is ignored.
	taskStart time.Time
	// grace is the idle window the CLI must stay quiet for before the detector
	// fires. New stdout/stderr activity restarts the countdown.
	grace time.Duration

	// clock, when nil, defaults to the real system clock.
	clock doneClock
	// pollInterval, when zero, defaults to defaultAgentDonePollInterval.
	pollInterval time.Duration
}

// agentDoneDetector watches for the three independent conditions that together
// mean "the agent has submitted its final result and gone quiet":
//
//  1. the protocol stream closed its terminal-result channel (completed);
//  2. a valid gate exists at the task's own GateResultPath, written no earlier
//     than taskStart; and
//  3. no new stdout/stderr activity for at least grace.
//
// It emits at most once on Done() and is a pure seam: it never terminates a
// process or interprets the gate decision — that stays with D4/D5 and the
// engine respectively.
type agentDoneDetector struct {
	cfg    agentDoneConfig
	clock  doneClock
	done   chan agentDoneReason
	stop   chan struct{}
	noop   bool
	stopMu sync.Once
}

// newAgentDoneDetector constructs a detector and, unless it is a no-op, starts
// its polling goroutine. The detector is a no-op when there is nothing to watch
// (no completed channel or no gate reader, e.g. a task with an empty
// GateResultPath): Done() never fires and Stop() is safe to call.
func newAgentDoneDetector(cfg agentDoneConfig) *agentDoneDetector {
	clock := cfg.clock
	if clock == nil {
		clock = systemDoneClock{}
	}
	if cfg.pollInterval <= 0 {
		cfg.pollInterval = defaultAgentDonePollInterval
	}
	d := &agentDoneDetector{
		cfg:   cfg,
		clock: clock,
		done:  make(chan agentDoneReason, 1),
		stop:  make(chan struct{}),
	}
	if cfg.completed == nil || cfg.readGate == nil || cfg.lastActivity == nil {
		d.noop = true
		return d
	}
	go d.run()
	return d
}

// Done returns the channel that receives the single detection. A no-op detector
// returns a channel that never fires (safe to use in a select).
func (d *agentDoneDetector) Done() <-chan agentDoneReason {
	return d.done
}

// Stop halts the polling goroutine. It is idempotent and safe to call even on a
// no-op detector or after the detector has already fired.
func (d *agentDoneDetector) Stop() {
	d.stopMu.Do(func() {
		close(d.stop)
	})
}

func (d *agentDoneDetector) run() {
	ticker := d.clock.NewTicker(d.cfg.pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-d.stop:
			return
		case <-ticker.C():
			if reason, ok := d.evaluate(d.clock.Now()); ok {
				select {
				case d.done <- reason:
				case <-d.stop:
				}
				return
			}
		}
	}
}

// evaluate is a pure check of the three conditions at time now. It returns a
// reason only when all three hold; otherwise ok is false. Keeping it pure makes
// the detector testable without a real process or real time.
func (d *agentDoneDetector) evaluate(now time.Time) (agentDoneReason, bool) {
	if d.noop {
		return agentDoneReason{}, false
	}
	// 1. The protocol stream must have signalled a terminal result.
	select {
	case <-d.cfg.completed:
	default:
		return agentDoneReason{}, false
	}
	// 2. A valid, fresh gate must exist at the task's own GateResultPath. A
	// parse error (including a partially written file) or a missing gate means
	// "not yet"; we retry on the next tick.
	gate, mtime, err := d.cfg.readGate()
	if err != nil || gate == nil {
		return agentDoneReason{}, false
	}
	if mtime.Before(d.cfg.taskStart) {
		return agentDoneReason{}, false
	}
	// 3. The CLI must have stayed quiet for at least grace. New activity bumps
	// lastActivity, which shrinks idle and restarts the countdown. When no
	// activity was ever recorded, measure quiet from taskStart.
	anchor := d.cfg.lastActivity()
	if anchor.IsZero() {
		anchor = d.cfg.taskStart
	}
	idle := now.Sub(anchor)
	if idle < d.cfg.grace {
		return agentDoneReason{}, false
	}
	return agentDoneReason{gate: gate, waited: idle}, true
}

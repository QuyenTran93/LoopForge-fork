package runner

import (
	"errors"
	"io"
	"os"
	"sync"
	"testing"
	"time"
)

func TestIsBenignStreamClose(t *testing.T) {
	if !isBenignStreamClose(os.ErrClosed) {
		t.Fatal("os.ErrClosed should be ignored")
	}
	if !isBenignStreamClose(io.ErrClosedPipe) {
		t.Fatal("closed pipe should be ignored")
	}
	if !isBenignStreamClose(errors.New("read |0: file already closed")) {
		t.Fatal("linux pipe close should be ignored")
	}
	if isBenignStreamClose(errors.New("read timeout")) {
		t.Fatal("real stream errors should surface")
	}
}

// newTestBatcher creates a minimal eventBatcher for unit tests (no client or
// observer, so flush and protocol paths are unused).
func newTestBatcher() *eventBatcher {
	return &eventBatcher{taskID: "test"}
}

func TestLastActivityTime_ZeroBeforeAnyOutput(t *testing.T) {
	b := newTestBatcher()
	got := b.LastActivityTime()
	if !got.IsZero() {
		t.Fatalf("expected zero time before any output, got %v", got)
	}
}

func TestLastActivityTime_UpdatedByStdout(t *testing.T) {
	b := newTestBatcher()
	before := time.Now()
	b.addLine("stdout", "hello world")
	after := time.Now()

	got := b.LastActivityTime()
	if got.Before(before) || got.After(after) {
		t.Fatalf("lastActivity %v not in [%v, %v]", got, before, after)
	}
}

func TestLastActivityTime_UpdatedByStderr(t *testing.T) {
	b := newTestBatcher()
	before := time.Now()
	b.addLine("stderr", "some error")
	after := time.Now()

	got := b.LastActivityTime()
	if got.Before(before) || got.After(after) {
		t.Fatalf("lastActivity %v not in [%v, %v]", got, before, after)
	}
}

func TestLastActivityTime_NotUpdatedBySystemEvents(t *testing.T) {
	b := newTestBatcher()
	b.addLine("system", "cancel requested by platform")

	got := b.LastActivityTime()
	if !got.IsZero() {
		t.Fatalf("system events must not count as activity, got %v", got)
	}
}

func TestLastActivityTime_EmptyLinesIgnored(t *testing.T) {
	b := newTestBatcher()
	b.addLine("stdout", "")
	b.addLine("stderr", "")

	got := b.LastActivityTime()
	if !got.IsZero() {
		t.Fatalf("empty lines must not count as activity, got %v", got)
	}
}

func TestLastActivityTime_MonotonicallyAdvances(t *testing.T) {
	b := newTestBatcher()

	b.addLine("stdout", "first")
	t1 := b.LastActivityTime()

	// Small sleep to guarantee monotonic advancement on systems with
	// coarse time resolution.
	time.Sleep(time.Millisecond)

	b.addLine("stderr", "second")
	t2 := b.LastActivityTime()

	if !t2.After(t1) {
		t.Fatalf("expected t2 (%v) > t1 (%v)", t2, t1)
	}
}

func TestLastActivityTime_ConcurrentAccess(t *testing.T) {
	b := newTestBatcher()
	var wg sync.WaitGroup
	const writers = 10
	const lines = 100

	// Concurrent writers.
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < lines; j++ {
				b.addLine("stdout", "data")
			}
		}()
	}

	// Concurrent readers — must never panic or see a torn value.
	stop := make(chan struct{})
	var readerWg sync.WaitGroup
	readerWg.Add(1)
	go func() {
		defer readerWg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_ = b.LastActivityTime()
			}
		}
	}()

	wg.Wait()
	close(stop)
	readerWg.Wait()

	got := b.LastActivityTime()
	if got.IsZero() {
		t.Fatal("expected non-zero lastActivity after concurrent writes")
	}
}

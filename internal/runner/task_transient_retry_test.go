package runner

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func fastStartRetries(t *testing.T) {
	t.Helper()
	prev := startTaskRetryDelays
	startTaskRetryDelays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	t.Cleanup(func() { startTaskRetryDelays = prev })
}

// AC: a start that hits a database deadlock (503 from this server, 500 with
// the raw 1213 text from older servers) is retried, so the node keeps running.
func TestStartTaskRetriesTransientServerErrors(t *testing.T) {
	fastStartRetries(t)
	for _, failure := range []struct {
		status int
		body   string
	}{
		{http.StatusServiceUnavailable, `{"error":"runner_tasks.start: transient database error: deadlock retries exhausted","transient":true}`},
		{http.StatusInternalServerError, `{"error":"Error 1213 (40001): Deadlock found when trying to get lock; try restarting transaction"}`},
	} {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasSuffix(r.URL.Path, "/runners/tasks/rt-1/start") {
				t.Errorf("unexpected path %s", r.URL.Path)
			}
			if calls.Add(1) <= 2 {
				w.WriteHeader(failure.status)
				_, _ = w.Write([]byte(failure.body))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		if err := NewClient(server.URL).StartTask(context.Background(), "rt-1"); err != nil {
			t.Fatalf("HTTP %d start must be retried: %v", failure.status, err)
		}
		if calls.Load() != 3 {
			t.Fatalf("start calls = %d, want 3", calls.Load())
		}
		server.Close()
	}
}

func TestStartTaskDoesNotRetryFinalAnswersAndStopsAfterBudget(t *testing.T) {
	fastStartRetries(t)
	for _, tc := range []struct {
		status int
		body   string
		calls  int32
		want   error
	}{
		{http.StatusConflict, `{"error":"task lease lost"}`, 1, ErrTaskLeaseLost},
		{http.StatusUnauthorized, ``, 1, ErrUnauthorized},
		{http.StatusBadRequest, `{"error":"bad"}`, 1, nil},
		{http.StatusServiceUnavailable, `{"error":"deadlock","transient":true}`, int32(len(startTaskRetryDelays) + 1), nil},
	} {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		err := NewClient(server.URL).StartTask(context.Background(), "rt-1")
		server.Close()
		if err == nil || calls.Load() != tc.calls {
			t.Fatalf("HTTP %d: err=%v calls=%d want %d", tc.status, err, calls.Load(), tc.calls)
		}
		if tc.want != nil && !errors.Is(err, tc.want) {
			t.Fatalf("HTTP %d: err=%v want %v", tc.status, err, tc.want)
		}
	}
}

// AC: several consecutive transient renewal errors while the acknowledged
// lease is still valid do not cancel the task; the loop retries quickly and
// keeps the lease, then returns to the normal renewal interval.
func TestTaskLeaseSurvivesConsecutiveTransientRenewErrors(t *testing.T) {
	prev := leaseRetryBase
	leaseRetryBase = 5 * time.Millisecond
	t.Cleanup(func() { leaseRetryBase = prev })
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n <= 4 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"deadlock","transient":true}`))
			return
		}
		_ = json.NewEncoder(w).Encode(RenewResponse{LeaseUntil: time.Now().Add(time.Minute)})
	}))
	defer server.Close()
	d := &Daemon{client: NewClient(server.URL)}
	until := time.Now().Add(time.Minute)
	// The normal interval is far longer than the test: only the quick
	// transient retries can reach the later responses.
	ctx, stop := d.keepTaskLease(context.Background(), domain.RunnerTask{ID: "deadlocked-renew", LeaseUntil: &until}, time.Hour)
	defer stop()
	deadline := time.After(2 * time.Second)
	for calls.Load() < 5 {
		select {
		case <-ctx.Done():
			t.Fatalf("task cancelled after %d renewals during transient errors", calls.Load())
		case <-deadline:
			t.Fatalf("transient renewal errors were not retried quickly: %d calls", calls.Load())
		case <-time.After(time.Millisecond):
		}
	}
	time.Sleep(50 * time.Millisecond)
	if ctx.Err() != nil {
		t.Fatal("task cancelled while the lease was valid")
	}
	if calls.Load() != 5 {
		t.Fatalf("after a successful renewal the loop must wait for the normal interval: %d calls", calls.Load())
	}
}

func TestTaskLeaseStopsOnConfirmedLossAfterTransientErrors(t *testing.T) {
	prev := leaseRetryBase
	leaseRetryBase = 5 * time.Millisecond
	t.Cleanup(func() { leaseRetryBase = prev })
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) <= 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"task lease lost"}`))
	}))
	defer server.Close()
	d := &Daemon{client: NewClient(server.URL)}
	until := time.Now().Add(time.Minute)
	ctx, stop := d.keepTaskLease(context.Background(), domain.RunnerTask{ID: "lost", LeaseUntil: &until}, time.Hour)
	defer stop()
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatalf("confirmed lease loss did not stop the task (%d calls)", calls.Load())
	}
	if calls.Load() != 4 {
		t.Fatalf("calls = %d, want 3 transient + 1 lost", calls.Load())
	}
}

func TestLeaseRetryDelayDoublesUpToInterval(t *testing.T) {
	prev := leaseRetryBase
	leaseRetryBase = time.Second
	t.Cleanup(func() { leaseRetryBase = prev })
	for failures, want := range map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 3: 4 * time.Second, 5: 16 * time.Second, 6: 30 * time.Second, 20: 30 * time.Second} {
		if got := leaseRetryDelay(failures, 30*time.Second); got != want {
			t.Fatalf("leaseRetryDelay(%d) = %s, want %s", failures, got, want)
		}
	}
}

package httpapi

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func waitRefresh(t *testing.T, c *platformURLCache) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for c.refreshing.Load() {
		if time.Now().After(deadline) {
			t.Fatal("refresh did not finish")
		}
		time.Sleep(time.Millisecond)
	}
}

// A failed settings read keeps the last known address; before any read has
// succeeded the address is unknown, so the preview host counts as shared.
func TestPlatformURLCacheKeepsLastKnownAddress(t *testing.T) {
	now := time.Unix(1000, 0)
	var fail atomic.Bool
	value := "https://saved.example"
	c := newPlatformURLCache(func() (string, error) {
		if fail.Load() {
			return "", errors.New("db down")
		}
		return value, nil
	})
	c.now = func() time.Time { return now }

	fail.Store(true)
	c.refresh()
	if urls, known := c.urls(); known || urls != nil {
		t.Fatalf("unknown address reported as %v, %v", urls, known)
	}
	waitRefresh(t, c)

	fail.Store(false)
	now = now.Add(platformURLRetry + time.Second)
	c.refresh()
	if urls, known := c.urls(); !known || len(urls) != 1 || urls[0] != value {
		t.Fatalf("after a read: %v, %v", urls, known)
	}

	fail.Store(true)
	now = now.Add(platformURLCacheTTL + time.Second)
	if urls, known := c.urls(); !known || len(urls) != 1 || urls[0] != value {
		t.Fatalf("stale value must still be served: %v, %v", urls, known)
	}
	waitRefresh(t, c)
	if urls, known := c.urls(); !known || len(urls) != 1 || urls[0] != value {
		t.Fatalf("a failed read dropped the saved address: %v, %v", urls, known)
	}
}

// Requests never wait for the settings query: a slow read happens in the
// background while callers get the last snapshot.
func TestPlatformURLCacheDoesNotBlockOnSlowRead(t *testing.T) {
	now := time.Unix(1000, 0)
	release := make(chan struct{})
	var calls atomic.Int32
	c := newPlatformURLCache(func() (string, error) {
		if calls.Add(1) > 1 {
			<-release
		}
		return "https://saved.example", nil
	})
	c.now = func() time.Time { return now }
	c.refresh()
	now = now.Add(platformURLCacheTTL + time.Second)
	done := make(chan struct{})
	go func() {
		for i := 0; i < 50; i++ {
			if _, known := c.urls(); !known {
				t.Error("snapshot lost during refresh")
			}
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("callers waited for the settings query")
	}
	deadline := time.Now().Add(2 * time.Second)
	for calls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("expected one background read, got %d reads", got)
	}
	close(release)
	waitRefresh(t, c)
}

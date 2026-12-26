package httpapi

import (
	"log"
	"sync"
	"sync/atomic"
	"time"

	"agentflow/internal/repo"
)

const (
	platformURLCacheTTL = 15 * time.Second
	// platformURLRetry spaces out reads after a failed one.
	platformURLRetry = 2 * time.Second
)

// platformURLCache holds the saved external address for the preview
// service's host checks, which run on every request. Requests never wait for
// the settings query: they read the last snapshot, and a stale one is
// refreshed by a single background read. A failed read keeps the last known
// address; until one read has succeeded the address is unknown, and the
// preview service then treats its host as shared with the platform.
type platformURLCache struct {
	load       func() (string, error)
	snapshot   atomic.Pointer[platformURLSnapshot]
	refreshing atomic.Bool
	mu         sync.Mutex // guards lastTry
	lastTry    time.Time
	now        func() time.Time
}

type platformURLSnapshot struct {
	value   string
	fetched time.Time
}

func newPlatformURLCache(load func() (string, error)) *platformURLCache {
	return &platformURLCache{load: load, now: time.Now}
}

// cachedPlatformURL returns the saved external address of the platform for
// preview.Service.SetPlatformURLs. The first read happens here, before the
// server takes requests.
func cachedPlatformURL(s *repo.Store) func() ([]string, bool) {
	c := newPlatformURLCache(func() (string, error) {
		settings, err := s.LoadPlatformSettings()
		return settings.PublicURL, err
	})
	c.refresh()
	return c.urls
}

func (c *platformURLCache) urls() ([]string, bool) {
	snap := c.snapshot.Load()
	if snap == nil || c.now().Sub(snap.fetched) > platformURLCacheTTL {
		c.refreshAsync()
	}
	if snap == nil {
		return nil, false
	}
	if snap.value == "" {
		return nil, true
	}
	return []string{snap.value}, true
}

func (c *platformURLCache) refreshAsync() {
	c.mu.Lock()
	wait := !c.lastTry.IsZero() && c.now().Sub(c.lastTry) < platformURLRetry
	c.mu.Unlock()
	if wait || !c.refreshing.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer c.refreshing.Store(false)
		c.refresh()
	}()
}

func (c *platformURLCache) refresh() {
	c.mu.Lock()
	c.lastTry = c.now()
	c.mu.Unlock()
	value, err := c.load()
	if err != nil {
		log.Printf("preview isolation: reading the saved platform address failed, keeping the last known one: %v", err)
		return
	}
	c.snapshot.Store(&platformURLSnapshot{value: value, fetched: c.now()})
}

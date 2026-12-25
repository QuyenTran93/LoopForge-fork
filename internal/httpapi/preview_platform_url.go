package httpapi

import (
	"sync"
	"time"

	"agentflow/internal/repo"
)

const platformURLCacheTTL = 15 * time.Second

// cachedPlatformURL returns the saved external address for the preview
// service's host checks, which run on every request, reading the settings
// at most once per platformURLCacheTTL.
func cachedPlatformURL(s *repo.Store) func() []string {
	var (
		mu      sync.Mutex
		value   string
		fetched time.Time
	)
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		if fetched.IsZero() || time.Since(fetched) > platformURLCacheTTL {
			value = s.PlatformSettings().PublicURL
			fetched = time.Now()
		}
		if value == "" {
			return nil
		}
		return []string{value}
	}
}

package botinteraction

import (
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Helpers shared by the chat adapters that answer slash commands and
// mentions over a long-lived connection (Discord Gateway, Slack Socket
// Mode): channel allowlist, per-user rate limit, text chunking and secret
// masking. Channel-specific wrappers keep their exported names.

const (
	imRateLimitPerMinute = 10
	imRateWindow         = time.Minute
)

// ChunkIMText splits s into chunks of at most limit runes. Non-empty input
// never yields empty chunks; limit <= 0 returns s whole.
func ChunkIMText(s string, limit int) []string {
	if s == "" {
		return nil
	}
	if limit <= 0 || utf8.RuneCountInString(s) <= limit {
		return []string{s}
	}
	runes := []rune(s)
	out := make([]string, 0, (len(runes)/limit)+1)
	for len(runes) > 0 {
		n := min(limit, len(runes))
		out = append(out, string(runes[:n]))
		runes = runes[n:]
	}
	return out
}

// imTextLimit caps a platform message limit by the inbound channel text limit.
func imTextLimit(platformMax int) int {
	if channelTextLimit > 0 && channelTextLimit < platformMax {
		return channelTextLimit
	}
	return platformMax
}

// MaskIMSecret returns a masked hint (•••• + last 4 runes) for API display.
func MaskIMSecret(secret string) string {
	r := []rune(secret)
	if len(r) < 4 {
		return "••••"
	}
	return "••••" + string(r[len(r)-4:])
}

// RedactIMSecrets replaces every occurrence of each non-empty secret in s
// with its masked hint.
func RedactIMSecrets(s string, secrets ...string) string {
	for _, secret := range secrets {
		if secret != "" && strings.Contains(s, secret) {
			s = strings.ReplaceAll(s, secret, MaskIMSecret(secret))
		}
	}
	return s
}

// imChannelAllowed reports whether channelID is in the allowlist; an empty
// allowlist allows every channel.
func imChannelAllowed(channelID string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	for _, id := range allowed {
		if id == channelID {
			return true
		}
	}
	return false
}

// imAllowedScope is the enterprise scope (guild, workspace) an adapter
// accepts: the administrator-entered value, else the locked one.
func imAllowedScope(expected, locked string) string {
	if scope := strings.TrimSpace(expected); scope != "" {
		return scope
	}
	return strings.TrimSpace(locked)
}

// IMRateLimiter caps commands per user (default 10 / minute).
type IMRateLimiter struct {
	mu     sync.Mutex
	hits   map[string][]time.Time
	limit  int
	window time.Duration
}

// NewIMRateLimiter builds a limiter; zero limit/window use defaults.
func NewIMRateLimiter(limit int, window time.Duration) *IMRateLimiter {
	if limit <= 0 {
		limit = imRateLimitPerMinute
	}
	if window <= 0 {
		window = imRateWindow
	}
	return &IMRateLimiter{hits: map[string][]time.Time{}, limit: limit, window: window}
}

// Allow reports whether userID may issue another command at now.
func (r *IMRateLimiter) Allow(userID string, now time.Time) bool {
	if r == nil {
		return true
	}
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hits == nil {
		r.hits = map[string][]time.Time{}
	}
	cutoff := now.Add(-r.window)
	kept := r.hits[userID][:0]
	for _, t := range r.hits[userID] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= r.limit {
		r.hits[userID] = kept
		return false
	}
	r.hits[userID] = append(kept, now)
	return true
}

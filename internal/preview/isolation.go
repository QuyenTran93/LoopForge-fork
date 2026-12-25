package preview

import (
	"net"
	"net/http"
	"strings"
)

// Run previews, dev server pages and workspace files are authored by whoever
// can write to a run's workspace, yet they are served by the platform host.
// Without isolation a page there runs with the platform origin and the
// viewer's session (an administrator opening a member's link could have
// platform admins or tokens changed on their behalf). The CSP sandbox below
// gives such pages an opaque origin: they still run scripts, but cannot read
// platform cookies or storage and their requests to the platform are
// cross-origin and carry no session cookie.

// sandboxTokens are what preview pages may do. allow-same-origin is never
// listed here: it is only added when the page is served from an origin that
// is not the platform's (see SandboxCSP).
const sandboxTokens = "allow-scripts allow-forms allow-modals allow-downloads"

const isolationPermissionsPolicy = "camera=(), microphone=(), geolocation=(), clipboard-read=(), clipboard-write=()"

// SandboxCSP is a Content-Security-Policy whose sandbox directive isolates
// the page, followed by the given directives. sameOrigin keeps the page's
// own origin and must only be true when that origin is not the platform's.
func SandboxCSP(sameOrigin bool, directives ...string) string {
	sandbox := "sandbox " + sandboxTokens
	if sameOrigin {
		sandbox += " allow-same-origin"
	}
	parts := []string{sandbox}
	for _, d := range directives {
		if d = strings.TrimSpace(d); d != "" {
			parts = append(parts, d)
		}
	}
	return strings.Join(parts, "; ")
}

// SetIsolationHeaders marks a response carrying workspace-authored content
// served on the platform host: the sandboxing CSP, no MIME sniffing (a text
// file must not turn into HTML) and no powerful features.
func SetIsolationHeaders(h http.Header, csp string) {
	h.Set("Content-Security-Policy", csp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Permissions-Policy", isolationPermissionsPolicy)
}

// separateOrigin reports whether a request reached the preview through its
// own public host (AGENTFLOW_PREVIEW_PUBLIC_URL) and that host shares no
// cookies with the platform: it is not the platform's host
// (AGENTFLOW_PUBLIC_URL) and not under the session cookie's domain
// (AGENTFLOW_APP_DOMAIN). Only then can a preview keep its origin without
// receiving the platform session. Unknown platform hosts count as shared.
func (c Config) separateOrigin(r *http.Request) bool {
	if r == nil || !c.dedicatedHost() {
		return false
	}
	return strings.EqualFold(hostname(r.Host), hostname(c.PublicHost))
}

// dedicatedHost reports whether the configured preview host is isolated from
// the platform session (see separateOrigin).
func (c Config) dedicatedHost() bool {
	preview := strings.ToLower(strings.TrimSuffix(hostname(c.PublicHost), "."))
	platform := strings.ToLower(strings.TrimSuffix(hostname(c.PlatformHost), "."))
	if preview == "" || platform == "" {
		return false
	}
	// Cookies ignore ports, so a different port on the same host still
	// receives the platform session.
	if preview == platform {
		return false
	}
	if domain := strings.ToLower(strings.Trim(hostname(c.CookieDomain), ".")); domain != "" {
		if preview == domain || strings.HasSuffix(preview, "."+domain) {
			return false
		}
	}
	return true
}

// OnDedicatedHost reports whether a request arrived on the dedicated preview
// host. Only previews are served there: platform pages and APIs on that host
// would run with the preview origin, which archives are allowed to share.
func (s *Service) OnDedicatedHost(r *http.Request) bool {
	if s == nil || r == nil || !s.cfg.dedicatedHost() {
		return false
	}
	return strings.EqualFold(hostname(r.Host), hostname(s.cfg.PublicHost))
}

func hostname(hostport string) string {
	hostport = strings.TrimSpace(hostport)
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return strings.Trim(h, "[]")
	}
	return strings.Trim(hostport, "[]")
}

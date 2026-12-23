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
// own public host (AGENTFLOW_PREVIEW_PUBLIC_URL) and that host is not the
// platform's (AGENTFLOW_PUBLIC_URL). Only then can a preview keep its origin
// without sharing it, and the session cookie, with the platform. Unknown
// platform hosts count as shared.
func (c Config) separateOrigin(r *http.Request) bool {
	preview := hostname(c.PublicHost)
	platform := hostname(c.PlatformHost)
	if preview == "" || platform == "" || r == nil {
		return false
	}
	if !strings.EqualFold(hostname(r.Host), preview) {
		return false
	}
	// Cookies ignore ports, so a different port on the same host still
	// receives the platform session.
	return !strings.EqualFold(preview, platform)
}

func hostname(hostport string) string {
	hostport = strings.TrimSpace(hostport)
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return strings.Trim(h, "[]")
	}
	return strings.Trim(hostport, "[]")
}

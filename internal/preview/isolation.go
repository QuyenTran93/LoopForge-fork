package preview

import (
	"net"
	"net/http"
	"strings"

	"golang.org/x/net/publicsuffix"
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
// own public host (AGENTFLOW_PREVIEW_PUBLIC_URL) and that host is a
// dedicated one (see DedicatedHost). Only then can a preview keep its origin
// without receiving the platform session.
func (s *Service) separateOrigin(r *http.Request) bool {
	if s == nil || r == nil || s.cfg.PublicHost == "" || !strings.EqualFold(hostname(r.Host), hostname(s.cfg.PublicHost)) {
		return false
	}
	return s.DedicatedHost()
}

// DedicatedHost reports whether the configured preview host is isolated from
// the platform session. It must be switched on explicitly
// (AGENTFLOW_PREVIEW_DEDICATED_HOST): a stale or missing platform address
// would otherwise make the platform's own host look like a preview host,
// and every platform route on it would answer 404. Even then the preview
// host must share no cookies with the platform:
//   - it is none of the platform's hosts: the environment's
//     (AGENTFLOW_PUBLIC_URL) and the address an administrator saved, which
//     wins over the environment;
//   - it is not, and is not under, the session cookie's domain
//     (AGENTFLOW_APP_DOMAIN);
//   - it is not on the same site (registrable domain) as a platform host: a
//     sibling still gets SameSite cookies and can set cookies for the
//     parent domain.
//
// Unknown platform hosts count as shared.
func (s *Service) DedicatedHost() bool {
	if s == nil {
		return false
	}
	return s.cfg.dedicatedHost(s.platformHosts()...)
}

// SetPlatformURLs supplies platform addresses that can change at run time
// (the external address an administrator saved), in addition to
// Config.PlatformHost.
func (s *Service) SetPlatformURLs(urls func() []string) {
	if s != nil {
		s.extraPlatformURLs = urls
	}
}

type platformAddr struct{ scheme, host string }

func (s *Service) platformAddrs() []platformAddr {
	var out []platformAddr
	if s.cfg.PlatformHost != "" {
		scheme := s.cfg.PlatformScheme
		if scheme == "" {
			scheme = "https"
		}
		out = append(out, platformAddr{scheme, s.cfg.PlatformHost})
	}
	if s.extraPlatformURLs != nil {
		for _, raw := range s.extraPlatformURLs() {
			if scheme, host, ok := SplitPublicURL(raw); ok {
				out = append(out, platformAddr{scheme, host})
			}
		}
	}
	return out
}

func (s *Service) platformHosts() []string {
	var out []string
	for _, a := range s.platformAddrs() {
		out = append(out, a.host)
	}
	return out
}

// platformOrigins are the origins of the platform's own addresses, which may
// frame previews served from a dedicated host.
func (s *Service) platformOrigins() []string {
	var out []string
	seen := map[string]bool{}
	for _, a := range s.platformAddrs() {
		origin := a.scheme + "://" + strings.ToLower(a.host)
		if !seen[origin] {
			seen[origin] = true
			out = append(out, origin)
		}
	}
	return out
}

// PreviewFrameSource is the CSP source of the dedicated preview host, which
// the platform's run preview pane must be allowed to frame; empty without a
// dedicated host. It names the host only, so it matches the scheme the
// platform page itself was loaded with (see PublicURL).
func (s *Service) PreviewFrameSource() string {
	if !s.DedicatedHost() {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(s.cfg.PublicHost))
}

func normalHost(h string) string {
	return strings.ToLower(strings.Trim(strings.TrimSuffix(hostname(h), "."), "."))
}

func (c Config) dedicatedHost(platformHosts ...string) bool {
	if !c.DedicatedHostEnabled {
		return false
	}
	preview := normalHost(c.PublicHost)
	if preview == "" {
		return false
	}
	known := false
	for _, h := range platformHosts {
		platform := normalHost(h)
		if platform == "" {
			continue
		}
		known = true
		// Cookies ignore ports, so a different port on the same host still
		// receives the platform session.
		if preview == platform || sameSite(preview, platform) {
			return false
		}
	}
	if !known {
		return false
	}
	if domain := normalHost(c.CookieDomain); domain != "" {
		if preview == domain || strings.HasSuffix(preview, "."+domain) {
			return false
		}
	}
	return true
}

// sameSite reports whether two hosts share a registrable domain (eTLD+1).
// IP addresses only share a site with themselves.
func sameSite(a, b string) bool {
	if net.ParseIP(a) != nil || net.ParseIP(b) != nil {
		return a == b
	}
	ra, errA := publicsuffix.EffectiveTLDPlusOne(a)
	rb, errB := publicsuffix.EffectiveTLDPlusOne(b)
	if errA != nil || errB != nil {
		// A bare name such as "localhost" or a public suffix itself: compare
		// the hosts.
		return a == b
	}
	return ra == rb
}

// OnDedicatedHost reports whether a request arrived on the dedicated preview
// host. Only previews are served there: platform pages and APIs on that host
// would run with the preview origin, which archives are allowed to share.
func (s *Service) OnDedicatedHost(r *http.Request) bool {
	if s == nil || r == nil || s.cfg.PublicHost == "" || !strings.EqualFold(hostname(r.Host), hostname(s.cfg.PublicHost)) {
		return false
	}
	return s.DedicatedHost()
}

func hostname(hostport string) string {
	hostport = strings.TrimSpace(hostport)
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return strings.Trim(h, "[]")
	}
	return strings.Trim(hostport, "[]")
}

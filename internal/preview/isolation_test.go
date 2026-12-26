package preview

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSandboxCSP(t *testing.T) {
	if got := SandboxCSP(false, "frame-ancestors 'self'", " ", "base-uri 'self'"); got != "sandbox allow-scripts allow-forms allow-modals allow-downloads allow-popups allow-popups-to-escape-sandbox; frame-ancestors 'self'; base-uri 'self'" {
		t.Fatalf("opaque = %q", got)
	}
	if got := SandboxCSP(true); !strings.HasSuffix(got, " allow-same-origin") {
		t.Fatalf("same origin = %q", got)
	}
	h := http.Header{}
	SetIsolationHeaders(h, "sandbox")
	if h.Get("Content-Security-Policy") != "sandbox" || h.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(h.Get("Permissions-Policy"), "camera=()") {
		t.Fatalf("headers = %v", h)
	}
}

// A preview keeps its origin only on a dedicated preview host that is not
// the platform's; everything else, including an unknown platform host, gets
// an opaque origin so workspace scripts cannot act with the viewer's session.
func TestPreviewCSPKeepsOriginOnlyOnASeparateHost(t *testing.T) {
	req := func(host string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/preview/t/", nil)
		r.Host = host
		return r
	}
	on := func(c Config) Config { c.DedicatedHostEnabled = true; return c }
	cases := []struct {
		name     string
		cfg      Config
		host     string
		sameOrig bool
	}{
		{"no preview host", on(Config{PlatformHost: "app.example"}), "app.example", false},
		{"preview host is the platform", on(Config{PublicHost: "app.example", PlatformHost: "app.example"}), "app.example", false},
		{"platform host unknown", on(Config{PublicHost: "preview.example"}), "preview.example", false},
		{"same host other port", on(Config{PublicHost: "app.example:8443", PlatformHost: "app.example"}), "app.example:8443", false},
		{"preview link opened on the platform host", on(Config{PublicHost: "preview.example", PlatformHost: "app.example"}), "app.example", false},
		{"dedicated preview host", on(Config{PublicHost: "preview.example", PlatformHost: "app.example"}), "PREVIEW.example", true},
		{"not switched on", Config{PublicHost: "preview.example", PlatformHost: "app.example"}, "preview.example", false},
		{"sibling under the cookie domain", on(Config{PublicHost: "preview.corp.example", PlatformHost: "app.corp.example", CookieDomain: ".corp.example"}), "preview.corp.example", false},
		{"preview host is the cookie domain", on(Config{PublicHost: "corp.example", PlatformHost: "app.corp.example", CookieDomain: "corp.example"}), "corp.example", false},
		{"outside the cookie domain", on(Config{PublicHost: "preview-usercontent.example", PlatformHost: "app.corp.example", CookieDomain: "corp.example"}), "preview-usercontent.example", true},
		// Without AGENTFLOW_APP_DOMAIN a sibling is still same-site with the
		// platform: SameSite cookies reach it and it can set parent-domain
		// cookies.
		{"sibling without a cookie domain", on(Config{PublicHost: "preview.example.com", PlatformHost: "app.example.com"}), "preview.example.com", false},
		{"platform under the preview host", on(Config{PublicHost: "example.com", PlatformHost: "app.example.com"}), "example.com", false},
		{"sibling under a public suffix", on(Config{PublicHost: "preview.example.co.uk", PlatformHost: "app.example.co.uk"}), "preview.example.co.uk", false},
		{"other site under a public suffix", on(Config{PublicHost: "preview.github.io", PlatformHost: "app.github.io"}), "preview.github.io", true},
	}
	for _, tc := range cases {
		s := &Service{cfg: tc.cfg}
		rr := httptest.NewRecorder()
		s.writePreviewHeaders(rr, req(tc.host), "index.html", "")
		csp := rr.Header().Get("Content-Security-Policy")
		if strings.Contains(csp, "allow-same-origin") != tc.sameOrig || !strings.HasPrefix(csp, "sandbox allow-scripts") {
			t.Fatalf("%s: csp = %q", tc.name, csp)
		}
		if acao := rr.Header().Get("Access-Control-Allow-Origin"); (acao == "*") == tc.sameOrig {
			t.Fatalf("%s: Access-Control-Allow-Origin = %q", tc.name, acao)
		}
		if expose := rr.Header().Get("Access-Control-Expose-Headers"); (expose == "*") == tc.sameOrig {
			t.Fatalf("%s: Access-Control-Expose-Headers = %q", tc.name, expose)
		}
	}
}

// The saved external address wins over AGENTFLOW_PUBLIC_URL: a stale
// environment value must not make the platform's real host a preview host.
func TestDedicatedHostComparesTheSavedPlatformAddress(t *testing.T) {
	s := &Service{cfg: Config{PublicHost: "loopforge.example", PlatformHost: "old.example", DedicatedHostEnabled: true}}
	r := httptest.NewRequest(http.MethodGet, "/api/platform/admins", nil)
	r.Host = "loopforge.example"
	if !s.OnDedicatedHost(r) {
		t.Fatal("without a saved address the environment decides")
	}
	s.SetPlatformURLs(func() ([]string, bool) { return []string{"https://loopforge.example/"}, true })
	if s.OnDedicatedHost(r) || s.DedicatedHost() || s.PreviewFrameSource() != "" {
		t.Fatal("the platform's saved address must not count as a preview host")
	}
	s.SetPlatformURLs(func() ([]string, bool) { return []string{"https://app.other.example"}, true })
	if !s.DedicatedHost() {
		t.Fatal("an unrelated saved address keeps the dedicated host")
	}
	// Without the environment value the saved address alone is enough.
	s = &Service{cfg: Config{PublicHost: "preview.example", DedicatedHostEnabled: true}}
	s.SetPlatformURLs(func() ([]string, bool) { return []string{"http://app.example:8080"}, true })
	if !s.DedicatedHost() {
		t.Fatal("saved address alone")
	}
}

// The run preview pane frames the dedicated host from the platform's pages.
func TestDedicatedHostFraming(t *testing.T) {
	s := &Service{cfg: Config{PublicHost: "preview.example", PublicScheme: "https", PlatformHost: "app.example", PlatformScheme: "https", DedicatedHostEnabled: true}}
	s.SetPlatformURLs(func() ([]string, bool) { return []string{"http://app2.example:8080"}, true })
	if got := s.PreviewFrameSource(); got != "preview.example" {
		t.Fatalf("frame source = %q", got)
	}
	r := httptest.NewRequest(http.MethodGet, "/preview/t/", nil)
	r.Host = "preview.example"
	rr := httptest.NewRecorder()
	s.writePreviewHeaders(rr, r, "index.html", "")
	csp := rr.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "frame-ancestors 'self' https://app.example http://app2.example:8080;") {
		t.Fatalf("dedicated csp = %q", csp)
	}
	// On the platform host, 'self' already is the platform.
	r.Host = "app.example"
	rr = httptest.NewRecorder()
	s.writePreviewHeaders(rr, r, "index.html", "")
	if csp := rr.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'self';") {
		t.Fatalf("platform csp = %q", csp)
	}
	var none *Service
	if none.PreviewFrameSource() != "" || (&Service{}).PreviewFrameSource() != "" {
		t.Fatal("no dedicated host, no frame source")
	}
}

func TestLoadConfigDedicatedHost(t *testing.T) {
	t.Setenv("AGENTFLOW_PUBLIC_URL", "http://app.example:8080")
	t.Setenv("AGENTFLOW_PREVIEW_DEDICATED_HOST", "")
	if cfg := LoadConfig(); cfg.DedicatedHostEnabled || cfg.PlatformScheme != "http" || cfg.PlatformHost != "app.example:8080" {
		t.Fatalf("cfg = %#v", cfg)
	}
	t.Setenv("AGENTFLOW_PREVIEW_DEDICATED_HOST", "true")
	if cfg := LoadConfig(); !cfg.DedicatedHostEnabled {
		t.Fatal("opt-in not read")
	}
}

// Platform routes are refused on a dedicated preview host, and only there.
func TestOnDedicatedHost(t *testing.T) {
	req := func(host string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/api/platform/admins", nil)
		r.Host = host
		return r
	}
	dedicated := &Service{cfg: Config{PublicHost: "preview.example", PlatformHost: "app.example", DedicatedHostEnabled: true}}
	if !dedicated.OnDedicatedHost(req("preview.example:443")) {
		t.Fatal("dedicated preview host not recognised")
	}
	if dedicated.OnDedicatedHost(req("app.example")) {
		t.Fatal("platform host treated as preview host")
	}
	// Not switched on: a stale AGENTFLOW_PUBLIC_URL must not 404 the
	// platform served on the preview address.
	off := &Service{cfg: Config{PublicHost: "loopforge.example", PlatformHost: "old.example"}}
	if off.OnDedicatedHost(req("loopforge.example")) {
		t.Fatal("dedicated host without the opt-in")
	}
	shared := &Service{cfg: Config{PublicHost: "preview.corp.example", PlatformHost: "app.corp.example", CookieDomain: "corp.example", DedicatedHostEnabled: true}}
	if shared.OnDedicatedHost(req("preview.corp.example")) {
		t.Fatal("preview host under the cookie domain must not count as dedicated")
	}
	sibling := &Service{cfg: Config{PublicHost: "preview.example.com", PlatformHost: "app.example.com", DedicatedHostEnabled: true}}
	if sibling.OnDedicatedHost(req("preview.example.com")) {
		t.Fatal("sibling host must not count as dedicated")
	}
	var none *Service
	if none.OnDedicatedHost(req("preview.example")) {
		t.Fatal("nil service")
	}
}

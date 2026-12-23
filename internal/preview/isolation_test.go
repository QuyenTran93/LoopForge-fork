package preview

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSandboxCSP(t *testing.T) {
	if got := SandboxCSP(false, "frame-ancestors 'self'", " ", "base-uri 'self'"); got != "sandbox allow-scripts allow-forms allow-modals allow-downloads; frame-ancestors 'self'; base-uri 'self'" {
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
	cases := []struct {
		name     string
		cfg      Config
		host     string
		sameOrig bool
	}{
		{"no preview host", Config{PlatformHost: "app.example"}, "app.example", false},
		{"preview host is the platform", Config{PublicHost: "app.example", PlatformHost: "app.example"}, "app.example", false},
		{"platform host unknown", Config{PublicHost: "preview.example"}, "preview.example", false},
		{"same host other port", Config{PublicHost: "app.example:8443", PlatformHost: "app.example"}, "app.example:8443", false},
		{"preview link opened on the platform host", Config{PublicHost: "preview.example", PlatformHost: "app.example"}, "app.example", false},
		{"dedicated preview host", Config{PublicHost: "preview.example", PlatformHost: "app.example"}, "PREVIEW.example", true},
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
	}
}

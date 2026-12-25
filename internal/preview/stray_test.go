package preview

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStrayFrameNavigation(t *testing.T) {
	cases := []struct {
		method, path, mode, dest, site string
		want                           bool
	}{
		{"GET", "/login", "navigate", "iframe", "cross-site", true},
		{"HEAD", "/x", "navigate", "frame", "cross-site", true},
		{"GET", "/login", "navigate", "document", "cross-site", false},
		{"GET", "/login", "navigate", "iframe", "same-origin", false},
		{"GET", "/login", "no-cors", "image", "cross-site", false},
		{"POST", "/login", "navigate", "iframe", "cross-site", false},
		{"GET", "/preview/tok/x", "navigate", "iframe", "cross-site", false},
		{"GET", "/devpreview/run/3000/x", "navigate", "iframe", "cross-site", false},
		{"GET", "/login", "", "", "", false},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(tc.method, "http://platform.test"+tc.path, nil)
		for k, v := range map[string]string{"Sec-Fetch-Mode": tc.mode, "Sec-Fetch-Dest": tc.dest, "Sec-Fetch-Site": tc.site} {
			if v != "" {
				r.Header.Set(k, v)
			}
		}
		if got := StrayFrameNavigation(r); got != tc.want {
			t.Fatalf("%+v: got %v", tc, got)
		}
	}
}

func TestStrayFrameRecoveryScriptMatchesItsCSP(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteStrayFrameRecovery(rec, httptest.NewRequest("GET", "http://platform.test/login?q=<b>", nil))
	body := rec.Body.String()
	start := strings.Index(body, "<script>") + len("<script>")
	end := strings.Index(body, "</script>")
	if start < len("<script>") || end < start {
		t.Fatalf("no script: %s", body)
	}
	sum := sha256.Sum256([]byte(body[start:end]))
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"'") || !strings.Contains(csp, "frame-ancestors 'self'") {
		t.Fatalf("csp %q does not allow the inline script", csp)
	}
	if strings.Contains(body, "<b>") || rec.Header().Get("X-Frame-Options") != "SAMEORIGIN" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("recovery page: %v %s", rec.Header(), body)
	}
	head := httptest.NewRecorder()
	WriteStrayFrameRecovery(head, httptest.NewRequest("HEAD", "http://platform.test/login", nil))
	if head.Body.Len() != 0 {
		t.Fatal("HEAD must have no body")
	}
}

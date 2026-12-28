package httpapi

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// With a dedicated preview host, the app and the chat panel may frame it
// (the run preview pane); nothing else widens.
func TestSecurityHeadersFrameTheDedicatedPreviewHost(t *testing.T) {
	source := "preview-usercontent.example"
	g := gin.New()
	g.Use(securityHeaders(func() string { return source }))
	g.NoRoute(func(c *gin.Context) { c.String(200, "ok") })
	csp := func(path string) string {
		rec := httptest.NewRecorder()
		g.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		return rec.Header().Get("Content-Security-Policy")
	}
	for _, path := range []string{"/", "/chatbot/index.html"} {
		if got := csp(path); !strings.Contains(got, "frame-src 'self' blob: preview-usercontent.example") {
			t.Fatalf("%s: %q", path, got)
		}
	}
	for _, path := range []string{"/vscode.html", "/chatbot/preview.html"} {
		if got := csp(path); strings.Contains(got, source) {
			t.Fatalf("%s must not frame the preview host: %q", path, got)
		}
	}
	// No dedicated host, or a value that would inject a directive: unchanged.
	for _, v := range []string{"", "x; script-src *", "'unsafe-inline'"} {
		source = v
		if got := csp("/"); !strings.HasSuffix(got, "frame-src 'self' blob:") {
			t.Fatalf("source %q: %q", v, got)
		}
	}
}

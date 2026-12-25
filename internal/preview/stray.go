package preview

import (
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"net/http"
	"strings"
)

//go:embed stray_recovery.js
var strayRecoveryJS string

var strayRecoveryCSP = "default-src 'none'; script-src 'sha256-" + scriptHash(strayRecoveryJS) +
	"'; style-src 'unsafe-inline'; frame-ancestors 'self'; base-uri 'none'; form-action 'none'"

func scriptHash(src string) string {
	sum := sha256.Sum256([]byte(src))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// StrayFrameNavigation reports a frame navigation that a sandboxed preview
// page started towards a root path of the platform host. Preview pages have
// an opaque origin, so such a navigation is cross-site and, under the
// previews' Referrer-Policy, has no Referer: the Referer rules of
// StrayNavigationTarget and the dev server host cannot place it. Plain-HTTP
// deployments send no fetch metadata and are not recognized.
func StrayFrameNavigation(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if r.Header.Get("Sec-Fetch-Mode") != "navigate" || r.Header.Get("Sec-Fetch-Site") != "cross-site" {
		return false
	}
	switch r.Header.Get("Sec-Fetch-Dest") {
	case "iframe", "frame":
	default:
		return false
	}
	p := r.URL.Path
	return !strings.HasPrefix(p, HTTPPathPrefix) && !strings.HasPrefix(p, "/devpreview/")
}

// WriteStrayFrameRecovery answers a StrayFrameNavigation with a platform page
// that sends the frame to the same path under the preview's prefix (see
// stray_recovery.js). It never reflects the request, and the page never
// requests the platform path itself.
func WriteStrayFrameRecovery(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", strayRecoveryCSP)
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNotFound)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write([]byte(`<!doctype html><html><head><meta charset="utf-8"><meta name="referrer" content="same-origin"><title>Preview</title></head><body>` +
		`<p id="af-stray" hidden style="font:14px/1.6 sans-serif;text-align:center;margin-top:40vh">This page is outside the preview. Refresh the preview to go back.</p>` +
		`<script>` + strayRecoveryJS + `</script></body></html>`))
}

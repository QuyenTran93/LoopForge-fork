package preview

import (
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"html"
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

const standaloneFrameCSP = "default-src 'none'; frame-src 'self'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'"

// StandaloneNavigation reports a browser window navigating to a preview page
// itself (the preview opened in a new window or a pasted link). Only
// browsers sending fetch metadata are recognized.
func StandaloneNavigation(r *http.Request) bool {
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		r.Header.Get("Sec-Fetch-Dest") == "document" && r.Header.Get("Sec-Fetch-Mode") == "navigate"
}

// WriteStandaloneFrame answers a StandaloneNavigation with a platform page
// that shows target (a same-origin preview path) in a full-window frame. A
// sandboxed preview page sends no Referer, so in a window of its own a root
// navigation (location.href = "/login") could not be placed back under its
// prefix; inside this frame it reaches the stray recovery page, which reads
// the preview's address from the frame element, as it does in the panel.
// The page has no script.
func WriteStandaloneFrame(w http.ResponseWriter, r *http.Request, target string) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", standaloneFrameCSP)
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Cache-Control", "no-store")
	h.Set("Vary", "Sec-Fetch-Dest")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write([]byte(`<!doctype html><html><head><meta charset="utf-8"><meta name="referrer" content="same-origin"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Preview</title>` +
		`<style>html,body{margin:0;height:100%;overflow:hidden;background:#fff}iframe{display:block;border:0;width:100%;height:100%}</style></head>` +
		`<body><iframe src="` + html.EscapeString(target) + `" title="Preview" allow="fullscreen" allowfullscreen></iframe></body></html>`))
}

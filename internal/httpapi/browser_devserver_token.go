package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
	"time"

	"agentflow/internal/preview"

	"github.com/gin-gonic/gin"
)

// Dev server pages and workspace files are sandboxed into an opaque origin
// (see devPreviewCSP), so the browser no longer sends the platform session
// cookie with the requests they make: scripts, stylesheets, images, module
// imports, fetches and in-frame navigations. Those requests are authorized
// by a short-lived capability in the path instead:
//
//	/devpreview/{runID}~{token}/{port}/...
//	/devpreview/{runID}~{token}/file/...
//
// The panel opens the plain /devpreview/{runID}/{port}/ address; that
// navigation still carries the session cookie and is redirected to the
// tokenized one, so every URL the page resolves (relative links, rewritten
// root paths, the intercept script's prefix) carries the token. The token is
// bound to the run, the port (or "file") and the viewer, expires, and the
// viewer's access to the run is checked again on every request. Run IDs never
// contain "~", so the separator is unambiguous.

const (
	devServerTokenSeparator = "~"
	devServerTokenTTL       = 2 * time.Hour
	// devServerTokenWindow rounds expiries up, so every navigation within
	// one window gets the same token: reloads keep the page's URLs, and with
	// them the browser cache of its scripts and assets.
	devServerTokenWindow = 30 * time.Minute
)

// devServerScope names what a token grants inside a run: one port or the
// workspace files.
func devServerScope(port int) string {
	if port <= 0 {
		return devServerFileSegment
	}
	return strconv.Itoa(port)
}

func (h *browserHandlers) devServerTokenKey() []byte {
	return []byte("loopforge-devpreview\x00" + h.getAuthClient().Config().SessionSecret)
}

func devServerTokenMAC(key []byte, runID, scope, user, expires string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(runID + "\x00" + scope + "\x00" + user + "\x00" + expires))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:18])
}

// issueDevServerToken mints a token for userID on runID/scope. Tokens issued
// within the same devServerTokenWindow are identical; each stays valid for
// at least devServerTokenTTL.
func (h *browserHandlers) issueDevServerToken(runID, scope string, userID int64, now time.Time) string {
	window := int64(devServerTokenWindow / time.Second)
	deadline := now.Add(devServerTokenTTL).Unix()
	if rem := deadline % window; rem != 0 {
		deadline += window - rem
	}
	expires := strconv.FormatInt(deadline, 36)
	user := strconv.FormatInt(userID, 36)
	return expires + "." + user + "." + devServerTokenMAC(h.devServerTokenKey(), runID, scope, user, expires)
}

// verifyDevServerToken returns the user a valid, unexpired token was issued
// to for runID/scope.
func (h *browserHandlers) verifyDevServerToken(token, runID, scope string, now time.Time) (int64, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return 0, false
	}
	want := devServerTokenMAC(h.devServerTokenKey(), runID, scope, parts[1], parts[0])
	if !hmac.Equal([]byte(parts[2]), []byte(want)) {
		return 0, false
	}
	expires, err := strconv.ParseInt(parts[0], 36, 64)
	if err != nil || now.Unix() >= expires {
		return 0, false
	}
	userID, err := strconv.ParseInt(parts[1], 36, 64)
	if err != nil || userID <= 0 {
		return 0, false
	}
	return userID, true
}

// splitDevServerRunSegment splits "{runID}" or "{runID}~{token}".
func splitDevServerRunSegment(segment string) (runID, token string, ok bool) {
	runID, token, tokenized := strings.Cut(segment, devServerTokenSeparator)
	if !devServerRunIDPattern.MatchString(runID) || tokenized && token == "" {
		return "", "", false
	}
	return runID, token, true
}

// devServerRunSegment is the run segment of a preview path.
func devServerRunSegment(runID, token string) string {
	if token == "" {
		return runID
	}
	return runID + devServerTokenSeparator + token
}

// devServerTokenUser authorizes a request by its path token: the token must
// be valid and its user still enabled. The user becomes the request user, so
// the access check that follows sees them.
func (h *browserHandlers) devServerTokenUser(c *gin.Context, runID, scope, token string) bool {
	userID, ok := h.verifyDevServerToken(token, runID, scope, time.Now())
	if !ok {
		return false
	}
	stored, ok := h.repo.User(userID)
	if !ok || stored.Disabled() {
		return false
	}
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), requestUserContextKey{}, domainUserToAuth(stored)))
	return true
}

// devServerTokenRedirect sends a navigation authorized by the session cookie
// to the same address under a fresh token.
func (h *browserHandlers) devServerTokenRedirect(c *gin.Context, runID, scope string, userID int64) {
	c.Header("Cache-Control", "no-store")
	c.Redirect(http.StatusFound, h.devServerTokenTarget(c.Request, runID, scope, userID))
}

// devServerTokenTarget is the request's address under a fresh token of
// userID; any token the address carried is replaced.
func (h *browserHandlers) devServerTokenTarget(r *http.Request, runID, scope string, userID int64) string {
	escaped := r.URL.EscapedPath()
	tail := escaped[len(devServerPathPrefix):]
	_, tail, _ = strings.Cut(tail, "/")
	target := devServerPathPrefix + devServerRunSegment(runID, h.issueDevServerToken(runID, scope, userID, time.Now())) + "/" + tail
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	return target
}

// devServerTopLevel reports a navigation of a browser window itself (the
// preview opened in a new window, a pasted link), as opposed to the panel's
// frame or the page's own resources. Only browsers sending fetch metadata
// are recognized.
func devServerTopLevel(r *http.Request) bool {
	return preview.StandaloneNavigation(r)
}

// devServerWindow answers a top-level navigation with a platform page that
// frames the preview under the viewer's own token. The path token alone
// never authorizes a window: a tokenized address copied from somewhere opens
// only for a signed-in user who may drive the run, under their own token.
// Inside the frame, the page's root navigations reach the stray recovery as
// they do in the panel.
func (h *browserHandlers) devServerWindow(c *gin.Context, runID, scope string, userID int64) {
	preview.WriteStandaloneFrame(c.Writer, c.Request, h.devServerTokenTarget(c.Request, runID, scope, userID))
}

// devServerPreflight answers a CORS preflight of a token-authorized request
// itself: the sandboxed page is cross-origin to the platform, while on the
// execution machine the dev server sees same-origin requests that need none.
func devServerPreflight(c *gin.Context) bool {
	r := c.Request
	if r.Method != http.MethodOptions || r.Header.Get("Access-Control-Request-Method") == "" {
		return false
	}
	h := c.Writer.Header()
	h.Set("Access-Control-Allow-Methods", r.Header.Get("Access-Control-Request-Method"))
	if headers := r.Header.Get("Access-Control-Request-Headers"); headers != "" {
		h.Set("Access-Control-Allow-Headers", headers)
	}
	h.Set("Access-Control-Max-Age", "600")
	c.Status(http.StatusNoContent)
	return true
}

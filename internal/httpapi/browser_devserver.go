package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/locale"
	"agentflow/internal/preview"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

// Dev server preview: the user's own browser renders a dev server running in
// the run sandbox, under /devpreview/{runID}/{port}/ on the platform origin,
// so the page is native (input, scrolling, devtools) instead of a screencast.
// Like build previews it lives under a path prefix: markup, module imports and
// stylesheets are rewritten under it, the HTML gets the history shim and an
// intercept script, and requests a page still sends to root paths are
// redirected back under the prefix by Referer. Each request travels the
// browser operation channel ("http") to the executor hosting the sandbox.
// Workspace files the Agent opens as file:// are served the same way under
// /devpreview/{runID}/file/ (operation "file"), as they are, unrewritten.

const (
	devServerPathPrefix   = "/devpreview/"
	devServerTimeout      = 90 * time.Second
	devServerRequestLimit = 8 << 20
)

var devServerRunIDPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

func devServerPrefix(runID string, port int) string {
	return devServerTokenPrefix(runID, "", port)
}

// devServerTokenPrefix is the path prefix of a page served under a token
// (see browser_devserver_token.go); token may be empty.
func devServerTokenPrefix(runID, token string, port int) string {
	return devServerPathPrefix + devServerRunSegment(runID, token) + "/" + strconv.Itoa(port)
}

// devServerPath is a parsed /devpreview/{runID}[~{token}]/{port}/{rest}.
type devServerPath struct {
	runID, token string
	port         int
	rest         string
	slash        bool
}

func (p devServerPath) prefix() string { return devServerTokenPrefix(p.runID, p.token, p.port) }

// parseDevServerPath splits /devpreview/{runID}/{port}/{rest}. rest keeps its
// escaping; slash reports whether anything, even "/", follows the port.
func parseDevServerPath(escaped string) (runID string, port int, rest string, slash, ok bool) {
	p, ok := parseDevServerTokenPath(escaped)
	return p.runID, p.port, p.rest, p.slash, ok
}

// parseDevServerTokenPath is parseDevServerPath keeping the path token.
func parseDevServerTokenPath(escaped string) (devServerPath, bool) {
	tail, found := strings.CutPrefix(escaped, devServerPathPrefix)
	if !found {
		return devServerPath{}, false
	}
	segment, tail, found := strings.Cut(tail, "/")
	if !found {
		return devServerPath{}, false
	}
	runID, token, ok := splitDevServerRunSegment(segment)
	if !ok {
		return devServerPath{}, false
	}
	rawPort, rest, slash := strings.Cut(tail, "/")
	port, err := strconv.Atoi(rawPort)
	if err != nil || port <= 0 || port > 65535 || strconv.Itoa(port) != rawPort {
		return devServerPath{}, false
	}
	return devServerPath{runID: runID, token: token, port: port, rest: rest, slash: slash}, true
}

// devServerHost runs before routing, like the build preview host: it serves
// /devpreview/ and sends a dev page's root-path requests back under its prefix.
func (h *browserHandlers) devServerHost() gin.HandlerFunc {
	return func(c *gin.Context) {
		r := c.Request
		if runID, token, file, ok := parseDevFileTokenPath(r.URL.Path); ok {
			h.serveDevFile(c, runID, token, file)
			c.Abort()
			return
		}
		p, ok := parseDevServerTokenPath(r.URL.EscapedPath())
		if !ok {
			if target, stray := devServerStrayTarget(r); stray {
				c.Redirect(http.StatusTemporaryRedirect, target)
				c.Abort()
				return
			}
			if preview.StrayFrameNavigation(r) {
				// A sandboxed page (dev server or run preview) sent its frame
				// to a root path without a Referer; recover it in the frame.
				preview.WriteStrayFrameRecovery(c.Writer, r)
				c.Abort()
				return
			}
			c.Next()
			return
		}
		if !p.slash {
			target := p.prefix() + "/"
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			c.Redirect(http.StatusFound, target)
			c.Abort()
			return
		}
		h.proxyDevServer(c, p, "/"+p.rest)
		c.Abort()
	}
}

// devServerStrayTarget maps a request a dev page sent to a root path (module
// imports such as /src/App.tsx, assets, links, forms) under the page's
// prefix. Dev pages are served with Referrer-Policy: same-origin, so their
// requests name the page they come from.
func devServerStrayTarget(r *http.Request) (string, bool) {
	if strings.HasPrefix(r.URL.Path, devServerPathPrefix) || websocket.IsWebSocketUpgrade(r) {
		return "", false
	}
	ref, err := url.Parse(r.Referer())
	if err != nil || ref.Host == "" {
		return "", false
	}
	p, ok := parseDevServerTokenPath(ref.EscapedPath())
	if !ok {
		return "", false
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin":
	case "":
		// Plain-HTTP deployments get no fetch metadata; compare hosts.
		if !strings.EqualFold(ref.Host, r.Host) {
			return "", false
		}
	default:
		return "", false
	}
	target := p.prefix() + r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	return target, true
}

func (h *browserHandlers) proxyDevServer(c *gin.Context, p devServerPath, path string) {
	runID, port := p.runID, p.port
	r := c.Request
	if websocket.IsWebSocketUpgrade(r) {
		devServerFail(c, http.StatusNotImplemented, "Real-time connections to the development server (such as hot updates) are not currently supported. Please refresh the page after modifying the code.", false)
		return
	}
	run, viaToken, ok := h.devServerRun(c, runID, p.token, devServerScope(port))
	if !ok {
		return
	}
	r = c.Request
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, r.Body, devServerRequestLimit))
	if err != nil {
		devServerFail(c, http.StatusRequestEntityTooLarge, "The request body is too large", false)
		return
	}
	prefix := p.prefix()
	target := path
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	req := domain.BrowserRequest{Operation: "http", HTTP: &domain.BrowserHTTPRequest{
		Port: port, Method: r.Method, Path: target, Header: devServerRequestHeader(r, prefix, port, viaToken), Body: body,
	}}
	res, ok := h.devServerFetch(c, run, req, "The development server is temporarily unavailable")
	if !ok {
		return
	}
	writeDevServerResponse(c, res, prefix, port, path)
}

// devServerRun resolves the run of a preview request for a user who may
// drive its workspace; otherwise it answers the request itself. A request
// under a valid path token acts as the user the token was issued to (the
// sandboxed page sends no cookie); a navigation authorized by the session
// cookie is redirected under a fresh token, so the page it loads can reach
// its own resources. scope is the port or "file" the request is for.
// viaToken reports that the path token, not the session cookie, authorized
// the request: it came from the sandboxed page itself.
func (h *browserHandlers) devServerRun(c *gin.Context, runID, token, scope string) (run domain.Run, viaToken, ok bool) {
	run, ok = h.repo.RunState(runID)
	if !ok {
		devServerFail(c, http.StatusNotFound, "run not found", false)
		return domain.Run{}, false, false
	}
	r := c.Request
	if devServerTopLevel(r) {
		// A window needs the viewer's own session, whatever token its
		// address carries (see devServerWindow).
		user, ok := h.requestUser(r, false)
		if !ok {
			devServerFail(c, http.StatusUnauthorized, "Please log in to the platform first", false)
			return domain.Run{}, false, false
		}
		if !h.canControl(r, run, user.ID) {
			devServerFail(c, http.StatusForbidden, "Do not have access to the development server for this task", false)
			return domain.Run{}, false, false
		}
		if user.ID > 0 {
			h.devServerWindow(c, runID, scope, user.ID)
			return domain.Run{}, false, false
		}
	}
	viaToken = token != "" && h.devServerTokenUser(c, runID, scope, token)
	r = c.Request
	user, ok := h.requestUser(r, false)
	if !ok {
		if token != "" {
			devServerFail(c, http.StatusUnauthorized, "The preview link has expired. Refresh the preview.", false)
			return domain.Run{}, false, false
		}
		devServerFail(c, http.StatusUnauthorized, "Please log in to the platform first", false)
		return domain.Run{}, false, false
	}
	if !h.canControl(r, run, user.ID) {
		devServerFail(c, http.StatusForbidden, "Do not have access to the development server for this task", false)
		return domain.Run{}, false, false
	}
	if !viaToken && user.ID > 0 && (r.Method == http.MethodGet || r.Method == http.MethodHead) && devServerNavigation(r) {
		h.devServerTokenRedirect(c, runID, scope, user.ID)
		return domain.Run{}, false, false
	}
	if viaToken {
		// The token is the only credential and no cookie is read, so the
		// opaque page (origin "null") may read what the token grants: module
		// scripts, fonts and fetches are CORS requests from there.
		c.Header("Access-Control-Allow-Origin", "*")
		// Without this the page could read only CORS-safelisted response
		// headers of its own dev server (X-Total-Count, ETag, ...).
		c.Header("Access-Control-Expose-Headers", "*")
		if devServerPreflight(c) {
			return domain.Run{}, false, false
		}
	}
	h.touchWorkspace(run.ID)
	return run, viaToken, true
}

// devServerFetch runs a preview operation on the executor, starting the run
// browser when it is not up: dev server ports live in its network namespace
// and file:// paths are the ones it sees. Failures are answered here.
func (h *browserHandlers) devServerFetch(c *gin.Context, run domain.Run, req domain.BrowserRequest, unavailable string) (*domain.BrowserHTTPResponse, bool) {
	r := c.Request
	state, opErr := h.devServerCall(r.Context(), run, req)
	if state.HTTP == nil && !state.Available && opErr == "" {
		req.Ensure = true
		state, opErr = h.devServerCall(r.Context(), run, req)
	}
	if opErr == errRunnerPreviewBusy.Error() {
		c.Header("Retry-After", "1")
		devServerFail(c, http.StatusServiceUnavailable, opErr, false)
		return nil, false
	}
	if opErr != "" {
		if strings.Contains(opErr, "Unsupported browser operation") {
			opErr = "The executor version is too old and does not support native preview. Please upgrade the executor."
		}
		devServerFail(c, http.StatusBadGateway, opErr, false)
		return nil, false
	}
	if state.HTTP == nil {
		devServerFail(c, http.StatusBadGateway, firstNonEmpty(state.Reason, unavailable), devServerNavigation(r))
		return nil, false
	}
	return state.HTTP, true
}

func (h *browserHandlers) devServerCall(ctx context.Context, run domain.Run, req domain.BrowserRequest) (domain.BrowserState, string) {
	// Starting the sandbox browser uses the existing control path and its
	// prepared workspace specification. Live resources use the preview link.
	if !req.Ensure && h.runnerControls != nil {
		if tunnel := h.runnerControls.previewTunnel(h.engine.RunExecutionRunner(run)); tunnel != nil {
			request, err := h.engine.BrowserWorkspaceRequest(run, &req)
			if err != nil {
				return domain.BrowserState{Reason: err.Error()}, ""
			}
			previewCtx, cancel := context.WithTimeout(ctx, browserRequestTimeout(req))
			defer cancel()
			state, opErr, err := tunnel.request(previewCtx, request)
			switch {
			case err == nil:
				return state, opErr
			case errors.Is(err, errRunnerPreviewBusy):
				return state, err.Error()
			case !errors.Is(err, errRunnerWorkspaceUnavailable):
				return state, "浏览器所在执行端不可达：" + err.Error()
			}
			// The connection closed while the request was still waiting.
		}
	}
	payload, opErr := h.dispatch(ctx, run, req)
	var state domain.BrowserState
	_ = json.Unmarshal(payload, &state)
	return state, opErr
}

func devServerNavigation(r *http.Request) bool {
	if mode := r.Header.Get("Sec-Fetch-Mode"); mode != "" {
		return mode == "navigate"
	}
	return r.Method == http.MethodGet && strings.Contains(r.Header.Get("Accept"), "text/html")
}

// Request headers that carry the platform's identity or the proxy chain stay
// on this side; the sandbox only sees what a browser talking to the dev
// server directly would send.
var devServerRequestHeaders = map[string]bool{
	"Accept": true, "Accept-Language": true, "Cache-Control": true, "Pragma": true,
	"Content-Type": true, "If-None-Match": true, "If-Modified-Since": true, "If-Match": true,
	"If-Unmodified-Since": true, "Range": true, "If-Range": true, "User-Agent": true,
	"Sec-Fetch-Dest": true, "Sec-Fetch-Mode": true, "Sec-Fetch-Site": true, "Sec-Fetch-User": true,
	"Sec-Ch-Ua": true, "Sec-Ch-Ua-Mobile": true, "Sec-Ch-Ua-Platform": true,
	"Upgrade-Insecure-Requests": true, "Purpose": true, "Sec-Purpose": true,
}

var devServerBlockedXHeaders = []string{"X-Forwarded-", "X-Real-", "X-Client-", "X-Rio-", "X-Tai-", "X-Ext-", "X-Original-"}

// viaToken marks a request of the sandboxed page itself (see devServerRun).
func devServerRequestHeader(r *http.Request, prefix string, port int, viaToken bool) map[string][]string {
	out := map[string][]string{}
	for name, values := range r.Header {
		key := http.CanonicalHeaderKey(name)
		switch {
		case devServerRequestHeaders[key]:
		case key == "Authorization":
			// Browsers replay cached Basic credentials of the platform itself.
			if v := r.Header.Get(key); v == "" || strings.HasPrefix(strings.ToLower(v), "basic ") {
				continue
			}
		case strings.HasPrefix(key, "X-") && !devServerBlockedXHeader(key):
		default:
			continue
		}
		out[key] = values
	}
	local := "http://localhost:" + strconv.Itoa(port)
	if r.Header.Get("Origin") != "" {
		out["Origin"] = []string{local}
	}
	// The sandbox makes the page's own requests cross-site ("null" origin),
	// while the dev server serves that page on its own origin. Dev servers
	// that check fetch metadata (Next.js answers cross-site /_next requests
	// with 403) must see what a browser on localhost would send, as Origin
	// does above. A navigation the user started ("none") stays as it is.
	if site := r.Header.Get("Sec-Fetch-Site"); viaToken && site != "" && site != "none" {
		out["Sec-Fetch-Site"] = []string{"same-origin"}
	}
	if ref, err := url.Parse(r.Referer()); err == nil {
		if refPath, ok := parseDevServerTokenPath(ref.EscapedPath()); ok && refPath.prefix() == prefix {
			referer := local + "/" + refPath.rest
			if ref.RawQuery != "" {
				referer += "?" + ref.RawQuery
			}
			out["Referer"] = []string{referer}
		}
	}
	if tags := devServerUpstreamETags(r.Header.Values("If-None-Match")); tags != "" {
		out["If-None-Match"] = []string{tags}
	} else {
		delete(out, "If-None-Match")
	}
	cookiePrefix := preview.DevServerCookiePrefix(prefix)
	var cookies []string
	for _, cookie := range r.Cookies() {
		if name, ok := strings.CutPrefix(cookie.Name, cookiePrefix); ok && name != "" {
			cookies = append(cookies, name+"="+cookie.Value)
		}
	}
	if len(cookies) > 0 {
		out["Cookie"] = []string{strings.Join(cookies, "; ")}
	}
	return out
}

// devServerRewriteVersion tags the ETags of rewritten responses: a cached
// copy rewritten by an older gateway must not be revalidated as current.
const devServerRewriteVersion = "-af1"

func devServerETag(etag string) string {
	if strings.HasSuffix(etag, `"`) {
		return strings.TrimSuffix(etag, `"`) + devServerRewriteVersion + `"`
	}
	return etag + devServerRewriteVersion
}

// devServerUpstreamETags keeps the If-None-Match tags this gateway version
// issued, restored to the dev server's own form.
func devServerUpstreamETags(values []string) string {
	var tags []string
	for _, value := range values {
		for _, tag := range strings.Split(value, ",") {
			tag = strings.TrimSpace(tag)
			quoted := strings.HasSuffix(tag, `"`)
			bare := strings.TrimSuffix(tag, `"`)
			if !strings.HasSuffix(bare, devServerRewriteVersion) {
				continue
			}
			bare = strings.TrimSuffix(bare, devServerRewriteVersion)
			if quoted {
				bare += `"`
			}
			tags = append(tags, bare)
		}
	}
	return strings.Join(tags, ", ")
}

func devServerBlockedXHeader(key string) bool {
	for _, prefix := range devServerBlockedXHeaders {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// devPreviewCSP sandboxes dev server pages and workspace files into an opaque
// origin. They are always served by the platform host, so they never keep
// their origin.
var devPreviewCSP = preview.SandboxCSP(false)

// Response headers that would reach beyond the preview: framing and CSP that
// block the side panel, HSTS and Clear-Site-Data for the platform origin, and
// Service-Worker-Allowed, which would let a worker control the platform,
// and resource policies that assume the page shares the dev server's origin.
var devServerDroppedResponseHeaders = map[string]bool{
	"Content-Length": true, "Content-Security-Policy": true, "Content-Security-Policy-Report-Only": true,
	"X-Frame-Options": true, "Strict-Transport-Security": true, "Clear-Site-Data": true,
	"Service-Worker-Allowed": true, "Referrer-Policy": true, "Set-Cookie": true, "Location": true,
	"Alt-Svc": true, "Access-Control-Allow-Origin": true, "Access-Control-Allow-Credentials": true,
	"Access-Control-Expose-Headers": true,
	// The sandboxed page is cross-origin to its own assets; a same-origin
	// or same-site policy written for localhost would block them, and so
	// would COEP require-corp (or credentialless) on the page, which asks
	// every asset of the opaque origin for a CORP or CORS opt-in. A framed,
	// sandboxed page can't be cross-origin isolated anyway.
	"Cross-Origin-Resource-Policy": true, "Cross-Origin-Embedder-Policy": true,
	"Cross-Origin-Embedder-Policy-Report-Only": true,
}

// upstreamPath is the escaped path the dev server was asked for.
func writeDevServerResponse(c *gin.Context, res *domain.BrowserHTTPResponse, prefix string, port int, upstreamPath string) {
	header := c.Writer.Header()
	for name, values := range res.Header {
		key := http.CanonicalHeaderKey(name)
		if devServerDroppedResponseHeaders[key] {
			continue
		}
		for _, v := range values {
			header.Add(key, v)
		}
	}
	for name, values := range res.Header {
		switch http.CanonicalHeaderKey(name) {
		case "Location":
			if len(values) > 0 {
				header.Set("Location", preview.RewriteDevServerLocation(values[0], prefix, port, upstreamPath,
					c.Request.Host, c.Request.Header.Get("X-Forwarded-Host")))
			}
		case "Set-Cookie":
			for _, v := range values {
				header.Add("Set-Cookie", rewriteDevServerCookie(v, prefix))
			}
		}
	}
	if etag := header.Get("Etag"); etag != "" {
		header.Set("Etag", devServerETag(etag))
	}
	// Root-path requests find their way back by Referer.
	header.Set("Referrer-Policy", "same-origin")
	// The dev server runs workspace code; it must not run with the platform
	// origin and the viewer's session. Upstream CSP was dropped above.
	preview.SetIsolationHeaders(header, devPreviewCSP)
	body := res.Body
	if header.Get("Content-Encoding") == "" {
		mediaType := strings.ToLower(strings.TrimSpace(strings.Split(header.Get("Content-Type"), ";")[0]))
		switch mediaType {
		case "text/html", "application/xhtml+xml":
			body = preview.RewriteDevServerHTML(body, prefix, port)
		case "text/javascript", "application/javascript", "application/x-javascript", "text/ecmascript", "application/ecmascript":
			body = preview.RewriteDevServerScript(body, prefix)
		case "text/css":
			body = preview.RewriteDevServerCSS(body, prefix)
		}
	}
	header.Set("Content-Length", strconv.Itoa(len(body)))
	status := res.Status
	if status < 100 || status > 999 {
		status = http.StatusBadGateway
	}
	c.Status(status)
	if c.Request.Method != http.MethodHead && status != http.StatusNoContent && status != http.StatusNotModified {
		_, _ = c.Writer.Write(body)
	}
}

// rewriteDevServerCookie namespaces a dev server cookie by run and port and keeps it
// on the platform host under the preview prefix.
func rewriteDevServerCookie(raw, prefix string) string {
	parts := strings.Split(raw, ";")
	out := []string{preview.DevServerCookiePrefix(prefix) + strings.TrimSpace(parts[0])}
	for _, attr := range parts[1:] {
		attr = strings.TrimSpace(attr)
		name, value, _ := strings.Cut(attr, "=")
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "":
			continue
		case "domain":
			continue
		case "path":
			value = strings.TrimSpace(value)
			if !strings.HasPrefix(value, "/") {
				value = "/"
			}
			if value != prefix && !strings.HasPrefix(value, prefix+"/") {
				value = prefix + value
			}
			attr = "Path=" + value
		}
		out = append(out, attr)
	}
	return strings.Join(out, "; ")
}

var devServerPortError = regexp.MustCompile(`^端口 ([0-9]+) (上没有正在监听的开发服务器|的开发服务器响应超时)$`)

func devServerErrorMessage(lang locale.Language, message string, status int) string {
	if !lang.IsEnglish() {
		return message
	}
	if message == errRunnerPreviewBusy.Error() {
		return "The preview is busy. Try again shortly."
	}
	if match := devServerPortError.FindStringSubmatch(message); match != nil {
		if match[2] == "上没有正在监听的开发服务器" {
			return "No development server is listening on port " + match[1] + "."
		}
		return "The development server on port " + match[1] + " timed out."
	}
	if file, ok := strings.CutPrefix(message, "文件不存在："); ok {
		return "File not found: " + file
	}
	if directory, ok := strings.CutPrefix(message, "目录下没有 index.html："); ok {
		return "No index.html in directory: " + directory
	}
	return localizedErrorMessage(lang, message, status)
}

func devServerFail(c *gin.Context, status int, message string, retry bool) {
	lang := locale.Request(c.Request)
	message = devServerErrorMessage(lang, message, status)
	c.Header("Content-Language", lang.Text("zh-CN", "en"))
	c.Header("Cache-Control", "no-store")
	preview.SetIsolationHeaders(c.Writer.Header(), devPreviewCSP)
	if !devServerNavigation(c.Request) {
		c.Data(status, "text/plain; charset=utf-8", []byte(message))
		return
	}
	refresh := ""
	hint := ""
	if retry {
		refresh = `<meta http-equiv="refresh" content="3">`
		hint = `<p class="hint">` + lang.Text("页面每 3 秒自动重试；让 Agent 启动开发服务器后这里会自动打开。", "This page retries every three seconds and opens when the agent starts the development server.") + `</p>`
	}
	page := fmt.Sprintf(`<!doctype html><html lang="%s"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">%s<title>%s</title><style>body{margin:0;min-height:100vh;display:grid;place-items:center;font:14px/1.6 -apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif;color:#3b3f45;background:#f7f8fa}@media(prefers-color-scheme:dark){body{color:#d7dae0;background:#1d1f23}}main{max-width:420px;padding:24px;text-align:center}.hint{opacity:.65;font-size:13px}</style></head><body><main><p>%s</p>%s</main></body></html>`,
		lang.Text("zh-CN", "en"), refresh, lang.Text("开发服务器预览", "Development preview"), html.EscapeString(message), hint)
	body := []byte(page)
	if prefix, ok := devServerBridgePrefix(c.Request); ok {
		// The panel resets its bridge state on every load; without a bridge
		// here it would fall back to reading a frame it cannot reach.
		body = preview.InjectPreviewBridge(body, prefix)
	}
	c.Data(status, "text/html; charset=utf-8", body)
}

// devServerBridgePrefix is the preview prefix of a /devpreview/ request, as
// the bridge strips it from the address it reports.
func devServerBridgePrefix(r *http.Request) (string, bool) {
	if runID, token, _, ok := parseDevFileTokenPath(r.URL.Path); ok {
		return devServerPathPrefix + devServerRunSegment(runID, token) + "/" + devServerFileSegment, true
	}
	if p, ok := parseDevServerTokenPath(r.URL.EscapedPath()); ok {
		return p.prefix(), true
	}
	return "", false
}

// devServerFileSegment marks workspace files in place of a port:
// /devpreview/{runID}/file/{absolute path} serves what the run browser opens
// as file://{absolute path}, so relative links resolve as they do there.
const devServerFileSegment = "file"

// parseDevFilePath splits /devpreview/{runID}/file/{path} of an unescaped
// request path; file is absolute and cleaned, keeping a trailing slash.
func parseDevFilePath(p string) (runID, file string, ok bool) {
	runID, _, file, ok = parseDevFileTokenPath(p)
	return runID, file, ok
}

// parseDevFileTokenPath is parseDevFilePath keeping the path token of
// /devpreview/{runID}~{token}/file/{path}.
func parseDevFileTokenPath(p string) (runID, token, file string, ok bool) {
	tail, found := strings.CutPrefix(p, devServerPathPrefix)
	if !found {
		return "", "", "", false
	}
	segment, tail, found := strings.Cut(tail, "/")
	if !found {
		return "", "", "", false
	}
	if runID, token, ok = splitDevServerRunSegment(segment); !ok {
		return "", "", "", false
	}
	rest, found := strings.CutPrefix(tail, devServerFileSegment+"/")
	if !found || rest == "" {
		return "", "", "", false
	}
	file = path.Clean("/" + rest)
	if strings.HasSuffix(rest, "/") && file != "/" {
		file += "/"
	}
	return runID, token, file, true
}

func (h *browserHandlers) serveDevFile(c *gin.Context, runID, token, file string) {
	if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead && c.Request.Method != http.MethodOptions {
		devServerFail(c, http.StatusMethodNotAllowed, "Workspace files only support reading", false)
		return
	}
	run, _, ok := h.devServerRun(c, runID, token, devServerScope(0))
	if !ok {
		return
	}
	r := c.Request
	if r.Method == http.MethodOptions {
		devServerFail(c, http.StatusMethodNotAllowed, "Workspace files only support reading", false)
		return
	}
	res, ok := h.devServerFetch(c, run, domain.BrowserRequest{Operation: "file", File: file}, "Workspace files are temporarily unavailable")
	if !ok {
		return
	}
	header := c.Writer.Header()
	if res.Status == http.StatusMovedPermanently {
		// A directory: serve it with a slash so its relative links resolve.
		target := r.URL.EscapedPath() + "/"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		c.Redirect(http.StatusMovedPermanently, target)
		return
	}
	if v := res.Header["Content-Type"]; len(v) > 0 {
		header.Set("Content-Type", v[0])
	}
	// The Agent keeps editing these files; always revalidate.
	header.Set("Cache-Control", "no-cache")
	header.Set("Referrer-Policy", "same-origin")
	// Workspace files are written by any project member; an HTML file opened
	// by an administrator must not run with the platform origin.
	preview.SetIsolationHeaders(header, devPreviewCSP)
	status := res.Status
	if status < 100 || status > 999 {
		status = http.StatusBadGateway
	}
	body := res.Body
	if status == http.StatusOK && strings.EqualFold(strings.TrimSpace(strings.Split(header.Get("Content-Type"), ";")[0]), "text/html") {
		// The sandboxed page is opaque to the side panel; the bridge lets it
		// show the address, drive history and mark elements.
		body = preview.InjectPreviewBridge(body, devServerPathPrefix+devServerRunSegment(runID, token)+"/"+devServerFileSegment)
	}
	if status >= 400 {
		lang := locale.Request(r)
		body = []byte(devServerErrorMessage(lang, string(body), status))
		header.Set("Content-Language", lang.Text("zh-CN", "en"))
		header.Set("Cache-Control", "no-store")
	}
	header.Set("Content-Length", strconv.Itoa(len(body)))
	c.Status(status)
	if r.Method != http.MethodHead {
		_, _ = c.Writer.Write(body)
	}
}

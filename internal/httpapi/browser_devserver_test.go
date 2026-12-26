package httpapi

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/engine"
	"agentflow/internal/preview"
	"agentflow/internal/runtime"

	"github.com/gin-gonic/gin"
)

// fakeHostBrowser registers a host browser for runID the way a host driver
// does, so dev server requests are served from this machine's loopback.
func fakeHostBrowser(t *testing.T, runID string) {
	t.Helper()
	fakeHostBrowserIn(t, runID, "")
}

// fakeHostBrowserIn also records the workspace the browser serves file:// from.
func fakeHostBrowserIn(t *testing.T, runID, workspace string) {
	t.Helper()
	devtools := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	t.Cleanup(devtools.Close)
	_, rawPort, _ := net.SplitHostPort(strings.TrimPrefix(devtools.URL, "http://"))
	port, _ := strconv.Atoi(rawPort)
	dir := filepath.Join(os.TempDir(), "agentflow-browser", runID)
	_ = os.RemoveAll(dir)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	record, _ := json.Marshal(map[string]any{"pid": os.Getpid(), "owner": os.Getpid(), "webSocket": "ws://127.0.0.1:" + rawPort, "port": port, "workspace": workspace})
	if err := os.WriteFile(filepath.Join(dir, "endpoint.json"), record, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDevServerPreviewProxiesTheSandboxPort(t *testing.T) {
	a, owner, _, outsider, _ := sharedWorkbenchFixture(t)
	h := &browserHandlers{deps: a.deps}
	h.engine = engine.New(h.repo, runtime.NewManager(t.TempDir()))
	fakeHostBrowser(t, "shared-run")

	var seen *http.Request
	dev := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r
		switch r.URL.Path {
		case "/":
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "1", Path: "/", Domain: "localhost"})
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
			w.Header().Set("Cross-Origin-Embedder-Policy", "require-corp")
			w.Header().Set("Cross-Origin-Embedder-Policy-Report-Only", "require-corp")
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>app</title></head><body><script type="module" src="/src/main.ts"></script></body></html>`))
		case "/login":
			http.Redirect(w, r, "http://localhost:"+r.Host[strings.LastIndex(r.Host, ":")+1:]+"/home?x=1", http.StatusFound)
		case "/escape/relative", "/escape/root", "/escape/encoded", "/escape/platform":
			// Raw headers: http.Redirect would clean the dot segments.
			w.Header().Set("Location", map[string]string{
				"/escape/relative": "../../../api/platform/admins",
				"/escape/root":     "/../../../api/platform/admins",
				"/escape/encoded":  "/%2e%2e/%2e%2e/%2e%2e/api/platform/admins",
				"/escape/platform": "http://platform.test/api/platform/admins",
			}[r.URL.Path])
			w.WriteHeader(http.StatusFound)
		default:
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write([]byte(`export default 1`))
			if r.URL.Path == "/src/app.ts" {
				_, _ = w.Write([]byte(`;import "/src/b.ts"`))
			}
		}
	}))
	defer dev.Close()
	_, devPort, _ := net.SplitHostPort(strings.TrimPrefix(dev.URL, "http://"))
	prefix := "/devpreview/shared-run/" + devPort

	g := gin.New()
	user := owner
	g.Use(func(c *gin.Context) {
		// A zero user is a request without the platform session cookie, as
		// the sandboxed page's own requests are.
		if user.ID != 0 {
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), requestUserContextKey{}, domainUserToAuth(user)))
		}
	})
	g.Use(h.devServerHost())
	g.NoRoute(func(c *gin.Context) { c.String(404, "platform") })
	serve := func(method, path string, header map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://platform.test"+path, nil)
		for k, v := range header {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		g.ServeHTTP(rec, req)
		return rec
	}

	if rec := serve("GET", prefix, nil); rec.Code != 302 || rec.Header().Get("Location") != prefix+"/" {
		t.Fatalf("bare prefix: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	// The panel's navigation carries the session cookie and is sent to the
	// same address under a path token: the sandboxed page sends no cookie, so
	// everything it loads must carry the token instead.
	rec := serve("GET", prefix+"/?q=1", map[string]string{"Accept": "text/html"})
	tokenized, ok := parseDevServerTokenPath(strings.SplitN(rec.Header().Get("Location"), "?", 2)[0])
	if rec.Code != 302 || !ok || tokenized.token == "" || tokenized.runID != "shared-run" || !strings.HasSuffix(rec.Header().Get("Location"), "/?q=1") {
		t.Fatalf("navigation: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	plain := prefix
	prefix = tokenized.prefix()
	user = domain.User{}
	rec = serve("GET", prefix+"/", map[string]string{"Accept": "text/html"})
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "data-af-dev-server") || !strings.Contains(body, "data-af-preview-history") || !strings.Contains(body, "data-af-preview-bridge") {
		t.Fatalf("document: %d %s", rec.Code, body)
	}
	if !strings.Contains(body, `src="`+prefix+`/src/main.ts"`) || strings.Contains(body, "<base") {
		t.Fatalf("module references must move under the prefix: %s", body)
	}
	if rec.Header().Get("X-Frame-Options") != "" || rec.Header().Get("Referrer-Policy") != "same-origin" || rec.Header().Get("Cross-Origin-Resource-Policy") != "" ||
		rec.Header().Get("Cross-Origin-Embedder-Policy") != "" || rec.Header().Get("Cross-Origin-Embedder-Policy-Report-Only") != "" {
		t.Fatalf("headers: %v", rec.Header())
	}
	// The dev server page runs workspace code: it must be sandboxed into an
	// opaque origin, never the platform's.
	assertOpaqueSandbox(t, "dev server page", rec.Header())
	if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("token responses must be readable by the opaque page: %v", rec.Header())
	}
	if cookie := rec.Header().Get("Set-Cookie"); cookie != preview.DevServerCookiePrefix(prefix)+"sid=1; Path="+prefix+"/" {
		t.Fatalf("cookie: %q", cookie)
	}

	// A module import from the page comes back under the prefix by Referer.
	rec = serve("GET", "/src/main.ts?v=2", map[string]string{"Referer": "http://platform.test" + prefix + "/", "Sec-Fetch-Site": "same-origin"})
	if rec.Code != 307 || rec.Header().Get("Location") != prefix+"/src/main.ts?v=2" {
		t.Fatalf("stray import: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := serve("GET", "/src/main.ts", map[string]string{"Referer": "http://platform.test/chatbot/", "Sec-Fetch-Site": "same-origin"}); rec.Code != 404 || rec.Body.String() != "platform" {
		t.Fatalf("platform request rerouted: %d", rec.Code)
	}
	if rec := serve("GET", "/src/main.ts", map[string]string{"Referer": "http://evil.test" + prefix + "/", "Sec-Fetch-Site": "cross-site"}); rec.Code != 404 {
		t.Fatalf("cross-site request rerouted: %d", rec.Code)
	}
	// The opaque page's own frame navigations to root paths carry no
	// Referer; they get the recovery page, which sends them under the
	// preview's prefix.
	stray := map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "iframe", "Sec-Fetch-Site": "cross-site"}
	rec = serve("GET", "/login?next=%2F", stray)
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "location.replace(target.href)") || strings.Contains(rec.Body.String(), "history.replaceState") || strings.Contains(rec.Body.String(), "next=") ||
		!strings.Contains(rec.Header().Get("Content-Security-Policy"), "script-src 'sha256-") || rec.Header().Get("Referrer-Policy") != "same-origin" {
		t.Fatalf("stray frame navigation: %d %v %s", rec.Code, rec.Header(), rec.Body.String())
	}
	stray["Sec-Fetch-Dest"] = "document"
	if rec := serve("GET", "/login", stray); rec.Body.String() != "platform" {
		t.Fatalf("top-level navigation must reach the platform: %d", rec.Code)
	}

	if rec := serve("GET", prefix+"/src/app.ts", nil); !strings.Contains(rec.Body.String(), `import "`+prefix+`/src/b.ts"`) {
		t.Fatalf("module imports: %s", rec.Body.String())
	}

	rec = serve("GET", prefix+"/login", nil)
	if rec.Code != 302 || rec.Header().Get("Location") != prefix+"/home?x=1" {
		t.Fatalf("redirect: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	// A redirect must not lead the frame out of the prefix to a platform
	// route, where the browser would send the viewer's session.
	for path, want := range map[string]string{
		"/escape/relative": prefix + "/api/platform/admins",
		"/escape/root":     prefix + "/api/platform/admins",
		"/escape/encoded":  prefix + "/api/platform/admins",
		"/escape/platform": prefix + "/",
	} {
		if rec := serve("GET", prefix+path, nil); rec.Code != 302 || rec.Header().Get("Location") != want {
			t.Fatalf("redirect %s: %d %q", path, rec.Code, rec.Header().Get("Location"))
		}
	}

	rec = serve("GET", prefix+"/src/main.ts", map[string]string{
		// Only this run's cookies reach its dev server: not the platform's,
		// not another run's on the same port, not the old port-only names.
		"Cookie": preview.DevServerCookiePrefix(prefix) + "sid=1; " + authCookieName + "=secret; " +
			"af_devpreview_other-run_" + devPort + "_leak=2; afdev" + devPort + "_old=3",
		"Origin":           "http://platform.test",
		"Sec-Fetch-Site":   "cross-site",
		"Referer":          "http://platform.test" + prefix + "/admin?a=1",
		"Staffname":        "bob",
		"X-Forwarded-For":  "10.0.0.1",
		"X-Requested-With": "XMLHttpRequest",
		"Authorization":    "Basic cGxhdGZvcm06cGFzcw==",
	})
	if rec.Code != 200 || rec.Body.String() != "export default 1" {
		t.Fatalf("module: %d %s", rec.Code, rec.Body.String())
	}
	if got := seen.Header.Get("Cookie"); got != "sid=1" {
		t.Fatalf("upstream cookie %q", got)
	}
	if seen.Host != "localhost:"+devPort || seen.Header.Get("Origin") != "http://localhost:"+devPort || seen.Header.Get("Referer") != "http://localhost:"+devPort+"/admin?a=1" {
		t.Fatalf("upstream host/origin/referer: %q %q %q", seen.Host, seen.Header.Get("Origin"), seen.Header.Get("Referer"))
	}
	// The sandbox makes the page's requests cross-site; the dev server must
	// see them as its own page's (Next.js rejects cross-site /_next loads).
	if got := seen.Header.Get("Sec-Fetch-Site"); got != "same-origin" {
		t.Fatalf("upstream Sec-Fetch-Site %q", got)
	}
	for _, name := range []string{"Staffname", "X-Forwarded-For", "Authorization"} {
		if seen.Header.Get(name) != "" {
			t.Fatalf("upstream got %s", name)
		}
	}
	if seen.Header.Get("X-Requested-With") != "XMLHttpRequest" {
		t.Fatal("app headers must pass")
	}

	if rec := serve("GET", prefix+"/", map[string]string{"Upgrade": "websocket", "Connection": "Upgrade", "Sec-Websocket-Version": "13"}); rec.Code != 501 {
		t.Fatalf("websocket: %d", rec.Code)
	}

	closed, _ := net.Listen("tcp", "127.0.0.1:0")
	_, idlePort, _ := net.SplitHostPort(closed.Addr().String())
	closed.Close()
	idle := devServerTokenPrefix("shared-run", h.issueDevServerToken("shared-run", idlePort, owner.ID, time.Now()), mustAtoi(t, idlePort))
	rec = serve("GET", idle+"/", map[string]string{"Sec-Fetch-Mode": "navigate"})
	if rec.Code != 502 || !strings.Contains(rec.Body.String(), "没有正在监听") || !strings.Contains(rec.Body.String(), `http-equiv="refresh"`) ||
		!strings.Contains(rec.Body.String(), "data-af-preview-bridge") {
		t.Fatalf("idle port: %d %s", rec.Code, rec.Body.String())
	}
	rec = serve("GET", idle+"/", map[string]string{
		"Sec-Fetch-Mode": "navigate", "Cookie": "loopforge_lang=en", "Accept-Language": "zh-CN",
	})
	if rec.Code != 502 || rec.Header().Get("Content-Language") != "en" ||
		!strings.Contains(rec.Body.String(), `<html lang="en">`) ||
		!strings.Contains(rec.Body.String(), "No development server is listening on port "+idlePort) ||
		!strings.Contains(rec.Body.String(), "This page retries every three seconds") {
		t.Fatalf("English idle port: %d %s", rec.Code, rec.Body.String())
	}

	// A CORS preflight from the opaque page is answered here.
	if rec := serve("OPTIONS", prefix+"/api/items", map[string]string{"Origin": "null", "Access-Control-Request-Method": "POST", "Access-Control-Request-Headers": "content-type"}); rec.Code != 204 ||
		rec.Header().Get("Access-Control-Allow-Origin") != "*" || rec.Header().Get("Access-Control-Allow-Methods") != "POST" || rec.Header().Get("Access-Control-Allow-Headers") != "content-type" {
		t.Fatalf("preflight: %d %v", rec.Code, rec.Header())
	}

	// Without the session cookie, only a valid token for this run and port
	// opens the dev server.
	if rec := serve("GET", plain+"/src/main.ts", nil); rec.Code != 401 {
		t.Fatalf("no cookie, no token: %d", rec.Code)
	}
	forged := devServerTokenPrefix("shared-run", tokenized.token+"x", tokenized.port)
	if rec := serve("GET", forged+"/src/main.ts", nil); rec.Code != 401 || rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("forged token: %d %v", rec.Code, rec.Header())
	}
	otherPort := devServerTokenPrefix("shared-run", tokenized.token, tokenized.port+1)
	if rec := serve("GET", otherPort+"/src/main.ts", nil); rec.Code != 401 {
		t.Fatalf("token reused on another port: %d", rec.Code)
	}
	expired := devServerTokenPrefix("shared-run", h.issueDevServerToken("shared-run", devPort, owner.ID, time.Now().Add(-3*time.Hour)), tokenized.port)
	if rec := serve("GET", expired+"/src/main.ts", nil); rec.Code != 401 {
		t.Fatalf("expired token: %d", rec.Code)
	}
	// An expired token on a navigation that still has the session is renewed.
	user = owner
	if rec := serve("GET", expired+"/app", map[string]string{"Sec-Fetch-Mode": "navigate"}); rec.Code != 302 || strings.Contains(rec.Header().Get("Location"), expired) {
		t.Fatalf("renewal: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	// The token's user must still be allowed to drive the run.
	outsiderToken := devServerTokenPrefix("shared-run", h.issueDevServerToken("shared-run", devPort, outsider.ID, time.Now()), tokenized.port)
	user = domain.User{}
	if rec := serve("GET", outsiderToken+"/", nil); rec.Code != 403 {
		t.Fatalf("outsider token: %d", rec.Code)
	}

	user = outsider
	if rec := serve("GET", plain+"/", nil); rec.Code != 403 {
		t.Fatalf("outsider: %d", rec.Code)
	}

	// A browser window (the preview opened in a new window, a pasted link)
	// gets a platform page framing the preview under the viewer's own token,
	// so root navigations reach the stray recovery as in the panel.
	window := map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document", "Sec-Fetch-Site": "none"}
	user = owner
	for _, address := range []string{plain + "/app?q=1", prefix + "/app?q=1"} {
		rec = serve("GET", address, window)
		body := rec.Body.String()
		if rec.Code != 200 || !strings.Contains(body, `<iframe src="`+prefix+`/app?q=1"`) || strings.Contains(body, "<script") ||
			!strings.Contains(rec.Header().Get("Content-Security-Policy"), "frame-src 'self'") || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("window %s: %d %v %s", address, rec.Code, rec.Header(), body)
		}
	}
	// The path token alone never opens a window: a copied tokenized address
	// needs a signed-in viewer who may drive the run.
	user = domain.User{}
	if rec := serve("GET", prefix+"/app", window); rec.Code != 401 || strings.Contains(rec.Body.String(), "<iframe") {
		t.Fatalf("token-only window: %d %s", rec.Code, rec.Body.String())
	}
	user = outsider
	if rec := serve("GET", prefix+"/app", window); rec.Code != 403 {
		t.Fatalf("outsider window with the owner's token: %d", rec.Code)
	}
	// Frames and subresources keep working with the token alone.
	user = domain.User{}
	if rec := serve("GET", prefix+"/src/main.ts", map[string]string{"Sec-Fetch-Dest": "script", "Sec-Fetch-Mode": "cors"}); rec.Code != 200 ||
		rec.Header().Get("Access-Control-Expose-Headers") != "*" {
		t.Fatalf("token subresource: %d %v", rec.Code, rec.Header())
	}
}

// A window opened on another member's tokenized address is reframed under
// the viewer's own token.
func TestDevServerWindowUsesTheViewersToken(t *testing.T) {
	a, owner, _, _, _ := sharedWorkbenchFixture(t)
	h := &browserHandlers{deps: a.deps}
	h.engine = engine.New(h.repo, runtime.NewManager(t.TempDir()))
	other := owner
	other.ID = owner.ID + 1000
	theirs := devServerTokenPrefix("shared-run", h.issueDevServerToken("shared-run", "3000", other.ID, time.Now()), 3000)
	req := httptest.NewRequest("GET", "http://platform.test"+theirs+"/app", nil)
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Dest", "document")
	g := gin.New()
	g.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), requestUserContextKey{}, domainUserToAuth(owner)))
	})
	g.Use(h.devServerHost())
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, req)
	mine := devServerTokenPrefix("shared-run", h.issueDevServerToken("shared-run", "3000", owner.ID, time.Now()), 3000)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `<iframe src="`+mine+`/app"`) || strings.Contains(rec.Body.String(), theirs) {
		t.Fatalf("window: %d %s", rec.Code, rec.Body.String())
	}
}

func mustAtoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestParseDevServerPath(t *testing.T) {
	for _, tc := range []struct {
		path  string
		run   string
		port  int
		rest  string
		slash bool
		ok    bool
	}{
		{"/devpreview/run-1/5173/src/a.ts", "run-1", 5173, "src/a.ts", true, true},
		{"/devpreview/run-1/5173/", "run-1", 5173, "", true, true},
		{"/devpreview/run-1/5173", "run-1", 5173, "", false, true},
		{"/devpreview/run-1/05173/", "", 0, "", false, false},
		{"/devpreview/run-1/70000/", "", 0, "", false, false},
		{"/devpreview/run 1/80/", "", 0, "", false, false},
		{"/devpreview/run-1", "", 0, "", false, false},
		{"/preview/run-1/80/", "", 0, "", false, false},
	} {
		run, port, rest, slash, ok := parseDevServerPath(tc.path)
		if run != tc.run || port != tc.port || rest != tc.rest || slash != tc.slash || ok != tc.ok {
			t.Fatalf("%s: %q %d %q %v %v", tc.path, run, port, rest, slash, ok)
		}
	}
}

func TestDevServerETagsCarryTheRewriteVersion(t *testing.T) {
	if got := devServerETag(`W/"12-abc"`); got != `W/"12-abc-af1"` {
		t.Fatal(got)
	}
	if got := devServerUpstreamETags([]string{`W/"12-abc-af1", "old"`, `"x-af1"`}); got != `W/"12-abc", "x"` {
		t.Fatal(got)
	}
	if got := devServerUpstreamETags([]string{`"old"`}); got != "" {
		t.Fatal(got)
	}
}

func TestRewriteDevServerCookie(t *testing.T) {
	prefix := "/devpreview/r/3000"
	for raw, want := range map[string]string{
		"a=1; Path=/; Domain=localhost; HttpOnly": "af_devpreview_r_3000_a=1; Path=/devpreview/r/3000/; HttpOnly",
		"a=1; path=/api; SameSite=Lax":            "af_devpreview_r_3000_a=1; Path=/devpreview/r/3000/api; SameSite=Lax",
		"a=1":                                     "af_devpreview_r_3000_a=1",
	} {
		if got := rewriteDevServerCookie(raw, prefix); got != want {
			t.Fatalf("%q: %q", raw, got)
		}
	}
	_ = domain.BrowserRequest{}
}

func TestDevServerPreviewServesWorkspaceFiles(t *testing.T) {
	a, owner, _, outsider, _ := sharedWorkbenchFixture(t)
	h := &browserHandlers{deps: a.deps}
	h.engine = engine.New(h.repo, runtime.NewManager(t.TempDir()))
	ws := t.TempDir()
	for name, body := range map[string]string{"demo.html": `<link href="style.css"><h1>demo</h1>`, "style.css": "h1{}", "site/index.html": "<p>site</p>"} {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(ws, name)), 0o755)
		if err := os.WriteFile(filepath.Join(ws, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fakeHostBrowserIn(t, "shared-run", ws)

	g := gin.New()
	user := owner
	g.Use(func(c *gin.Context) {
		// A zero user is a request without the platform session cookie, as
		// the sandboxed page's own requests are.
		if user.ID != 0 {
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), requestUserContextKey{}, domainUserToAuth(user)))
		}
	})
	g.Use(h.devServerHost())
	g.NoRoute(func(c *gin.Context) { c.String(404, "platform") })
	serve := func(method, path string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		g.ServeHTTP(rec, httptest.NewRequest(method, "http://platform.test"+path, nil))
		return rec
	}
	prefix := "/devpreview/shared-run/file" + ws

	rec := serve("GET", prefix+"/demo.html")
	// The file is served as written, plus the worker shim and the side panel
	// bridge: the page is opaque to the panel.
	if rec.Code != 200 || !strings.HasPrefix(rec.Body.String(), `<script data-af-preview-worker>`) ||
		!strings.Contains(rec.Body.String(), `</script><link href="style.css"><h1>demo</h1><script data-af-preview-bridge>`) ||
		!strings.Contains(rec.Body.String(), `var root = "/devpreview/shared-run/file";`) || rec.Header().Get("Content-Type") != "text/html; charset=utf-8" ||
		rec.Header().Get("Content-Length") != strconv.Itoa(rec.Body.Len()) {
		t.Fatalf("page: %d %q %v", rec.Code, rec.Body.String(), rec.Header())
	}
	if rec.Header().Get("Cache-Control") != "no-cache" || rec.Header().Get("Referrer-Policy") != "same-origin" {
		t.Fatalf("headers: %v", rec.Header())
	}
	// A member's evil.html opened by an administrator runs without the
	// platform origin.
	assertOpaqueSandbox(t, "workspace file", rec.Header())
	if rec := serve("GET", prefix+"/missing.html"); rec.Code < 400 {
		t.Fatalf("missing file: %d", rec.Code)
	} else {
		assertOpaqueSandbox(t, "workspace file error", rec.Header())
	}
	if rec := serve("GET", prefix+"/style.css"); rec.Code != 200 || rec.Header().Get("Content-Type") != "text/css; charset=utf-8" {
		t.Fatalf("stylesheet: %d %v", rec.Code, rec.Header())
	}
	if rec := serve("GET", prefix+"/site"); rec.Code != 301 || rec.Header().Get("Location") != prefix+"/site/" {
		t.Fatalf("directory: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := serve("GET", prefix+"/site/"); rec.Code != 200 || !strings.HasPrefix(rec.Body.String(), "<script data-af-preview-worker>") || !strings.Contains(rec.Body.String(), "</script><p>site</p><script data-af-preview-bridge>") {
		t.Fatalf("index: %d %q", rec.Code, rec.Body.String())
	}
	if rec := serve("HEAD", prefix+"/site/"); rec.Code != 200 || rec.Body.Len() != 0 {
		t.Fatalf("head: %d %q", rec.Code, rec.Body.String())
	}
	if rec := serve("GET", prefix+"/missing.html"); rec.Code != 404 {
		t.Fatalf("missing: %d", rec.Code)
	}
	request := httptest.NewRequest("GET", "http://platform.test"+prefix+"/缺档.html", nil)
	request.Header.Set("Accept-Language", "en")
	missing := httptest.NewRecorder()
	g.ServeHTTP(missing, request)
	if missing.Code != 404 || missing.Body.String() != "File not found: "+ws+"/缺档.html" ||
		missing.Header().Get("Content-Length") != strconv.Itoa(missing.Body.Len()) {
		t.Fatalf("English missing file: %d %q %v", missing.Code, missing.Body.String(), missing.Header())
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(ws), "secret.txt"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rec := serve("GET", prefix+"/../secret.txt"); rec.Code != 403 {
		t.Fatalf("outside: %d %q", rec.Code, rec.Body.String())
	}
	if rec := serve("POST", prefix+"/demo.html"); rec.Code != 405 {
		t.Fatalf("post: %d", rec.Code)
	}
	// The panel's navigation is moved under a token; the page's relative
	// stylesheet then resolves under it and loads without the cookie.
	nav := httptest.NewRequest("GET", "http://platform.test"+prefix+"/demo.html", nil)
	nav.Header.Set("Sec-Fetch-Mode", "navigate")
	navRec := httptest.NewRecorder()
	g.ServeHTTP(navRec, nav)
	runID, token, file, ok := parseDevFileTokenPath(navRec.Header().Get("Location"))
	if navRec.Code != 302 || !ok || runID != "shared-run" || token == "" || file != ws+"/demo.html" {
		t.Fatalf("file navigation: %d %q", navRec.Code, navRec.Header().Get("Location"))
	}
	tokenPrefix := "/devpreview/shared-run~" + token + "/file" + ws
	signedIn := user
	user = domain.User{}
	if rec := serve("GET", tokenPrefix+"/style.css"); rec.Code != 200 || rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("stylesheet by token: %d %v", rec.Code, rec.Header())
	}
	if rec := serve("GET", prefix+"/style.css"); rec.Code != 401 {
		t.Fatalf("stylesheet without cookie or token: %d", rec.Code)
	}
	portToken := h.issueDevServerToken("shared-run", "3000", signedIn.ID, time.Now())
	if rec := serve("GET", "/devpreview/shared-run~"+portToken+"/file"+ws+"/style.css"); rec.Code != 401 {
		t.Fatalf("port token reused for files: %d", rec.Code)
	}
	user = signedIn

	user = outsider
	if rec := serve("GET", prefix+"/demo.html"); rec.Code != 403 {
		t.Fatalf("outsider: %d", rec.Code)
	}
}

func TestParseDevFilePath(t *testing.T) {
	for _, tc := range []struct {
		path, run, file string
		ok              bool
	}{
		{"/devpreview/run-1/file/workspace/demo.html", "run-1", "/workspace/demo.html", true},
		{"/devpreview/run-1/file/workspace/site/", "run-1", "/workspace/site/", true},
		{"/devpreview/run-1/file/workspace/a/../b.html", "run-1", "/workspace/b.html", true},
		{"/devpreview/run-1/file/", "", "", false},
		{"/devpreview/run-1/file", "", "", false},
		{"/devpreview/run-1/5173/file/a", "", "", false},
		{"/devpreview/run 1/file/a", "", "", false},
	} {
		run, file, ok := parseDevFilePath(tc.path)
		if run != tc.run || file != tc.file || ok != tc.ok {
			t.Fatalf("%s: %q %q %v", tc.path, run, file, ok)
		}
	}
}

func assertOpaqueSandbox(t *testing.T, what string, h http.Header) {
	t.Helper()
	csp := h.Get("Content-Security-Policy")
	if !strings.HasPrefix(csp, "sandbox allow-scripts") || strings.Contains(csp, "allow-same-origin") {
		t.Fatalf("%s CSP = %q, want an opaque-origin sandbox", what, csp)
	}
	if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Permissions-Policy") == "" {
		t.Fatalf("%s isolation headers: %v", what, h)
	}
}

func TestParseDevServerTokenPath(t *testing.T) {
	p, ok := parseDevServerTokenPath("/devpreview/run-1~abc.d.EF-_/5173/x/y")
	if !ok || p.runID != "run-1" || p.token != "abc.d.EF-_" || p.port != 5173 || p.rest != "x/y" || p.prefix() != "/devpreview/run-1~abc.d.EF-_/5173" {
		t.Fatalf("tokenized: %+v %v", p, ok)
	}
	for _, bad := range []string{"/devpreview/run-1~/5173/", "/devpreview/~tok/5173/", "/devpreview/run 1~tok/5173/"} {
		if _, ok := parseDevServerTokenPath(bad); ok {
			t.Fatalf("%q parsed", bad)
		}
	}
	if run, token, file, ok := parseDevFileTokenPath("/devpreview/run-1~tok/file/workspace/a.html"); !ok || run != "run-1" || token != "tok" || file != "/workspace/a.html" {
		t.Fatalf("file: %q %q %q %v", run, token, file, ok)
	}
}

func TestDevServerTokensAreStableWithinAWindow(t *testing.T) {
	a, owner, _, _, _ := sharedWorkbenchFixture(t)
	h := &browserHandlers{deps: a.deps}
	start := time.Unix(1_800_000_000, 0).Truncate(devServerTokenWindow)
	first := h.issueDevServerToken("shared-run", "3000", owner.ID, start.Add(time.Second))
	if again := h.issueDevServerToken("shared-run", "3000", owner.ID, start.Add(devServerTokenWindow-time.Second)); again != first {
		t.Fatalf("reloads within a window must reuse the token: %q != %q", again, first)
	}
	if next := h.issueDevServerToken("shared-run", "3000", owner.ID, start.Add(devServerTokenWindow+time.Second)); next == first {
		t.Fatal("the next window must issue a new token")
	}
	// Every token stays valid for at least the TTL, and not much longer.
	at := start.Add(devServerTokenWindow - time.Second)
	if _, ok := h.verifyDevServerToken(first, "shared-run", "3000", at.Add(devServerTokenTTL-time.Second)); !ok {
		t.Fatal("token expired before its TTL")
	}
	if _, ok := h.verifyDevServerToken(first, "shared-run", "3000", start.Add(devServerTokenTTL+devServerTokenWindow+time.Second)); ok {
		t.Fatal("token outlived TTL plus one window")
	}
}

func TestDevServerRequestHeaderFetchMetadata(t *testing.T) {
	cases := []struct {
		site     string
		viaToken bool
		want     string
	}{
		{"cross-site", true, "same-origin"},
		{"same-site", true, "same-origin"},
		{"none", true, "none"},
		{"", true, ""},
		{"cross-site", false, "cross-site"},
	}
	for _, tc := range cases {
		r := httptest.NewRequest("GET", "http://platform.test/devpreview/run/3000/_next/static/a.js", nil)
		if tc.site != "" {
			r.Header.Set("Sec-Fetch-Site", tc.site)
		}
		got := ""
		if v := devServerRequestHeader(r, "/devpreview/run/3000", 3000, tc.viaToken)["Sec-Fetch-Site"]; len(v) > 0 {
			got = v[0]
		}
		if got != tc.want {
			t.Fatalf("site %q viaToken %v: got %q want %q", tc.site, tc.viaToken, got, tc.want)
		}
	}
}

package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	htmlpkg "html"
	"io/fs"
	"net/http"
	"os"
	"regexp"
	"runtime/debug"
	"strings"
	"time"

	"agentflow/internal/locale"
	"golang.org/x/text/language"
)

var studioReleaseVersion = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)

var studioAssetRef = regexp.MustCompile(`((?:href|src)=")(/[^"]+\.(?:js|css))(\?v=[^"]*)?(")`)

// Vite emits content-hashed files in assets/ using eight-character URL-safe hashes.
var studioHashedChatAsset = regexp.MustCompile(`^assets/[^/]+-[A-Za-z0-9_-]{8}\.[A-Za-z0-9]+$`)

func stampStudioIndex(static fs.FS, raw []byte) []byte {
	html := string(raw)
	html = studioAssetRef.ReplaceAllStringFunc(html, func(m string) string {
		sub := studioAssetRef.FindStringSubmatch(m)
		if len(sub) < 5 {
			return m
		}
		name := strings.TrimPrefix(sub[2], "/")
		body, err := fs.ReadFile(static, name)
		if err != nil {
			return m
		}
		sum := sha256.Sum256(body)
		return sub[1] + sub[2] + "?v=" + hex.EncodeToString(sum[:8]) + sub[4]
	})
	domain := strings.TrimSpace(os.Getenv("AGENTFLOW_APP_DOMAIN"))
	if domain == "" {
		domain = strings.TrimSpace(os.Getenv("APP_DOMAIN"))
	}
	// A meta tag, not an inline script: the CSP is script-src 'self', so an
	// inline assignment would be blocked. app.js copies it onto window.
	if domain != "" && strings.Contains(html, "</head>") {
		tag := fmt.Sprintf(`<meta name="agentflow-app-domain" content="%s"></head>`, htmlpkg.EscapeString(domain))
		html = strings.Replace(html, "</head>", tag, 1)
	}
	if version := studioVersion(); version != "" {
		meta := fmt.Sprintf(`<meta name="loopforge-release-version" content="%s"></head>`, version)
		html = strings.Replace(html, "</head>", meta, 1)
	}
	if date := studioBuildDate(); date != "" {
		meta := fmt.Sprintf(`<meta name="loopforge-build-date" content="%s"></head>`, date)
		html = strings.Replace(html, "</head>", meta, 1)
	}
	html = injectBuildCommit(html)
	return []byte(html)
}

func studioVersion() string {
	if version := strings.TrimSpace(os.Getenv("LOOPFORGE_RELEASE_VERSION")); studioReleaseVersion.MatchString(version) {
		return version
	}
	return ""
}

func studioBuildDate() string {
	if date, err := time.Parse(time.DateOnly, strings.TrimSpace(os.Getenv("LOOPFORGE_BUILD_DATE"))); err == nil {
		return date.Format(time.DateOnly)
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.time" {
				if date, err := time.Parse(time.RFC3339, setting.Value); err == nil {
					return date.UTC().Format(time.DateOnly)
				}
				break
			}
		}
	}
	return ""
}

// defaultBuildCommitFile is written by docker build from the LOOPFORGE_COMMIT
// build-arg, or from git HEAD when none was passed.
const defaultBuildCommitFile = "/app/loopforge-commit"

// buildCommit is the git SHA baked into a published image. A short label in
// the corner is enough to tell two images apart.
func buildCommit() (short, full string) {
	raw := strings.ToLower(strings.TrimSpace(commitSource()))
	// 64 covers SHA-256 repositories.
	if len(raw) < 7 || len(raw) > 64 {
		return "", ""
	}
	for _, r := range raw {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return "", ""
		}
	}
	return raw[:7], raw
}

func commitSource() string {
	if raw := strings.TrimSpace(os.Getenv("LOOPFORGE_COMMIT")); raw != "" {
		return raw
	}
	path := strings.TrimSpace(os.Getenv("LOOPFORGE_COMMIT_FILE"))
	if path == "" {
		path = defaultBuildCommitFile
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(body))
}

func injectBuildCommit(html string) string {
	short, full := buildCommit()
	if short == "" || !strings.Contains(html, "</body>") {
		return html
	}
	// Inline style: login and vscode pages do not share the workbench stylesheet.
	// The CSP allows style-src 'unsafe-inline' and forbids inline scripts.
	label := fmt.Sprintf(
		`<style>.loopforge-build{position:fixed;right:12px;bottom:8px;z-index:35;margin:0;font:11px/1 ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;letter-spacing:.02em;color:#7c7c82;user-select:text}</style><span class="loopforge-build" title="%s">%s</span></body>`,
		htmlpkg.EscapeString("Mirror version "+full),
		htmlpkg.EscapeString(short),
	)
	return strings.Replace(html, "</body>", label, 1)
}

// mcpSetupLanguage picks the MCP setup guide for a request: the explicit
// X-LoopForge-Language header, then the page language cookie, then
// Accept-Language. It returns "vi", "en" or "zh". A request that names no
// supported language (agents that curl the guide send none) gets the
// deployment default (LOOPFORGE_DEFAULT_LANGUAGE): Chinese upstream, English
// where the deployment chose it.
// locale.Request only knows zh/en, so the Vietnamese choice lives here until
// the backend learns vi.
func mcpSetupLanguage(r *http.Request) string {
	pick := func(value string, allowed ...string) string {
		value = strings.ToLower(strings.TrimSpace(value))
		for _, lang := range allowed {
			if value == lang {
				return lang
			}
		}
		return ""
	}
	if lang := pick(r.Header.Get("X-LoopForge-Language"), "vi", "en", "zh"); lang != "" {
		return lang
	}
	if c, err := r.Cookie("loopforge_ui_lang"); err == nil {
		if lang := pick(c.Value, "vi", "en"); lang != "" {
			return lang
		}
	}
	if c, err := r.Cookie("loopforge_lang"); err == nil {
		if lang := pick(c.Value, "vi", "en", "zh"); lang != "" {
			return lang
		}
	}
	tags, _, err := language.ParseAcceptLanguage(r.Header.Get("Accept-Language"))
	if err == nil {
		for _, tag := range tags {
			base, _, _ := tag.Raw()
			switch base.String() {
			case "mul", "und":
				continue
			case "vi", "en", "zh":
				return base.String()
			default:
				return string(locale.Default())
			}
		}
	}
	return string(locale.Default())
}

// serveMCPSetup answers /mcp-setup.txt in the request language. mcp-setup.txt
// stays the Chinese original; mcp-setup.<lang>.txt are its translations. A
// missing translation falls back to the deployment default, then Chinese.
func serveMCPSetup(static fs.FS, w http.ResponseWriter, r *http.Request) bool {
	name := "mcp-setup.txt"
	for _, lang := range []string{mcpSetupLanguage(r), string(locale.Default())} {
		if lang == "zh" {
			break
		}
		if _, err := fs.Stat(static, "mcp-setup."+lang+".txt"); err == nil {
			name = "mcp-setup." + lang + ".txt"
			break
		}
	}
	raw, err := fs.ReadFile(static, name)
	if err != nil {
		return false
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Vary", "Accept-Language, Cookie, X-LoopForge-Language")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(raw)
	}
	return true
}

// extensionNLSBundles maps the page language cookie (loopforge_ui_lang) to the
// package.nls.<lang>.json bundle the workspace extension ships besides the
// English package.nls.json.
var extensionNLSBundles = map[string]string{"vi": "vi", "zh": "zh-cn"}

// serveExtensionNLS answers package.nls.json in the page language. VS Code for
// the Web only reads package.nls.json for extensions given by location
// (additionalBuiltinExtensions) and never the package.nls.<lang>.json files.
// The extension URL cannot carry the language (a query breaks extension
// identification and activation), so the loopforge_ui_lang cookie picks the
// bundle. English or an unknown language gets package.nls.json as usual.
func serveExtensionNLS(static fs.FS, w http.ResponseWriter, r *http.Request) bool {
	w.Header().Add("Vary", "Cookie")
	c, err := r.Cookie("loopforge_ui_lang")
	if err != nil {
		return false
	}
	bundle, ok := extensionNLSBundles[strings.ToLower(strings.TrimSpace(c.Value))]
	if !ok {
		return false
	}
	raw, err := fs.ReadFile(static, "extensions/agentflow-workspace/package.nls."+bundle+".json")
	if err != nil {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
	return true
}

func studioFileServer(static fs.FS) http.Handler {
	const chatPath = "/chatbot/"
	files := http.FileServer(http.FS(static))
	native, _ := fs.Sub(static, "native-chat")
	nativeFiles := http.StripPrefix(chatPath, http.FileServer(http.FS(native)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if name, ok := strings.CutPrefix(r.URL.Path, chatPath); ok {
			w.Header().Set("Cache-Control", "no-store")
			if studioHashedChatAsset.MatchString(name) {
				info, err := fs.Stat(native, name)
				if errors.Is(err, fs.ErrNotExist) {
					// FileServer removes Cache-Control from its error responses.
					http.NotFound(w, r)
					return
				}
				if err == nil && info.Mode().IsRegular() {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
			}
			nativeFiles.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/mcp-setup.txt" && serveMCPSetup(static, w, r) {
			return
		}
		if r.URL.Path == "/login.html" {
			raw, err := fs.ReadFile(static, "login.html")
			if err != nil {
				files.ServeHTTP(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(injectBuildCommit(string(raw))))
			return
		}
		if r.URL.Path == "/" || r.URL.Path == "/index.html" || r.URL.Path == "/vscode.html" {
			// The version hash is read and recalculated in real time on every request,
			// Ensure that modifications to the front-end files can take effect without restarting the service.
			name := "index.html"
			if r.URL.Path == "/vscode.html" {
				name = "vscode.html"
			}
			raw, err := fs.ReadFile(static, name)
			if err != nil {
				files.ServeHTTP(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			// Explicit write status code: gin's NoRoute defaults to 404, and the implicit WriteHeader will follow it.
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(stampStudioIndex(static, raw))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/extensions/agentflow-workspace/") ||
			r.URL.Path == "/vscode.js" || r.URL.Path == "/vscode.css" {
			w.Header().Set("Cache-Control", "no-store")
		}
		if r.URL.Path == "/extensions/agentflow-workspace/package.nls.json" && serveExtensionNLS(static, w, r) {
			return
		}
		files.ServeHTTP(w, r)
	})
}

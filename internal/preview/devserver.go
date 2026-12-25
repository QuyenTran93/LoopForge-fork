package preview

import (
	_ "embed"
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

//go:embed devserver_intercept.js
var devServerInterceptJS string

//go:embed preview_bridge.js
var previewBridgeJS string

//go:embed worker_shim.js
var workerShimJS string

// devServerScriptMax bounds rewritten scripts; pre-bundled dependencies of a
// dev server are larger than built HTML.
const devServerScriptMax = 16 << 20

// Root-absolute ES module specifiers: `from "/x"`, `import "/x"`, `import("/x")`.
var devServerImportRe = regexp.MustCompile(`(\bfrom\s*|\bimport\s*\(?\s*)(["'])(/[^/"'\s][^"'\s]*)(["'])`)
var devServerScriptRe = regexp.MustCompile(`(?is)(<script\b[^>]*>)(.*?)(</script>)`)

// RewriteDevServerHTML prepares a dev server document for its path prefix,
// the way build previews are served: root references in markup move under
// the prefix, the history shim hides the prefix from client routers, and the
// intercept script keeps runtime requests, sockets and cookies inside it. No
// <base> is injected: pages resolve relative URLs against their own address.
//
// Module specifiers must be rewritten, not just redirected: a module loaded
// through a redirect keys the module map by the root URL while import.meta.url
// is the prefixed one, and anything importing import.meta.url (React Refresh
// does) would evaluate the module a second time. Requests that still go to
// root paths are redirected under the prefix by the gateway.
func RewriteDevServerHTML(body []byte, prefix string, port int) []byte {
	if len(body) > maxRewrittenHTML {
		return body
	}
	prefix = strings.TrimRight(prefix, "/")
	html := rewriteReferrerMeta(string(body))
	html = devServerScriptRe.ReplaceAllStringFunc(html, func(m string) string {
		parts := devServerScriptRe.FindStringSubmatch(m)
		if len(parts) != 4 || strings.Contains(parts[1], "data-af-") {
			return m
		}
		return parts[1] + rewriteDevServerImports(parts[2], prefix) + parts[3]
	})
	html = rewriteRootRelativeRefs(html, prefix)
	html = rewriteCSSURLs(html, prefix)
	html = injectDevServerIntercept(html, prefix, port)
	html = injectWorkerShim(html)
	html = injectPreviewHistory(html, prefix, true)
	html = injectPreviewBridge(html, prefix)
	return []byte(html)
}

// InjectPreviewBridge adds the side panel bridge (preview_bridge.js) to a
// workspace HTML file served under prefix. The page is sandboxed into an
// opaque origin, so the panel reaches its location, history and elements
// only through the bridge. Nothing else of the file changes.
func InjectPreviewBridge(body []byte, prefix string) []byte {
	if len(body) > maxRewrittenHTML {
		return body
	}
	return []byte(injectWorkerShim(injectPreviewBridge(string(body), strings.TrimRight(prefix, "/"))))
}

// injectWorkerShim adds worker_shim.js, which lets a page in an opaque
// origin start Web Workers from its own scripts. It does nothing in a page
// that kept its origin. It goes at the start of <head>, before any script
// of the page.
func injectWorkerShim(html string) string {
	if strings.Contains(html, `data-af-preview-worker`) || strings.Contains(workerShimJS, "</script>") {
		return html
	}
	tag := `<script data-af-preview-worker>` + workerShimJS + `</script>`
	if out, ok := insertAfterHeadOpen(html, tag); ok {
		return out
	}
	if i := strings.Index(strings.ToLower(html), "<html"); i >= 0 {
		if end := strings.Index(html[i:], ">"); end >= 0 {
			at := i + end + 1
			return html[:at] + tag + html[at:]
		}
	}
	return tag + html
}

func injectPreviewBridge(html, prefix string) string {
	if strings.Contains(html, `data-af-preview-bridge`) || strings.Contains(previewBridgeJS, "</script>") {
		return html
	}
	prefixJSON, err := json.Marshal(prefix)
	if err != nil {
		return html
	}
	tag := `<script data-af-preview-bridge>` + strings.Replace(previewBridgeJS, "__AF_PREFIX__", string(prefixJSON), 1) + `</script>`
	if out, ok := insertBeforeHeadClose(html, tag); ok {
		return out
	}
	if i := strings.LastIndex(strings.ToLower(html), "</body>"); i >= 0 {
		return html[:i] + tag + html[i:]
	}
	return html + tag
}

// RewriteDevServerScript moves root-absolute module specifiers of a dev
// server script under the prefix.
func RewriteDevServerScript(body []byte, prefix string) []byte {
	if len(body) > devServerScriptMax {
		return body
	}
	prefix = strings.TrimRight(prefix, "/")
	src := rewriteDevServerImports(string(body), prefix)
	if strings.Contains(src, "__vite__css") {
		// Vite serves imported stylesheets as modules that inject a <style>.
		src = rewriteCSSURLs(src, prefix)
	}
	return []byte(src)
}

// RewriteDevServerCSS moves root url() references under the prefix.
func RewriteDevServerCSS(body []byte, prefix string) []byte {
	if len(body) > devServerScriptMax {
		return body
	}
	return []byte(rewriteCSSURLs(string(body), strings.TrimRight(prefix, "/")))
}

func rewriteDevServerImports(src, prefix string) string {
	if prefix == "" || !strings.Contains(src, "/") {
		return src
	}
	return devServerImportRe.ReplaceAllStringFunc(src, func(m string) string {
		parts := devServerImportRe.FindStringSubmatch(m)
		if len(parts) != 5 || parts[2] != parts[4] {
			return m
		}
		ref := parts[3]
		if ref == prefix || strings.HasPrefix(ref, prefix+"/") {
			return m
		}
		return parts[1] + parts[2] + prefix + ref + parts[4]
	})
}

// DevServerCookiePrefix namespaces the cookies of one dev server preview
// (its /devpreview/{run}/{port} prefix): the gateway forwards only these to
// the dev server, and the intercept script shows only these to the page.
// With the run in the name, two tasks serving the same port never share a
// cookie, whatever path it was set for.
func DevServerCookiePrefix(prefix string) string {
	var b strings.Builder
	b.WriteString("af_")
	for _, r := range strings.Trim(prefix, "/") {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	b.WriteByte('_')
	return b.String()
}

func injectDevServerIntercept(html, prefix string, port int) string {
	if strings.Contains(html, `data-af-dev-server`) || strings.Contains(devServerInterceptJS, "</script>") {
		return html
	}
	prefixJSON, err := json.Marshal(prefix)
	if err != nil {
		return html
	}
	cookieJSON, _ := json.Marshal(DevServerCookiePrefix(prefix))
	script := strings.NewReplacer("__AF_PREFIX__", string(prefixJSON), "__AF_PORT__", strconv.Itoa(port),
		"__AF_COOKIE__", string(cookieJSON)).Replace(devServerInterceptJS)
	tag := `<script data-af-dev-server>` + script + `</script>`
	// First thing in the document: module scripts and inline boot code must
	// already see the patched fetch/WebSocket.
	if out, ok := insertAfterHeadOpen(html, tag); ok {
		return out
	}
	if i := strings.Index(strings.ToLower(html), "<html"); i >= 0 {
		if end := strings.Index(html[i:], ">"); end >= 0 {
			at := i + end + 1
			return html[:at] + tag + html[at:]
		}
	}
	return tag + html
}

// RewriteDevServerLocation maps a redirect target of the dev server back
// under the prefix: root paths, relative paths and http://localhost:PORT
// addresses move, other origins stay as they are. upstreamPath is the escaped
// path the dev server was asked for; relative targets resolve against it.
// Dot segments (also percent-encoded) are resolved the way a browser does,
// so no target can climb out of the prefix. A target on platformHost outside
// the prefix, or one the browser would read differently from Go, falls back
// to the preview root: following it would carry the viewer's session to a
// platform route. platformHosts are the hosts the viewer reached the platform
// on (Host and any X-Forwarded-Host).
func RewriteDevServerLocation(raw, prefix string, port int, upstreamPath string, platformHosts ...string) string {
	prefix = strings.TrimRight(prefix, "/")
	// Browsers drop tabs and newlines in URLs and read "\" as "/" in http ones.
	cleaned := strings.Map(func(r rune) rune {
		switch r {
		case '\t', '\n', '\r':
			return -1
		case '\\':
			return '/'
		}
		return r
	}, strings.TrimSpace(raw))
	if cleaned == "" {
		return raw
	}
	refused := prefix + "/"
	u, err := url.Parse(cleaned)
	if err != nil {
		return refused
	}
	scheme := strings.ToLower(u.Scheme)
	web := scheme == "" || scheme == "http" || scheme == "https"
	if !web {
		// mailto:, custom app schemes: never a request to the platform.
		return raw
	}
	var upstream string
	switch {
	case u.Host != "" || strings.HasPrefix(cleaned, "//"):
		host := strings.ToLower(u.Hostname())
		local := host == "localhost" || host == "127.0.0.1" || host == "0.0.0.0" || host == "::1"
		p := u.Port()
		if p == "" {
			p = map[string]string{"https": "443"}[scheme]
			if p == "" {
				p = "80"
			}
		}
		if local && p == strconv.Itoa(port) {
			upstream = u.EscapedPath()
			break
		}
		if u.Host == "" {
			// "///host/x" is http://host/x to a browser; do not guess.
			return refused
		}
		if !sameDevServerHost(u.Host, platformHosts) {
			return raw
		}
		target := removeDotSegments("/" + strings.TrimLeft(u.EscapedPath(), "/"))
		if target != prefix && !strings.HasPrefix(target, prefix+"/") {
			return refused
		}
		return devServerLocation(target, u)
	case scheme != "" || u.Opaque != "":
		// "http:../x" is relative to an http page; do not guess.
		return refused
	case u.EscapedPath() == "":
		// Query or fragment only: stays on the requested page.
		return devServerLocation(prefix+removeDotSegments(ensureRootPath(upstreamPath)), u)
	case strings.HasPrefix(u.EscapedPath(), "/"):
		if target := removeDotSegments(u.EscapedPath()); target == prefix || strings.HasPrefix(target, prefix+"/") {
			return devServerLocation(target, u)
		}
		upstream = u.EscapedPath()
	default:
		base := ensureRootPath(upstreamPath)
		upstream = base[:strings.LastIndex(base, "/")+1] + u.EscapedPath()
	}
	if upstream == "" {
		return devServerLocation(prefix, u)
	}
	return devServerLocation(prefix+removeDotSegments(ensureRootPath(upstream)), u)
}

func ensureRootPath(p string) string {
	if !strings.HasPrefix(p, "/") {
		return "/" + p
	}
	return p
}

// devServerLocation rebuilds a root-relative Location from a path and the
// query and fragment of u.
func devServerLocation(path string, u *url.URL) string {
	if u.RawQuery != "" || u.ForceQuery {
		path += "?" + u.RawQuery
	}
	if u.Fragment != "" {
		path += "#" + u.EscapedFragment()
	}
	return path
}

// removeDotSegments resolves "." and ".." segments of an escaped root path
// like a browser, which also reads %2e as a dot. ".." never climbs above "/".
func removeDotSegments(p string) string {
	segs := strings.Split(p, "/")[1:]
	out := make([]string, 0, len(segs))
	for i, s := range segs {
		last := i == len(segs)-1
		switch strings.ReplaceAll(strings.ToLower(s), "%2e", ".") {
		case ".":
			if last {
				out = append(out, "")
			}
		case "..":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
			if last {
				out = append(out, "")
			}
		default:
			out = append(out, s)
		}
	}
	return "/" + strings.Join(out, "/")
}

// sameDevServerHost reports whether host (from a URL) names one of
// platformHosts, ignoring case, a trailing dot and default ports.
func sameDevServerHost(host string, platformHosts []string) bool {
	norm := func(h string) string {
		h = strings.ToLower(strings.TrimSpace(h))
		h = strings.TrimSuffix(strings.TrimSuffix(h, ":80"), ":443")
		return strings.TrimSuffix(h, ".")
	}
	for _, h := range platformHosts {
		for _, one := range strings.Split(h, ",") {
			if norm(one) != "" && norm(one) == norm(host) {
				return true
			}
		}
	}
	return false
}

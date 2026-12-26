package preview

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"html"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"agentflow/internal/domain"
)

//go:embed backend_intercept.js
var previewBackendInterceptJS string

//go:embed history_shim.js
var previewHistoryShimJS string

const maxRewrittenHTML = 2 << 20

func init() {
	_ = mime.AddExtensionType(".js", "text/javascript; charset=utf-8")
	_ = mime.AddExtensionType(".mjs", "text/javascript; charset=utf-8")
	_ = mime.AddExtensionType(".css", "text/css; charset=utf-8")
	_ = mime.AddExtensionType(".json", "application/json")
	_ = mime.AddExtensionType(".svg", "image/svg+xml")
	_ = mime.AddExtensionType(".wasm", "application/wasm")
	_ = mime.AddExtensionType(".map", "application/json")
	_ = mime.AddExtensionType(".woff2", "font/woff2")
}

var rootAttrRe = regexp.MustCompile(`(?i)(\s(?:src|href|poster|action)\s*=\s*(['"]))(/[^/][^'"]*)`)
var rootSrcsetRe = regexp.MustCompile(`(?i)(\s(?:srcset|imagesrcset)\s*=\s*)("[^"]*"|'[^']*')`)
var jsRootAssetRe = regexp.MustCompile("([`'\"])(/(?:assets|static|chunks|media|fonts|css|js|img|images)(?:/[^`'\"]*)?)")
var referrerMetaRe = regexp.MustCompile(`(?i)<meta\b[^>]*?\sname\s*=\s*(?:"referrer"|'referrer'|referrer\b)[^>]*>`)

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token, rel, ok := ParsePreviewPath(r.URL.Path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	prefix := PreviewBasePath(token)
	if strings.TrimSuffix(r.URL.Path, "/") == prefix && !strings.HasSuffix(r.URL.Path, "/") {
		http.Redirect(w, r, prefix+"/", http.StatusFound)
		return
	}
	session, preview, ok := s.LookupSession(token)
	if !ok {
		http.Error(w, "preview session expired", http.StatusForbidden)
		return
	}
	s.RenewSession(session)
	entry := preview.EntryFile
	site := ""
	multi := preview.HasRepositorySites()
	if multi {
		site = repositoryPreviewSite(rel)
	}
	if site != "" {
		prefix += "/" + site
		entry = path.Join(site, entry)
		if rel == entry || rel == site && !strings.HasSuffix(r.URL.Path, "/") {
			// A router should boot at the site root when the archive's index
			// is opened by the site list or linked directly.
			u := *r.URL
			u.Path, u.RawPath = prefix+"/", ""
			http.Redirect(w, r, u.RequestURI(), http.StatusFound)
			return
		}
		if rel == site {
			rel = entry
		}
	} else if rel == "" || !multi && strings.HasSuffix(r.URL.Path, "/") {
		rel = entry
	}
	spaFallback := preview.SPAFallback && (!multi || site != "")
	body, name, err := s.memberBytes(r, preview, rel, entry, spaFallback)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ext := strings.ToLower(path.Ext(name))
	if (ext == ".html" || ext == ".htm") && StandaloneNavigation(r) && !s.separateOrigin(r) {
		// A sandboxed page in a window of its own sends no Referer, so
		// its root navigations could not be placed back under the
		// preview; it is shown in a platform frame instead (the frame's
		// request is not a document navigation).
		WriteStandaloneFrame(w, r, r.URL.RequestURI())
		return
	}
	modified := preview.UpdatedAt
	backend := session.BackendURL
	if configured, ok := preview.SiteBackends[site]; site != "" && ok {
		backend = configured
	}
	if multi && name == preview.EntryFile {
		body = rewriteRepositoryPicker(body, prefix, entry)
		// The picker can change when the platform updates, independent of the archive timestamp.
		modified = time.Time{}
	} else if ext == ".html" || ext == ".htm" {
		body = rewritePreviewHTML(body, prefix, backend, s.routedBundle(r, preview, site))
		if site != "" {
			// A site's backend can change while a session URL stays valid.
			modified = time.Time{}
		}
	} else if ext == ".css" {
		body = []byte(rewriteCSSURLs(string(body), prefix))
	} else if ext == ".js" || ext == ".mjs" || ext == ".cjs" {
		body = []byte(rewriteJSRootURLs(string(body), prefix))
	}
	s.writePreviewHeaders(w, r, name, backend)
	http.ServeContent(w, r, name, modified, bytes.NewReader(body))
}

// StrayNavigationTarget maps a page navigation that a preview document sent
// to a root path (location.href = "/login", a plain <a href="/x">, a form)
// back under that preview's session path. It relies on preview responses
// sending Referrer-Policy: same-origin.
func (s *Service) StrayNavigationTarget(r *http.Request) (string, bool) {
	if !isNavigation(r) {
		return "", false
	}
	ref, err := url.Parse(r.Referer())
	if err != nil || ref.Host == "" {
		return "", false
	}
	token, rel, ok := ParsePreviewPath(ref.Path)
	if !ok {
		return "", false
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin":
	case "":
		// Browsers only send fetch metadata over HTTPS; plain-HTTP
		// deployments fall back to comparing hosts.
		if !strings.EqualFold(ref.Host, r.Host) && !strings.EqualFold(ref.Host, s.cfg.PublicHost) {
			return "", false
		}
	default:
		return "", false
	}
	prefix := PreviewBasePath(token)
	if site := repositoryPreviewSite(rel); site != "" {
		if _, p, ok := s.LookupSession(token); ok && p.HasRepositorySites() {
			prefix += "/" + site
		}
	}
	target := prefix + r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	return target, true
}

func isNavigation(r *http.Request) bool {
	if mode := r.Header.Get("Sec-Fetch-Mode"); mode != "" {
		return mode == "navigate"
	}
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) && strings.Contains(r.Header.Get("Accept"), "text/html")
}

func repositoryPreviewSite(rel string) string {
	root, rest, _ := strings.Cut(rel, "/")
	if root != domain.RepositoryPreviewSitesDir {
		return ""
	}
	segment, _, _ := strings.Cut(rest, "/")
	n, err := strconv.Atoi(segment)
	if err != nil || n <= 0 || segment != strconv.Itoa(n) {
		return ""
	}
	return root + "/" + segment
}

func (s *Service) memberBytes(r *http.Request, preview domain.RunPreview, rel, entry string, spaFallback bool) ([]byte, string, error) {
	safe, err := SanitizeArchiveMember(rel)
	if err != nil {
		return nil, "", err
	}
	body, err := s.readMember(r.Context(), preview, safe)
	if err == nil {
		return body, safe, nil
	}
	if spaFallback && safe != entry && acceptsHTML(r) {
		body, err = s.readMember(r.Context(), preview, entry)
		if err == nil {
			return body, entry, nil
		}
	}
	return nil, "", err
}

func bundleKey(preview domain.RunPreview) string {
	if preview.StorageKey != "" {
		return preview.StorageKey
	}
	return preview.ContentSHA256
}

// routedBundle reports whether the preview ships a client-side router; pages
// without one keep their real address from the start. Bundles are
// content-addressed, so each key is scanned once.
func (s *Service) routedBundle(r *http.Request, preview domain.RunPreview, site string) bool {
	key := bundleKey(preview)
	cacheKey := key + ":" + site
	s.routedMu.Lock()
	routed, ok := s.routed[cacheKey]
	s.routedMu.Unlock()
	if ok {
		return routed
	}
	obj, _, err := s.store.Open(r.Context(), key)
	if err != nil {
		return true
	}
	defer obj.Close()
	routed, err = usesHistoryAPI(obj, s.limits(), site)
	if err != nil {
		return true
	}
	s.routedMu.Lock()
	if s.routed == nil {
		s.routed = map[string]bool{}
	}
	s.routed[cacheKey] = routed
	s.routedMu.Unlock()
	return routed
}

func (s *Service) readMember(ctx context.Context, preview domain.RunPreview, name string) ([]byte, error) {
	key := bundleKey(preview)
	if key == "" {
		return nil, os.ErrNotExist
	}
	obj, _, err := s.store.Open(ctx, key)
	if err != nil {
		return nil, err
	}
	defer obj.Close()
	body, err := ReadTarZstMember(obj, name, s.limits())
	if errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return body, err
}

func (s *Service) writePreviewHeaders(w http.ResponseWriter, r *http.Request, name, backend string) {
	ext := strings.ToLower(path.Ext(name))
	ctype := mime.TypeByExtension(ext)
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("Referrer-Policy", "same-origin")
	sameOrigin := s.separateOrigin(r)
	SetIsolationHeaders(h, s.previewCSP(backend, sameOrigin))
	if !sameOrigin {
		// The sandboxed page has an opaque origin, so its module scripts,
		// fonts and fetches of its own files are cross-origin requests. The
		// session token in the path is the only credential; no cookie is
		// read here, so any origin may read what the token already grants.
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Expose-Headers", "*")
	}
	h.Set("Cache-Control", "no-cache")
	if ext != ".html" && ext != ".htm" && strings.Contains(name, ".") {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	}
}

// previewCSP keeps the page's origin (allow-same-origin) only when it is not
// the platform's; otherwise the archive's scripts would run with the
// viewer's platform session.
func (s *Service) previewCSP(backend string, sameOrigin bool) string {
	ancestors := strings.TrimSpace(s.cfg.FrameAncestors)
	if ancestors == "" {
		ancestors = "'self'"
	} else if !strings.Contains(ancestors, "'self'") {
		ancestors = "'self' " + ancestors
	}
	if sameOrigin {
		// On the dedicated preview host 'self' is the preview host; the run
		// preview pane frames it from the platform's pages.
		for _, origin := range s.platformOrigins() {
			if !strings.Contains(" "+ancestors+" ", " "+origin+" ") {
				ancestors += " " + origin
			}
		}
	}
	connect := "'none'"
	if origin := backendOrigin(backend); origin != "" {
		connect = "'self' " + origin
	}
	return SandboxCSP(sameOrigin, "frame-ancestors "+ancestors, "base-uri 'self'", "connect-src "+connect, "form-action 'self'")
}

func backendOrigin(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func acceptsHTML(r *http.Request) bool {
	accept := r.Header.Get("Accept")
	return accept == "" || strings.Contains(accept, "text/html") || strings.Contains(accept, "*/*")
}

func rewritePreviewHTML(body []byte, prefix, backend string, routed bool) []byte {
	if len(body) > maxRewrittenHTML {
		return body
	}
	html := injectBaseTag(string(body), prefix)
	html = rewriteReferrerMeta(html)
	html = injectPreviewViewport(html)
	html = injectPreviewBackend(html, prefix, backend)
	html = injectWorkerShim(html)
	html = injectPreviewHistory(html, prefix, routed)
	html = rewriteRootRelativeRefs(html, prefix)
	html = rewriteCSSURLs(html, prefix)
	return []byte(html)
}

func injectBaseTag(doc, prefix string) string {
	if strings.Contains(strings.ToLower(doc), "<base") {
		return doc
	}
	href := prefix
	if href == "" {
		href = "/"
	}
	if !strings.HasSuffix(href, "/") {
		href += "/"
	}
	tag := `<base href="` + html.EscapeString(href) + `">`
	if out, ok := insertAfterHeadOpen(doc, tag); ok {
		return out
	}
	return prependToDocument(doc, tag)
}

// insertAfterHeadOpen places tag right after the first <head> or <head ...>
// opening tag (case-insensitive). It reports false when there is none.
func insertAfterHeadOpen(html, tag string) (string, bool) {
	lower := strings.ToLower(html)
	if i := strings.Index(lower, "<head>"); i >= 0 {
		at := i + len("<head>")
		return html[:at] + tag + html[at:], true
	}
	if i := strings.Index(lower, "<head "); i >= 0 {
		if end := strings.Index(html[i:], ">"); end >= 0 {
			at := i + end + 1
			return html[:at] + tag + html[at:], true
		}
	}
	return html, false
}

// prependToDocument places tag at the start of a document that has no
// <head>: after the <html> opening tag, or else after a leading doctype
// (and any BOM, whitespace and comments before it). Anything put in front
// of the doctype would render the page in quirks mode.
func prependToDocument(html, tag string) string {
	lower := strings.ToLower(html)
	for from := 0; ; {
		i := strings.Index(lower[from:], "<html")
		if i < 0 {
			break
		}
		i += from
		next := i + len("<html")
		if next < len(lower) && strings.IndexByte("> \t\r\n\f/", lower[next]) >= 0 {
			if end := strings.Index(html[i:], ">"); end >= 0 {
				at := i + end + 1
				return html[:at] + tag + html[at:]
			}
			break
		}
		from = next
	}
	if at := afterDoctype(lower); at > 0 {
		return html[:at] + tag + html[at:]
	}
	return tag + html
}

// afterDoctype returns the offset right after a doctype that only a BOM,
// whitespace and comments precede, or 0 when there is none.
func afterDoctype(lower string) int {
	i := 0
	if strings.HasPrefix(lower, "\ufeff") {
		i = len("\ufeff")
	}
	for {
		for i < len(lower) && strings.ContainsRune(" \t\r\n\f", rune(lower[i])) {
			i++
		}
		if !strings.HasPrefix(lower[i:], "<!--") {
			break
		}
		end := strings.Index(lower[i+4:], "-->")
		if end < 0 {
			return 0
		}
		i += 4 + end + 3
	}
	if !strings.HasPrefix(lower[i:], "<!doctype") {
		return 0
	}
	end := strings.Index(lower[i:], ">")
	if end < 0 {
		return 0
	}
	return i + end + 1
}

// insertBeforeHeadClose places tag right before the first </head>
// (case-insensitive). It reports false when there is none.
func insertBeforeHeadClose(html, tag string) (string, bool) {
	if i := strings.Index(strings.ToLower(html), "</head>"); i >= 0 {
		return html[:i] + tag + html[i:], true
	}
	return html, false
}

// A page's own <meta name="referrer"> overrides the response header, and
// StrayNavigationTarget needs the same-origin Referer.
func rewriteReferrerMeta(html string) string {
	return referrerMetaRe.ReplaceAllLiteralString(html, `<meta name="referrer" content="same-origin">`)
}

func injectPreviewViewport(html string) string {
	const tag = `<style data-af-preview-viewport>html,body{height:100%;min-height:100%;margin:0}</style>`
	if strings.Contains(html, `data-af-preview-viewport`) {
		return html
	}
	if out, ok := insertBeforeHeadClose(html, tag); ok {
		return out
	}
	return prependToDocument(html, tag)
}

func injectPreviewBackend(html, prefix, backend string) string {
	backend = strings.TrimSpace(backend)
	if backend == "" || strings.Contains(html, `data-af-preview-backend`) {
		return html
	}
	raw, err := json.Marshal(backend)
	if err != nil {
		return html
	}
	prefixJSON, err := json.Marshal(strings.TrimRight(prefix, "/"))
	if err != nil {
		return html
	}
	if strings.Contains(previewBackendInterceptJS, "</script>") {
		return html
	}
	// Classic script at the start of <head> runs before deferred module
	// bundles. Axios/jQuery/ky and the rest go through fetch or XHR;
	// sendBeacon/EventSource/WebSocket are patched the same way. Preview
	// static files under prefix stay local; every other http(s) call is
	// sent to the configured backend origin with path/query unchanged.
	intercept := strings.Replace(previewBackendInterceptJS, "__AF_PREFIX__", string(prefixJSON), 1)
	tag := `<script data-af-preview-backend>window.__AGENTFLOW_PREVIEW_BACKEND__=` + string(raw) + `;` + intercept + `</script>`
	if out, ok := insertAfterHeadOpen(html, tag); ok {
		return out
	}
	return prependToDocument(html, tag)
}

func injectPreviewHistory(html, prefix string, routed bool) string {
	prefix = strings.TrimRight(prefix, "/")
	if prefix == "" || strings.Contains(html, `data-af-preview-history`) || strings.Contains(previewHistoryShimJS, "</script>") {
		return html
	}
	prefixJSON, err := json.Marshal(prefix)
	if err != nil {
		return html
	}
	// SPA routers built for "/" push root paths and read location right
	// after the write, so the shim lets the write land and moves the address
	// back under the preview path once the current task ends. Popstate, and
	// in routed bundles the boot up to the router's first write, hand the
	// router the path without the prefix. It goes at the end of <head> so
	// any <base> has resolved against the real preview URL.
	shim := strings.NewReplacer("__AF_PREFIX__", string(prefixJSON), "__AF_ROUTED__", strconv.FormatBool(routed)).Replace(previewHistoryShimJS)
	tag := `<script data-af-preview-history>` + shim + `</script>`
	if out, ok := insertBeforeHeadClose(html, tag); ok {
		return out
	}
	return prependToDocument(html, tag)
}

func rewriteRootRelativeRefs(html, prefix string) string {
	if prefix == "" {
		return html
	}
	html = rootAttrRe.ReplaceAllStringFunc(html, func(m string) string {
		parts := rootAttrRe.FindStringSubmatch(m)
		if len(parts) != 4 {
			return m
		}
		ref := parts[3]
		if strings.HasPrefix(ref, prefix+"/") || ref == prefix {
			return m
		}
		return parts[1] + prefix + ref
	})
	return rewriteSrcsetAttrs(html, prefix)
}

// rewriteSrcsetAttrs moves the root-path candidates of srcset and
// imagesrcset attributes under prefix.
func rewriteSrcsetAttrs(html, prefix string) string {
	if prefix == "" {
		return html
	}
	return rootSrcsetRe.ReplaceAllStringFunc(html, func(m string) string {
		parts := rootSrcsetRe.FindStringSubmatch(m)
		if len(parts) != 3 || len(parts[2]) < 2 {
			return m
		}
		quote := parts[2][:1]
		value := parts[2][1 : len(parts[2])-1]
		return parts[1] + quote + RewriteSrcset(value, prefix) + quote
	})
}

// RewriteSrcset moves every root-path image candidate of a srcset value
// ("/a.png 1x, /b.png 2x") under prefix, keeping descriptors, other URLs
// and the separators as they are. Candidates are split as browsers do: a
// URL runs to the next whitespace, and commas only separate candidates
// after one (so data: URLs keep theirs).
func RewriteSrcset(value, prefix string) string {
	prefix = strings.TrimRight(prefix, "/")
	if prefix == "" || !strings.Contains(value, "/") {
		return value
	}
	var b strings.Builder
	i := 0
	for i < len(value) {
		// Separators before a candidate.
		start := i
		for i < len(value) && (isSrcsetSpace(value[i]) || value[i] == ',') {
			i++
		}
		b.WriteString(value[start:i])
		if i >= len(value) {
			break
		}
		// The URL.
		start = i
		for i < len(value) && !isSrcsetSpace(value[i]) {
			i++
		}
		u := value[start:i]
		trail := ""
		for strings.HasSuffix(u, ",") {
			u, trail = u[:len(u)-1], ","+trail
		}
		if strings.HasPrefix(u, "/") && !strings.HasPrefix(u, "//") && u != prefix && !strings.HasPrefix(u, prefix+"/") {
			u = prefix + u
		}
		b.WriteString(u)
		b.WriteString(trail)
		if trail != "" {
			continue
		}
		// Descriptors up to the next comma.
		start = i
		for i < len(value) && value[i] != ',' {
			i++
		}
		b.WriteString(value[start:i])
	}
	return b.String()
}

func isSrcsetSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'
}

func rewriteCSSURLs(s, prefix string) string {
	var b strings.Builder
	i := 0
	for {
		j := strings.Index(s[i:], "url(")
		if j < 0 {
			b.WriteString(s[i:])
			break
		}
		j += i
		b.WriteString(s[i : j+4])
		k := j + 4
		for k < len(s) && (s[k] == ' ' || s[k] == '\t') {
			b.WriteByte(s[k])
			k++
		}
		if k < len(s) && (s[k] == '\'' || s[k] == '"') {
			b.WriteByte(s[k])
			k++
		}
		if k < len(s) && s[k] == '/' && (k+1 >= len(s) || s[k+1] != '/') {
			if !strings.HasPrefix(s[k:], prefix) {
				b.WriteString(prefix)
			}
		}
		i = k
	}
	return b.String()
}

// rewriteJSRootURLs prefixes quoted root-relative asset paths inside JS
// bundles. Dynamic concatenation and non-asset routes such as /api stay
// untouched; builds should still use a relative base for those cases.
func rewriteJSRootURLs(s, prefix string) string {
	if prefix == "" || len(s) > maxRewrittenHTML {
		return s
	}
	return jsRootAssetRe.ReplaceAllStringFunc(s, func(m string) string {
		parts := jsRootAssetRe.FindStringSubmatch(m)
		if len(parts) != 3 {
			return m
		}
		ref := parts[2]
		if strings.HasPrefix(ref, prefix+"/") || ref == prefix {
			return m
		}
		return parts[1] + prefix + ref
	})
}

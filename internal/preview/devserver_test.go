package preview

import (
	"net/url"
	"strings"
	"testing"
)

func TestRewriteDevServerHTML(t *testing.T) {
	in := `<!doctype html><html><head><meta name="referrer" content="no-referrer"><script type="module" src="/@vite/client"></script></head><body><img src="/logo.svg"></body></html>`
	out := string(RewriteDevServerHTML([]byte(in), "/devpreview/r/5173/", 5173))
	intercept := strings.Index(out, "<script data-af-dev-server>")
	if intercept < 0 || intercept > strings.Index(out, `src="/devpreview/r/5173/@vite/client"`) {
		t.Fatalf("intercept must run before page scripts: %s", out)
	}
	if !strings.Contains(out, `var root = "/devpreview/r/5173"`) || !strings.Contains(out, `String(5173)`) {
		t.Fatalf("intercept placeholders: %s", out)
	}
	if !strings.Contains(out, "data-af-preview-history") || !strings.Contains(out, `content="same-origin"`) {
		t.Fatalf("history shim / referrer: %s", out)
	}
	if !strings.Contains(out, `src="/devpreview/r/5173/logo.svg"`) || !strings.Contains(out, `src="/devpreview/r/5173/@vite/client"`) || strings.Contains(out, "<base") {
		t.Fatalf("markup references: %s", out)
	}
	if again := string(RewriteDevServerHTML([]byte(out), "/devpreview/r/5173", 5173)); strings.Count(again, "data-af-dev-server") != 1 {
		t.Fatal("rewrite must be idempotent")
	}
}

// Root-path srcset candidates move under the prefix too: the sandboxed page
// sends no Referer that would let the platform move them back.
func TestRewriteSrcset(t *testing.T) {
	const prefix = "/devpreview/r~t/5173"
	for in, want := range map[string]string{
		"/a.png 1x, /b.png 2x": prefix + "/a.png 1x, " + prefix + "/b.png 2x",
		"/a.png, /b.png 2x":    prefix + "/a.png, " + prefix + "/b.png 2x",
		// Without whitespace the comma is part of the URL, as browsers read it.
		"/a.png,/b.png 2x":                                           prefix + "/a.png,/b.png 2x",
		"  /a.png  480w ,\n/b.png 800w ":                             "  " + prefix + "/a.png  480w ,\n" + prefix + "/b.png 800w ",
		"data:image/png;base64,AA== 1x, /c.png 2x":                   "data:image/png;base64,AA== 1x, " + prefix + "/c.png 2x",
		"//cdn.test/x.png 1x, https://cdn.test/y.png 2x, rel.png 3x": "//cdn.test/x.png 1x, https://cdn.test/y.png 2x, rel.png 3x",
		prefix + "/done.png 1x":                                      prefix + "/done.png 1x",
		"":                                                           "",
	} {
		if got := RewriteSrcset(in, prefix); got != want {
			t.Fatalf("RewriteSrcset(%q) = %q, want %q", in, got, want)
		}
	}
	in := `<picture><source srcset="/a.webp 1x, /b.webp 2x"><img src="/a.png" srcset='/a.png 1x, /b.png 2x' data-srcset="/x.png"></picture><link rel=preload as=image imagesrcset="/h.png 2x">`
	out := string(RewriteDevServerHTML([]byte(in), prefix, 5173))
	for _, want := range []string{
		`srcset="` + prefix + `/a.webp 1x, ` + prefix + `/b.webp 2x"`,
		`srcset='` + prefix + `/a.png 1x, ` + prefix + `/b.png 2x'`,
		`imagesrcset="` + prefix + `/h.png 2x"`,
		`data-srcset="/x.png"`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %s in %s", want, out)
		}
	}
	if got := string(rewritePreviewHTML([]byte(`<html><head></head><body><img srcset="/a.png 2x"></body></html>`), "/preview/tok", "", false)); !strings.Contains(got, `srcset="/preview/tok/a.png 2x"`) {
		t.Fatalf("build preview srcset: %s", got)
	}
}

// Pages in an opaque origin get the worker shim, before their own scripts.
func TestWorkerShimIsInjected(t *testing.T) {
	page := `<!doctype html><html><head><script src="/main.js"></script></head><body></body></html>`
	for name, out := range map[string]string{
		"dev server":     string(RewriteDevServerHTML([]byte(page), "/devpreview/r/5173", 5173)),
		"build preview":  string(rewritePreviewHTML([]byte(page), "/preview/tok", "", false)),
		"workspace file": string(InjectPreviewBridge([]byte(page), "/devpreview/r/file")),
	} {
		shim := strings.Index(out, "<script data-af-preview-worker>")
		if shim < 0 || shim > strings.Index(out, `main.js"`) || strings.Count(out, "data-af-preview-worker") != 1 {
			t.Fatalf("%s: %s", name, out)
		}
	}
	if strings.Contains(workerShimJS, "</script>") {
		t.Fatal("the shim must be inlinable")
	}
}

func TestRewriteDevServerModuleSpecifiers(t *testing.T) {
	prefix := "/devpreview/r/5173"
	html := string(RewriteDevServerHTML([]byte(`<head><script type="module">import { injectIntoGlobalHook } from "/@react-refresh";</script></head>`), prefix, 5173))
	if !strings.Contains(html, `from "/devpreview/r/5173/@react-refresh"`) {
		t.Fatalf("inline module: %s", html)
	}
	js := `import React from "/node_modules/.vite/deps/react.js?v=1";import "/src/a.css";import{x}from'/src/x.ts';` +
		`const m = import ( "/src/lazy.tsx" );export * from "/src/re.ts";` +
		`Array.from("/not/a/module");fetch("/api");importScripts("/sw.js");import "//cdn.example.com/a.js";import "./rel.js";` +
		`import "/devpreview/r/5173/done.js";`
	out := string(RewriteDevServerScript([]byte(js), prefix))
	for _, want := range []string{
		`from "/devpreview/r/5173/node_modules/.vite/deps/react.js?v=1"`,
		`import "/devpreview/r/5173/src/a.css"`,
		`from'/devpreview/r/5173/src/x.ts'`,
		`import ( "/devpreview/r/5173/src/lazy.tsx" )`,
		`export * from "/devpreview/r/5173/src/re.ts"`,
		`Array.from("/not/a/module")`,
		`fetch("/api")`,
		`importScripts("/sw.js")`,
		`import "//cdn.example.com/a.js"`,
		`import "./rel.js"`,
		`import "/devpreview/r/5173/done.js"`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %s in %s", want, out)
		}
	}
	viteCSS := string(RewriteDevServerScript([]byte(`const __vite__css = ".card{background:url(/bg.svg)}"`), prefix))
	if !strings.Contains(viteCSS, `url(/devpreview/r/5173/bg.svg)`) {
		t.Fatalf("vite css module: %s", viteCSS)
	}
	if plain := string(RewriteDevServerScript([]byte(`const s = "url(/x)"`), prefix)); plain != `const s = "url(/x)"` {
		t.Fatalf("plain script urls must stay: %s", plain)
	}
	if css := string(RewriteDevServerCSS([]byte(`.a{background:url(/bg.svg)}`), prefix)); css != `.a{background:url(/devpreview/r/5173/bg.svg)}` {
		t.Fatalf("css: %s", css)
	}
}

func TestRewriteDevServerLocation(t *testing.T) {
	prefix := "/devpreview/r/5173"
	for raw, want := range map[string]string{
		"/login?next=/a":                prefix + "/login?next=/a",
		"http://localhost:5173/home#x":  prefix + "/home#x",
		"http://127.0.0.1:5173":         prefix,
		prefix + "/already":             prefix + "/already",
		"http://localhost:3000/other":   "http://localhost:3000/other",
		"https://sso.example.com/login": "https://sso.example.com/login",
		"relative/path":                 prefix + "/app/relative/path",
		"?page=2":                       prefix + "/app/list?page=2",
		"mailto:a@example.com":          "mailto:a@example.com",
	} {
		if got := RewriteDevServerLocation(raw, prefix, 5173, "/app/list", "platform.example.com"); got != want {
			t.Fatalf("%q: got %q want %q", raw, got, want)
		}
	}
}

// A dev server must not redirect the preview frame out of its prefix to a
// platform route: the browser would send the viewer's session along.
func TestRewriteDevServerLocationStaysUnderPrefix(t *testing.T) {
	prefix := "/devpreview/r~tok/5173"
	for raw, want := range map[string]string{
		"../../../api/platform/admins":                   prefix + "/api/platform/admins",
		"/../../../api/platform/admins":                  prefix + "/api/platform/admins",
		"%2e%2e/%2E%2E/%2e./.%2e/api/tokens":             prefix + "/api/tokens",
		"/%2e%2e/%2e%2e/%2e%2e/api/tokens?x=1#f":         prefix + "/api/tokens?x=1#f",
		prefix + "/../../../api/tokens":                  prefix + "/api/tokens",
		prefix + "/%2e%2e/%2e%2e/%2e%2e/api":             prefix + "/api",
		"..\\..\\..\\api":                                prefix + "/api",
		"/\t../..\n/../api":                              prefix + "/api",
		"http://localhost:5173/../../../api":             prefix + "/api",
		"https://platform.example.com/api/platform/x":    prefix + "/",
		"//platform.example.com/api":                     prefix + "/",
		"//PLATFORM.example.com.:443/api":                prefix + "/",
		"http://platform.example.com" + prefix + "/../x": prefix + "/",
		"http://platform.example.com" + prefix + "/ok":   prefix + "/ok",
		"https://edge.example.com/api":                   prefix + "/",
		"///platform.example.com/api":                    prefix + "/",
		"http:../../api":                                 prefix + "/",
		"./":                                             prefix + "/app/",
		"..":                                             prefix + "/",
		"https://sso.example.com/../login":               "https://sso.example.com/../login",
	} {
		got := RewriteDevServerLocation(raw, prefix, 5173, "/app/list", "platform.example.com", "edge.example.com")
		if got != want {
			t.Fatalf("%q: got %q want %q", raw, got, want)
		}
		if u, err := url.Parse("https://platform.example.com" + prefix + "/app/list"); err == nil && strings.HasPrefix(got, "/") {
			if r, err := u.Parse(got); err != nil || !strings.HasPrefix(r.Path, prefix+"/") && r.Path != prefix {
				t.Fatalf("%q resolved outside the prefix: %v", raw, r)
			}
		}
	}
}

func TestDevServerCookiePrefixSeparatesRunsOnOnePort(t *testing.T) {
	a, b := DevServerCookiePrefix("/devpreview/run-a/3000"), DevServerCookiePrefix("/devpreview/run-b/3000/")
	if a != "af_devpreview_run-a_3000_" || b != "af_devpreview_run-b_3000_" {
		t.Fatalf("prefixes %q %q", a, b)
	}
	if got := DevServerCookiePrefix("/devpreview/r.x;y/file"); got != "af_devpreview_r_x_y_file_" {
		t.Fatalf("cookie names allow only token characters: %q", got)
	}
	html := string(RewriteDevServerHTML([]byte("<html><head></head><body></body></html>"), "/devpreview/run-a/3000", 3000))
	if !strings.Contains(html, `var cookiePrefix = "af_devpreview_run-a_3000_"`) || strings.Contains(html, "__AF_") {
		t.Fatalf("intercept script must carry the run's cookie namespace")
	}
}

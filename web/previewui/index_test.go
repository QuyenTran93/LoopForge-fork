package previewui

import (
	"strings"
	"testing"
)

func TestSiteIndexKeepsDistinctCheckoutDirectories(t *testing.T) {
	sites := []struct{ Name, WorkspaceDir, Href string }{
		{"Storefront", "storefront", "_loopforge-sites/1/index.html"},
		{"Admin", "apps/admin", "_loopforge-sites/2/index.html"},
	}
	var out strings.Builder
	if err := WriteIndex(&out, sites); err != nil {
		t.Fatal(err)
	}
	doc := out.String()
	if !strings.Contains(doc, `href="_loopforge-sites/1/index.html" data-site-href="_loopforge-sites/1/index.html" data-site-name="Storefront">`) ||
		strings.Contains(doc, `data-site-dir="storefront"`) ||
		strings.Contains(doc, `<code>storefront</code>`) {
		t.Fatalf("matching checkout directory should not be repeated: %s", doc)
	}
	if !strings.Contains(doc, `href="_loopforge-sites/2/index.html" data-site-href="_loopforge-sites/2/index.html" data-site-name="Admin" data-site-dir="apps/admin">`) ||
		!strings.Contains(doc, `<code>apps/admin</code>`) {
		t.Fatalf("distinct checkout directory missing: %s", doc)
	}
	if !strings.Contains(doc, `2 个站点`) {
		t.Fatalf("site count badge missing: %s", doc)
	}
	if got := StyleIndex(doc); got != doc {
		t.Fatal("the current style should be applied only once")
	}
}

func TestStyleIndexRefreshesAnArchivedPicker(t *testing.T) {
	legacy := `<!doctype html><html><head><style>main { margin: 48px auto; }</style></head><body><main><h1>选择预览站点</h1><ul>` +
		`<li><a href="_loopforge-sites/1/index.html">Storefront<small>storefront</small></a></li>` +
		`<li><a href="_loopforge-sites/2/index.html">Admin<small>apps/admin</small></a></li></ul></main></body></html>`
	updated := StyleIndex(legacy)
	if !strings.Contains(updated, presentation+"</head>") ||
		!strings.Contains(updated, `href="_loopforge-sites/1/index.html">Storefront</a>`) ||
		!strings.Contains(updated, `href="_loopforge-sites/2/index.html">Admin<small>apps/admin</small></a>`) ||
		!strings.Contains(updated, `main:not(.site-picker) > ul > li + li`) {
		t.Fatalf("archived picker was not updated: %s", updated)
	}
	if got := StyleIndex(updated); got != updated {
		t.Fatal("updating the archived style again should produce the same document")
	}
}

func TestSiteSearchStartsAtMinimum(t *testing.T) {
	sites := make([]struct{ Name, WorkspaceDir, Href string }, SiteSearchMinimum)
	for _, n := range []int{SiteSearchMinimum - 1, SiteSearchMinimum} {
		var out strings.Builder
		if err := WriteIndex(&out, sites[:n]); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(out.String(), `<input type="search" data-site-search`); got != (n == SiteSearchMinimum) {
			t.Fatalf("search rendered for %d sites: %v", n, got)
		}
	}
}

func TestSiteIndexMarksEveryChineseLabelForTranslation(t *testing.T) {
	sites := []struct{ Name, WorkspaceDir, Href string }{{"Storefront", "", "_loopforge-sites/1/index.html"}}
	var out strings.Builder
	if err := WriteIndex(&out, append(sites, sites[0], sites[0], sites[0], sites[0])); err != nil {
		t.Fatal(err)
	}
	doc := out.String()
	body := doc[strings.Index(doc, presentationEnd):]
	head := doc[:strings.Index(doc, presentationStart)]
	for _, want := range []string{
		`<title data-i18n-key="doc-title">选择预览站点 · LoopForge</title>`,
		`<em data-i18n-key="brand">多仓库前端预览</em>`,
		`data-i18n-key="theme-toggle" aria-label="切换明暗主题" title="切换明暗主题"`,
		`data-i18n-key="count">5 个站点</span>`,
		`<h1 data-i18n-key="title">选择预览站点</h1>`,
		`data-i18n-key="desc">`,
		`data-i18n-key="search" placeholder="搜索仓库名称或目录…" aria-label="搜索预览站点"`,
		`<span class="site-card-action" data-i18n-key="open">打开预览</span>`,
		`data-i18n-key="empty" hidden>没有匹配的预览站点</p>`,
	} {
		if !strings.Contains(head+body, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, line := range strings.Split(head+body, "\n") {
		if strings.ContainsFunc(line, func(r rune) bool { return r >= 0x3400 && r <= 0x9fff }) && !strings.Contains(line, "data-i18n-key=") {
			t.Errorf("Chinese text without data-i18n-key: %s", strings.TrimSpace(line))
		}
	}
	for _, want := range []string{"vi: {", "en: {", "'theme-toggle':", "'doc-title':", "brand:", "empty:"} {
		if !strings.Contains(siteThemeScript, want) {
			t.Errorf("theme.js catalog misses %q", want)
		}
	}
}

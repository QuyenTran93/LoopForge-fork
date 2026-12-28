package locale

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func TestRequestLanguage(t *testing.T) {
	SetDefault(Chinese) // upstream fallback, regardless of LOOPFORGE_DEFAULT_LANGUAGE
	tests := []struct {
		name, accept, preference, override string
		want                               Language
	}{
		{name: "international browser", accept: "en-US,en;q=0.9", want: English},
		{name: "other browser language", accept: "fr-CA,fr;q=0.9,zh;q=0.5", want: English},
		{name: "Chinese browser", accept: "en;q=0.5,zh-TW;q=0.9", want: Chinese},
		{name: "saved preference", accept: "zh-CN", preference: "en", want: English},
		{name: "API override", accept: "en-US", preference: "en", override: "zh", want: Chinese},
		{name: "legacy integration", want: Chinese},
		{name: "fetch without a language preference", accept: "*", want: Chinese},
		{name: "wildcard before explicit English", accept: "*,en-US;q=0.8", want: English},
		{name: "wildcard before explicit Chinese", accept: "*,zh-TW;q=0.8", want: Chinese},
		{name: "unspecified language", accept: "und", want: Chinese},
		{name: "Vietnamese browser", accept: "vi-VN,vi;q=0.9,en;q=0.8", want: Vietnamese},
		{name: "Vietnamese saved preference", accept: "zh-CN", preference: "vi", want: Vietnamese},
		{name: "Vietnamese API override", accept: "en-US", preference: "en", override: "vi", want: Vietnamese},
		{name: "override is case-insensitive", override: " VI ", want: Vietnamese},
		{name: "unknown override falls through", accept: "vi", override: "fr", want: Vietnamese},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/bootstrap", nil)
			req.Header.Set("Accept-Language", tt.accept)
			req.Header.Set("X-LoopForge-Language", tt.override)
			if tt.preference != "" {
				req.AddCookie(&http.Cookie{Name: Cookie, Value: tt.preference})
			}
			if got := Request(req); got != tt.want {
				t.Fatalf("locale = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestInternalRequestsCarryLocaleWithoutBrowserHeaders(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/assistant/chat", nil)
	req = req.WithContext(WithContext(req.Context(), English))
	if got := Request(req); got != English {
		t.Fatalf("locale = %q, want English", got)
	}
	req.Header.Set("Accept-Language", "*")
	if got := Request(req); got != English {
		t.Fatalf("locale with wildcard = %q, want English", got)
	}
}

func TestDefaultLanguageSetting(t *testing.T) {
	t.Cleanup(func() { SetDefault(Chinese) })
	SetDefault(English)
	if got := Language("").Text("中", "en"); got != "en" {
		t.Fatalf("unset language with English default = %q", got)
	}
	if got := FromContext(context.Background()); got != English {
		t.Fatalf("context default = %q", got)
	}
	if got := ForMessage(""); got != English {
		t.Fatalf("empty message = %q", got)
	}
	if got := ForMessage("你好"); got != Chinese {
		t.Fatalf("Chinese message = %q", got)
	}
	if got := FromContext(WithContext(context.Background(), Chinese)); got != Chinese {
		t.Fatalf("explicit Chinese = %q", got)
	}
	SetDefault("vi")
	if Default() != Chinese {
		t.Fatalf("unknown default should fall back to Chinese")
	}
}

func TestVietnameseIsADisplayLanguage(t *testing.T) {
	SetDefault(Chinese)
	if got := FromContext(WithContext(context.Background(), Vietnamese)); got != Vietnamese {
		t.Fatalf("context vi = %q", got)
	}
	if got := FromContext(WithContext(context.Background(), Language("fr"))); got != Chinese {
		t.Fatalf("unknown context language = %q", got)
	}
	for lang, want := range map[Language]Language{Vietnamese: English, English: English, Chinese: Chinese, "": Chinese} {
		if got := lang.Content(); got != want {
			t.Fatalf("%q.Content() = %q, want %q", lang, got, want)
		}
	}
	for lang, want := range map[Language]bool{Vietnamese: true, English: true, Chinese: false, "": false} {
		if got := lang.IsEnglish(); got != want {
			t.Fatalf("%q.IsEnglish() = %v, want %v", lang, got, want)
		}
	}
	SetDefault(English)
	t.Cleanup(func() { SetDefault(Chinese) })
	if got := Language("").Content(); got != English {
		t.Fatalf("unset content language with English default = %q", got)
	}
}

func withCatalog(t *testing.T, files fstest.MapFS) {
	t.Helper()
	loaded, problems, err := loadCatalogs(files)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 0 {
		t.Fatalf("problems = %+v", problems)
	}
	previous := catalogs
	catalogs = loaded
	t.Cleanup(func() { catalogs = previous })
}

func TestTextAndMessageFallBackFromVietnamese(t *testing.T) {
	withCatalog(t, fstest.MapFS{
		"catalog/en/core.json":    {Data: []byte(`{"保存":"Save","只有英文":"English only","运行 %s 已取消":"Run %s was cancelled","重试第 %d 次：%q":"Retry %d: %q"}`)},
		"catalog/vi/core.json":    {Data: []byte(`{"保存":"Lưu","运行 %s 已取消":"Lần chạy %s đã bị hủy"}`)},
		"catalog/vi/httpapi.json": {Data: []byte(`{"重试第 %d 次：%q":"Thử lại lần %d: %q","%[1]s 属于 %[2]s":"%[1]s thuộc %[2]s"}`)},
	})
	cases := []struct {
		lang         Language
		zh, en, want string
	}{
		{Vietnamese, "保存", "Save!", "Lưu"},
		{Vietnamese, "没有越南语", "No Vietnamese", "No Vietnamese"},
		{Vietnamese, "运行 r-1 已取消", "ignored", "Lần chạy r-1 đã bị hủy"},
		{Vietnamese, "运行 %s 已取消", "Run %s was cancelled", "Lần chạy %s đã bị hủy"},
		{English, "保存", "Save!", "Save!"},
		{Chinese, "保存", "Save!", "保存"},
	}
	for _, tt := range cases {
		if got := tt.lang.Text(tt.zh, tt.en); got != tt.want {
			t.Fatalf("%s.Text(%q) = %q, want %q", tt.lang, tt.zh, got, tt.want)
		}
	}
	if got := Vietnamese.Text("没有越南语", ""); ContainsHan(got) {
		t.Fatalf("Vietnamese Text returned Chinese: %q", got)
	}
	messages := []struct {
		lang       Language
		text, want string
	}{
		{Vietnamese, "保存", "Lưu"},
		{Vietnamese, "只有英文", "English only"},
		{Vietnamese, "未知文案", "未知文案"},
		{Vietnamese, "重试第 3 次：\"main\"", "Thử lại lần 3: \"main\""},
		{Vietnamese, "a 属于 b", "a thuộc b"},
		{English, "运行 r-2 已取消", "Run r-2 was cancelled"},
		{English, "重试第 x 次：\"main\"", "重试第 x 次：\"main\""}, // %d only matches digits
		{Chinese, "保存", "保存"},
	}
	for _, tt := range messages {
		if got := tt.lang.Message(tt.text); got != tt.want {
			t.Fatalf("%s.Message(%q) = %q, want %q", tt.lang, tt.text, got, tt.want)
		}
	}
}

func TestMoreSpecificPatternWins(t *testing.T) {
	withCatalog(t, fstest.MapFS{
		"catalog/en/core.json": {Data: []byte(`{"%s 已取消":"%s cancelled","运行 %s 已取消":"Run %s was cancelled"}`)},
	})
	if got := English.Message("运行 r-1 已取消"); got != "Run r-1 was cancelled" {
		t.Fatalf("got %q", got)
	}
	if got := English.Message("任务 已取消"); got != "任务 cancelled" {
		t.Fatalf("got %q", got)
	}
}

func TestDuplicateCatalogKeysWithDifferentValuesAreReported(t *testing.T) {
	_, problems, err := loadCatalogs(fstest.MapFS{
		"catalog/en/core.json":    {Data: []byte(`{"保存":"Save","取消":"Cancel"}`)},
		"catalog/en/httpapi.json": {Data: []byte(`{"保存":"Store","取消":"Cancel"}`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || problems[0].Key != "保存" || problems[0].Language != English {
		t.Fatalf("problems = %+v", problems)
	}
	if _, _, err := loadCatalogs(fstest.MapFS{"catalog/vi/core.json": {Data: []byte(`{"x":1}`)}}); err == nil {
		t.Fatal("malformed catalog must fail to load")
	}
}

// TestEmbeddedCatalog guards the shipped catalog: every area file exists for
// both languages, keys never disagree across files, translations keep the fmt
// verbs of their Chinese key, and vi/core covers en/core.
func TestEmbeddedCatalog(t *testing.T) {
	for _, problem := range CatalogProblems() {
		t.Errorf("duplicate key %q in %s: %s", problem.Key, problem.Language, problem.Detail)
	}
	for _, lang := range []Language{English, Vietnamese} {
		for _, area := range CatalogAreas {
			if _, err := fs.Stat(catalogFiles, "catalog/"+string(lang)+"/"+area+".json"); err != nil {
				t.Errorf("missing catalog file: %v", err)
			}
		}
		for key, value := range CatalogEntries(lang) {
			if strings.TrimSpace(value) == "" {
				t.Errorf("%s: empty translation for %q", lang, key)
			}
			if ContainsHan(value) {
				t.Errorf("%s: translation of %q contains Chinese: %q", lang, key, value)
			}
			if want, got := PlaceholderSignature(key), PlaceholderSignature(value); !slices.Equal(want, got) {
				t.Errorf("%s: placeholders of %q = %v, translation %q has %v", lang, key, want, value, got)
			}
		}
	}
	vi := CatalogEntries(Vietnamese)
	raw, err := catalogFiles.ReadFile("catalog/en/core.json")
	if err != nil {
		t.Fatal(err)
	}
	var core map[string]string
	if err := json.Unmarshal(raw, &core); err != nil {
		t.Fatal(err)
	}
	for key := range core {
		if vi[key] == "" {
			t.Errorf("vi catalog misses core key %q", key)
		}
	}
}

func TestPlaceholderSignature(t *testing.T) {
	if got := PlaceholderSignature("%[2]s 和 %d%% 与 %q、%v"); !slices.Equal(got, []string{"%d", "%q", "%s", "%v"}) {
		t.Fatalf("signature = %v", got)
	}
}

// Indexed verbs let a translation reorder the values of its Chinese key.
func TestVietnameseWorkspaceNoticesKeepIssueAndRunOrder(t *testing.T) {
	for _, zh := range []string{
		"已将本对话绑定到需求 %s 的 LOOP 运行 %s 的工作区。",
		"继续使用本对话当前绑定的需求 %s 的 LOOP 运行 %s 的工作区。",
	} {
		got := fmt.Sprintf(Vietnamese.Text(zh, ""), "ISSUE-1", "run-9")
		if !strings.Contains(got, "LOOP run-9 thuộc yêu cầu ISSUE-1") {
			t.Fatalf("%q rendered %q", zh, got)
		}
		formatted := fmt.Sprintf(zh, "ISSUE-1", "run-9")
		if got := Vietnamese.Message(formatted); !strings.Contains(got, "LOOP run-9 thuộc yêu cầu ISSUE-1") {
			t.Fatalf("Message(%q) = %q", formatted, got)
		}
	}
}

// A format-string zh matches only its own key, and a broad Vietnamese pattern
// never captures literal copy of a message the catalog knows more precisely.
func TestBroadVietnamesePatternsDoNotCaptureOtherMessages(t *testing.T) {
	const zh, en = "子 LOOP %s 已完成，交接 %d 个产物", "Child LOOP %s completed and handed off %d artifacts."
	if got := Vietnamese.Text(zh, en); got != "LOOP con %s đã hoàn tất và bàn giao %d tạo phẩm." {
		t.Fatalf("Text(format string) = %q, want its own Vietnamese entry", got)
	}
	if got := Vietnamese.Message("子 LOOP r1 已完成，交接 3 个产物"); got != "LOOP con r1 đã hoàn tất và bàn giao 3 tạo phẩm." {
		t.Fatalf("Message = %q", got)
	}
	if got := Vietnamese.Message("子 LOOP r1 failed"); got != "LOOP con r1 đã kết thúc với trạng thái failed." {
		t.Fatalf("broad pattern no longer matches its own message: %q", got)
	}
	// A format string without a Vietnamese entry falls back to the caller's
	// English instead of a broader Vietnamese pattern.
	vi := CatalogEntries(Vietnamese)
	for key, english := range CatalogEntries(English) {
		if vi[key] != "" || !hasVerbs(key) {
			continue
		}
		if got := Vietnamese.Text(key, english); got != english {
			t.Fatalf("Text(%q) = %q, want English fallback %q", key, got, english)
		}
		return
	}
}

// Every Text(zh, en) pair seeded into the English catalog renders without
// Chinese for Vietnamese readers.
func TestVietnameseTextNeverReturnsChinese(t *testing.T) {
	for zh, en := range CatalogEntries(English) {
		if got := Vietnamese.Text(zh, en); ContainsHan(got) && !ContainsHan(en) {
			t.Errorf("Text(%q) = %q", zh, got)
		}
	}
}

// Callers concatenate labels with values, relying on the English spacing.
func TestVietnameseTextKeepsLabelSpacing(t *testing.T) {
	for zh, en := range map[string]string{"用户：": "User: ", "审查模型：": "Review model: ", "当前 LOOP 运行：": "Current LOOP run: ", "\n用户：\n": "\nUser:\n"} {
		got := Vietnamese.Text(zh, en)
		if strings.HasSuffix(en, " ") && !strings.HasSuffix(got, " ") {
			t.Errorf("Text(%q) = %q lost the trailing space", zh, got)
		}
		if strings.HasPrefix(en, "\n") && !strings.HasPrefix(got, "\n") {
			t.Errorf("Text(%q) = %q lost the leading newline", zh, got)
		}
	}
	if got := keepEdgeSpace("Người dùng:", "User: "); got != "Người dùng: " {
		t.Fatalf("keepEdgeSpace = %q", got)
	}
	if got := keepEdgeSpace("Người dùng: ", "User: "); got != "Người dùng: " {
		t.Fatalf("keepEdgeSpace doubled the space: %q", got)
	}
}

func TestExactMessageNeverAppliesPatterns(t *testing.T) {
	const command = `grep -q "报告 必须包含 结论" out.md`
	if English.Message(command) == command {
		t.Fatalf("fixture no longer matches a catalog pattern; pick another")
	}
	for _, lang := range []Language{English, Vietnamese, Chinese} {
		if got := lang.ExactMessage(command); got != command {
			t.Fatalf("%s ExactMessage rewrote %q to %q", lang, command, got)
		}
	}
	if got := Vietnamese.ExactMessage("补充信息，重跑当前节点"); got == "补充信息，重跑当前节点" || ContainsHan(got) {
		t.Fatalf("exact keys must still translate, got %q", got)
	}
}

func TestPatternMatchingSkipsOversizedText(t *testing.T) {
	short := "报告 必须包含 结论"
	if _, ok := Lookup(English, short); !ok {
		t.Fatalf("fixture %q should match a pattern", short)
	}
	long := "报告 必须包含 " + strings.Repeat("结", maxPatternInput)
	if got, ok := Lookup(English, long); ok {
		t.Fatalf("oversized text was pattern-matched: %.40q", got)
	}
	if got, ok := LocalizedMessage(Vietnamese, long); ok {
		t.Fatalf("oversized text was pattern-matched for vi: %.40q", got)
	}
}

func TestForMessageDetectsVietnamese(t *testing.T) {
	cases := map[string]Language{
		"你好":                          Chinese,
		"/clarify LOOP-7":             English,
		"Please review the café menu": English,
		"Đăng nhập bằng số điện thoại": Vietnamese,
		"tôi muốn xem tiến độ":         Vietnamese,
		"ăn":                           Vietnamese,
		"Xác nhận 部署":                  Chinese,
	}
	for text, want := range cases {
		if got := ForMessage(text); got != want {
			t.Errorf("ForMessage(%q) = %q, want %q", text, got, want)
		}
	}
}

// Every Vietnamese entry of the bots catalog is what a Vietnamese reader
// gets for its Chinese key, and Chinese keeps the source text.
func TestBotsCatalogServesVietnamese(t *testing.T) {
	raw, err := catalogFiles.ReadFile("catalog/vi/bots.json")
	if err != nil {
		t.Fatal(err)
	}
	var vi map[string]string
	if err := json.Unmarshal(raw, &vi); err != nil {
		t.Fatal(err)
	}
	en := CatalogEntries(English)
	for zh, want := range vi {
		if hasVerbs(zh) && en[zh] == "" {
			continue // a pattern for concatenated text, covered by its callers
		}
		english := en[zh]
		if english == "" {
			english = "x"
		}
		if got := Vietnamese.Text(zh, english); got != keepEdgeSpace(want, english) {
			t.Errorf("Vietnamese.Text(%q) = %q, want %q", zh, got, want)
		}
		if got := Chinese.Text(zh, english); got != zh {
			t.Errorf("Chinese.Text(%q) = %q", zh, got)
		}
	}
}

// The sentinel is spliced into the message with %w, so the whole sentence
// needs its own entry; otherwise its Chinese prefix survives translation.
func TestRemoteBranchExistsMessageHasNoChinese(t *testing.T) {
	const stored = "远端已存在分支 feature/x，请选择继续已有分支或调整命名设置"
	for _, lang := range []Language{English, Vietnamese} {
		if got := lang.Message(stored); ContainsHan(got) || !strings.Contains(got, "feature/x") {
			t.Errorf("%s.Message = %q", lang, got)
		}
	}
}

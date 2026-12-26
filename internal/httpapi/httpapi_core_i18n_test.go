package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/locale"
	"agentflow/internal/runtime"

	"github.com/gin-gonic/gin"
)

// D3: errors of the core httpapi handlers (catalog, issues, projects,
// schedule) follow X-LoopForge-Language. The Chinese literal in the handler is
// the catalog key: zh returns it verbatim, en and vi return the catalog
// translation. Status code and JSON shape stay the same for every language.
func TestCoreHandlerErrorsFollowLanguageHeader(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	projectID := firstFixtureProjectID(t, f)
	cases := []struct {
		name, method, path string
		body               any
		status             int
		zh                 string
	}{
		{"catalog repository url", http.MethodPost, "/api/repositories", map[string]any{"projectId": projectID, "repoUrl": "not a repository"}, http.StatusBadRequest, "请填写完整的 GitHub、HTTP(S) 或 Git SSH 仓库地址"},
		{"issues limit", http.MethodGet, "/api/issues?projectId=" + projectID + "&limit=abc", nil, http.StatusBadRequest, "limit 必须是整数"},
		{"projects business domain", http.MethodPut, "/api/projects", map[string]any{"id": projectID, "name": "Default", "businessDomainId": "bd-other"}, http.StatusBadRequest, "请通过业务域归属接口调整项目归属"},
		{"schedule cron", http.MethodPost, "/api/schedule-jobs", map[string]any{"id": "i18n-cron", "name": "cron", "skipDispatch": true, "assistantPrompt": "Summarize.", "cron": "bad cron"}, http.StatusBadRequest, "Cron 表达式无效，需为 5 段（分 时 日 月 周，东八区），例如 0 * * * *"},
	}
	cvBGiveCodeBuddyKey(t, &f)
	for _, tc := range cases {
		en, okEN := locale.Lookup(locale.English, tc.zh)
		vi, okVI := locale.Lookup(locale.Vietnamese, tc.zh)
		if !okEN || !okVI || en == vi {
			t.Fatalf("%s: catalog must translate %q for en (%q) and vi (%q)", tc.name, tc.zh, en, vi)
		}
		for _, want := range []struct{ language, message string }{{"zh", tc.zh}, {"en", en}, {"vi", vi}} {
			rec := coreI18nRequest(t, f, tc.method, tc.path, tc.body, want.language)
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("%s (%s): %v (%s)", tc.name, want.language, err, rec.Body)
			}
			if rec.Code != tc.status || body["error"] != want.message {
				t.Fatalf("%s (%s) = %d %v, want %d %q", tc.name, want.language, rec.Code, body, tc.status, want.message)
			}
			if len(body) != 1 {
				t.Fatalf("%s (%s): JSON shape changed: %v", tc.name, want.language, body)
			}
		}
	}
}

// Messages assembled from several pieces are translated as whole sentences
// through catalog patterns.
func TestCoreHandlerConcatenatedMessagesTranslate(t *testing.T) {
	for _, tt := range []struct{ zh, en, vi string }{
		{"前端预览使用了不支持的 CLI：foo", "The frontend preview uses an unsupported CLI: foo", "Bản xem trước giao diện dùng CLI không được hỗ trợ: foo"},
		{"只能绑定已共享给当前项目的执行机器。「box」还没有共享给这个项目", "You can only bind a runner that is shared with this project. \"box\" is not shared with this project yet.", "Chỉ có thể gắn máy thực thi đã được chia sẻ cho dự án hiện tại. “box” chưa được chia sẻ cho dự án này."},
		{"项目「Demo」已删除，标识 demo 仍被占用；请换一个标识，或先恢复该项目", "Project \"Demo\" was deleted, but its ID demo is still taken. Choose another ID or restore the project first.", "Dự án “Demo” đã bị xóa nhưng ID demo vẫn đang bị chiếm. Hãy chọn ID khác hoặc khôi phục dự án trước."},
		{"项目「Demo」还有2 active runs，请先停止后再删除", "Project \"Demo\" still has 2 active runs. Stop them before deleting.", "Dự án “Demo” vẫn còn 2 active runs. Hãy dừng chúng trước khi xóa."},
	} {
		if got := localizedErrorMessage(locale.English, tt.zh, http.StatusBadRequest); got != tt.en {
			t.Fatalf("en %q = %q", tt.zh, got)
		}
		if got := localizedErrorMessage(locale.Vietnamese, tt.zh, http.StatusBadRequest); got != tt.vi {
			t.Fatalf("vi %q = %q", tt.zh, got)
		}
	}
	vi := locale.Vietnamese
	if got := vi.Message("2 个未结束的运行"); got != "2 lượt chạy chưa kết thúc" {
		t.Fatalf("blocker = %q", got)
	}
	if got := vi.Text("正在用 "+"gpt-x"+" 分析并评分", "Evaluating the run with gpt-x"); got != "Đang phân tích và chấm điểm bằng gpt-x" {
		t.Fatalf("run eval stage = %q", got)
	}
}

// Platform copy inside 200 responses is translated where the response is
// built; Chinese stays verbatim for zh.
func TestCoreSuccessResponseCopyFollowsLanguage(t *testing.T) {
	for _, tt := range []struct{ language, want string }{
		{"zh", "请先填写 CodeBuddy API Key"},
		{"en", "Enter a CodeBuddy API key first."},
		{"vi", "Hãy nhập CodeBuddy API Key trước."},
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-LoopForge-Language", tt.language)
		c, _ := newI18nTestContext(req)
		got := localizedProbeResult(c, cliModelProbeResult{Error: "请先填写 CodeBuddy API Key", Code: "x"})
		if got.Error != tt.want || got.Code != "x" {
			t.Fatalf("%s probe = %+v", tt.language, got)
		}
	}
}

func coreI18nRequest(t *testing.T, f cvBHTTPFixture, method, path string, body any, language string) *httptest.ResponseRecorder {
	t.Helper()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-LoopForge-Language", language)
	req = authedRequest(t, req, f.user)
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	return rec
}

func firstFixtureProjectID(t *testing.T, f cvBHTTPFixture) string {
	t.Helper()
	projects := f.s.Projects()
	if len(projects) == 0 {
		t.Fatal("fixture has no project")
	}
	return projects[0].ID
}

func newI18nTestContext(req *http.Request) (*gin.Context, *httptest.ResponseRecorder) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req
	return c, rec
}

// F1: the CLI model probe answers in the display language. Its literals are
// the Chinese catalog keys, so zh users get Chinese and en/vi get the catalog
// copy; status code and the 200/400 result shape are unchanged.
func TestCLIModelProbeErrorsFollowLanguageHeader(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	path := "/api/users/" + strconv.FormatInt(f.user.ID, 10) + "/cli-models/probe"
	cases := []struct {
		name   string
		body   any
		status int
		want   map[string]string
	}{
		{"unsupported cli", map[string]any{"engine": "nope"}, http.StatusBadRequest, map[string]string{
			"zh": "不支持的 CLI：nope", "en": "Unsupported CLI: nope", "vi": "CLI không được hỗ trợ: nope"}},
		{"api key first", map[string]any{"engine": "cursor"}, http.StatusOK, map[string]string{
			"zh": "请先填写 Cursor CLI API Key", "en": "Enter the Cursor CLI API key first.", "vi": "Hãy nhập API Key của Cursor CLI trước."}},
	}
	for _, tc := range cases {
		for _, language := range []string{"zh", "en", "vi"} {
			rec := coreI18nRequest(t, f, http.MethodPost, path, tc.body, language)
			var got cliModelProbeResult
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("%s/%s decode %q: %v", tc.name, language, rec.Body.String(), err)
			}
			want := tc.want[language]
			if rec.Code != tc.status || got.Error != want {
				t.Fatalf("%s/%s = %d %q, want %d %q", tc.name, language, rec.Code, got.Error, tc.status, want)
			}
		}
	}
}

// F2: a model-list failure is one sentence in the display language, with its
// Chinese cause (here a Gemini error) translated before it is joined.
func TestModelListFailureTranslatesCause(t *testing.T) {
	cause := fmt.Errorf("Gemini 模型接口返回 HTTP %d", 503)
	for _, tt := range []struct{ language, want string }{
		{"zh", "获取模型列表失败：Gemini 模型接口返回 HTTP 503"},
		{"en", "Couldn't load the model list: Gemini model API returned HTTP 503"},
		{"vi", "Không lấy được danh sách mô hình: API mô hình Gemini trả về HTTP 503"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-LoopForge-Language", tt.language)
		c, _ := newI18nTestContext(req)
		got := localizedProbeResult(c, cliModelProbeResult{Error: modelListFailure(c, cause)}).Error
		if got != tt.want {
			t.Fatalf("%s = %q, want %q", tt.language, got, tt.want)
		}
	}
}

// F3: the invalid Base URL and CodeBuddy key-rejection probe errors are Chinese
// catalog keys too, so en/vi users get one sentence in their language.
func TestCLIModelProbeBaseURLErrorFollowsLanguageHeader(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	path := "/api/users/" + strconv.FormatInt(f.user.ID, 10) + "/cli-models/probe"
	body := map[string]any{"engine": "codex", "baseUrl": "https://user:pass@example.com/v1"}
	want := map[string]string{
		"zh": "Base URL 必须为 HTTP(S) 服务地址，不能包含账号密码、查询参数或片段",
		"en": "Base URL must be the HTTP(S) service address and cannot contain account password, query parameters or fragments",
		"vi": "Base URL phải là địa chỉ dịch vụ HTTP(S), không được chứa tài khoản, mật khẩu, tham số truy vấn hoặc phân đoạn",
	}
	for language, message := range want {
		rec := coreI18nRequest(t, f, http.MethodPost, path, body, language)
		var got cliModelProbeResult
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("%s decode %q: %v", language, rec.Body.String(), err)
		}
		if rec.Code != http.StatusOK || got.Error != message {
			t.Fatalf("%s = %d %q, want 200 %q", language, rec.Code, got.Error, message)
		}
	}
}

func TestCodeBuddyCredentialRejectionTranslates(t *testing.T) {
	credentials := []runtime.CodeBuddyCredential{
		{InternetEnvironment: domain.CodeBuddyCloudHosted},
		{BaseURL: "https://gw.example/v1"},
		{}, {InternetEnvironment: "internal"}, {InternetEnvironment: "ioa"},
		{Sponsored: true}, {InternetEnvironment: "internal", Sponsored: true}, {InternetEnvironment: "ioa", Sponsored: true},
	}
	for _, credential := range credentials {
		for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
			zh := runtime.CodeBuddyCredentialRejectionMessage(credential, status)
			for _, language := range []locale.Language{locale.English, locale.Vietnamese} {
				got := language.Message(zh)
				if got == zh || locale.ContainsHan(got) || !strings.Contains(got, strconv.Itoa(status)) {
					t.Errorf("%+v %d %s: %q not translated from %q", credential, status, language, got, zh)
				}
			}
		}
	}
}

// F3: a rejected Cursor key (cursor-agent prints "unauthorized") reaches the
// probe as assistantCredentialError wrapped by modelListFailure; en/vi users
// must not see the Chinese cause.
func TestCursorKeyRejectionProbeErrorTranslates(t *testing.T) {
	cause := assistantCredentialError{engine: runtime.AgentCLICursor}
	for _, tt := range []struct{ language, want string }{
		{"zh", "获取模型列表失败：Cursor CLI 拒绝了你的 API Key，请在「设置」里检查 Cursor CLI API Key 和 Base URL"},
		{"en", "Couldn't load the model list: Cursor CLI rejected your API Key. Check the Cursor CLI API Key and Base URL in personal settings."},
		{"vi", "Không lấy được danh sách mô hình: Cursor CLI đã từ chối API Key bạn đã cung cấp. Hãy kiểm tra Cursor CLI API Key và Base URL trong cấu hình cá nhân."},
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-LoopForge-Language", tt.language)
		c, _ := newI18nTestContext(req)
		got := localizedProbeResult(c, cliModelProbeResult{Error: modelListFailure(c, cause)}).Error
		if got != tt.want {
			t.Fatalf("%s = %q, want %q", tt.language, got, tt.want)
		}
	}
	for _, credential := range []assistantCredentialError{
		{engine: runtime.AgentCLICursor, status: http.StatusUnauthorized},
		{engine: runtime.AgentCLICursor, status: http.StatusForbidden},
		{engine: runtime.AgentCLICursor, status: http.StatusForbidden, runnerLogin: true},
	} {
		for _, language := range []locale.Language{locale.English, locale.Vietnamese} {
			if got := language.Message(credential.Error()); locale.ContainsHan(got) {
				t.Errorf("%+v %s: %q still Chinese", credential, language, got)
			}
		}
	}
}

// F4: English shared-key rejections read as one article plus the site name.
func TestSharedCodeBuddyKeyRejectionEnglishWording(t *testing.T) {
	for _, environment := range []string{"", "internal", "ioa"} {
		zh := runtime.CodeBuddyCredentialRejectionMessage(runtime.CodeBuddyCredential{InternetEnvironment: environment, Sponsored: true}, http.StatusUnauthorized)
		got := locale.English.Message(zh)
		if strings.Contains(got, "The the") || strings.Contains(got, "The iOA") || locale.ContainsHan(got) {
			t.Errorf("%q: %q", environment, got)
		}
	}
}

// F6: the probe returns assistantCLIMissingError.Error() (Chinese) when the
// server lacks the CLI; en must match the English copy and vi must not show
// Chinese, while zh stays verbatim.
func TestMissingCLIProbeErrorTranslates(t *testing.T) {
	for _, missing := range []assistantCLIMissingError{
		{engine: assistantEngineCodeBuddy, binary: "codebuddy"},
		{engine: runtime.AgentCLIZCode, binary: "zcode"},
		{engine: "example-cli", binary: "example"},
	} {
		zh := missing.Error()
		for _, tt := range []struct {
			language string
			check    func(string) bool
		}{
			{"zh", func(got string) bool { return got == zh }},
			{"en", func(got string) bool { return got == missing.english() }},
			{"vi", func(got string) bool { return got != missing.english() && !locale.ContainsHan(got) }},
		} {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("X-LoopForge-Language", tt.language)
			c, _ := newI18nTestContext(req)
			if got := localizedProbeResult(c, cliModelProbeResult{Error: zh}).Error; !tt.check(got) {
				t.Errorf("%s %s: got %q (zh %q)", missing.engine, tt.language, got, zh)
			}
		}
	}
}

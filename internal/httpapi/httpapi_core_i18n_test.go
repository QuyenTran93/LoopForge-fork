package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"agentflow/internal/locale"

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

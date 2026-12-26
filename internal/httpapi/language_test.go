package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"agentflow/internal/locale"

	"github.com/gin-gonic/gin"
)

func localizedTestRouter() *gin.Engine {
	router := gin.New()
	router.Use(requestLanguage())
	router.GET("/api/runs/missing", func(c *gin.Context) {
		c.JSON(http.StatusNotFound, gin.H{"error": "运行不存在", "code": "run_missing"})
	})
	router.GET("/api/workflows/missing", func(c *gin.Context) {
		c.JSON(http.StatusNotFound, gin.H{"error": "LOOP wf-42 不存在"})
	})
	router.GET("/api/unknown", func(c *gin.Context) {
		c.JSON(http.StatusConflict, gin.H{"error": "上游返回了未识别的问题"})
	})
	router.GET("/api/credential", func(c *gin.Context) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请先在个人配置中配置 DeepSeek API Key 后再使用 deepseek-flash 模型"})
	})
	router.GET("/api/ok", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"name": "运行不存在", "error": "运行不存在"})
	})
	return router
}

func localizedTestRequest(t *testing.T, router *gin.Engine, path, language string) (*httptest.ResponseRecorder, map[string]string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Accept-Language", "zh-CN")
	if language != "" {
		req.Header.Set("X-LoopForge-Language", language)
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)
	var body map[string]string
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: %v (%s)", path, err, recorder.Body)
	}
	return recorder, body
}

func TestLocalizedErrorFollowsLanguageHeader(t *testing.T) {
	router := localizedTestRouter()
	vi, _ := locale.Lookup(locale.Vietnamese, "运行不存在")
	en, _ := locale.Lookup(locale.English, "运行不存在")
	if vi == "" || en == "" || vi == en {
		t.Fatalf("catalog must translate 运行不存在 differently for vi (%q) and en (%q)", vi, en)
	}
	for _, tt := range []struct{ language, want, contentLanguage string }{
		{"vi", vi, "vi"},
		{"en", en, "en"},
		{"zh", "运行不存在", "zh-CN"},
		{"", "运行不存在", "zh-CN"},
	} {
		recorder, body := localizedTestRequest(t, router, "/api/runs/missing", tt.language)
		if recorder.Code != http.StatusNotFound || body["error"] != tt.want || body["code"] != "run_missing" {
			t.Fatalf("language %q: HTTP %d body %v, want error %q", tt.language, recorder.Code, body, tt.want)
		}
		if got := recorder.Header().Get("Content-Language"); got != tt.contentLanguage {
			t.Fatalf("language %q: Content-Language = %q", tt.language, got)
		}
	}
}

func TestLocalizedErrorMatchesPatternsAndFallsBack(t *testing.T) {
	router := localizedTestRouter()
	_, body := localizedTestRequest(t, router, "/api/workflows/missing", "vi")
	if locale.ContainsHan(body["error"]) || !strings.Contains(body["error"], "wf-42") {
		t.Fatalf("vi pattern error = %q", body["error"])
	}
	_, body = localizedTestRequest(t, router, "/api/workflows/missing", "en")
	if locale.ContainsHan(body["error"]) || !strings.Contains(body["error"], "wf-42") {
		t.Fatalf("en pattern error = %q", body["error"])
	}
	_, body = localizedTestRequest(t, router, "/api/unknown", "vi")
	if body["error"] != genericErrorMessages[http.StatusConflict][1] {
		t.Fatalf("vi generic error = %q", body["error"])
	}
	_, body = localizedTestRequest(t, router, "/api/unknown", "en")
	if body["error"] != genericErrorMessages[http.StatusConflict][0] {
		t.Fatalf("en generic error = %q", body["error"])
	}
	_, body = localizedTestRequest(t, router, "/api/credential", "vi")
	if !strings.Contains(body["error"], "DeepSeek API Key") || locale.ContainsHan(body["error"]) || strings.Contains(body["error"], "Configure") {
		t.Fatalf("vi credential error = %q", body["error"])
	}
}

func TestLocalizedErrorLeavesSuccessfulResponsesIntact(t *testing.T) {
	router := localizedTestRouter()
	for _, language := range []string{"vi", "en"} {
		recorder, body := localizedTestRequest(t, router, "/api/ok", language)
		if recorder.Code != http.StatusOK || body["name"] != "运行不存在" || body["error"] != "运行不存在" {
			t.Fatalf("language %s changed a successful response: %v", language, body)
		}
	}
}

func TestGenericErrorMessagesHaveVietnamese(t *testing.T) {
	for status, pair := range genericErrorMessages {
		if pair[0] == "" || pair[1] == "" || pair[0] == pair[1] {
			t.Fatalf("status %d: %q", status, pair)
		}
	}
	if got := localizedErrorMessage(locale.Vietnamese, "未知", 418); got != genericErrorFallback[1] {
		t.Fatalf("fallback = %q", got)
	}
}

func TestVietnameseRequestStoresEnglishScheduleJob(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	raw, _ := json.Marshal(map[string]any{"id": "vi-job", "name": "vi job", "skipDispatch": true, "assistantPrompt": "Summarize the day."})
	cvBGiveCodeBuddyKey(t, &f)
	req := httptest.NewRequest(http.MethodPost, "/api/schedule-jobs", strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-LoopForge-Language", "vi")
	req = authedRequest(t, req, f.user)
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("create schedule job = %d: %s", rec.Code, rec.Body)
	}
	job, ok := f.s.ScheduleJob("vi-job")
	if !ok || job.Language != string(locale.English) {
		t.Fatalf("stored schedule job language = %q (%v), want en", job.Language, ok)
	}
}

// A guest's sign-in errors read as whole Vietnamese sentences (UI/UX review
// D2 F1: the seeded web-dictionary text was "Đăng nhập đầu tiên").
func TestVietnameseGuestSignInErrors(t *testing.T) {
	f := cvBNewHTTPFixture(t)
	for _, tt := range []struct{ method, path, language, want string }{
		{http.MethodGet, "/api/assistant/preferences", "vi", "Hãy đăng nhập trước."},
		{http.MethodGet, "/api/assistant/preferences", "en", "Sign in first."},
		{http.MethodGet, "/api/assistant/preferences", "zh", "请先登录"},
		{http.MethodPost, "/api/assistant/cli-install", "vi", "Hãy đăng nhập để cài CLI."},
	} {
		req := httptest.NewRequest(tt.method, tt.path, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-LoopForge-Language", tt.language)
		rec := httptest.NewRecorder()
		f.h.ServeHTTP(rec, req)
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != http.StatusUnauthorized || body["error"] != tt.want {
			t.Fatalf("%s %s (%s) = %d %v, want 401 %q", tt.method, tt.path, tt.language, rec.Code, body, tt.want)
		}
	}
}

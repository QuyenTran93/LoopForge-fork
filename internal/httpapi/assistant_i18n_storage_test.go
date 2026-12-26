package httpapi

import (
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/locale"
)

// The panic-recovery failure and workspace warning are stored with the
// generation in the content language; the exit point gives each reader
// their display language.
func TestAssistantStoredCopyUsesContentLanguage(t *testing.T) {
	failure := domain.AssistantFailure{Code: "INTERNAL_ERROR", Phase: "server", Message: "生成异常中断，请重试", Suggestion: "请携带诊断编号联系管理员排查服务端日志。"}
	stored := localizeAssistantFailure(locale.Vietnamese.Content(), failure)
	if locale.ContainsHan(stored.Message) || stored.Message == "" {
		t.Fatalf("stored message should be English content copy, got %q", stored.Message)
	}
	viStored := localizeAssistantFailure(locale.Vietnamese, failure)
	if stored.Message == viStored.Message {
		t.Fatalf("content-language copy must differ from Vietnamese display copy: %q", stored.Message)
	}
	g := domain.AssistantGeneration{Status: "failed", Error: stored.Message, Failure: &stored}
	if out := localizeAssistantGeneration(locale.Vietnamese, g); out.Failure.Message != viStored.Message {
		t.Fatalf("vi exit = %q, want %q", out.Failure.Message, viStored.Message)
	}

	zhPrefix := "工作区保存未完成，暂缓回收："
	enPrefix, _ := locale.LocalizedMessage(locale.English, zhPrefix)
	viPrefix, _ := locale.LocalizedMessage(locale.Vietnamese, zhPrefix)
	warning := locale.Vietnamese.Content().Text(zhPrefix, enPrefix) + "boom"
	if warning != enPrefix+"boom" {
		t.Fatalf("stored warning = %q", warning)
	}
	for _, tc := range []struct {
		lang locale.Language
		in   string
		want string
	}{
		{locale.Chinese, zhPrefix + "boom", zhPrefix + "boom"},
		{locale.English, warning, enPrefix + "boom"},
		{locale.Vietnamese, warning, viPrefix + "boom"},
		{locale.Vietnamese, zhPrefix + "boom", viPrefix + "boom"},
	} {
		out := localizeAssistantGeneration(tc.lang, domain.AssistantGeneration{Status: "completed", WorkspaceWarning: tc.in})
		if out.WorkspaceWarning != tc.want {
			t.Fatalf("%s: warning = %q, want %q", tc.lang, out.WorkspaceWarning, tc.want)
		}
	}
}

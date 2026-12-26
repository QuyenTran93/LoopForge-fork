package httpapi

import (
	"context"
	"testing"

	"agentflow/internal/locale"
)

// A Vietnamese reader gets English prompts: the content language drives the
// system prompt and turn context, while stream status copy stays Vietnamese.
func TestAssistantRequestVietnameseUsesEnglishPrompts(t *testing.T) {
	newReq := func(display locale.Language) assistantRequest {
		req := assistantRequest{ProjectID: "p1", RunID: "run-9"}
		req.setLanguage(display)
		return req
	}
	vi, en := newReq(locale.Vietnamese), newReq(locale.English)
	if vi.language != locale.English || vi.uiLanguage() != locale.Vietnamese {
		t.Fatalf("vi request languages = content %q, display %q", vi.language, vi.uiLanguage())
	}
	if got, want := assistantTurnContext(vi), assistantTurnContext(en); got != want {
		t.Fatalf("vi turn context differs from en:\n%s\n---\n%s", got, want)
	}
	for _, mode := range []string{"", "workspace"} {
		if got, want := assistantSystemPromptForRequest(vi, mode), assistantSystemPromptForRequest(en, mode); got != want {
			t.Fatalf("vi system prompt (%q) differs from en", mode)
		}
	}
	if got, want := vi.language.Text("\n用户：\n", "\nUser:\n"), "\nUser:\n"; got != want {
		t.Fatalf("prompt label = %q, want %q", got, want)
	}
	if locale.ContainsHan(vi.uiLanguage().Text("正在调用模型…", "Calling the model…")) {
		t.Fatal("vi status copy fell back to Chinese")
	}
	if zh := newReq(locale.Chinese); zh.language != locale.Chinese || zh.uiLanguage() != locale.Chinese {
		t.Fatalf("zh request languages = %q/%q", zh.language, zh.uiLanguage())
	}
}

func TestVietnameseContextBuildsEnglishApprovalPolicy(t *testing.T) {
	vi := approvalPolicy(locale.WithContext(context.Background(), locale.Vietnamese))
	en := approvalPolicy(locale.WithContext(context.Background(), locale.English))
	if vi != en {
		t.Fatalf("vi approval policy differs from en")
	}
}

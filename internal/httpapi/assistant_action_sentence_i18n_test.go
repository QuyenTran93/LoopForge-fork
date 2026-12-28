package httpapi

import (
	"net/http"
	"testing"

	"agentflow/internal/domain"
	"agentflow/internal/locale"
)

// The catalog has Vietnamese for the Chinese CLI-missing and API key
// sentences, but the chat client parses their English form for its install
// and API key actions. An engine or binary outside assistantActionSentences
// must keep that form too.
func TestAssistantActionSentenceKeepsUnlistedEnginesEnglish(t *testing.T) {
	errs := map[string]interface {
		Error() string
		english() string
	}{
		"cli engine":  assistantCLIMissingError{engine: "claude", binary: "claude"},
		"cli binary":  assistantCLIMissingError{engine: "opencode", binary: "/opt/tools/opencode"},
		"key 401":     assistantCredentialError{engine: "custom-cli", status: http.StatusUnauthorized},
		"key 403":     assistantCredentialError{engine: "custom-cli", status: http.StatusForbidden},
		"key default": assistantCredentialError{engine: "custom-cli"},
	}
	for name, err := range errs {
		t.Run(name, func(t *testing.T) {
			en := err.english()
			for _, lang := range []locale.Language{locale.English, locale.Vietnamese} {
				for _, stored := range []string{err.Error(), en} {
					got := localizeAssistantFailure(lang, domain.AssistantFailure{Code: "CLI_NOT_INSTALLED", Message: stored})
					if got.Message != en {
						t.Fatalf("%s reader of %q got %q, want %q", lang, stored, got.Message, en)
					}
				}
			}
			if zh := localizeAssistantFailure(locale.Chinese, domain.AssistantFailure{Message: err.Error()}); zh.Message != err.Error() {
				t.Fatalf("zh reader got %q", zh.Message)
			}
		})
	}
}

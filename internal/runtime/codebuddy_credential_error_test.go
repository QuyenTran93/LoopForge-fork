package runtime

import (
	"errors"
	"strings"
	"testing"

	"agentflow/internal/locale"
)

func TestCodeBuddyNodeCredentialErrorsIdentifyTheAttemptedSite(t *testing.T) {
	credential := CodeBuddyCredential{InternetEnvironment: "ioa"}
	if err := ExplainCodeBuddyCredentialRejection(locale.Chinese, credential, "401 Unauthorized", nil); err == nil || !strings.Contains(err.Error(), "在iOA鉴权失败（HTTP 401）") {
		t.Fatalf("terminal rejection = %v", err)
	}
	cliErr := errors.New("CodeBuddy provider returned status code 403")
	if err := ExplainCodeBuddyCredentialRejection(locale.Chinese, credential, "", cliErr); err == nil || !strings.Contains(err.Error(), "在iOA拒绝访问") {
		t.Fatalf("failed invocation = %v", err)
	}
	gitErr := errors.New("git fetch failed with HTTP 403")
	if err := ExplainCodeBuddyCredentialRejection(locale.English, credential, "", gitErr); err != gitErr {
		t.Fatalf("an unrelated failure was relabeled: %v", err)
	}
	if err := ExplainCodeBuddyCredentialRejection(locale.English, credential, "The endpoint returned HTTP 401 in the test.", nil); err != nil {
		t.Fatalf("output was incorrectly treated as an auth failure: %v", err)
	}
}

// A rejected key surfaces as a run/node error, which never passes the HTTP
// error writer, so the run's language must be applied when it is created.
func TestCodeBuddyNodeCredentialErrorsFollowTheRunLanguage(t *testing.T) {
	cases := []struct {
		name       string
		lang       locale.Language
		credential CodeBuddyCredential
		output     string
		want       string
	}{
		{"zh user key", locale.Chinese, CodeBuddyCredential{InternetEnvironment: "ioa"}, "401 Unauthorized", "CodeBuddy API Key 在iOA鉴权失败（HTTP 401）"},
		{"en user key", locale.English, CodeBuddyCredential{InternetEnvironment: "ioa"}, "401 Unauthorized", "CodeBuddy API Key on iOA: authentication failed (HTTP 401)"},
		{"vi user key", locale.Vietnamese, CodeBuddyCredential{InternetEnvironment: "internal"}, "403 Forbidden", "CodeBuddy API Key trên trang Trung Quốc: bị từ chối truy cập"},
		{"en gateway", locale.English, CodeBuddyCredential{BaseURL: "https://gateway.example"}, "401 Unauthorized", "The custom gateway rejected the CodeBuddy API Key (HTTP 401)"},
		{"en shared key", locale.English, CodeBuddyCredential{Sponsored: true}, "403 Forbidden", "The international site rejected the platform's shared CodeBuddy API Key (HTTP 403)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ExplainCodeBuddyCredentialRejection(tc.lang, tc.credential, tc.output, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("message = %v, want it to contain %q", err, tc.want)
			}
			if tc.lang != locale.Chinese && locale.ContainsHan(err.Error()) {
				t.Fatalf("%s message still contains Chinese: %v", tc.lang, err)
			}
		})
	}
}

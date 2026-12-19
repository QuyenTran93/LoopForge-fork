package runtime

import "testing"

func TestBindClaudeCodeCredentialModes(t *testing.T) {
	for _, tc := range []struct {
		name, credential, baseURL string
		want                      map[string]string
	}{
		{"api-key", "sk-ant-api", "https://gw.example", map[string]string{
			"ANTHROPIC_API_KEY": "sk-ant-api", "ANTHROPIC_AUTH_TOKEN": "", "CLAUDE_CODE_OAUTH_TOKEN": "", "ANTHROPIC_BASE_URL": "https://gw.example"}},
		{"bearer", "Bearer gw-token", "https://gw.example", map[string]string{
			"ANTHROPIC_API_KEY": "", "ANTHROPIC_AUTH_TOKEN": "gw-token", "CLAUDE_CODE_OAUTH_TOKEN": "", "ANTHROPIC_BASE_URL": "https://gw.example"}},
		{"oauth", "OAuth sk-ant-oat01-x", "https://gw.example", map[string]string{
			"ANTHROPIC_API_KEY": "", "ANTHROPIC_AUTH_TOKEN": "", "CLAUDE_CODE_OAUTH_TOKEN": "sk-ant-oat01-x", "ANTHROPIC_BASE_URL": "https://api.anthropic.com"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "inherited"}
			if !BindClaudeCodeCredential(env, tc.credential, tc.baseURL) {
				t.Fatal("credential not bound")
			}
			for key, want := range tc.want {
				if got, ok := env[key]; !ok || got != want {
					t.Errorf("%s = %q (set %v), want %q", key, got, ok, want)
				}
			}
		})
	}
	if BindClaudeCodeCredential(map[string]string{}, "OAuth two values", "") {
		t.Fatal("malformed OAuth credential must not bind")
	}
}

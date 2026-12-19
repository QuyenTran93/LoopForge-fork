package domain

import (
	"errors"
	"testing"
)

func TestSplitClaudeCodeCredentialRecognizesOAuth(t *testing.T) {
	for _, tc := range []struct {
		value, secret, mode string
	}{
		{"sk-ant-api", "sk-ant-api", ClaudeCodeAuthAPIKey},
		{"Bearer gw-token", "gw-token", ClaudeCodeAuthBearer},
		{"OAuth sk-ant-oat01-x", "sk-ant-oat01-x", ClaudeCodeAuthOAuth},
		{" oauth  sk-ant-oat01-y ", "sk-ant-oat01-y", ClaudeCodeAuthOAuth},
		{"OAuth two values", "", ClaudeCodeAuthOAuth},
		{"OAuth", "", ClaudeCodeAuthOAuth},
	} {
		secret, mode := SplitClaudeCodeCredential(tc.value)
		if secret != tc.secret || mode != tc.mode {
			t.Errorf("Split(%q) = %q,%q want %q,%q", tc.value, secret, mode, tc.secret, tc.mode)
		}
	}
}

func TestNormalizeClaudeCodeCredentialOAuth(t *testing.T) {
	for _, tc := range []struct {
		value, mode, want string
		err               error
	}{
		{"sk-ant-oat01-x", ClaudeCodeAuthOAuth, "OAuth sk-ant-oat01-x", nil},
		{"Bearer tok", ClaudeCodeAuthOAuth, "OAuth tok", nil},
		{"OAuth tok", ClaudeCodeAuthBearer, "Bearer tok", nil},
		{"OAuth tok", ClaudeCodeAuthAPIKey, "tok", nil},
		{"OAuth tok", "", "OAuth tok", nil},
		{"two values", ClaudeCodeAuthOAuth, "", ErrInvalidClaudeCodeOAuthCredential},
		{"OAuth ", "", "", ErrInvalidClaudeCodeOAuthCredential},
		{"", ClaudeCodeAuthOAuth, "", ErrClaudeCodeCredentialRequired},
	} {
		got, err := NormalizeClaudeCodeCredential(tc.value, tc.mode)
		if got != tc.want || !errors.Is(err, tc.err) {
			t.Errorf("Normalize(%q,%q) = %q,%v want %q,%v", tc.value, tc.mode, got, err, tc.want, tc.err)
		}
	}
}

func TestPublicUserReportsOAuthMode(t *testing.T) {
	u := PublicUser(User{ClaudeCodeAPIKey: "OAuth sk-ant-oat01-x"})
	if !u.ClaudeCodeAPIKeyConfigured || u.ClaudeCodeAuthMode != ClaudeCodeAuthOAuth || u.ClaudeCodeAPIKey != "" {
		t.Fatalf("public user = configured %v mode %q key %q", u.ClaudeCodeAPIKeyConfigured, u.ClaudeCodeAuthMode, u.ClaudeCodeAPIKey)
	}
	if !(User{ClaudeCodeAPIKey: "OAuth sk-ant-oat01-x"}).HasExecutorCredential("claude-code") {
		t.Fatal("an OAuth credential must count as a configured claude-code executor")
	}
}

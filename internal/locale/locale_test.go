package locale

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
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

func TestResolvedFollowsDefault(t *testing.T) {
	t.Cleanup(func() { SetDefault(Chinese) })
	SetDefault(English)
	if got := Language("").Resolved(); got != English {
		t.Fatalf("unset language resolved = %q, want en", got)
	}
	if got := Language("vi").Resolved(); got != English {
		t.Fatalf("unknown language resolved = %q, want en", got)
	}
	if got := Chinese.Resolved(); got != Chinese {
		t.Fatalf("explicit Chinese resolved = %q", got)
	}
}

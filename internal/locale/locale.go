package locale

import (
	"context"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"unicode"

	"golang.org/x/text/language"
)

// Language is the platform language, independent of the language of stored content.
type Language string

const (
	English Language = "en"
	Chinese Language = "zh"
	Cookie           = "loopforge_lang"
)

type languageKey struct{}

// DefaultEnv names the deployment setting for the language used when a
// request, run or chat message does not say which one it wants. Upstream keeps
// Chinese; a deployment whose users do not read Chinese sets it to "en".
const DefaultEnv = "LOOPFORGE_DEFAULT_LANGUAGE"

var defaultLanguage atomic.Value

func init() { SetDefault(Language(strings.ToLower(strings.TrimSpace(os.Getenv(DefaultEnv))))) }

// SetDefault sets the fallback language; anything but English means Chinese.
func SetDefault(lang Language) {
	if lang != English {
		lang = Chinese
	}
	defaultLanguage.Store(lang)
}

// Default is the language used when nothing more specific is known.
func Default() Language {
	if lang, ok := defaultLanguage.Load().(Language); ok {
		return lang
	}
	return Chinese
}

// Request uses a browser's explicit preference before its negotiated language.
// Calls without a language retain the legacy default used by integrations.
func Request(r *http.Request) Language {
	if explicit := Language(r.Header.Get("X-LoopForge-Language")); explicit == English || explicit == Chinese {
		return explicit
	}
	if cookie, err := r.Cookie(Cookie); err == nil {
		if explicit := Language(cookie.Value); explicit == English || explicit == Chinese {
			return explicit
		}
	}
	tags, _, err := language.ParseAcceptLanguage(r.Header.Get("Accept-Language"))
	if err != nil {
		return FromContext(r.Context())
	}
	for _, tag := range tags {
		base, _, _ := tag.Raw()
		switch base.String() {
		case "mul", "und": // Wildcards and unspecified languages carry no preference.
			continue
		case "zh":
			return Chinese
		default:
			return English
		}
	}
	return FromContext(r.Context())
}

func WithContext(ctx context.Context, lang Language) context.Context {
	return context.WithValue(ctx, languageKey{}, lang)
}

func FromContext(ctx context.Context) Language {
	if lang, _ := ctx.Value(languageKey{}).(Language); lang == English || lang == Chinese {
		return lang
	}
	return Default()
}

// Resolved returns l, or Default for an unset or unknown value. Code that
// compares a language (lang == English) must resolve it first: a run started
// without a language would otherwise take the Chinese branch even on an
// English deployment.
func (l Language) Resolved() Language {
	if l == English || l == Chinese {
		return l
	}
	return Default()
}

// Text picks the copy for l; an unset language follows Default.
func (l Language) Text(zh, en string) string {
	if l == "" {
		l = Default()
	}
	if l == English {
		return en
	}
	return zh
}

// ForMessage is used for integrations such as chat bots which have no browser.
func ForMessage(text string) Language {
	if strings.TrimSpace(text) == "" {
		return Default()
	}
	if ContainsHan(text) {
		return Chinese
	}
	return English
}

func ContainsHan(text string) bool {
	return strings.ContainsFunc(text, func(r rune) bool { return unicode.Is(unicode.Han, r) })
}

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
	// Vietnamese is a display language only: copy shown to the user comes from
	// the vi catalog (falling back to English), while stored content, prompts and
	// agent instructions use Content(), which is English.
	Vietnamese Language = "vi"
	Cookie              = "loopforge_lang"
)

// Supported reports whether l is a language a request may ask for.
func (l Language) Supported() bool {
	return l == English || l == Chinese || l == Vietnamese
}

// Content is the language used for stored content and prompts: Vietnamese
// readers get English content; an unset language follows Default.
func (l Language) Content() Language {
	switch l {
	case "":
		return Default()
	case Vietnamese:
		return English
	}
	return l
}

// IsEnglish reports whether l shows non-Chinese copy (English or Vietnamese,
// which falls back to English). Use it for display decisions instead of
// comparing with English.
func (l Language) IsEnglish() bool {
	return l == English || l == Vietnamese
}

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
	if explicit := Language(strings.ToLower(strings.TrimSpace(r.Header.Get("X-LoopForge-Language")))); explicit.Supported() {
		return explicit
	}
	if cookie, err := r.Cookie(Cookie); err == nil {
		if explicit := Language(strings.ToLower(strings.TrimSpace(cookie.Value))); explicit.Supported() {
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
		case "vi":
			return Vietnamese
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
	if lang, _ := ctx.Value(languageKey{}).(Language); lang.Supported() {
		return lang
	}
	return Default()
}

// Text picks the copy for l; an unset language follows Default. Vietnamese
// looks zh up in the vi catalog (exact, then %s/%d/%v/%q patterns for already
// formatted text) and falls back to en, so it never returns the Chinese copy.
// A format-string zh only matches its own key; the translation keeps the
// leading/trailing whitespace of en so concatenated labels stay spaced.
func (l Language) Text(zh, en string) string {
	if l == "" {
		l = Default()
	}
	switch l {
	case English:
		return en
	case Vietnamese:
		if translated, ok := lookupVietnameseText(zh); ok {
			return keepEdgeSpace(translated, en)
		}
		return en
	}
	return zh
}

// ForMessage is used for integrations such as chat bots which have no browser:
// Chinese text answers in Chinese, text with Vietnamese letters (ă, đ, ơ, ư
// or a tone-marked vowel) in Vietnamese, anything else in English.
func ForMessage(text string) Language {
	if strings.TrimSpace(text) == "" {
		return Default()
	}
	if ContainsHan(text) {
		return Chinese
	}
	if containsVietnamese(text) {
		return Vietnamese
	}
	return English
}

// containsVietnamese reports letters that only Vietnamese uses among the
// languages bots see: ă, đ, ơ, ư and the tone-marked vowels of the Latin
// Extended Additional block (U+1EA0–U+1EF9).
func containsVietnamese(text string) bool {
	return strings.ContainsFunc(text, func(r rune) bool {
		switch r {
		case 'ă', 'Ă', 'đ', 'Đ', 'ơ', 'Ơ', 'ư', 'Ư':
			return true
		}
		return r >= 0x1EA0 && r <= 0x1EF9
	})
}

func ContainsHan(text string) bool {
	return strings.ContainsFunc(text, func(r rune) bool { return unicode.Is(unicode.Han, r) })
}

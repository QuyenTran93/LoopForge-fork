package locale

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// The catalog holds platform-authored copy keyed by the Chinese source string
// (or a Chinese fmt pattern such as "运行 %s 已取消"). Source code keeps its
// Chinese literals; English and Vietnamese are applied where copy leaves the
// server: Text, Message and the HTTP error writer. Files are flat JSON objects
// under catalog/<lang>/<area>.json and are merged per language at init.
//
//go:embed catalog/*/*.json
var catalogFiles embed.FS

// CatalogAreas lists the catalog files each language provides.
var CatalogAreas = []string{"core", "httpapi", "assistant", "bots", "engine"}

type catalogPattern struct {
	key, translation string
	re               *regexp.Regexp
	prefix, suffix   string
	literal          int
}

type catalog struct {
	exact    map[string]string
	patterns []catalogPattern
}

// CatalogProblem describes an entry that cannot be merged, such as a key
// defined with different translations in two files of one language.
type CatalogProblem struct {
	Language Language
	Key      string
	Detail   string
}

var catalogs, catalogProblems = mustLoadCatalogs(catalogFiles)

func mustLoadCatalogs(files fs.FS) (map[Language]*catalog, []CatalogProblem) {
	loaded, problems, err := loadCatalogs(files)
	if err != nil {
		panic(err)
	}
	return loaded, problems
}

// loadCatalogs merges catalog/<lang>/*.json. Malformed JSON is an error; a key
// repeated with a different value is reported as a problem and the first value
// (in file name order) wins, so a release never fails to start over a typo.
func loadCatalogs(files fs.FS) (map[Language]*catalog, []CatalogProblem, error) {
	paths, err := fs.Glob(files, "catalog/*/*.json")
	if err != nil {
		return nil, nil, err
	}
	sort.Strings(paths)
	result := map[Language]*catalog{}
	sources := map[Language]map[string]string{}
	var problems []CatalogProblem
	for _, file := range paths {
		lang := Language(path.Base(path.Dir(file)))
		raw, err := fs.ReadFile(files, file)
		if err != nil {
			return nil, nil, err
		}
		var entries map[string]string
		if err := json.Unmarshal(raw, &entries); err != nil {
			return nil, nil, fmt.Errorf("locale catalog %s: %w", file, err)
		}
		c := result[lang]
		if c == nil {
			c = &catalog{exact: map[string]string{}}
			result[lang] = c
			sources[lang] = map[string]string{}
		}
		keys := make([]string, 0, len(entries))
		for key := range entries {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			value := entries[key]
			if previous, ok := c.exact[key]; ok {
				if previous != value {
					problems = append(problems, CatalogProblem{Language: lang, Key: key, Detail: fmt.Sprintf("%s and %s disagree", sources[lang][key], file)})
				}
				continue
			}
			c.exact[key] = value
			sources[lang][key] = file
			if pattern, ok := compilePattern(key, value); ok {
				c.patterns = append(c.patterns, pattern)
			}
		}
	}
	for _, c := range result {
		// Most specific pattern first, so "运行 %s 已取消" wins over "%s 已取消".
		sort.SliceStable(c.patterns, func(i, j int) bool {
			if c.patterns[i].literal != c.patterns[j].literal {
				return c.patterns[i].literal > c.patterns[j].literal
			}
			return c.patterns[i].key < c.patterns[j].key
		})
	}
	return result, problems, nil
}

// CatalogProblems reports duplicate keys with conflicting translations.
func CatalogProblems() []CatalogProblem { return append([]CatalogProblem(nil), catalogProblems...) }

// CatalogEntries returns a copy of the merged catalog for lang.
func CatalogEntries(lang Language) map[string]string {
	out := map[string]string{}
	if c := catalogs[lang]; c != nil {
		for k, v := range c.exact {
			out[k] = v
		}
	}
	return out
}

var verbPattern = regexp.MustCompile(`%(?:\[(\d+)\])?[-+# 0]*\d*(?:\.\d+)?([sdvq%])`)

// PlaceholderSignature lists the fmt verbs of text in order ("%%" excluded),
// normalising flags and explicit indexes so "%[1]s" and "%s" compare equal
// as long as the multiset matches.
func PlaceholderSignature(text string) []string {
	var verbs []string
	for _, m := range verbPattern.FindAllStringSubmatch(text, -1) {
		if m[2] == "%" {
			continue
		}
		verbs = append(verbs, "%"+m[2])
	}
	sort.Strings(verbs)
	return verbs
}

func compilePattern(key, translation string) (catalogPattern, bool) {
	return compilePatternWith(key, translation, false)
}

// compilePatternWith is compilePattern; with greedy, %s and %v values match
// as much text as they can, so a leading name keeps copy it happens to
// contain instead of splitting at its first occurrence.
func compilePatternWith(key, translation string, greedy bool) (catalogPattern, bool) {
	matches := verbPattern.FindAllStringSubmatchIndex(key, -1)
	var expr strings.Builder
	var literals []string
	var current strings.Builder
	verbs := 0
	last := 0
	expr.WriteString(`(?s)^`)
	for _, m := range matches {
		current.WriteString(key[last:m[0]])
		expr.WriteString(regexp.QuoteMeta(key[last:m[0]]))
		last = m[1]
		verb := key[m[4]:m[5]]
		if verb == "%" {
			current.WriteString("%")
			expr.WriteString("%")
			continue
		}
		literals = append(literals, current.String())
		current.Reset()
		verbs++
		switch verb {
		case "d":
			expr.WriteString(`([-+]?\d+)`)
		case "q":
			expr.WriteString(`("(?:[^"\\]|\\.)*"|` + "`[^`]*`" + `)`)
		default:
			if greedy {
				expr.WriteString(`(.+)`)
			} else {
				expr.WriteString(`(.+?)`)
			}
		}
	}
	if verbs == 0 {
		return catalogPattern{}, false
	}
	current.WriteString(key[last:])
	expr.WriteString(regexp.QuoteMeta(key[last:]))
	literals = append(literals, current.String())
	expr.WriteString(`$`)
	re, err := regexp.Compile(expr.String())
	if err != nil {
		return catalogPattern{}, false
	}
	total := 0
	for _, l := range literals {
		total += len(l)
	}
	return catalogPattern{key: key, translation: translation, re: re, prefix: literals[0], suffix: literals[len(literals)-1], literal: total}, true
}

// fill substitutes captured values into the translation's verbs: sequential
// verbs take the next value, "%[n]v" takes value n; "%%" becomes "%".
func (p catalogPattern) fill(values []string) string {
	next := 0
	return verbPattern.ReplaceAllStringFunc(p.translation, func(verb string) string {
		m := verbPattern.FindStringSubmatch(verb)
		if m[2] == "%" {
			return "%"
		}
		index := next
		if m[1] != "" {
			if n, err := strconv.Atoi(m[1]); err == nil {
				index = n - 1
			}
		}
		next = index + 1
		if index < 0 || index >= len(values) {
			return verb
		}
		return values[index]
	})
}

// Lookup translates text into lang using the catalog: an exact key first, then
// a fmt pattern key whose literal parts match. Unknown text reports false.
func Lookup(lang Language, text string) (string, bool) {
	if translated, ok := lookupExact(lang, text); ok {
		return translated, true
	}
	return lookupPattern(lang, text)
}

func lookupExact(lang Language, text string) (string, bool) {
	c := catalogs[lang]
	if c == nil || text == "" {
		return "", false
	}
	if translated, ok := c.exact[text]; ok && translated != "" {
		return translated, true
	}
	return "", false
}

func lookupPattern(lang Language, text string) (string, bool) {
	translated, _, ok := matchPattern(lang, text)
	return translated, ok
}

// maxPatternInput bounds the text run through the catalog's regex patterns.
// Platform messages are short; longer text (an error echoing a large request
// value, say) skips pattern matching so callers fall back to an exact key or
// their generic copy instead of paying for every regex.
const maxPatternInput = 4 << 10

// matchPattern returns the most specific matching pattern's translation and
// the length of its literal text.
func matchPattern(lang Language, text string) (string, int, bool) {
	return matchPatternWhere(lang, text, nil)
}

// matchPatternWhere is matchPattern limited to the patterns accept allows
// (all patterns when accept is nil).
func matchPatternWhere(lang Language, text string, accept func(catalogPattern) bool) (string, int, bool) {
	c := catalogs[lang]
	if c == nil || text == "" || len(text) > maxPatternInput {
		return "", 0, false
	}
	for _, p := range c.patterns {
		if p.translation == "" || len(text) < p.literal || !strings.HasPrefix(text, p.prefix) || !strings.HasSuffix(text, p.suffix) {
			continue
		}
		if accept != nil && !accept(p) {
			continue
		}
		if m := p.re.FindStringSubmatch(text); m != nil {
			return p.fill(m[1:]), p.literal, true
		}
	}
	return "", 0, false
}

// vietnamesePattern matches formatted text against the Vietnamese patterns,
// unless an English pattern fits it more specifically: then a broad
// Vietnamese key such as "子 LOOP %s %s" would swallow literal copy of
// another message ("子 LOOP %s 已完成，交接 %d 个产物") as a value.
// english reports that the English translation should be used instead.
func vietnamesePattern(text string) (translated string, english bool, ok bool) {
	return vietnamesePatternWhere(text, nil)
}

func vietnamesePatternWhere(text string, accept func(catalogPattern) bool) (translated string, english bool, ok bool) {
	vi, viLiteral, viOK := matchPatternWhere(Vietnamese, text, accept)
	en, enLiteral, enOK := matchPatternWhere(English, text, accept)
	switch {
	case enOK && (!viOK || enLiteral > viLiteral):
		return en, true, true
	case viOK:
		return vi, false, true
	}
	return "", false, false
}

// hasVerbs reports whether text is itself a fmt format string. Such text is
// a catalog key or nothing: matching it against a broader pattern would
// capture literal copy (and its verbs) as if they were values.
func hasVerbs(text string) bool {
	return len(PlaceholderSignature(text)) > 0
}

// lookupVietnameseText translates the Chinese argument of Text. An exact
// Vietnamese key wins; text that English knows exactly, or that is a format
// string, never falls through to a Vietnamese pattern, so the caller's
// English copy is used instead of a partial translation.
func lookupVietnameseText(zh string) (string, bool) {
	if translated, ok := lookupExact(Vietnamese, zh); ok {
		return translated, true
	}
	if hasVerbs(zh) {
		return "", false
	}
	if _, ok := lookupExact(English, zh); ok {
		return "", false
	}
	if translated, english, ok := vietnamesePattern(zh); ok && !english {
		return translated, true
	}
	return "", false
}

// keepEdgeSpace gives a translation the leading and trailing whitespace of
// the caller's English copy, which callers rely on when they concatenate a
// label such as Text("用户：", "User: ") with a value.
func keepEdgeSpace(translated, en string) string {
	if lead := en[:len(en)-len(strings.TrimLeftFunc(en, unicode.IsSpace))]; lead != "" && strings.TrimLeftFunc(translated, unicode.IsSpace) == translated {
		translated = lead + translated
	}
	if trail := en[len(strings.TrimRightFunc(en, unicode.IsSpace)):]; trail != "" && strings.TrimRightFunc(translated, unicode.IsSpace) == translated {
		translated += trail
	}
	return translated
}

// EnglishMessage looks up a platform-authored message. Callers keep structured
// data and provide an appropriate fallback when a message is unknown.
func EnglishMessage(message string) (string, bool) {
	return Lookup(English, message)
}

// LocalizedMessage looks a message up for a display language: Vietnamese
// falls back to English; Chinese (the source language) never matches. Exact
// keys in either language win over patterns, so a message English knows
// exactly is never replaced by a broader Vietnamese pattern.
func LocalizedMessage(lang Language, message string) (string, bool) {
	return localizedMessage(lang, message, nil)
}

// localizedMessage is LocalizedMessage limited to the fmt patterns accept
// allows (all patterns when accept is nil); exact keys always apply.
func localizedMessage(lang Language, message string, accept func(catalogPattern) bool) (string, bool) {
	switch lang {
	case Vietnamese:
		if translated, ok := lookupExact(Vietnamese, message); ok {
			return translated, true
		}
		if translated, ok := lookupExact(English, message); ok {
			return translated, true
		}
		if translated, _, ok := vietnamesePatternWhere(message, accept); ok {
			return translated, true
		}
		return "", false
	case English:
		if translated, ok := lookupExact(English, message); ok {
			return translated, true
		}
		translated, _, ok := matchPatternWhere(English, message, accept)
		return translated, ok
	}
	return "", false
}

// ExactMessage translates text only when the catalog has it as an exact key
// (Vietnamese falls back to the English exact key) and otherwise returns it
// unchanged. Use it for prompts, scripts, gate commands and rule content:
// fmt patterns would rewrite parts of text an administrator edited.
func (l Language) ExactMessage(text string) string {
	switch l {
	case Vietnamese:
		if translated, ok := lookupExact(Vietnamese, text); ok {
			return translated
		}
		if translated, ok := lookupExact(English, text); ok {
			return translated
		}
	case English:
		if translated, ok := lookupExact(English, text); ok {
			return translated
		}
	}
	return text
}

// Message translates recognized platform copy and preserves unknown text.
func (l Language) Message(text string) string {
	if translated, ok := LocalizedMessage(l, text); ok {
		return translated
	}
	return text
}

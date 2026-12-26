package locale

import (
	"sort"
	"strings"
	"sync"
)

// Platform copy stored with a run (events, node errors, activity) is written
// in the run's content language: the Chinese source for zh runs and the
// English translation for en runs. Vietnamese readers write en runs (see
// Content), so their copy is stored in English. Display translates such copy
// for the language of the request reading it, where it leaves the server;
// stored data stays unchanged.

// reverseCatalog maps English copy back to its Vietnamese translation through
// the shared Chinese key: exact English values and English fmt patterns.
type reverseCatalog struct {
	exact    map[string]string
	patterns []catalogPattern
}

var (
	reverseOnce sync.Once
	reverseVi   *reverseCatalog
)

// minReversePatternLiteral keeps very broad English patterns such as "%s: %s"
// from rewriting arbitrary English text.
const minReversePatternLiteral = 6

func vietnameseFromEnglish() *reverseCatalog {
	reverseOnce.Do(func() {
		reverseVi = &reverseCatalog{exact: map[string]string{}}
		en, vi := catalogs[English], catalogs[Vietnamese]
		if en == nil || vi == nil {
			return
		}
		keys := make([]string, 0, len(vi.exact))
		for key := range vi.exact {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			english, translated := en.exact[key], vi.exact[key]
			if english == "" || translated == "" || english == translated {
				continue
			}
			if !hasVerbs(english) {
				if _, ok := reverseVi.exact[english]; !ok {
					reverseVi.exact[english] = translated
				}
				continue
			}
			// Explicit argument indexes in the English copy would capture
			// values in an order the Vietnamese copy does not expect.
			if strings.Contains(english, "%[") {
				continue
			}
			if p, ok := compilePattern(english, translated); ok && p.literal >= minReversePatternLiteral {
				reverseVi.patterns = append(reverseVi.patterns, p)
			}
		}
		sort.SliceStable(reverseVi.patterns, func(i, j int) bool {
			if reverseVi.patterns[i].literal != reverseVi.patterns[j].literal {
				return reverseVi.patterns[i].literal > reverseVi.patterns[j].literal
			}
			return reverseVi.patterns[i].key < reverseVi.patterns[j].key
		})
	})
	return reverseVi
}

func (r *reverseCatalog) lookup(text string) (string, bool) {
	if r == nil || text == "" {
		return "", false
	}
	if translated, ok := r.exact[text]; ok {
		return translated, true
	}
	if len(text) > maxPatternInput {
		return "", false
	}
	for _, p := range r.patterns {
		if len(text) < p.literal || !strings.HasPrefix(text, p.prefix) || !strings.HasSuffix(text, p.suffix) {
			continue
		}
		if m := p.re.FindStringSubmatch(text); m != nil {
			return p.fill(m[1:]), true
		}
	}
	return "", false
}

// Display translates platform copy stored with a run, issue or job for the
// display language l. Chinese source copy is looked up like Message;
// Vietnamese readers also get English copy (written by an en run) translated
// through the catalog. Unknown text, and any text for Chinese readers, is
// returned unchanged.
func (l Language) Display(text string) string {
	if !l.IsEnglish() || strings.TrimSpace(text) == "" {
		return text
	}
	if translated, ok := LocalizedMessage(l, text); ok {
		return translated
	}
	if l == Vietnamese {
		if translated, ok := vietnameseFromEnglish().lookup(text); ok {
			return translated
		}
	}
	return text
}

// transcriptNotes are platform annotations that agent CLI adapters write into
// a transcript in Chinese (for example internal/runtime/dsh_reasoning.mjs
// marks reasoning of an abandoned attempt). Their translations live in the
// engine catalog under the same key.
var transcriptNotes = []string{
	"[此尝试未完成，以上思考未用于最终回复。]",
}

// TranscriptNotes lists the Chinese transcript annotations Transcript replaces.
func TranscriptNotes() []string { return append([]string(nil), transcriptNotes...) }

// Transcript replaces the platform's Chinese transcript annotations in text
// (a transcript, a stream frame or its JSON encoding) with their translation
// for l. Everything else in text, including the agent's own words, is left
// as is. Chinese readers get text unchanged.
func (l Language) Transcript(text string) string {
	if !l.IsEnglish() || text == "" {
		return text
	}
	for _, note := range transcriptNotes {
		if !strings.Contains(text, note) {
			continue
		}
		if translated := l.ExactMessage(note); translated != note {
			text = strings.ReplaceAll(text, note, translated)
		}
	}
	return text
}

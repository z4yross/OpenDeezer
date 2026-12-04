package ytvideo

import (
	"strings"
	"unicode"
)

// langWords are frequent words that tell the search languages apart. Words
// shared by two of them ("de", "a", "que") are left out.
var langWords = map[string][]string{
	"en": {"the", "and", "of", "to", "is", "in", "you", "that", "it", "with", "for", "this", "what", "we", "how", "why", "are", "was", "about", "our", "my", "your"},
	"es": {"el", "los", "las", "y", "es", "por", "con", "una", "para", "del", "lo", "como", "pero", "más", "nos", "nuestro", "porque", "qué", "cómo", "también", "hay", "sobre", "cuando", "fue", "muy", "ser"},
	"pt": {"o", "os", "e", "é", "um", "uma", "não", "com", "para", "do", "da", "dos", "das", "no", "na", "mais", "como", "mas", "você", "isso", "sobre", "quando", "muito", "nós"},
	"fr": {"le", "les", "et", "est", "un", "une", "des", "du", "pour", "dans", "pas", "qui", "sur", "avec", "nous", "vous", "ce", "cette", "mais", "comme", "c'est", "très", "au", "aux"},
	"de": {"der", "die", "das", "und", "ist", "nicht", "mit", "ein", "eine", "den", "dem", "für", "auf", "wir", "ich", "sie", "es", "zu", "von", "wie", "auch", "über", "was", "warum"},
}

var langIndex = func() map[string][]string {
	idx := map[string][]string{}
	for lang, ws := range langWords {
		for _, w := range ws {
			idx[w] = append(idx[w], lang)
		}
	}
	return idx
}()

// GuessLang reads the language of an episode from its texts (title, show,
// description): "en", "es", "pt", "fr", "de", or "" when too little of it is
// known to say. Good enough to ask YouTube for titles in that language.
func GuessLang(texts ...string) string {
	score := map[string]float64{}
	n := 0
	for _, t := range texts {
		for _, w := range strings.FieldsFunc(strings.ToLower(t), func(r rune) bool {
			return !unicode.IsLetter(r) && r != '\''
		}) {
			if n >= 400 {
				break
			}
			n++
			langs := langIndex[w]
			for _, l := range langs {
				score[l] += 1 / float64(len(langs))
			}
			// Letters only one of them writes.
			switch {
			case strings.ContainsAny(w, "ñ¿¡"):
				score["es"] += 2
			case strings.ContainsAny(w, "ãõ"):
				score["pt"] += 2
			case strings.ContainsAny(w, "ß"):
				score["de"] += 2
			case strings.ContainsAny(w, "èêëœ"):
				score["fr"] += 1
			}
		}
	}
	best, top, second := "", 0.0, 0.0
	for l, s := range score {
		switch {
		case s > top || (s == top && l < best):
			best, top, second = l, s, top
		case s > second:
			second = s
		}
	}
	if top < 2 || top < second*1.5 {
		return ""
	}
	return best
}

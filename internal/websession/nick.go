package websession

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxNickLen is the maximum length of a guest nickname, in runes.
const MaxNickLen = 24

// NormalizeNick validates a guest-supplied nickname and returns its canonical
// form: surrounding whitespace trimmed and inner runs of whitespace collapsed
// to one space. It rejects invalid UTF-8, empty names, names longer than
// MaxNickLen runes and names containing non-printable runes (control and
// format characters, including bidirectional overrides and zero-width
// characters). The result is plain text: callers must still escape it for
// HTML like any other user input.
func NormalizeNick(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", ErrInvalidNick
	}
	nick := strings.Join(strings.Fields(raw), " ")
	if nick == "" || utf8.RuneCountInString(nick) > MaxNickLen {
		return "", ErrInvalidNick
	}
	for _, r := range nick {
		if !unicode.IsPrint(r) {
			return "", ErrInvalidNick
		}
	}
	return nick, nil
}

// dedupeNick returns nick, or "nick (2)", "nick (3)"... when taken reports
// the plain name as already in use. Comparison is the caller's business
// (taken is expected to be case-insensitive). The base is shortened when
// needed so the result never exceeds MaxNickLen runes.
func dedupeNick(nick string, taken func(string) bool) string {
	if !taken(nick) {
		return nick
	}
	base := []rune(nick)
	for n := 2; ; n++ {
		suffix := fmt.Sprintf(" (%d)", n)
		b := base
		if over := len(b) + len(suffix) - MaxNickLen; over > 0 {
			b = b[:len(b)-over]
		}
		candidate := strings.TrimSpace(string(b)) + suffix
		if !taken(candidate) {
			return candidate
		}
	}
}

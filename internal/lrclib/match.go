package lrclib

import (
	"math"
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

// DurationTolerance is how far (in seconds) a candidate's length may be from
// the track's. A candidate outside it is never used: a different length is a
// different recording (live, radio edit, extended mix), whose timings would
// be wrong.
const DurationTolerance = 2.0

// record is one LRCLIB answer (GET /api/get, or an item of /api/search).
type record struct {
	ID           int64   `json:"id"`
	TrackName    string  `json:"trackName"`
	ArtistName   string  `json:"artistName"`
	AlbumName    string  `json:"albumName"`
	Duration     float64 `json:"duration"`
	Instrumental bool    `json:"instrumental"`
	PlainLyrics  string  `json:"plainLyrics"`
	SyncedLyrics string  `json:"syncedLyrics"`
}

func (r record) hasSynced() bool { return strings.TrimSpace(r.SyncedLyrics) != "" }
func (r record) hasPlain() bool  { return strings.TrimSpace(r.PlainLyrics) != "" }

var (
	// bracketed also takes "(with X)": "with" is only a credit inside brackets.
	bracketed = regexp.MustCompile(`\([^)]*\)|\[[^\]]*\]`)
	// featTail cuts a bare credit tail. Not "with": "Stay With Me" is a title.
	featTail   = regexp.MustCompile(`(?i)\s(feat\.?|ft\.?|featuring)\s.*$`)
	dashTail   = regexp.MustCompile(`\s[-–—]\s.*$`)
	stripMarks = transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)
)

// fold lowercases s, drops accents and punctuation, and collapses spaces:
// "Beyoncé & JAY-Z" -> "beyonce and jay z".
func fold(s string) string {
	if t, _, err := transform.String(stripMarks, s); err == nil {
		s = t
	}
	s = strings.ReplaceAll(strings.ToLower(s), "&", " and ")
	var b strings.Builder
	space := true
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			space = false
		} else if !space {
			b.WriteByte(' ')
			space = true
		}
	}
	return strings.TrimSpace(b.String())
}

// foldTitle is fold without the decorations a title gathers between
// releases: "(Remastered 2011)", "[Live]", "- Radio Edit", "feat. X".
func foldTitle(title string) string {
	s := bracketed.ReplaceAllString(title, " ")
	s = dashTail.ReplaceAllString(s, "")
	s = featTail.ReplaceAllString(s, "")
	if f := fold(s); f != "" {
		return f
	}
	return fold(title) // a title that is only decoration keeps it
}

// titleMatches reports whether two titles name the same song.
func titleMatches(a, b string) bool {
	fa, fb := fold(a), fold(b)
	if fa != "" && fa == fb {
		return true
	}
	ta, tb := foldTitle(a), foldTitle(b)
	return ta != "" && ta == tb
}

// artistMatches reports whether the candidate's artist credit names one of
// the track's artists as a whole word sequence ("Queen" in "Queen & David
// Bowie", or the other way round).
func artistMatches(candidate string, artists []string) bool {
	c := " " + fold(candidate) + " "
	if strings.TrimSpace(c) == "" {
		return false
	}
	for _, a := range artists {
		fa := fold(a)
		if fa == "" {
			continue
		}
		if strings.Contains(c, " "+fa+" ") || strings.Contains(" "+fa+" ", c) {
			return true
		}
	}
	return false
}

// durationMatches reports whether a candidate's length is within tolerance.
func durationMatches(candidate float64, track int) bool {
	return track > 0 && candidate > 0 && math.Abs(candidate-float64(track)) <= DurationTolerance
}

// accepts reports whether r is the same recording as t.
func accepts(r record, t Track) bool {
	return durationMatches(r.Duration, t.DurationSec) && titleMatches(r.TrackName, t.Title) && artistMatches(r.ArtistName, t.Artists)
}

// pick chooses the best candidate for t: only accepted ones count; synced
// lyrics beat plain ones, then the exact title beats a loose one, then the
// closest length wins. ok is false when no candidate is the track. An
// accepted instrumental candidate with no better one makes instrumental true:
// the track has no words to show.
func pick(cands []record, t Track) (best record, ok, instrumental bool) {
	rank := func(r record) (int, int, float64) {
		kind := 0
		switch {
		case r.Instrumental:
			kind = 0
		case r.hasSynced():
			kind = 2
		case r.hasPlain():
			kind = 1
		}
		exact := 0
		if fold(r.TrackName) == fold(t.Title) {
			exact = 1
		}
		return kind, exact, math.Abs(r.Duration - float64(t.DurationSec))
	}
	found := false
	for _, r := range cands {
		if !accepts(r, t) {
			continue
		}
		if !r.Instrumental && !r.hasSynced() && !r.hasPlain() {
			continue // an empty entry says nothing
		}
		if !found {
			best, found = r, true
			continue
		}
		k1, e1, d1 := rank(r)
		k0, e0, d0 := rank(best)
		if k1 > k0 || (k1 == k0 && (e1 > e0 || (e1 == e0 && d1 < d0))) {
			best = r
		}
	}
	if !found {
		return record{}, false, false
	}
	if best.Instrumental {
		return best, false, true
	}
	return best, true, false
}

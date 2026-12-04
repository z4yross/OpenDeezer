// Package ytvideo finds the YouTube video of a podcast episode, so the web UI
// can play the episode as an embedded YouTube player instead of Deezer's
// audio. Nothing is downloaded from YouTube: the engine only searches and
// remembers which video belongs to which episode. It searches without a key
// by default (Web: YouTube's own web search, anonymously), or with the
// owner's YouTube Data API v3 key when one is set (API). The key never leaves
// the engine.
package ytvideo

import (
	"math"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

// Thresholds of Score.
const (
	// MinConfidence: below it a candidate is not a match at all.
	MinConfidence = 0.5
	// Confident: at or above it the UI plays the video by default; between
	// MinConfidence and Confident it offers it.
	Confident = 0.75
)

// Episode is what is known of the episode being matched.
type Episode struct {
	Title string
	Show  string
	// DurationSec is 0 when unknown.
	DurationSec int
	// Lang is the episode's language as GuessLang reads it ("" unknown):
	// the keyless search asks YouTube for titles in it.
	Lang string
}

// Candidate is one video of a search answer.
type Candidate struct {
	VideoID     string
	Title       string
	Channel     string
	DurationSec int // 0 when unknown
	Embeddable  bool
	Live        bool // live or upcoming: never a recording of the episode
}

// Score is how sure the matcher is that c is the video of ep, 0..1.
//
//   - 0.6 for the words of the episode title found in the video title;
//   - 0.25 for the words of the show name found in the channel or the title;
//   - 0.15 when both lengths are known and within two minutes, -0.3 when they
//     differ by more than ten (a clip, a trailer, another episode);
//   - -0.2 when the episode title carries a number (an episode number) the
//     video title does not.
//
// A video that cannot be embedded or is live scores 0.
func Score(ep Episode, c Candidate) float64 {
	if !c.Embeddable || c.Live || !ValidID(c.VideoID) {
		return 0
	}
	epWords := words(ep.Title)
	if len(epWords) == 0 {
		return 0
	}
	vidWords := words(c.Title)
	score := 0.6 * containment(epWords, vidWords)

	if show := words(ep.Show); len(show) > 0 {
		in := containment(show, append(words(c.Channel), vidWords...))
		score += 0.25 * in
	} else {
		score += 0.1 // nothing to check the show against: neither a hint nor a penalty
	}

	if ep.DurationSec > 0 && c.DurationSec > 0 {
		diff := math.Abs(float64(ep.DurationSec - c.DurationSec))
		switch {
		case diff <= 120:
			score += 0.15
		case diff > 600:
			score -= 0.3
		}
	}

	if nums := numbers(epWords); len(nums) > 0 {
		have := set(vidWords)
		found := false
		for _, n := range nums {
			if have[n] {
				found = true
				break
			}
		}
		if !found {
			score -= 0.2
		}
	}
	return math.Max(0, math.Min(1, score))
}

// Best returns the highest scoring candidate and its score. ok is false when
// none reaches MinConfidence.
func Best(ep Episode, cs []Candidate) (best Candidate, score float64, ok bool) {
	for _, c := range cs {
		if s := Score(ep, c); s > score {
			best, score = c, s
		}
	}
	return best, score, score >= MinConfidence
}

// Query is the search text for an episode: the show and the title.
func Query(ep Episode) string {
	q := strings.TrimSpace(ep.Title)
	show := strings.TrimSpace(ep.Show)
	if show != "" && !strings.Contains(strings.ToLower(q), strings.ToLower(show)) {
		q = show + " " + q
	}
	if len(q) > 200 {
		q = q[:200]
	}
	return q
}

// stopwords are left out of the comparison: they match anything.
var stopwords = map[string]bool{
	"the": true, "a": true, "an": true, "and": true, "of": true, "to": true, "in": true, "on": true, "with": true, "for": true,
	"el": true, "la": true, "los": true, "las": true, "de": true, "del": true, "y": true, "en": true, "con": true, "un": true, "una": true, "por": true, "que": true,
	"le": true, "les": true, "des": true, "et": true, "du": true, "au": true,
	"ep": true, "episode": true, "episodio": true, "épisode": true, "podcast": true, "feat": true, "ft": true,
}

var fold = strings.NewReplacer(
	"á", "a", "à", "a", "â", "a", "ä", "a", "ã", "a", "å", "a",
	"é", "e", "è", "e", "ê", "e", "ë", "e",
	"í", "i", "ì", "i", "î", "i", "ï", "i",
	"ó", "o", "ò", "o", "ô", "o", "ö", "o", "õ", "o",
	"ú", "u", "ù", "u", "û", "u", "ü", "u",
	"ñ", "n", "ç", "c", "ß", "ss",
)

// words splits s into lower case, accent-folded words, without stopwords.
func words(s string) []string {
	s = fold.Replace(strings.ToLower(s))
	parts := strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	out := parts[:0]
	for _, p := range parts {
		if stopwords[p] {
			continue
		}
		// Leading zeros of an episode number: "#007" is "7".
		if isNumber(p) {
			p = strings.TrimLeft(p, "0")
			if p == "" {
				p = "0"
			}
		}
		out = append(out, p)
	}
	return out
}

func isNumber(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

func numbers(ws []string) []string {
	var out []string
	for _, w := range ws {
		// Years and the like are not episode numbers worth insisting on.
		if isNumber(w) && len(w) <= 4 {
			out = append(out, w)
		}
	}
	return out
}

func set(ws []string) map[string]bool {
	m := make(map[string]bool, len(ws))
	for _, w := range ws {
		m[w] = true
	}
	return m
}

// containment is the share of the distinct words of want found in have.
func containment(want, have []string) float64 {
	w := set(want)
	if len(w) == 0 {
		return 0
	}
	h := set(have)
	n := 0
	for k := range w {
		if h[k] {
			n++
		}
	}
	return float64(n) / float64(len(w))
}

var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)

// ValidID reports whether id has the shape of a YouTube video id.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// ParseLink returns the video id of a YouTube link the owner pasted
// (youtube.com/watch?v=, youtu.be/, /embed/, /shorts/, /live/, music.youtube.com,
// youtube-nocookie.com), or a bare video id. ok is false for anything else.
func ParseLink(raw string) (id string, ok bool) {
	raw = strings.TrimSpace(raw)
	if ValidID(raw) {
		return raw, true
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
		return "", false
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	host = strings.TrimPrefix(host, "m.")
	path := strings.Trim(u.Path, "/")
	switch host {
	case "youtu.be":
		id = strings.SplitN(path, "/", 2)[0]
	case "youtube.com", "music.youtube.com", "youtube-nocookie.com":
		parts := strings.Split(path, "/")
		switch {
		case parts[0] == "watch":
			id = u.Query().Get("v")
		case len(parts) >= 2 && (parts[0] == "embed" || parts[0] == "shorts" || parts[0] == "live" || parts[0] == "v"):
			id = parts[1]
		}
	}
	if !ValidID(id) {
		return "", false
	}
	return id, true
}

// ParseISODuration reads the PT#H#M#S durations of the Data API. 0 when it
// cannot.
func ParseISODuration(s string) int {
	if !strings.HasPrefix(s, "PT") && !strings.HasPrefix(s, "P") {
		return 0
	}
	total, n := 0, 0
	inTime := false
	for _, r := range s[1:] {
		switch {
		case r >= '0' && r <= '9':
			n = n*10 + int(r-'0')
		case r == 'T':
			inTime = true
		case r == 'D' && !inTime:
			total += n * 86400
			n = 0
		case r == 'H' && inTime:
			total += n * 3600
			n = 0
		case r == 'M' && inTime:
			total += n * 60
			n = 0
		case r == 'S' && inTime:
			total += n
			n = 0
		default:
			return 0
		}
	}
	return total
}

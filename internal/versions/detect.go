// Package versions is OpenDeezer's own "versions" preference: for one song,
// which recording Flow and the mixes should send. Deezer often recommends a
// cover, a live take or a remaster of a song the listener knows in another
// version; an entry here says "prefer this recording" (the others are
// replaced by it) or "no covers of this song" (recordings by other artists
// are dropped). Like the "not for me" list it is local to this app and never
// written to the Deezer account.
//
// Deezer has no link between the versions of a song. What there is:
//   - the title, which says little on its own ("Intro", "Hurt", "Hallelujah"
//     are each the title of many different songs), and never triggers
//     anything alone;
//   - the main artist, and the version label (gw VERSION, REST
//     title_version, or a bracketed / dashed suffix of the title: "(Live)",
//     "- Remastered 2011");
//   - the songwriters (gw SNG_CONTRIBUTORS composer / author), when Deezer
//     files them. Two recordings of the same title by different artists
//     that share a songwriter are the same song.
//
// So detection has two tiers (Relate):
//   - cover (high confidence): same normalised title, different main
//     artist, at least one songwriter in common;
//   - version (medium confidence): same normalised title, same main artist,
//     different version label.
//
// Without songwriter data only the second tier works: covers are not
// recognised, but an entry the listener made by hand still links the
// artists it names (see Entry).
//
// The package holds the matching (this file), the list (Store, one JSON file
// per Deezer user) and the decision per track (Rules). Where it applies is the
// engine's business (corelib/webapp_versions.go).
package versions

import (
	"strings"
	"unicode"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

// fold maps the accented Latin letters common in titles and names to their
// base letter, so "Café" and "Cafe" compare equal.
var fold = map[rune]string{
	'à': "a", 'á': "a", 'â': "a", 'ã': "a", 'ä': "a", 'å': "a", 'æ': "ae",
	'ç': "c", 'è': "e", 'é': "e", 'ê': "e", 'ë': "e",
	'ì': "i", 'í': "i", 'î': "i", 'ï': "i", 'ñ': "n",
	'ò': "o", 'ó': "o", 'ô': "o", 'õ': "o", 'ö': "o", 'ø': "o", 'œ': "oe",
	'ù': "u", 'ú': "u", 'û': "u", 'ü': "u", 'ý': "y", 'ÿ': "y", 'ß': "ss",
}

// simplify lowercases s, folds accents, drops apostrophes, turns "&" into
// "and" and every other character that is not a letter or a digit into a
// space, and collapses the spaces.
func simplify(s string) string {
	var b strings.Builder
	space := true
	for _, r := range strings.ToLower(s) {
		switch {
		case r == '\'' || r == '’' || r == '`' || r == '´':
			continue
		case r == '&':
			if !space {
				b.WriteByte(' ')
			}
			b.WriteString("and ")
			space = true
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if f, ok := fold[r]; ok {
				b.WriteString(f)
			} else {
				b.WriteRune(r)
			}
			space = false
		default:
			if !space {
				b.WriteByte(' ')
				space = true
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// versionWords mark a dashed suffix as a version label ("Hurt - Live at
// Glastonbury", "Help! - Remastered 2009"). A dash followed by anything else
// is part of the title ("Part I - The Beginning").
var versionWords = []string{
	"remaster", "live", "remix", "mix", "edit", "version", "mono", "stereo",
	"acoustic", "demo", "instrumental", "radio", "extended", "single",
	"deluxe", "bonus", "unplugged", "session", "karaoke",
	"re recorded", "rerecorded", "recorded", "anniversary", "orchestral",
	"piano", "a cappella", "acapella", "original", "feat", "ft", "from",
	"soundtrack", "cover", "rework", "dub", "vip", "sped up", "slowed",
}

func hasVersionWord(s string) bool {
	s = " " + simplify(s) + " "
	for _, w := range versionWords {
		if strings.Contains(s, " "+w) {
			return true
		}
	}
	return false
}

// split cuts a title into its base and its version label: bracketed parts
// ("(Live)", "[Remastered]") and a dashed suffix that reads as a version
// ("- Remastered 2011") go to the label; a trailing "feat. X" is dropped.
// Case is kept. A title that is nothing but brackets keeps their content.
func split(title string) (base, label string) {
	var b strings.Builder
	var labels []string
	depth := 0
	var cur strings.Builder
	for _, r := range title {
		switch r {
		case '(', '[', '{':
			if depth == 0 {
				cur.Reset()
			} else {
				cur.WriteRune(r)
			}
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
				if depth == 0 {
					labels = append(labels, strings.TrimSpace(cur.String()))
					b.WriteByte(' ')
				} else {
					cur.WriteRune(r)
				}
			}
		default:
			if depth > 0 {
				cur.WriteRune(r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	base = strings.Join(strings.Fields(b.String()), " ")
	for _, sep := range []string{" - ", " – ", " — "} {
		if i := strings.LastIndex(base, sep); i > 0 && hasVersionWord(base[i+len(sep):]) {
			labels = append(labels, strings.TrimSpace(base[i+len(sep):]))
			base = strings.TrimSpace(base[:i])
		}
	}
	for _, feat := range []string{" feat. ", " feat ", " ft. ", " featuring "} {
		if i := strings.Index(strings.ToLower(base), feat); i > 0 {
			base = strings.TrimSpace(base[:i])
		}
	}
	// "feat." in brackets is a credit, not a version.
	kept := labels[:0]
	for _, l := range labels {
		if s := simplify(l); s != "" && !strings.HasPrefix(s, "feat") && !strings.HasPrefix(s, "ft ") && !strings.HasPrefix(s, "with ") {
			kept = append(kept, l)
		}
	}
	if simplify(base) == "" && len(kept) > 0 {
		// "(I Can't Get No)" alone: the brackets are the title.
		return strings.Join(kept, " "), ""
	}
	return base, strings.Join(kept, " ")
}

// BaseTitle is the title without its version label, case kept: "Hallelujah
// (Live)" and "Hallelujah - Remastered" give "Hallelujah".
func BaseTitle(title string) string {
	base, _ := split(title)
	if base == "" {
		return strings.TrimSpace(title)
	}
	return base
}

// SongKey is the normalised title two recordings of one song share:
// lowercase, accents folded, punctuation gone, version labels and featured
// artists dropped. "" when nothing is left.
func SongKey(title string) string {
	base, _ := split(title)
	return simplify(base)
}

// Label is the version label of a track, normalised: Deezer's own (gw
// VERSION, REST title_version) when it names one, else what the title's
// brackets and dashed suffix say. "" for the plain recording.
func Label(t deezer.Track) string {
	if l := simplify(t.Version); l != "" {
		return l
	}
	_, l := split(t.Name)
	return simplify(l)
}

// generic titles name many unrelated pieces; they never link two tracks.
var generic = map[string]bool{
	"intro": true, "outro": true, "interlude": true, "untitled": true,
	"skit": true, "prelude": true, "reprise": true, "theme": true,
	"instrumental": true, "bonus track": true, "hidden track": true,
	"main theme": true, "overture": true, "finale": true, "coda": true,
	"opening": true, "ending": true, "epilogue": true, "prologue": true,
	"track": true, "song": true, "untitled track": true, "silence": true,
}

// Generic reports that a song key is too common to say which song it is:
// a generic word ("Intro", "Interlude 2"), or under three characters.
func Generic(key string) bool {
	return len([]rune(key)) < 3 || generic[key] || generic[strings.TrimRight(key, " 0123456789")]
}

// placeholder songwriter names that say nothing about the song.
var placeholder = map[string]bool{
	"traditional": true, "trad": true, "unknown": true, "anonymous": true,
	"anon": true, "public domain": true, "dp": true, "pd": true, "various": true,
	"various artists": true, "n a": true, "na": true, "none": true, "x": true,
}

// Names normalises a list of person names for comparison: simplified, each
// once, placeholders ("Traditional", "Unknown") dropped.
func Names(names []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, n := range names {
		k := simplify(n)
		if len([]rune(k)) < 2 || placeholder[k] || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	return out
}

// shares reports a name common to two normalised lists.
func shares(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}

// mainArtist is the track's first credited artist.
func mainArtist(t deezer.Track) deezer.Artist {
	if len(t.Artists) > 0 {
		return t.Artists[0]
	}
	if len(t.Credits) > 0 {
		return t.Credits[0]
	}
	return deezer.Artist{}
}

// sameArtist compares main artists by id, or by name when an id is missing.
func sameArtist(a, b deezer.Track) bool {
	x, y := mainArtist(a), mainArtist(b)
	if x.ID != "" && x.ID != "0" && y.ID != "" && y.ID != "0" {
		return x.ID == y.ID
	}
	return x.Name != "" && simplify(x.Name) == simplify(y.Name)
}

// WritesOwn reports that one of the track's credited artists is also one of
// its songwriters: the songwriter's own recording.
func WritesOwn(t deezer.Track) bool {
	writers := Names(t.Composers)
	if len(writers) == 0 {
		return false
	}
	for _, a := range t.CreditedArtists() {
		if shares(Names([]string{a.Name}), writers) {
			return true
		}
	}
	return shares(Names([]string{mainArtist(t).Name}), writers)
}

// Relation is how two tracks relate as recordings of a song.
type Relation string

const (
	// None: nothing says they are the same song.
	None Relation = ""
	// Same: the same track.
	Same Relation = "same"
	// Version: the same artist's other recording of the song (medium
	// confidence: same title, same artist, different version label).
	Version Relation = "version"
	// Cover: another artist's recording of the song (high confidence:
	// same title, a songwriter in common).
	Cover Relation = "cover"
)

// Relate says how b relates to a. The title alone never links them; a
// generic title never does either.
func Relate(a, b deezer.Track) Relation {
	if a.ID != "" && a.ID == b.ID {
		return Same
	}
	key := SongKey(a.Name)
	if key == "" || Generic(key) || key != SongKey(b.Name) {
		return None
	}
	if sameArtist(a, b) {
		if Label(a) != Label(b) {
			return Version
		}
		return None
	}
	if shares(Names(a.Composers), Names(b.Composers)) {
		return Cover
	}
	return None
}

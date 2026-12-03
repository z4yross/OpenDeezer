package albumfacts

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ---- Wikipedia ----

// wikiFact tries the titles an album's article usually has, most precise
// first, and takes a sentence of the first page that reads as that album.
func (c *Client) wikiFact(ctx context.Context, album, artist string) (fact, pageURL string) {
	pctx, cancel := context.WithTimeout(ctx, phaseTimeout)
	defer cancel()
	name := baseTitle(album)
	for _, title := range []string{
		fmt.Sprintf("%s (%s album)", name, artist),
		name + " (album)",
		name,
	} {
		if pctx.Err() != nil {
			return "", ""
		}
		if f, u, ok := c.wikiPage(pctx, title, artist); ok {
			return f, u
		}
	}
	return "", ""
}

func (c *Client) wikiPage(ctx context.Context, title, artist string) (fact, pageURL string, ok bool) {
	b, status, err := c.get(ctx, c.wikiURL+"/"+wikiPath(title))
	if err != nil || status != http.StatusOK {
		return "", "", false
	}
	var p struct {
		Type        string `json:"type"`
		Description string `json:"description"`
		Extract     string `json:"extract"`
		ContentURLs struct {
			Desktop struct {
				Page string `json:"page"`
			} `json:"desktop"`
		} `json:"content_urls"`
	}
	if json.Unmarshal(b, &p) != nil || p.Type == "disambiguation" || p.Extract == "" {
		return "", "", false
	}
	if !aboutAlbum(p.Description+" "+p.Extract, artist) {
		return "", "", false
	}
	fact = funFact(p.Extract)
	if fact == "" {
		return "", "", false
	}
	page := p.ContentURLs.Desktop.Page
	if !strings.HasPrefix(page, "https://") {
		page = ""
	}
	return fact, page, true
}

// aboutAlbum: the page calls itself an album and names the artist.
func aboutAlbum(text, artist string) bool {
	t := fold(text)
	return strings.Contains(t, "album") && strings.Contains(t, fold(artist))
}

// fold lower-cases, drops common accents and collapses spaces, enough for
// "Beyoncé" to match "Beyonce".
func fold(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch r {
		case 'á', 'à', 'â', 'ä', 'ã', 'å':
			r = 'a'
		case 'é', 'è', 'ê', 'ë':
			r = 'e'
		case 'í', 'ì', 'î', 'ï':
			r = 'i'
		case 'ó', 'ò', 'ô', 'ö', 'õ', 'ø':
			r = 'o'
		case 'ú', 'ù', 'û', 'ü':
			r = 'u'
		case 'ñ':
			r = 'n'
		case 'ç':
			r = 'c'
		case '’', '‘':
			r = '\''
		}
		b.WriteRune(r)
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func wikiPath(title string) string {
	return url.PathEscape(strings.ReplaceAll(title, " ", "_"))
}

// editionSuffix matches the edition notes Deezer appends to album titles.
var editionSuffix = regexp.MustCompile(`(?i)\s*(?:[\(\[][^\)\]]*(?:edition|remaster|deluxe|expanded|anniversary|version|bonus|reissue|explicit)[^\)\]]*[\)\]]|\s-\s[^-]*(?:edition|remaster|deluxe|expanded|anniversary|version|reissue)[^-]*)\s*$`)

// baseTitle drops trailing edition notes: "Rumours (Super Deluxe)" -> "Rumours".
func baseTitle(t string) string {
	for {
		s := editionSuffix.ReplaceAllString(t, "")
		if s == t || strings.TrimSpace(s) == "" {
			return strings.TrimSpace(t)
		}
		t = s
	}
}

// remarkable matches what makes a sentence worth telling: records, charts,
// sales, firsts, awards, controversy, how it was made.
var remarkable = regexp.MustCompile(`(?i)\b(best[- ]selling|most|largest|biggest|first|only|record(?:ed|ing)?|charts?|charted|number one|debuted|peaked|platinum|gold|diamond|certified|million|sold|awards?|grammy|nominated|ranked|greatest|banned|controvers\w*|censor\w*|influential|acclaim\w*|cult|landmark)\b`)

// funFact picks one sentence of an article's opening: the first remarkable
// one after the opening sentence (which only says what the album is), else
// the second sentence, else the first. Sentences longer than maxFact are not
// taken, except the first as the last resort, cut at a word.
func funFact(extract string) string {
	all := sentences(extract)
	if len(all) == 0 {
		return ""
	}
	fits := func(s string) bool { n := utf8.RuneCountInString(s); return n >= 20 && n <= maxFact }
	for _, s := range all[1:] {
		if fits(s) && remarkable.MatchString(s) {
			return s
		}
	}
	if len(all) > 1 && fits(all[1]) {
		return all[1]
	}
	return clip(all[0])
}

// sentences splits text after ".", "!" or "?" followed by a space and a
// capital or a digit, so "3.5", "U.S. dollars" and "Mr. Smith" stay whole.
func sentences(text string) []string {
	text = strings.Join(strings.Fields(text), " ")
	var out []string
	start := 0
	for i, r := range text {
		if r != '.' && r != '!' && r != '?' {
			continue
		}
		next := i + utf8.RuneLen(r)
		if next >= len(text) || text[next] != ' ' {
			continue
		}
		after, _ := utf8.DecodeRuneInString(text[next+1:])
		if !unicode.IsUpper(after) && !unicode.IsDigit(after) && after != '"' && after != '“' {
			continue
		}
		if r == '.' && abbreviation(text[start:next]) {
			continue
		}
		if s := strings.TrimSpace(text[start:next]); s != "" {
			out = append(out, s)
		}
		start = next
	}
	if s := strings.TrimSpace(text[start:]); s != "" {
		out = append(out, s)
	}
	return out
}

// abbreviation: the text so far ends with a title ("Mr.", "St.") or an
// initialism ("U.S.", "R.E.M.") rather than a word that ends a sentence.
func abbreviation(s string) bool {
	last := s
	if i := strings.LastIndexByte(s, ' '); i >= 0 {
		last = s[i+1:]
	}
	switch strings.TrimRight(last, ".") {
	case "Mr", "Mrs", "Ms", "Dr", "St", "Jr", "Sr", "Vol", "No", "vs":
		return true
	}
	return strings.Count(last, ".") > 1
}

// clip cuts text to maxFact characters at a word.
func clip(text string) string {
	if utf8.RuneCountInString(text) <= maxFact {
		return text
	}
	cut := string([]rune(text)[:maxFact])
	if i := strings.LastIndexByte(cut, ' '); i > 0 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,;:") + "…"
}

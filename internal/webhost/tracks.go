package webhost

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Track is the display metadata of a track, as the engine resolves it for
// GET /api/track/{id}.
type Track struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Artist      string `json:"artist,omitempty"`
	Album       string `json:"album,omitempty"`
	CoverURL    string `json:"coverUrl,omitempty"`
	DurationSec int    `json:"durationSec,omitempty"`
}

// Bounds on the track metadata the server keeps and sends.
const (
	maxTitleLen   = 200
	maxArtistLen  = 200
	maxAlbumLen   = 200
	maxCoverLen   = 512
	maxTrackCache = 2000
)

// clip makes s safe to store and show: valid UTF-8, no control or format
// characters, whitespace collapsed, at most max runes.
func clip(s string, max int) string {
	s = strings.ToValidUTF8(s, "")
	var b strings.Builder
	n, space := 0, false
	for _, r := range s {
		if unicode.IsSpace(r) {
			space = b.Len() > 0
			continue
		}
		if !unicode.IsPrint(r) {
			continue
		}
		if space {
			if n+1 >= max {
				break
			}
			b.WriteByte(' ')
			n++
			space = false
		}
		if n >= max {
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// clipTrack bounds every field of t. A cover URL that is not plain https (or
// is too long to be one of Deezer's) is dropped rather than cut.
func clipTrack(t Track) Track {
	t.Title = clip(t.Title, maxTitleLen)
	t.Artist = clip(t.Artist, maxArtistLen)
	t.Album = clip(t.Album, maxAlbumLen)
	if len(t.CoverURL) > maxCoverLen || !strings.HasPrefix(t.CoverURL, "https://") ||
		!utf8.ValidString(t.CoverURL) || strings.ContainsAny(t.CoverURL, " \t\r\n\"<>\\") {
		t.CoverURL = ""
	}
	if t.DurationSec < 0 || t.DurationSec > 24*3600 {
		t.DurationSec = 0
	}
	return t
}

// trackCache remembers the tracks the server itself returned from a search,
// so a proposal only has to name an id. Bounded, oldest out first.
type trackCache struct {
	byID  map[string]Track
	order []string
}

func (s *Server) cacheTracks(ts ...Track) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := &s.tracks
	if c.byID == nil {
		c.byID = map[string]Track{}
	}
	for _, t := range ts {
		if _, ok := c.byID[t.ID]; !ok {
			c.order = append(c.order, t.ID)
		}
		c.byID[t.ID] = t
	}
	for len(c.order) > maxTrackCache {
		delete(c.byID, c.order[0])
		c.order = c.order[1:]
	}
}

func (s *Server) cachedTrack(id string) (Track, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tracks.byID[id]
	return t, ok
}

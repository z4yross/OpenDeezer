package webhost

import (
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/party"
)

// Bounds on the track metadata kept in a party and sent to guests.
const (
	maxTitleLen   = 200
	maxArtistLen  = 200
	maxAlbumLen   = 200
	maxCoverLen   = 512
	maxTrackCache = 2000
	maxSearchHits = 50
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
func clipTrack(t party.Track) party.Track {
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

// validTrackID accepts catalogue track ids only: a positive decimal number.
// Negative ids are the host's own uploads, which guests have no business
// naming, and nothing else is a track id.
func validTrackID(id string) bool {
	if id == "" || len(id) > 20 || id[0] == '0' {
		return false
	}
	for _, c := range id {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// searchTracks reduces an engine search result (the wire shape of
// GET /api/search) to what a guest needs to pick a track: no albums, artists
// or playlists, and none of the engine's other track fields.
func searchTracks(res any) []party.Track {
	out := []party.Track{}
	b, err := json.Marshal(res)
	if err != nil {
		return out
	}
	var wire struct {
		Tracks []struct {
			ID         string `json:"id"`
			Name       string `json:"name"`
			DurationMS int64  `json:"durationMs"`
			ArtistLine string `json:"artistLine"`
			AlbumName  string `json:"albumName"`
			ArtworkURL string `json:"artworkUrl"`
		} `json:"tracks"`
	}
	if json.Unmarshal(b, &wire) != nil {
		return out
	}
	for _, t := range wire.Tracks {
		if !validTrackID(t.ID) {
			continue
		}
		out = append(out, clipTrack(party.Track{
			ID: t.ID, Title: t.Name, Artist: t.ArtistLine, Album: t.AlbumName,
			CoverURL: t.ArtworkURL, DurationSec: int(t.DurationMS / 1000),
		}))
		if len(out) == maxSearchHits {
			break
		}
	}
	return out
}

// trackCache remembers the tracks the server itself returned from a search,
// so a proposal only has to name an id. Bounded, oldest out first.
type trackCache struct {
	byID  map[string]party.Track
	order []string
}

func (s *Server) cacheTracks(ts ...party.Track) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := &s.tracks
	if c.byID == nil {
		c.byID = map[string]party.Track{}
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

func (s *Server) cachedTrack(id string) (party.Track, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tracks.byID[id]
	return t, ok
}

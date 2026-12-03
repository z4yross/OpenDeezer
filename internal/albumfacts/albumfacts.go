// Package albumfacts tells what is known about the album of a track: release
// date, record label, track count, genres, from Deezer's public API, and a
// "did you know" sentence from Wikipedia when it has a page that is clearly
// about that album.
//
// Both sources are public and need no account: nothing of the user's session
// (ARL, cookies, tokens) is ever sent. Lookups are short (a few seconds at
// most) and fail silent: a source that does not answer only leaves its facts
// out. Answers are kept in memory, a small bounded cache per album and per
// track, so a poster that redraws does not call the network again.
package albumfacts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Facts is the body of GET /api/tracks/{id}/album-facts. Every field is
// optional: an unknown fact is left out.
type Facts struct {
	// AlbumID is Deezer's album id ("" when the album could not be read).
	AlbumID string `json:"albumId,omitempty"`
	Title   string `json:"title,omitempty"`
	Artist  string `json:"artist,omitempty"`
	// RecordType is Deezer's record_type: "album", "ep", "single", "compile".
	RecordType string `json:"recordType,omitempty"`
	// ReleaseDate is YYYY-MM-DD as Deezer gives it.
	ReleaseDate string `json:"releaseDate,omitempty"`
	Label       string `json:"label,omitempty"`
	Tracks      int    `json:"tracks,omitempty"`
	// DurationSec is the album's length.
	DurationSec int      `json:"durationSec,omitempty"`
	Fans        int      `json:"fans,omitempty"`
	Genres      []string `json:"genres"`
	// FunFact is one sentence of the opening of the album's Wikipedia
	// article, the most remarkable one (records, charts, firsts...);
	// FunFactURL is that article, for attribution.
	FunFact    string `json:"funFact,omitempty"`
	FunFactURL string `json:"funFactUrl,omitempty"`
	// FunFacts is FunFact followed by up to two more sentences of the same
	// opening, remarkable ones first, for a poster with room to tell more.
	FunFacts []string `json:"funFacts,omitempty"`
}

// UserAgent is sent to both sources (Wikimedia asks for an identifying one).
const UserAgent = "OpenDeezer/3 (https://github.com/z4yross/OpenDeezer)"

const (
	// requestTimeout bounds each HTTP request.
	requestTimeout = 4 * time.Second
	// phaseTimeout bounds each source (Deezer: track then album; Wikipedia:
	// up to three titles).
	phaseTimeout = 4 * time.Second
	// okTTL is how long an answer is kept; missTTL how long a failed one is,
	// so a source that is down is not asked on every redraw.
	okTTL   = 6 * time.Hour
	missTTL = time.Minute
	// keepAlbums and keepTracks bound the caches.
	keepAlbums = 64
	keepTracks = 256
	// maxBody bounds a response body read.
	maxBody = 1 << 20
	// maxFact bounds the fun fact, in characters.
	maxFact = 260
	// maxFacts bounds FunFacts.
	maxFacts = 3
)

// Client looks facts up. The zero value is not usable; call New.
type Client struct {
	http      *http.Client
	deezerURL string // https://api.deezer.com
	wikiURL   string // https://en.wikipedia.org/api/rest_v1/page/summary
	now       func() time.Time

	mu     sync.Mutex
	albums map[string]entry[Facts]  // album id -> facts
	tracks map[string]entry[string] // track id -> album id ("" = not found)
}

type entry[T any] struct {
	v   T
	at  time.Time
	ttl time.Duration
}

// New builds a Client on the public endpoints.
func New() *Client {
	return newClient(&http.Client{Timeout: requestTimeout}, "https://api.deezer.com", "https://en.wikipedia.org/api/rest_v1/page/summary")
}

func newClient(hc *http.Client, deezerURL, wikiURL string) *Client {
	return &Client{
		http: hc, deezerURL: strings.TrimRight(deezerURL, "/"), wikiURL: strings.TrimRight(wikiURL, "/"),
		now:    time.Now,
		albums: map[string]entry[Facts]{},
		tracks: map[string]entry[string]{},
	}
}

// ForTrack returns the facts of trackID's album. It never fails: what could
// not be read is left out (an empty Facts when nothing could).
func (c *Client) ForTrack(ctx context.Context, trackID string) Facts {
	albumID, ok := c.albumOf(ctx, trackID)
	if !ok || albumID == "" {
		return Facts{Genres: []string{}}
	}
	return c.ForAlbum(ctx, albumID)
}

// ForAlbum returns the facts of a Deezer album. It never fails.
func (c *Client) ForAlbum(ctx context.Context, albumID string) Facts {
	if f, ok := get(c, c.albums, albumID); ok {
		return f
	}
	f, err := c.deezerAlbum(ctx, albumID)
	if err != nil {
		f = Facts{Genres: []string{}}
		if ctx.Err() == nil { // the caller left: nothing learnt, keep nothing
			put(c, c.albums, albumID, f, missTTL, keepAlbums)
		}
		return f
	}
	if f.RecordType != "single" && f.Title != "" && f.Artist != "" {
		f.FunFacts, f.FunFactURL = c.wikiFact(ctx, f.Title, f.Artist)
		if len(f.FunFacts) > 0 {
			f.FunFact = f.FunFacts[0]
		}
	}
	if ctx.Err() != nil {
		return f
	}
	put(c, c.albums, albumID, f, okTTL, keepAlbums)
	return f
}

// albumOf maps a track to its album id, through GET /track/{id}.
func (c *Client) albumOf(ctx context.Context, trackID string) (string, bool) {
	if id, ok := get(c, c.tracks, trackID); ok {
		return id, true
	}
	var t struct {
		Album struct {
			ID json.Number `json:"id"`
		} `json:"album"`
	}
	pctx, cancel := context.WithTimeout(ctx, phaseTimeout)
	defer cancel()
	err := c.deezerGet(pctx, "/track/"+url.PathEscape(trackID), &t)
	id := t.Album.ID.String()
	if id == "0" {
		id = ""
	}
	switch {
	case err == nil:
		put(c, c.tracks, trackID, id, okTTL, keepTracks)
	case errors.Is(err, errNotFound):
		put(c, c.tracks, trackID, "", okTTL, keepTracks)
	case ctx.Err() == nil:
		put(c, c.tracks, trackID, "", missTTL, keepTracks)
	}
	return id, err == nil
}

func (c *Client) deezerAlbum(ctx context.Context, albumID string) (Facts, error) {
	var a struct {
		ID          json.Number `json:"id"`
		Title       string      `json:"title"`
		Label       string      `json:"label"`
		ReleaseDate string      `json:"release_date"`
		RecordType  string      `json:"record_type"`
		NbTracks    int         `json:"nb_tracks"`
		Duration    int         `json:"duration"`
		Fans        int         `json:"fans"`
		Artist      struct {
			Name string `json:"name"`
		} `json:"artist"`
		Genres struct {
			Data []struct {
				Name string `json:"name"`
			} `json:"data"`
		} `json:"genres"`
	}
	pctx, cancel := context.WithTimeout(ctx, phaseTimeout)
	defer cancel()
	if err := c.deezerGet(pctx, "/album/"+url.PathEscape(albumID), &a); err != nil {
		return Facts{}, err
	}
	f := Facts{
		AlbumID:     a.ID.String(),
		Title:       strings.TrimSpace(a.Title),
		Artist:      strings.TrimSpace(a.Artist.Name),
		RecordType:  a.RecordType,
		Label:       strings.TrimSpace(a.Label),
		Tracks:      max(0, a.NbTracks),
		DurationSec: max(0, a.Duration),
		Fans:        max(0, a.Fans),
		Genres:      []string{},
	}
	if f.AlbumID == "" || f.AlbumID == "0" {
		f.AlbumID = albumID
	}
	if validDate(a.ReleaseDate) {
		f.ReleaseDate = a.ReleaseDate
	}
	for _, g := range a.Genres.Data {
		if n := strings.TrimSpace(g.Name); n != "" {
			f.Genres = append(f.Genres, n)
		}
	}
	return f, nil
}

var errNotFound = errors.New("not found")

// deezerGet reads a public API object. Deezer answers 200 with
// {"error":{...}} for an unknown id.
func (c *Client) deezerGet(ctx context.Context, path string, into any) error {
	b, status, err := c.get(ctx, c.deezerURL+path)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("deezer: HTTP %d", status)
	}
	var e struct {
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(b, &e) == nil && e.Error != nil {
		if e.Error.Code == 800 { // "no data"
			return errNotFound
		}
		return fmt.Errorf("deezer: error %d", e.Error.Code)
	}
	return json.Unmarshal(b, into)
}

func (c *Client) get(ctx context.Context, u string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, 0, err
	}
	return b, resp.StatusCode, nil
}

func validDate(s string) bool {
	if len(s) != 10 || s == "0000-00-00" {
		return false
	}
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

// ValidID reports whether id looks like a Deezer id (digits, maybe a minus
// for a user upload).
func ValidID(id string) bool {
	if id == "" || len(id) > 20 {
		return false
	}
	_, err := strconv.ParseInt(id, 10, 64)
	return err == nil
}

// ---- cache ----

func get[T any](c *Client, m map[string]entry[T], key string) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := m[key]
	if ok && c.now().Sub(e.at) >= e.ttl {
		delete(m, key)
		ok = false
	}
	return e.v, ok
}

// put stores v, evicting expired entries then the oldest when full.
func put[T any](c *Client, m map[string]entry[T], key string, v T, ttl time.Duration, keep int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if _, ok := m[key]; !ok && len(m) >= keep {
		oldest := ""
		for k, e := range m {
			if now.Sub(e.at) >= e.ttl {
				delete(m, k)
			} else if oldest == "" || e.at.Before(m[oldest].at) {
				oldest = k
			}
		}
		if len(m) >= keep {
			delete(m, oldest)
		}
	}
	m[key] = entry[T]{v: v, at: now, ttl: ttl}
}

// Package lrclib finds lyrics on LRCLIB (https://lrclib.net), a free, open
// lyrics database with no key, as a fallback for tracks Deezer has no lyrics
// for, or only unsynced ones.
//
// Only the track's title, artist, album and length are sent; nothing of the
// user's session or identity. Answers are cached on disk per track (found
// lyrics for 30 days, "none" for 3), lookups are bounded to a few seconds, and
// any failure leaves Deezer's answer as it was.
package lrclib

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

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/version"
)

// UserAgent identifies the app, as LRCLIB asks of its clients. It names the
// project, never the user.
var UserAgent = "OpenDeezer/" + version.Number + " (https://github.com/z4yross/OpenDeezer)"

const (
	// BaseURL is LRCLIB's public API.
	BaseURL = "https://lrclib.net"
	// requestTimeout bounds each HTTP request; lookupTimeout the whole
	// lookup (get, then search).
	requestTimeout = 5 * time.Second
	lookupTimeout  = 7 * time.Second
	// maxBody bounds a response body read (a search returns up to 20 items).
	maxBody = 2 << 20
)

// Sources of an answer (the "source" field of the lyrics JSON).
const (
	SourceDeezer = "deezer"
	SourceLRCLIB = "lrclib"
)

// Track is what a lookup sends: title, artist, album and length, nothing
// else. Artists lists every credited artist (the first is the main one).
type Track struct {
	ID          string
	Title       string
	Artists     []string
	Album       string
	DurationSec int
}

// TrackOf builds the lookup from a Deezer track.
func TrackOf(t deezer.Track) Track {
	lt := Track{ID: t.ID, Title: t.Name, Album: t.AlbumName, DurationSec: int((t.DurationMS + 500) / 1000)}
	seen := map[string]bool{}
	for _, list := range [][]deezer.Artist{t.Artists, t.Credits} {
		for _, a := range list {
			if n := strings.TrimSpace(a.Name); n != "" && !seen[n] {
				seen[n] = true
				lt.Artists = append(lt.Artists, n)
			}
		}
	}
	return lt
}

// Client looks lyrics up on LRCLIB. The zero value is not usable; call New.
type Client struct {
	http  *http.Client
	base  string
	cache *Cache

	mu       sync.Mutex
	inflight map[string]*call
}

type call struct {
	done chan struct{}
	l    *deezer.Lyrics
}

// New returns a client on the public API, caching in cacheDir ("" for no
// disk cache).
func New(cacheDir string) *Client {
	return newClient(&http.Client{Timeout: requestTimeout}, BaseURL, NewCache(cacheDir))
}

func newClient(hc *http.Client, base string, cache *Cache) *Client {
	return &Client{http: hc, base: strings.TrimRight(base, "/"), cache: cache, inflight: map[string]*call{}}
}

// Lookup returns LRCLIB's lyrics for t (Source "lrclib"), or nil when it has
// none, the track is instrumental, or LRCLIB could not be reached. Answers
// are cached; concurrent lookups of one track share one request.
func (c *Client) Lookup(ctx context.Context, t Track) *deezer.Lyrics {
	if c == nil || strings.TrimSpace(t.Title) == "" || len(t.Artists) == 0 || t.DurationSec <= 0 {
		return nil // nothing to check a candidate against
	}
	if e, ok := c.cache.Get(t.ID); ok {
		return fromEntry(e)
	}
	key := t.ID
	if key == "" {
		key = fmt.Sprintf("%s\x00%s\x00%d", t.Title, strings.Join(t.Artists, ","), t.DurationSec)
	}
	c.mu.Lock()
	if cl, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		select {
		case <-cl.done:
			return cl.l
		case <-ctx.Done():
			return nil
		}
	}
	cl := &call{done: make(chan struct{})}
	c.inflight[key] = cl
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.inflight, key)
		c.mu.Unlock()
		close(cl.done)
	}()

	lctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	e, err := c.fetch(lctx, t)
	if err != nil {
		return nil // unreachable or broken answer: nothing learnt, nothing cached
	}
	c.cache.Put(t.ID, e)
	cl.l = fromEntry(e)
	return cl.l
}

func fromEntry(e entry) *deezer.Lyrics {
	if !e.Hit {
		return nil
	}
	return &deezer.Lyrics{Plain: e.Plain, Synced: e.Synced, Source: SourceLRCLIB}
}

var errNotFound = errors.New("lrclib: not found")

// fetch asks /api/get with the full signature, then /api/search when that
// finds nothing. A definite answer (found, none, instrumental) has err nil.
func (c *Client) fetch(ctx context.Context, t Track) (entry, error) {
	q := url.Values{}
	q.Set("track_name", t.Title)
	q.Set("artist_name", t.Artists[0])
	if t.Album != "" {
		q.Set("album_name", t.Album)
	}
	q.Set("duration", strconv.Itoa(t.DurationSec))
	var r record
	err := c.get(ctx, "/api/get?"+q.Encode(), &r)
	var cands []record
	switch {
	case err == nil:
		cands = []record{r}
	case errors.Is(err, errNotFound):
	default:
		return entry{}, err
	}
	best, ok, instrumental := pick(cands, t)
	if !ok && !instrumental {
		sq := url.Values{}
		sq.Set("track_name", t.Title)
		sq.Set("artist_name", t.Artists[0])
		var list []record
		if err := c.get(ctx, "/api/search?"+sq.Encode(), &list); err != nil && !errors.Is(err, errNotFound) {
			return entry{}, err
		}
		best, ok, _ = pick(list, t)
	}
	if !ok {
		return entry{Hit: false}, nil
	}
	e := entry{Hit: true, Plain: strings.TrimSpace(best.PlainLyrics)}
	if best.hasSynced() {
		e.Synced = ParseLRC(best.SyncedLyrics)
	}
	if e.Plain == "" && len(e.Synced) > 0 {
		e.Plain = plainOf(e.Synced)
	}
	if e.Plain == "" && len(e.Synced) == 0 {
		return entry{Hit: false}, nil
	}
	return e, nil
}

func (c *Client) get(ctx context.Context, path string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return errNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("lrclib: HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return err
	}
	return json.Unmarshal(b, into)
}

// Source is what Resolve needs from Deezer.
type Source interface {
	Lyrics(trackID string) (*deezer.Lyrics, error)
	Track(trackID string) (deezer.Track, error)
}

// Resolve returns trackID's lyrics: Deezer's first. When Deezer has none, or
// only unsynced ones, and lr is not nil, LRCLIB is asked: its synced lyrics
// win over Deezer's plain ones, its plain lyrics are used only when Deezer
// has nothing. known, when not nil, is the track's metadata (saves a Deezer
// call). On any LRCLIB failure Deezer's answer (or error) stands.
func Resolve(ctx context.Context, src Source, lr *Client, trackID string, known *deezer.Track) (*deezer.Lyrics, error) {
	dz, dzErr := src.Lyrics(trackID)
	if dz != nil && dz.Source == "" {
		dz.Source = SourceDeezer
	}
	if lr == nil || (dzErr == nil && dz != nil && dz.IsSynced()) {
		return dz, dzErr
	}
	var t deezer.Track
	if known != nil && known.ID == trackID && known.Name != "" && known.DurationMS > 0 && len(known.Artists) > 0 {
		t = *known
	} else {
		var err error
		if t, err = src.Track(trackID); err != nil {
			return dz, dzErr
		}
	}
	if t.ID == "" {
		t.ID = trackID
	}
	l := lr.Lookup(ctx, TrackOf(t))
	if l == nil {
		return dz, dzErr
	}
	if l.IsSynced() {
		return l, nil
	}
	if dzErr == nil && dz != nil && strings.TrimSpace(dz.Plain) != "" {
		return dz, nil // plain for plain: Deezer's own stays
	}
	return l, nil
}

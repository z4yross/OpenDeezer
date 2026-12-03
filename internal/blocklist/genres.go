package blocklist

import (
	"container/list"
	"sync"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

// GenreLookup fetches the genres of one album. It is one network round-trip.
type GenreLookup func(albumID string) ([]deezer.Genre, error)

// GenreCache remembers the genres of albums (Deezer files genres per album)
// and fetches the missing ones with a bounded number of lookups in flight.
//
//   - The cache holds at most max albums; the least recently used go first.
//   - At most `concurrency` lookups run at once, whatever the number of
//     callers, and an album is never looked up twice at the same time.
//   - A failed lookup is not cached: the album stays unknown and is tried
//     again the next time it is asked for.
//   - Resolve waits for a bounded time. A lookup that is still running then
//     finishes in the background and fills the cache for the next call.
type GenreCache struct {
	mu       sync.Mutex
	max      int
	entries  map[string]*list.Element // album id -> element holding *genreEntry
	order    *list.List               // most recently used first
	inflight map[string]chan struct{} // closed when the lookup is over
	sem      chan struct{}
}

type genreEntry struct {
	album  string
	genres []deezer.Genre
}

// maxPending bounds the lookups that are running or waiting for a slot.
// Albums beyond it are left unknown for this call.
const maxPending = 256

// NewGenreCache builds a cache for max albums with the given number of
// concurrent lookups (both at least 1).
func NewGenreCache(max, concurrency int) *GenreCache {
	if max < 1 {
		max = 1
	}
	if concurrency < 1 {
		concurrency = 1
	}
	return &GenreCache{
		max:      max,
		entries:  map[string]*list.Element{},
		order:    list.New(),
		inflight: map[string]chan struct{}{},
		sem:      make(chan struct{}, concurrency),
	}
}

// Len is the number of cached albums.
func (g *GenreCache) Len() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.entries)
}

// Get returns the cached genres of an album. An album known to have no genre
// yields an empty, non-nil slice and true.
func (g *GenreCache) Get(albumID string) ([]deezer.Genre, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.getLocked(albumID)
}

func (g *GenreCache) getLocked(albumID string) ([]deezer.Genre, bool) {
	el, ok := g.entries[albumID]
	if !ok {
		return nil, false
	}
	g.order.MoveToFront(el)
	return el.Value.(*genreEntry).genres, true
}

func (g *GenreCache) putLocked(albumID string, genres []deezer.Genre) {
	if genres == nil {
		genres = []deezer.Genre{}
	}
	if el, ok := g.entries[albumID]; ok {
		el.Value.(*genreEntry).genres = genres
		g.order.MoveToFront(el)
		return
	}
	g.entries[albumID] = g.order.PushFront(&genreEntry{album: albumID, genres: genres})
	for len(g.entries) > g.max {
		last := g.order.Back()
		g.order.Remove(last)
		delete(g.entries, last.Value.(*genreEntry).album)
	}
}

// Resolve returns the genres of the given albums: the cached ones at once,
// the others after looking them up with fetch, for at most budget in total.
// An album missing from the result is unknown (the lookup failed, is still
// running, or was not started); callers must not filter its tracks by genre.
// Empty ids are ignored.
func (g *GenreCache) Resolve(albumIDs []string, fetch GenreLookup, budget time.Duration) map[string][]deezer.Genre {
	out := make(map[string][]deezer.Genre, len(albumIDs))
	var wait []chan struct{}
	var asked []string

	g.mu.Lock()
	for _, id := range albumIDs {
		if id == "" {
			continue
		}
		if _, done := out[id]; done {
			continue
		}
		if genres, ok := g.getLocked(id); ok {
			out[id] = genres
			continue
		}
		ch, running := g.inflight[id]
		if !running {
			if fetch == nil || len(g.inflight) >= maxPending {
				continue
			}
			ch = make(chan struct{})
			g.inflight[id] = ch
			go g.lookup(id, fetch, ch)
		}
		wait = append(wait, ch)
		asked = append(asked, id)
	}
	g.mu.Unlock()

	if len(wait) == 0 {
		return out
	}
	deadline := time.NewTimer(budget)
	defer deadline.Stop()
waiting:
	for _, ch := range wait {
		select {
		case <-ch:
		case <-deadline.C:
			break waiting
		}
	}
	g.mu.Lock()
	for _, id := range asked {
		if genres, ok := g.getLocked(id); ok {
			out[id] = genres
		}
	}
	g.mu.Unlock()
	return out
}

// lookup runs one fetch inside the concurrency limit and stores its result.
func (g *GenreCache) lookup(albumID string, fetch GenreLookup, done chan struct{}) {
	g.sem <- struct{}{}
	genres, err := fetch(albumID)
	<-g.sem
	g.mu.Lock()
	if err == nil {
		g.putLocked(albumID, genres)
	}
	delete(g.inflight, albumID)
	g.mu.Unlock()
	close(done)
}

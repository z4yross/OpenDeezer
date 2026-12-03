//go:build webapp

package main

// The "not for me" list (internal/blocklist) and where it applies.
//
// It applies to what Deezer recommends, never to what the listener picks:
//   - the endless queue sources (Flow, track and artist mixes): the batch a
//     source starts with and every refill pass through blockFilter before
//     anything enters the queue (webapp_endless.go, Play);
//   - the same sources read as plain lists (GET /api/flow, /api/mix/...),
//     which is what a browser that plays the music itself queues from.
//
// An album, a playlist, a search result, a single track and rows the listener
// adds to the queue are never filtered. The seed of a track mix always
// passes: the listener asked for that track.
//
// Blocking something while an endless queue plays also takes the upcoming
// rows it matches out of the queue and, when it matches the playing track,
// skips it. Rows already played stay.
//
// Genres are a property of the album (Deezer has no per-track genre). They
// are looked up through the public API, one call per album, cached, a few at
// a time, and only while at least one genre is blocked. A track whose genres
// are not known in time is not filtered by genre.
//
// The list is per Deezer user: <config dir>/blocklist-<user id>.json.

import (
	"errors"
	"path/filepath"
	"sync"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/blocklist"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/bridge"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

const (
	blockGenreAlbums      = 4000 // cached album -> genres entries
	blockGenreConcurrency = 4    // album lookups in flight
	blockFactsMax         = 6000 // remembered track -> album and credits
	// blockGenreBudget bounds the wait for album genres of one batch. Lookups
	// still running then finish in the background and serve the next batch.
	blockGenreBudget = 6 * time.Second
	// blockStartAttempts: how many batches a source may be asked for when it
	// starts and everything it sends is blocked.
	blockStartAttempts = 3
)

var (
	blockMu     sync.Mutex
	blockStores = map[string]*blocklist.Store{} // by file path (or dir, in memory)

	blockGenres = blocklist.NewGenreCache(blockGenreAlbums, blockGenreConcurrency)
	blockFacts  = &trackFacts{}

	// The two lookups, as variables so tests need no network.
	blockAlbumGenres = func(c *deezer.Client, albumID string) ([]deezer.Genre, error) {
		return c.AlbumGenres(albumID)
	}
	blockTrackLookup = func(c *deezer.Client, id string) (deezer.Track, error) { return c.Track(id) }
)

// trackFacts remembers, for tracks that passed through the engine, what the
// wire shape drops: the album id and the full artist credits. Bounded, oldest
// out first.
type trackFacts struct {
	mu    sync.Mutex
	m     map[string]deezer.Track
	order []string
}

func (f *trackFacts) remember(ts ...deezer.Track) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.m == nil {
		f.m = map[string]deezer.Track{}
	}
	for _, t := range ts {
		if t.ID == "" || (t.AlbumID == "" && len(t.Credits) == 0) {
			continue
		}
		if _, ok := f.m[t.ID]; !ok {
			f.order = append(f.order, t.ID)
		}
		f.m[t.ID] = deezer.Track{ID: t.ID, Name: t.Name, Artists: t.Artists, AlbumID: t.AlbumID, Credits: t.Credits}
	}
	if over := len(f.order) - blockFactsMax; over > 0 {
		for _, id := range f.order[:over] {
			delete(f.m, id)
		}
		f.order = append([]string(nil), f.order[over:]...)
	}
}

func (f *trackFacts) get(id string) (deezer.Track, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.m[id]
	return t, ok
}

// complete fills in the album id and the credits of a track that lacks them
// (a row that came in over the wire) from what is remembered.
func (f *trackFacts) complete(t deezer.Track) deezer.Track {
	if t.AlbumID != "" && len(t.Credits) > 0 {
		return t
	}
	if known, ok := f.get(t.ID); ok {
		if t.AlbumID == "" {
			t.AlbumID = known.AlbumID
		}
		if len(t.Credits) == 0 {
			t.Credits = known.Credits
		}
		if len(t.Artists) == 0 {
			t.Artists = known.Artists
		}
		if t.Name == "" {
			t.Name = known.Name
		}
	}
	return t
}

// blockStore returns the list of the client's user, loading it on first use.
func blockStore(c *deezer.Client) *blocklist.Store {
	dir, _ := config.Dir()
	path, key := "", dir+"|memory"
	if name, ok := blocklist.FileName(blockUserID(c)); ok && dir != "" {
		path = filepath.Join(dir, name)
		key = path
	}
	blockMu.Lock()
	defer blockMu.Unlock()
	if st := blockStores[key]; st != nil {
		return st
	}
	st, err := blocklist.Open(path)
	if err != nil {
		// Paths only: nothing secret. The list starts empty and the file is
		// replaced by the next change.
		odlog.Warn("blocklist: could not read %s: %v", filepath.Base(path), err)
	}
	blockStores[key] = st
	return st
}

// blockVersion is PlayerState.BlocklistVersion: 0 while logged out.
func blockVersion() uint64 {
	c := curClient()
	if c == nil {
		return 0
	}
	return blockStore(c).Version()
}

// blockGenresFor looks the genres of the tracks' albums up, for the tracks
// the rules do not block by identity already. It returns nothing, and costs
// nothing, while no genre is blocked.
func blockGenresFor(c *deezer.Client, ts []deezer.Track, r blocklist.Rules) map[string][]deezer.Genre {
	if !r.NeedsGenres() {
		return nil
	}
	albums := make([]string, 0, len(ts))
	for _, t := range ts {
		if t.AlbumID != "" && !r.BlocksIdentity(t) {
			albums = append(albums, t.AlbumID)
		}
	}
	return blockGenres.Resolve(albums, func(id string) ([]deezer.Genre, error) {
		return blockAlbumGenres(c, id)
	}, blockGenreBudget)
}

// blockFilter drops the tracks of a recommended batch that the listener
// blocked. keepID, when set, always passes (the seed of a track mix). It never
// fails: with no rules the batch comes back as it is, and a genre that cannot
// be looked up does not filter.
func blockFilter(c *deezer.Client, ts []deezer.Track, keepID string) []deezer.Track {
	if c == nil || len(ts) == 0 {
		return ts
	}
	blockFacts.remember(ts...)
	rules := blockStore(c).Rules()
	if rules.Empty() {
		return ts
	}
	kept, _ := blocklist.Filter(ts, rules, blockGenresFor(c, ts, rules), keepID)
	return kept
}

// endlessStart fetches the batch an endless source starts with, without what
// the listener blocked. When a whole batch is blocked the source is asked
// again, blockStartAttempts times in all: Flow answers with a new batch each
// time. If nothing is left then, the error says why.
func endlessStart(c *deezer.Client, src queue.Source) ([]deezer.Track, error) {
	keep := ""
	if src.Kind == queue.SourceMixTrack {
		keep = src.ID // the seed: the listener asked for this track
	}
	for attempt := 0; attempt < blockStartAttempts; attempt++ {
		batch, err := endlessFetch(c, src, "")
		if err != nil || len(batch) == 0 {
			return nil, err
		}
		if ts := blockFilter(c, batch, keep); len(ts) > 0 {
			return ts, nil
		}
	}
	return nil, webapi.BadRequestf("everything this source sent is on your Not for me list")
}

// blockSkipNow moves playback to the next row, as the Next button does. It
// reports false when there is no player to do it. A variable so tests can
// observe the skip without an audio device.
var blockSkipNow = func() bool {
	if curPlayer() == nil {
		return false
	}
	playSeq.Add(1)
	engineNext()
	return true
}

// blockUserID names the list's owner. A variable for tests.
var blockUserID = func(c *deezer.Client) string { return c.UserID() }

// blockApply takes out of an endless queue what rules block: the upcoming
// rows, and with skipCurrent the playing track (playback moves on). It does
// nothing to a finite queue, which the listener chose, or while playback is
// on another device.
func blockApply(c *deezer.Client, rules blocklist.Rules, skipCurrent bool) (removed int, skipped bool) {
	if rules.Empty() || routedRemote() != nil {
		return 0, false
	}
	queueMu.Lock()
	if !engineQ.Source().Endless() {
		queueMu.Unlock()
		return 0, false
	}
	from := max(engineQ.Index(), 0)
	rows := append([]deezer.Track(nil), engineQ.Tracks()[from:]...)
	queueMu.Unlock()

	for i := range rows {
		rows[i] = blockFacts.complete(rows[i])
	}
	genres := blockGenresFor(c, rows, rules)
	blocked := map[string]bool{}
	for _, t := range rows {
		if rules.Blocks(t, genres[t.AlbumID]) {
			blocked[t.ID] = true
		}
	}
	if len(blocked) == 0 {
		return 0, false
	}

	queueMu.Lock()
	if !engineQ.Source().Endless() { // replaced during the lookups
		queueMu.Unlock()
		return 0, false
	}
	for i := engineQ.Len() - 1; i > engineQ.Index() && i >= 0; i-- {
		if blocked[engineQ.Tracks()[i].ID] && engineQ.Remove(i) {
			removed++
		}
	}
	cur, ok := engineQ.Current()
	playing, kind := currentTrackSnapshot()
	skip := skipCurrent && ok && blocked[cur.ID] && playing.ID == cur.ID && kind == ""
	left := engineQ.Remaining()
	queueMu.Unlock()
	if removed > 0 {
		clearEnginePreload()
	}
	if skip {
		if left == 0 {
			// Nothing to skip to: ask the source for its next batch first.
			endlessRefill(true)
			queueMu.Lock()
			left = engineQ.Remaining()
			queueMu.Unlock()
		}
		if left > 0 {
			skipped = blockSkipNow()
		}
	}
	return removed, skipped
}

// ---- webapi.Engine ----

func blockEntryWire(e blocklist.Entry) webapi.BlockEntry {
	return webapi.BlockEntry{
		Kind: string(e.Kind), ID: e.ID, Name: e.Name, Enabled: e.Enabled,
		AddedAt: e.AddedAt.UTC().Format(time.RFC3339),
	}
}

func blockBody(st *blocklist.Store) webapi.Blocklist {
	es := st.List()
	out := webapi.Blocklist{Version: st.Version(), Entries: make([]webapi.BlockEntry, len(es))}
	for i, e := range es {
		out.Entries[i] = blockEntryWire(e)
	}
	return out
}

// blockErr maps the store's errors to HTTP statuses. Anything else is a
// failed write: a generic 500, logged.
func blockErr(err error) error {
	switch {
	case errors.Is(err, blocklist.ErrInvalid):
		return webapi.BadRequestf("invalid blocklist entry")
	case errors.Is(err, blocklist.ErrFull):
		return webapi.BadRequestf("the list is full (%d entries)", blocklist.MaxEntries)
	case errors.Is(err, blocklist.ErrNotFound):
		return &webapi.StatusError{Code: 404, Err: errors.New("no such blocklist entry")}
	}
	return err
}

func (e *webEngine) Blocklist() (webapi.Blocklist, error) {
	c, err := session()
	if err != nil {
		return webapi.Blocklist{}, err
	}
	return blockBody(blockStore(c)), nil
}

// blockChanged finishes a change: it applies the newly blocked entries to an
// endless queue, tells every client, and wakes the refiller (rows were taken
// out, or a block was lifted and a backed-off source may have tracks again).
func blockChanged(c *deezer.Client, st *blocklist.Store, newly []blocklist.Entry, skipCurrent bool) webapi.Blocklist {
	removed, skipped := blockApply(c, blocklist.RulesFor(newly...), skipCurrent)
	out := blockBody(st)
	out.Removed, out.Skipped = removed, skipped
	notifyControlState()
	return out
}

func (e *webEngine) BlocklistAdd(req webapi.BlockAddRequest) (webapi.Blocklist, error) {
	c, err := session()
	if err != nil {
		return webapi.Blocklist{}, err
	}
	st := blockStore(c)
	entry, err := st.Add(blocklist.Kind(req.Kind), req.ID, req.Name)
	if err != nil {
		return webapi.Blocklist{}, blockErr(err)
	}
	return blockChanged(c, st, []blocklist.Entry{entry}, req.Skip == nil || *req.Skip), nil
}

func (e *webEngine) BlocklistRemove(kind, id string) (webapi.Blocklist, error) {
	c, err := session()
	if err != nil {
		return webapi.Blocklist{}, err
	}
	st := blockStore(c)
	if err := st.Remove(blocklist.Kind(kind), id); err != nil {
		return webapi.Blocklist{}, blockErr(err)
	}
	return blockChanged(c, st, nil, false), nil
}

func (e *webEngine) BlocklistSetEnabled(kind, id string, on bool) (webapi.Blocklist, error) {
	c, err := session()
	if err != nil {
		return webapi.Blocklist{}, err
	}
	st := blockStore(c)
	entry, err := st.SetEnabled(blocklist.Kind(kind), id, on)
	if err != nil {
		return webapi.Blocklist{}, blockErr(err)
	}
	return blockChanged(c, st, []blocklist.Entry{entry}, false), nil
}

func (e *webEngine) BlocklistSetAllEnabled(kind string, on bool) (webapi.Blocklist, error) {
	c, err := session()
	if err != nil {
		return webapi.Blocklist{}, err
	}
	st := blockStore(c)
	changed, err := st.SetAllEnabled(blocklist.Kind(kind), on)
	if err != nil {
		return webapi.Blocklist{}, blockErr(err)
	}
	return blockChanged(c, st, changed, false), nil
}

// blockKnownTrack finds what the engine already holds about a track: the
// playing track, a queue row, or what a recommended batch brought.
func blockKnownTrack(id string) deezer.Track {
	t := deezer.Track{ID: id}
	if cur := currentTrack(); cur.ID == id {
		t = cur
	} else {
		queueMu.Lock()
		for _, row := range engineQ.Tracks() {
			if row.ID == id {
				t = row
				break
			}
		}
		queueMu.Unlock()
	}
	return blockFacts.complete(t)
}

// blockDescribe returns a track with its album id and credits: from what the
// engine holds when that is complete, else with one track lookup. A failed
// lookup leaves the track as far as it is known.
func blockDescribe(c *deezer.Client, id string) deezer.Track {
	t := blockKnownTrack(id)
	if t.AlbumID != "" {
		return t
	}
	full, err := blockTrackLookup(c, id)
	if err != nil || full.ID == "" {
		return t
	}
	blockFacts.remember(full)
	return full
}

func (e *webEngine) BlocklistOptions(trackID string) (webapi.BlockOptions, error) {
	c, err := session()
	if err != nil {
		return webapi.BlockOptions{}, err
	}
	rules := blockStore(c).Rules()
	t := blockDescribe(c, trackID)
	out := webapi.BlockOptions{
		Track:   webapi.BlockChoice{ID: trackID, Name: t.Name, Blocked: rules.Has(blocklist.KindTrack, trackID)},
		Artists: []webapi.BlockChoice{},
		Genres:  []webapi.BlockChoice{},
	}
	for _, a := range t.CreditedArtists() {
		out.Artists = append(out.Artists, webapi.BlockChoice{
			ID: a.ID, Name: a.Name, Blocked: rules.Has(blocklist.KindArtist, a.ID),
		})
	}
	if t.AlbumID == "" {
		return out, nil
	}
	genres, known := blockGenres.Resolve([]string{t.AlbumID}, func(id string) ([]deezer.Genre, error) {
		return blockAlbumGenres(c, id)
	}, blockGenreBudget)[t.AlbumID]
	out.GenresKnown = known
	for _, g := range genres {
		out.Genres = append(out.Genres, webapi.BlockChoice{
			ID: g.ID, Name: g.Name, Blocked: rules.Has(blocklist.KindGenre, g.ID),
		})
	}
	return out, nil
}

// BlocklistCheck judges tracks by what the engine remembers of them (a
// browser's own queue is made of batches that came through blockFilter, so
// they are remembered). An unknown track is judged by its id alone; nothing
// is looked up per track.
func (e *webEngine) BlocklistCheck(trackIDs []string) ([]string, error) {
	c, err := session()
	if err != nil {
		return nil, err
	}
	rules := blockStore(c).Rules()
	if rules.Empty() || len(trackIDs) == 0 {
		return nil, nil
	}
	ts := make([]deezer.Track, len(trackIDs))
	for i, id := range trackIDs {
		ts[i] = blockKnownTrack(id)
	}
	genres := blockGenresFor(c, ts, rules)
	var blocked []string
	for _, t := range ts {
		if rules.Blocks(t, genres[t.AlbumID]) {
			blocked = append(blocked, t.ID)
		}
	}
	return blocked, nil
}

// ---- the recommended sources as plain lists ----

// recommended fetches the first batch of a source as a list, {"tracks":[...]},
// and filters it. It is the fetch the endless queue starts with, so both read
// Deezer the same way. The errors are left unclassified on purpose (see
// goJSON): their text may quote a Deezer URL.
func recommended(src queue.Source) (any, error) {
	c, err := session()
	if err != nil {
		return nil, err
	}
	ts, err := endlessFetch(c, src, "")
	if err != nil {
		return nil, err
	}
	keep := ""
	if src.Kind == queue.SourceMixTrack {
		keep = src.ID
	}
	return map[string]any{"tracks": bridge.FromTracks(blockFilter(c, ts, keep))}, nil
}

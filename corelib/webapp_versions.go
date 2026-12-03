//go:build webapp

package main

// The versions preference (internal/versions): per song, which recording
// Flow and the mixes send.
//
// It applies where the "not for me" list applies, right after it: every
// batch an endless source starts with or refills with, and the same sources
// read as plain lists (endlessStart, recommended, endlessRefill). An album, a
// playlist, a search result or a track the listener picks is never touched,
// and the seed of a track mix always passes.
//
//   - "prefer": a recording of the song other than the preferred one is
//     replaced by the preferred one, at the same position. The preferred
//     track is read once (gw song.getData) and kept; when it cannot be read,
//     the recording Deezer sent stays. A replacement that is already queued,
//     or was queued recently, is dropped by the refiller's dedupe like any
//     repeat: the song is not played again and again.
//   - "noCovers": recordings of the song by other artists are dropped.
//
// Telling a cover from another song of the same title needs songwriters
// (SNG_CONTRIBUTORS). Flow may not send them; a track whose title is the
// title of an entry and that came without them is read once with
// song.getData, which may. When Deezer files no songwriter at all, only the
// same-artist tier (and the artists an entry names) works: covers are not
// recognised, and "no covers" drops nothing.
//
// Changing the list applies to the upcoming rows of an endless queue: they
// are replaced or taken out. The playing track is never skipped; a POST with
// "replace":"engine" (the Versions menu of the playing track) swaps it in place for
// the recording the new entry plays instead (versionReplaceCurrent), in any
// queue.
//
// The list is per Deezer user: <config dir>/versions-<user id>.json.
//
// GET /api/tracks/{id}/versions reports what detection makes of one track
// and what Deezer sent for it (read-only; for the "Versions" menu and for
// checking the gw fields against a real account).

import (
	"errors"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/audio"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/blocklist"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/versions"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

const (
	versionCacheMax = 1000 // looked-up tracks kept
	// versionLookupBudget: candidates whose songwriters are looked up per
	// GET /api/tracks/{id}/versions, a few at a time.
	versionLookupBudget      = 8
	versionLookupConcurrency = 4
	versionCandidatesMax     = 24
	// versionWriterSearches: songwriters searched for their own recording.
	versionWriterSearches = 2
)

var (
	versionMu     sync.Mutex
	versionStores = map[string]*versions.Store{}

	versionTracks = &trackCache{max: versionCacheMax}
	versionLight  = &lightCache{max: versionCacheMax}

	// The lookups, as variables so tests need no network.
	versionLookup    = func(c *deezer.Client, id string) (deezer.Track, error) { return c.Track(id) }
	versionSongFacts = func(c *deezer.Client, id string) (deezer.SongFacts, error) { return c.SongFacts(id) }
	versionSearch    = func(c *deezer.Client, artist, title string) ([]deezer.Track, error) {
		return c.SearchTracks(artist, title)
	}
)

// trackCache keeps tracks read with song.getData, bounded, oldest out first.
type trackCache struct {
	mu    sync.Mutex
	max   int
	m     map[string]deezer.Track
	order []string
}

func (k *trackCache) get(id string) (deezer.Track, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	t, ok := k.m[id]
	return t, ok
}

func (k *trackCache) put(t deezer.Track) {
	if t.ID == "" {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.m == nil {
		k.m = map[string]deezer.Track{}
	}
	if _, ok := k.m[t.ID]; !ok {
		k.order = append(k.order, t.ID)
	}
	k.m[t.ID] = t
	if over := len(k.order) - k.max; over > 0 {
		for _, id := range k.order[:over] {
			delete(k.m, id)
		}
		k.order = append([]string(nil), k.order[over:]...)
	}
}

// lightCache keeps the cheap answer of GET /api/tracks/{id}/versions?candidates=0
// (likely and original), which costs a search or two.
type lightCache struct {
	mu    sync.Mutex
	max   int
	m     map[string]lightAnswer
	order []string
}

type lightAnswer struct {
	likely   string
	original *webapi.VersionTrack
	searches []string
}

func (k *lightCache) get(id string) (lightAnswer, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	a, ok := k.m[id]
	return a, ok
}

func (k *lightCache) put(id string, a lightAnswer) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.m == nil {
		k.m = map[string]lightAnswer{}
	}
	if _, ok := k.m[id]; !ok {
		k.order = append(k.order, id)
	}
	k.m[id] = a
	if over := len(k.order) - k.max; over > 0 {
		for _, old := range k.order[:over] {
			delete(k.m, old)
		}
		k.order = append([]string(nil), k.order[over:]...)
	}
}

// versionStore returns the list of the client's user, loading it on first use.
func versionStore(c *deezer.Client) *versions.Store {
	dir, _ := config.Dir()
	path, key := "", dir+"|memory"
	if name, ok := versions.FileName(blockUserID(c)); ok && dir != "" {
		path = filepath.Join(dir, name)
		key = path
	}
	versionMu.Lock()
	defer versionMu.Unlock()
	if st := versionStores[key]; st != nil {
		return st
	}
	st, err := versions.Open(path)
	if err != nil {
		odlog.Warn("versions: could not read %s: %v", filepath.Base(path), err)
	}
	versionStores[key] = st
	return st
}

// versionDescribe returns a track with its songwriters as far as Deezer
// files them: what the engine holds when that carried a contributor list,
// else one song.getData lookup (kept). A failed lookup leaves the track as
// the engine knows it, or fails when it knows nothing.
func versionDescribe(c *deezer.Client, id string) (deezer.Track, error) {
	known := blockKnownTrack(id)
	if known.ComposersKnown && known.Name != "" {
		return known, nil
	}
	if t, ok := versionTracks.get(id); ok {
		return t, nil
	}
	full, err := versionLookup(c, id)
	if err != nil || full.ID == "" {
		if known.Name != "" {
			return known, nil
		}
		if err == nil {
			err = errors.New("not found")
		}
		return deezer.Track{}, err
	}
	versionTracks.put(full)
	return full, nil
}

// versionEnrich adds the songwriters to a recommended track whose title is
// the title of an entry and that came without a contributor list.
func versionEnrich(c *deezer.Client, t deezer.Track, keys map[string]bool) deezer.Track {
	if t.ComposersKnown || t.ID == "" || !keys[versions.SongKey(t.Name)] {
		return t
	}
	full, err := versionDescribe(c, t.ID)
	if err != nil || !full.ComposersKnown {
		return t
	}
	t.Composers, t.ComposersKnown = full.Composers, true
	if t.Version == "" {
		t.Version = full.Version
	}
	return t
}

func ruleKeys(rules versions.Rules) map[string]bool {
	keys := make(map[string]bool, len(rules))
	for _, e := range rules {
		keys[e.SongKey] = true
	}
	return keys
}

// versionFilter applies the versions list to a recommended batch, after
// blockFilter: preferred recordings replace the others, covers the listener
// does not want are dropped. keepID, when set, always passes as it is (the
// seed of a track mix). It never fails: with no entries the batch comes back
// as it is, and a preferred track that cannot be read is not swapped in.
func versionFilter(c *deezer.Client, ts []deezer.Track, keepID string) []deezer.Track {
	if c == nil || len(ts) == 0 {
		return ts
	}
	rules := versionStore(c).Rules()
	if len(rules) == 0 {
		return ts
	}
	keys := ruleKeys(rules)
	block := blockStore(c).Rules()
	out := make([]deezer.Track, 0, len(ts))
	seen := map[string]bool{}
	for _, t := range ts {
		if keepID == "" || t.ID != keepID {
			act, e := rules.Decide(versionEnrich(c, t, keys))
			switch act {
			case versions.Drop:
				continue
			case versions.Swap:
				if p, err := versionDescribe(c, e.PreferID); err == nil && !block.BlocksIdentity(p) {
					t = p
				}
			}
		}
		if seen[t.ID] {
			continue
		}
		seen[t.ID] = true
		out = append(out, t)
	}
	return out
}

// versionApply applies rules to the upcoming rows of an endless queue: a row
// to swap gets the preferred track (or goes, when that one is queued already),
// a cover to drop goes. The playing row and the played ones stay. Nothing
// happens to a finite queue or while playback is on another device.
func versionApply(c *deezer.Client, rules versions.Rules) (swapped, removed int) {
	if len(rules) == 0 || routedRemote() != nil {
		return 0, 0
	}
	queueMu.Lock()
	if !engineQ.Source().Endless() {
		queueMu.Unlock()
		return 0, 0
	}
	gen := engineQ.Generation()
	rows := append([]deezer.Track(nil), engineQ.Tracks()[engineQ.Index()+1:]...)
	queueMu.Unlock()

	type op struct {
		drop bool
		with deezer.Track
	}
	ops := map[string]op{}
	keys := ruleKeys(rules)
	block := blockStore(c).Rules()
	for _, t := range rows {
		switch act, e := rules.Decide(versionEnrich(c, t, keys)); act {
		case versions.Drop:
			ops[t.ID] = op{drop: true}
		case versions.Swap:
			if p, err := versionDescribe(c, e.PreferID); err == nil && !block.BlocksIdentity(p) {
				ops[t.ID] = op{with: p}
			}
		}
	}
	if len(ops) == 0 {
		return 0, 0
	}

	queueMu.Lock()
	if !engineQ.Source().Endless() || engineQ.Generation() != gen { // replaced during the lookups
		queueMu.Unlock()
		return 0, 0
	}
	cur := engineQ.Index()
	tracks := engineQ.Tracks()
	present := map[string]bool{}
	if t, ok := engineQ.Current(); ok {
		present[t.ID] = true
	}
	for i := cur + 1; i < len(tracks); i++ {
		if _, ok := ops[tracks[i].ID]; !ok {
			present[tracks[i].ID] = true
		}
	}
	type step struct {
		i    int
		drop bool
		with deezer.Track
	}
	var steps []step
	for i := cur + 1; i < len(tracks); i++ {
		o, ok := ops[tracks[i].ID]
		if !ok {
			continue
		}
		if o.drop || present[o.with.ID] {
			steps = append(steps, step{i: i, drop: true})
			continue
		}
		present[o.with.ID] = true
		steps = append(steps, step{i: i, with: o.with})
	}
	for k := len(steps) - 1; k >= 0; k-- {
		s := steps[k]
		if s.drop {
			if engineQ.Remove(s.i) {
				removed++
			}
		} else if engineQ.Replace(s.i, s.with) {
			swapped++
		}
	}
	queueMu.Unlock()
	if swapped+removed > 0 {
		clearEnginePreload()
		notifyControlState()
	}
	return swapped, removed
}

// ---- webapi.Engine ----

func versionEntryWire(e versions.Entry) webapi.VersionEntry {
	composers := e.Composers
	if composers == nil {
		composers = []string{}
	}
	return webapi.VersionEntry{
		ID: e.ID, SongKey: e.SongKey, Title: e.Title, Mode: string(e.Mode), PreferID: e.PreferID,
		Composers: composers, Enabled: e.Enabled, AddedAt: e.AddedAt.UTC().Format(time.RFC3339),
		Subtitle: e.Subtitle, Image: e.Image,
	}
}

func versionBody(st *versions.Store) webapi.Versions {
	es := st.List()
	out := webapi.Versions{Version: st.Version(), Entries: make([]webapi.VersionEntry, len(es))}
	for i, e := range es {
		out.Entries[i] = versionEntryWire(e)
	}
	return out
}

func versionErr(err error) error {
	switch {
	case errors.Is(err, versions.ErrInvalid):
		return webapi.BadRequestf("that recording is not a version of this song")
	case errors.Is(err, versions.ErrFull):
		return webapi.BadRequestf("the list is full (%d songs)", versions.MaxEntries)
	case errors.Is(err, versions.ErrNotFound):
		return &webapi.StatusError{Code: 404, Err: errors.New("no such versions entry")}
	}
	return err
}

// versionLookupErr is a track that could not be read: logged redacted, a
// generic 502 for the client.
func versionLookupErr(id string, err error) error {
	odlog.Warn("versions: track %s could not be read: %s", id, webapi.Redact(err.Error()))
	return &webapi.StatusError{Code: 502, Err: errors.New("the track could not be looked up on Deezer")}
}

func (e *webEngine) Versions() (webapi.Versions, error) {
	c, err := session()
	if err != nil {
		return webapi.Versions{}, err
	}
	return versionBody(versionStore(c)), nil
}

func (e *webEngine) VersionsAdd(req webapi.VersionAddRequest) (webapi.Versions, error) {
	c, err := session()
	if err != nil {
		return webapi.Versions{}, err
	}
	src, err := versionDescribe(c, req.TrackID)
	if err != nil {
		return webapi.Versions{}, versionLookupErr(req.TrackID, err)
	}
	pref := src
	var original deezer.Track
	switch {
	case req.Mode == string(versions.ModePrefer) && req.PreferID != "" && req.PreferID != req.TrackID:
		if pref, err = versionDescribe(c, req.PreferID); err != nil {
			return webapi.Versions{}, versionLookupErr(req.PreferID, err)
		}
	case req.Mode == string(versions.ModeNoCovers):
		// Made on a cover: the songwriters' own recording is the one kept,
		// and the cover goes like the others.
		if o, ok := versionOriginalOf(c, src); ok {
			original, pref = o, o
		}
	}
	entry, err := versions.NewEntry(versions.Mode(req.Mode), src, pref)
	if err != nil {
		return webapi.Versions{}, versionErr(err)
	}
	st := versionStore(c)
	saved, err := st.Put(entry)
	if err != nil {
		return webapi.Versions{}, versionErr(err)
	}
	// The playing track first: the upcoming rows are then checked against it
	// (a replacement already playing is not queued again).
	var replacement *webapi.VersionTrack
	replaced := false
	if req.Replace != "" {
		if with, ok := versionReplacement(c, saved, src, original); ok {
			w := versionTrackWire(with)
			replacement = &w
			replaced = req.Replace == webapi.ReplaceEngine && versionReplaceCurrent(src.ID, with)
		}
	}
	swapped, removed := versionApply(c, versions.RulesFor(saved))
	out := versionBody(st)
	out.Swapped, out.Removed = swapped, removed
	out.Replacement, out.Replaced = replacement, replaced
	return out, nil
}

func (e *webEngine) VersionsRemove(id string) (webapi.Versions, error) {
	c, err := session()
	if err != nil {
		return webapi.Versions{}, err
	}
	st := versionStore(c)
	if err := st.Remove(id); err != nil {
		return webapi.Versions{}, versionErr(err)
	}
	return versionBody(st), nil
}

func (e *webEngine) VersionsSetEnabled(id string, on bool) (webapi.Versions, error) {
	c, err := session()
	if err != nil {
		return webapi.Versions{}, err
	}
	st := versionStore(c)
	entry, err := st.SetEnabled(id, on)
	if err != nil {
		return webapi.Versions{}, versionErr(err)
	}
	out := versionBody(st)
	if on {
		out.Swapped, out.Removed = versionApply(c, versions.RulesFor(entry))
		out.Version = st.Version()
	}
	return out, nil
}

// ---- GET /api/tracks/{id}/versions ----

func versionTrackWire(t deezer.Track) webapi.VersionTrack {
	main := deezer.Artist{}
	if len(t.Artists) > 0 {
		main = t.Artists[0]
	}
	composers := t.Composers
	if composers == nil {
		composers = []string{}
	}
	return webapi.VersionTrack{
		ID: t.ID, Title: t.Name, ArtistID: main.ID, Artist: t.ArtistLine(), Album: t.AlbumName,
		Image: blocklist.CleanImage(t.ArtworkURL), DurationMS: t.DurationMS,
		Version: t.Version, Label: versions.Label(t), ISRC: t.ISRC,
		Composers: composers, ComposersKnown: t.ComposersKnown,
	}
}

// versionFinder runs the searches of one report and remembers them.
type versionFinder struct {
	c    *deezer.Client
	diag *webapi.VersionDiagnostics
	seen map[string]bool
	all  []deezer.Track
}

// search adds the results of a targeted search (artist + title), falling
// back to a plain one when the targeted syntax finds nothing (a known quirk
// of Deezer's search, see deezer.SearchTracks).
func (f *versionFinder) search(artist, title string) {
	ts, err := versionSearch(f.c, artist, title)
	f.diag.Searches = append(f.diag.Searches, versionQuery(artist, title))
	if err == nil && len(ts) == 0 && artist != "" {
		ts, err = versionSearch(f.c, "", artist+" "+title)
		f.diag.Searches = append(f.diag.Searches, versionQuery("", artist+" "+title))
	}
	if err != nil {
		f.diag.Errors = append(f.diag.Errors, "search: "+webapi.Redact(err.Error()))
		return
	}
	for _, t := range ts {
		if t.ID != "" && !f.seen[t.ID] {
			f.seen[t.ID] = true
			f.all = append(f.all, t)
		}
	}
}

func versionQuery(artist, title string) string {
	if artist == "" {
		return title
	}
	return artist + " / " + title
}

// writtenBy reports that the main artist of t is one of the names.
func writtenBy(t deezer.Track, writers []string) bool {
	if len(t.Artists) == 0 || len(writers) == 0 {
		return false
	}
	name := versions.Names([]string{t.Artists[0].Name})
	for _, w := range writers {
		for _, n := range name {
			if n == w {
				return true
			}
		}
	}
	return false
}

// versionCandidates classifies what the searches found against t: same song
// key only, t itself left out. With lookups, the songwriters of up to
// versionLookupBudget candidates by other artists are read.
func versionCandidates(c *deezer.Client, t deezer.Track, found []deezer.Track, lookups bool, diag *webapi.VersionDiagnostics) []webapi.VersionTrack {
	key := versions.SongKey(t.Name)
	writers := versions.Names(t.Composers)
	var same []deezer.Track
	for _, x := range found {
		if x.ID != t.ID && versions.SongKey(x.Name) == key {
			same = append(same, x)
		}
	}
	if lookups && len(writers) > 0 {
		sem := make(chan struct{}, versionLookupConcurrency)
		var wg sync.WaitGroup
		var mu sync.Mutex
		n := 0
		for i := range same {
			if versions.Relate(t, same[i]) != versions.None || same[i].ComposersKnown || n >= versionLookupBudget {
				continue
			}
			n++
			wg.Add(1)
			sem <- struct{}{}
			go func(i int) {
				defer wg.Done()
				defer func() { <-sem }()
				full, err := versionDescribe(c, same[i].ID)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					diag.Errors = append(diag.Errors, "song.getData "+same[i].ID+": "+webapi.Redact(err.Error()))
					return
				}
				same[i].Composers, same[i].ComposersKnown = full.Composers, full.ComposersKnown
				if same[i].Version == "" {
					same[i].Version = full.Version
				}
			}(i)
		}
		wg.Wait()
		diag.Lookups += n
	}
	out := make([]webapi.VersionTrack, 0, len(same))
	for _, x := range same {
		w := versionTrackWire(x)
		w.Relation = string(versions.Relate(t, x))
		w.Original = versions.WritesOwn(x) || writtenBy(x, writers)
		if w.Original && w.Relation == "" && !versions.Generic(key) {
			// The songwriter's own recording of this title: the song.
			w.Relation = string(versions.Cover)
		}
		out = append(out, w)
	}
	rank := func(v webapi.VersionTrack) int {
		switch {
		case v.Original:
			return 0
		case v.Relation == string(versions.Cover):
			return 1
		case v.Relation == string(versions.Version):
			return 2
		}
		return 3
	}
	sort.SliceStable(out, func(i, j int) bool { return rank(out[i]) < rank(out[j]) })
	if len(out) > versionCandidatesMax {
		out = out[:versionCandidatesMax]
	}
	return out
}

// versionOriginal looks for the songwriters' own recording of t's song: a
// search per songwriter (at most versionWriterSearches), only when t has
// songwriters and is not their own recording.
func versionOriginal(f *versionFinder, t deezer.Track) {
	if versions.WritesOwn(t) || versions.Generic(versions.SongKey(t.Name)) {
		return
	}
	base := versions.BaseTitle(t.Name)
	n := 0
	seen := map[string]bool{}
	for _, w := range t.Composers {
		k := versions.Names([]string{w})
		if len(k) == 0 || seen[k[0]] {
			continue
		}
		seen[k[0]] = true
		if n++; n > versionWriterSearches {
			break
		}
		f.search(w, base)
	}
}

// versionLightAnswer works out the cheap part of a report and caches it
// (unless a search failed): whether t is a cover of a song its songwriters
// recorded themselves, and that recording. The finder is returned so a full
// report can go on searching with it.
func versionLightAnswer(c *deezer.Client, t deezer.Track, diag *webapi.VersionDiagnostics) (lightAnswer, *versionFinder) {
	f := &versionFinder{c: c, diag: diag, seen: map[string]bool{}}
	failed := len(diag.Errors)
	versionOriginal(f, t)
	light := lightAnswer{searches: append([]string(nil), diag.Searches...)}
	own := versionTrackWire(t).ArtistID
	for _, x := range versionCandidates(c, t, f.all, false, diag) {
		if x.Original && x.ArtistID != own {
			x := x
			light.likely, light.original = string(versions.Cover), &x
			break
		}
	}
	if len(diag.Errors) == failed { // a failed search is asked again next time
		versionLight.put(t.ID, light)
	}
	return light, f
}

// versionOriginalOf returns the songwriters' own recording of t's song when
// t is a cover of it: the recording the report names as "original" (the same
// lookups, the same cache). False when t is not known to be a cover, or that
// recording cannot be read.
func versionOriginalOf(c *deezer.Client, t deezer.Track) (deezer.Track, bool) {
	if key := versions.SongKey(t.Name); key == "" || versions.Generic(key) || !t.ComposersKnown {
		return deezer.Track{}, false
	}
	light, cached := versionLight.get(t.ID)
	if !cached {
		diag := webapi.VersionDiagnostics{}
		light, _ = versionLightAnswer(c, t, &diag)
	}
	if light.likely != string(versions.Cover) || light.original == nil {
		return deezer.Track{}, false
	}
	o, err := versionDescribe(c, light.original.ID)
	if err != nil || o.ID == "" || versions.SongKey(o.Name) != versions.SongKey(t.Name) {
		return deezer.Track{}, false
	}
	return o, true
}

// ---- swapping the playing track ----

// What the swap needs from the audio player; variables so tests need no
// audio device.
var (
	versionPlayerState = func() audio.State {
		if p := curPlayer(); p != nil {
			return p.State()
		}
		return audio.Stopped
	}
	// versionStart opens t's stream and plays it from the start.
	versionStart = func(t deezer.Track) bool {
		c, p := curClient(), curPlayer()
		if c == nil || p == nil {
			return false
		}
		return enginePlayResolved(c, p, t)
	}
	// versionHalt lets go of the paused stream (its listen is recorded).
	versionHalt = func() {
		if p := curPlayer(); p != nil {
			noteTrackTransition(p)
			p.Stop()
		}
	}
)

// versionReplaceCurrent swaps the playing track, when it is still oldID, for
// t: the queue row is replaced in place (queue.ReplaceCurrent), so the rest
// of the queue, its order, its source and the history stay. Playing (or
// loading), t starts from the beginning; paused (or a restored session not
// started yet), t is shown paused at 0:00 and opens on the next play, the way
// a restored session does. A stopped player, an episode, or playback on
// another device is left alone. When t cannot be started the row goes back
// and the old track plays on. The usual state events follow.
func versionReplaceCurrent(oldID string, t deezer.Track) bool {
	if routedRemote() != nil || oldID == "" || t.ID == "" || t.ID == oldID {
		return false
	}
	if playing, kind := currentTrackSnapshot(); playing.ID != oldID || kind != "" {
		return false
	}
	_, restored := pendingResume()
	state := versionPlayerState()
	paused := restored || state == audio.Paused
	if !paused && state != audio.Playing && state != audio.Loading {
		return false
	}
	seq := playSeq.Add(1) // like any user play: an auto-advance in flight drops its result
	queueMu.Lock()
	old, _ := engineQ.Current()
	ok := engineQ.ReplaceCurrent(oldID, t)
	queueMu.Unlock()
	if !ok {
		return false
	}
	if paused {
		versionHalt()
		clearPreloadedTrack()
		pendMu.Lock()
		pending = &resumePending{track: t, seq: seq, inQueue: true}
		pendMu.Unlock()
		setCurrentTrack(t) // notifies
		kickResume()
		return true
	}
	if !versionStart(t) {
		queueMu.Lock()
		engineQ.ReplaceCurrent(t.ID, old)
		queueMu.Unlock()
		notifyControlState()
		return false
	}
	kickResume()
	return true
}

// versionReplacement is what entry plays instead of src, the track it was
// made on: the preferred recording, or for "no covers" made on a cover the
// songwriters' own recording (original, when known). False when src stays,
// or the replacement cannot be read or is on the Not for me list.
func versionReplacement(c *deezer.Client, entry versions.Entry, src, original deezer.Track) (deezer.Track, bool) {
	act, e := versions.RulesFor(entry).Decide(src)
	var with deezer.Track
	switch act {
	case versions.Swap:
		p, err := versionDescribe(c, e.PreferID)
		if err != nil {
			return deezer.Track{}, false
		}
		with = p
	case versions.Drop:
		with = original
	}
	if with.ID == "" || with.ID == src.ID || blockStore(c).Rules().BlocksIdentity(with) {
		return deezer.Track{}, false
	}
	return with, true
}

func (e *webEngine) TrackVersions(trackID string, candidates bool) (webapi.TrackVersions, error) {
	c, err := session()
	if err != nil {
		return webapi.TrackVersions{}, err
	}
	diag := webapi.VersionDiagnostics{Roles: map[string][]string{}, Searches: []string{}, Errors: []string{}, SongDataFields: []string{}}
	known := blockKnownTrack(trackID)
	if known.Name != "" {
		w := versionTrackWire(known)
		diag.Engine = &w
	}
	t := known
	facts, ferr := versionSongFacts(c, trackID)
	if ferr == nil {
		t = facts.Track
		versionTracks.put(t)
		diag.SongDataFields = facts.Keys
		diag.ContributorsShape = facts.ContributorsShape
		if facts.Roles != nil {
			diag.Roles = facts.Roles
		}
		diag.LyricsID = facts.LyricsID
		if t.AlbumName == "" {
			t.AlbumName = known.AlbumName
		}
	} else {
		diag.Errors = append(diag.Errors, "song.getData: "+webapi.Redact(ferr.Error()))
		if known.Name == "" {
			return webapi.TrackVersions{}, versionLookupErr(trackID, ferr)
		}
	}
	if !t.ComposersKnown && known.ComposersKnown {
		// Flow sent songwriters that song.getData did not.
		t.Composers, t.ComposersKnown = known.Composers, true
	}

	key := versions.SongKey(t.Name)
	out := webapi.TrackVersions{Track: versionTrackWire(t), SongKey: key, Generic: versions.Generic(key)}
	if entry, ok := versionStore(c).For(t); ok {
		w := versionEntryWire(entry)
		out.Rule = &w
	}
	if versions.Label(t) != "" && !out.Generic {
		out.Likely = string(versions.Version)
	}
	if key == "" || out.Generic {
		out.Diagnostics = diag
		return out, nil
	}

	// The cheap part (cached): is this a cover of a song its songwriters
	// recorded themselves?
	light, cached := versionLight.get(trackID)
	var found []deezer.Track
	if !cached || candidates {
		var f *versionFinder
		light, f = versionLightAnswer(c, t, &diag)
		if candidates {
			if len(t.Artists) > 0 {
				f.search(t.Artists[0].Name, versions.BaseTitle(t.Name))
			}
			f.search("", versions.BaseTitle(t.Name))
			found = f.all
		}
	} else {
		diag.Searches = append(diag.Searches, light.searches...)
	}
	if light.likely != "" {
		out.Likely, out.Original = light.likely, light.original
	}
	if candidates {
		out.Candidates = versionCandidates(c, t, found, true, &diag)
	}
	out.Diagnostics = diag
	return out, nil
}

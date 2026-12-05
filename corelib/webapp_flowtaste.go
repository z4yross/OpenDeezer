//go:build webapp

package main

// The Comfy and Discover modes of the varied Flow (docs/flow-modes.md).
//
// This file holds what the modes need from the engine:
//   - the taste of each user (flowmix.Taste): the session's, and each Family
//     profile's that a profile lane plays. Built in the background from
//     durable signals read from Deezer (tasteSignals), cached in memory and on
//     disk (<config dir>/flowtaste-<user id>.json), rebuilt when older than
//     flowmix.TasteMaxAge or when the mixes' seeds changed (and then stayed so
//     for tasteSeedSettle), and patched at once on a Keep / un-Keep
//     (tasteKept), patches that survive a rebuild running meanwhile. Nothing
//     ever waits for a taste: a lane uses what is known, and a Comfy
//     flow/profile lane without one plays as sent until it is ready;
//   - the implicit feedback (flowmix.Feedback, <config dir>/flowfeedback-<user
//     id>.json): songs played from Flow or a mix, unless off the record, as
//     audio actually heard (seeks left out), through listenFeedback and
//     noteSeek (services.go);
//   - fetching a lane in a mode (laneJob.run): Discover filters what the lane
//     sends; Comfy filters a flow/profile lane's Flow (more pages when short,
//     plus the known core) and plays a seeds lane from the seeds' own top
//     tracks instead of radios.
//
// No lock of this file is held while Deezer is asked or a file is read.

import (
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/flowmix"
	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
)

const (
	// tastePlaylists, tastePlaylistTracks bound the playlists read.
	tastePlaylists      = 10
	tastePlaylistTracks = 300
	// tasteSeedSettle: seeds edited are only built into the taste once they
	// stayed the same this long (an editing session is one rebuild).
	tasteSeedSettle = 30 * time.Second
	// tasteRetry: a failed build is not tried again before.
	tasteRetry = time.Minute
	// tastePatchMax bounds the Keep patches remembered for a rebuild.
	tastePatchMax = 500
	// laneTopTTL, laneTopMax: the artists' top tracks cached for Comfy seeds;
	// a failed lookup is remembered for laneTopFailTTL.
	laneTopTTL     = 6 * time.Hour
	laneTopFailTTL = 10 * time.Minute
	laneTopMax     = 300
	// laneTrackMax: seed tracks looked up, cached.
	laneTrackMax = 500
)

var (
	// tasteSignals reads the durable signals of a user: the session's own
	// (uid == c.UserID(), with the mixes' seeds) or a Family profile's. A
	// variable so tests need no network.
	tasteSignals = loadTasteSignals
	// tasteRelated lists an artist's related artists (the adjacent set).
	tasteRelated = func(c *deezer.Client, id string) ([]deezer.Artist, error) { return c.ArtistRelated(id) }
	// tastePace separates the requests of a build, so a build does not burst
	// against Deezer (tests set 0).
	tastePace = 150 * time.Millisecond
	// laneArtistTop, laneTrack: a Comfy seeds lane's sources (tests).
	laneArtistTop = func(c *deezer.Client, id string) ([]deezer.Track, error) { return c.ArtistTop(id) }
	laneTrack     = func(c *deezer.Client, id string) (deezer.Track, error) { return c.Track(id) }
	// feedbackNow is the feedback's wall clock (tests).
	feedbackNow = time.Now

	tasteMu    sync.Mutex
	tasteSlots = map[string]*tasteSlot{} // by user id
	// tasteBuilds counts the builds in flight (tests wait for them).
	tasteBuilds sync.WaitGroup

	feedbackMu    sync.Mutex
	feedbackStore = map[string]*flowmix.Feedback{} // by file path (or "memory|uid")

	// listenStamp is the playing song as the feedback sees it: whether it
	// plays from Flow or a mix, and how much of it was heard before the last
	// seek (see noteSeek).
	listenStamp struct {
		sync.Mutex
		id       string
		flow     bool
		started  time.Time
		segStart int64 // position where the current stretch of listening began
		heard    int64 // ms heard before it
	}

	laneTopMu  sync.Mutex
	laneTops   = map[string]laneTopEntry{}
	laneTracks = map[string]deezer.Track{}
)

type laneTopEntry struct {
	ts     []deezer.Track
	at     time.Time
	failed bool
}

// tasteSlot is the taste of one user and its build.
type tasteSlot struct {
	taste   *flowmix.Taste
	loading bool          // the disk cache is being read (once)
	loaded  bool          // it was
	done    chan struct{} // non-nil while a build runs; closed when it ends
	// The seeds signature seen differing from the taste's, and since when.
	pendingSeeds string
	pendingAt    time.Time
	lastFail     time.Time
	// patches are the Keeps since the oldest build still running: a build
	// that read the Kept list before them would undo them.
	patches []keptPatch
}

type keptPatch struct {
	t  deezer.Track
	on bool
	at time.Time
}

func init() {
	// recordListen (services.go) reports every song that stops playing, and
	// every seek passes by noteSeek: what the feedback needs.
	listenFeedback = feedbackListen
	noteSeek = feedbackSeek
}

// feedbackStampTrack starts the feedback's account of a song that starts
// (engineTrackStarted): it counts only when the queue plays Flow or a mix.
func feedbackStampTrack(t deezer.Track) {
	queueMu.Lock()
	kind := engineQ.Source().Kind
	queueMu.Unlock()
	listenStamp.Lock()
	defer listenStamp.Unlock()
	listenStamp.id = t.ID
	listenStamp.flow = !t.Episode && (kind == queue.SourceFlowLanes || kind == queue.SourceFlow)
	listenStamp.started = feedbackNow()
	listenStamp.segStart, listenStamp.heard = 0, 0
}

// feedbackSeek is noteSeek: the stretch heard before a seek counts, the jump
// does not.
func feedbackSeek(fromMS, toMS int64) {
	listenStamp.Lock()
	defer listenStamp.Unlock()
	if d := fromMS - listenStamp.segStart; d > 0 {
		listenStamp.heard += d
	}
	listenStamp.segStart = toMS
}

// feedbackListen is listenFeedback. It runs on recordListen's goroutine
// before the next song is stamped; the store is written off it.
func feedbackListen(t deezer.Track, kind string, positionMS int64) {
	if kind != "" || t.ID == "" {
		return // episodes are not music taste
	}
	listenStamp.Lock()
	ok := listenStamp.id == t.ID && listenStamp.flow
	heard := listenStamp.heard
	if d := positionMS - listenStamp.segStart; d > 0 {
		heard += d
	}
	// Never more than the time since it started: covers a seek no hook saw
	// (a restored position) and a seek that landed before the stamp.
	if wall := feedbackNow().Sub(listenStamp.started).Milliseconds() + 1000; heard > wall {
		heard = wall
	}
	listenStamp.Unlock()
	if !ok {
		return // not played from Flow or a mix: says nothing of the modes
	}
	c := curClient()
	if c == nil {
		return
	}
	go func() {
		if fb := feedbackFor(c); fb != nil {
			fb.Record(t, heard)
		}
	}()
}

// tastePath is where a user's taste is cached; "" keeps it in memory. A
// variable for tests.
var tastePath = tasteFilePath

func tasteFilePath(uid string) string {
	dir, _ := config.Dir()
	name, ok := flowmix.TasteFileName(uid)
	if !ok || dir == "" {
		return ""
	}
	return filepath.Join(dir, name)
}

// feedbackFor is the feedback store of the session's user.
func feedbackFor(c *deezer.Client) *flowmix.Feedback {
	dir, _ := config.Dir()
	uid := mixUserID(c)
	path, key := "", "memory|"+uid
	if name, ok := flowmix.FeedbackFileName(uid); ok && dir != "" {
		path = filepath.Join(dir, name)
		key = path
	}
	feedbackMu.Lock()
	defer feedbackMu.Unlock()
	if f := feedbackStore[key]; f != nil {
		return f
	}
	f, err := flowmix.OpenFeedback(path)
	if err != nil {
		odlog.Warn("flow feedback: could not read %s: %v", filepath.Base(path), err)
	}
	feedbackStore[key] = f
	return f
}

// mixSeeds lists the seeds of every saved mix of the session's user, and a
// signature of them that changes when they do.
func mixSeeds(c *deezer.Client) (artists, tracks []flowmix.Seed, sig string) {
	seenA, seenT := map[string]bool{}, map[string]bool{}
	for _, m := range mixStore(c).List() {
		for _, l := range m.Lanes {
			for _, s := range l.Artists {
				if !seenA[s.ID] {
					seenA[s.ID] = true
					artists = append(artists, s)
				}
			}
			for _, s := range l.Tracks {
				if !seenT[s.ID] {
					seenT[s.ID] = true
					tracks = append(tracks, s)
				}
			}
		}
	}
	keys := make([]string, 0, len(seenA)+len(seenT))
	for id := range seenA {
		keys = append(keys, "a"+id)
	}
	for id := range seenT {
		keys = append(keys, "t"+id)
	}
	sort.Strings(keys)
	return artists, tracks, strings.Join(keys, ",")
}

// tasteFor returns the taste of user uid (the session's, or a Family
// profile's) as it is now, nil while none is known, and starts a build in
// the background when there is none, it is stale, or (for the session) the
// seeds changed and settled. It never waits for Deezer.
func tasteFor(c *deezer.Client, uid string) *flowmix.Taste {
	session := uid == c.UserID()
	seeds := ""
	if session {
		_, _, seeds = mixSeeds(c)
	}
	tasteMu.Lock()
	slot := tasteSlots[uid]
	if slot == nil {
		slot = &tasteSlot{}
		tasteSlots[uid] = slot
	}
	if !slot.loaded && !slot.loading {
		// The disk cache, read once, without the lock.
		slot.loading = true
		tasteMu.Unlock()
		var disk *flowmix.Taste
		if p := tastePath(uid); p != "" {
			disk, _ = flowmix.LoadTaste(p)
		}
		tasteMu.Lock()
		slot.loading, slot.loaded = false, true
		if slot.taste == nil && disk != nil {
			slot.taste = disk
		}
	}
	now := lanesNow()
	due := slot.taste == nil || slot.taste.Stale(now)
	if session && slot.taste != nil && slot.taste.Seeds != seeds {
		if slot.pendingSeeds != seeds {
			slot.pendingSeeds, slot.pendingAt = seeds, now
		}
		due = due || now.Sub(slot.pendingAt) >= tasteSeedSettle
	}
	if due && !slot.loading && slot.done == nil && now.Sub(slot.lastFail) > tasteRetry {
		slot.done = make(chan struct{})
		tasteBuilds.Add(1)
		go tasteBuild(c, uid, seeds, now, slot.done, tasteSignals, tasteRelated)
	}
	t := slot.taste
	tasteMu.Unlock()
	return t
}

// tasteBuild builds a taste and publishes it, with the Keeps made while it
// ran applied on top.
func tasteBuild(c *deezer.Client, uid, seeds string, started time.Time, done chan struct{},
	signals func(*deezer.Client, string) (flowmix.Signals, error),
	related func(*deezer.Client, string) ([]deezer.Artist, error)) {
	defer tasteBuilds.Done()
	defer close(done)
	sig, err := signals(c, uid)
	var t *flowmix.Taste
	if err == nil {
		t = flowmix.BuildTaste(sig, lanesNow())
		sig.Related = map[string][]deezer.Artist{}
		for _, k := range t.TopArtists(flowmix.AdjacentFrom) {
			id, ok := strings.CutPrefix(k, "id:")
			if !ok {
				continue
			}
			tasteSleep()
			if rel, rerr := related(c, id); rerr == nil {
				sig.Related[k] = rel
			}
		}
		t = flowmix.BuildTaste(sig, lanesNow())
		t.Seeds = seeds
		odlog.Info("flow taste: built for %s: %d familiar artists, %d kept tracks", tasteWho(c, uid), t.Familiar(), len(sig.Kept))
	} else {
		odlog.Warn("flow taste: %s: %v", tasteWho(c, uid), err)
	}
	tasteMu.Lock()
	slot := tasteSlots[uid]
	if slot == nil || slot.done != done {
		tasteMu.Unlock()
		return
	}
	slot.done = nil
	if t == nil {
		slot.lastFail = lanesNow()
		tasteMu.Unlock()
		return
	}
	// Keeps made after the build started may be missing from what it read.
	var keep []keptPatch
	for _, p := range slot.patches {
		if !p.at.Before(started) {
			t = t.WithKept(p.t, p.on)
			keep = append(keep, p)
		}
	}
	slot.patches = keep
	slot.taste = t
	tasteMu.Unlock()
	tasteSave(uid)
}

var (
	// tasteSaveLocks serialise the writes of one user's taste file.
	tasteSaveMu    sync.Mutex
	tasteSaveLocks = map[string]*sync.Mutex{}
	// tasteSaves counts the saves in flight (tests wait for them).
	tasteSaves sync.WaitGroup
)

// tasteSave writes the user's taste to its cache file in the background.
// Writes of one user run one at a time, and each writes the taste as it is
// when its turn comes, so the file only ever moves forward: an older taste
// never lands after a newer one.
func tasteSave(uid string) {
	tasteSaves.Add(1)
	go func() {
		defer tasteSaves.Done()
		p := tastePath(uid)
		if p == "" {
			return
		}
		tasteSaveMu.Lock()
		l := tasteSaveLocks[uid]
		if l == nil {
			l = &sync.Mutex{}
			tasteSaveLocks[uid] = l
		}
		tasteSaveMu.Unlock()
		l.Lock()
		defer l.Unlock()
		tasteMu.Lock()
		var t *flowmix.Taste
		if slot := tasteSlots[uid]; slot != nil {
			t = slot.taste
		}
		tasteMu.Unlock()
		if t == nil {
			return
		}
		if err := flowmix.SaveTaste(p, t); err != nil {
			odlog.Debug("flow taste: save: %v", err)
		}
	}()
}

func tasteWho(c *deezer.Client, uid string) string {
	if uid == c.UserID() {
		return "the session"
	}
	return "a profile"
}

// tasteSleep paces a build (see tastePace).
func tasteSleep() {
	if tastePace > 0 {
		time.Sleep(tastePace)
	}
}

// loadTasteSignals reads a user's durable signals. Each signal that fails is
// logged and left out; only a user whose Kept tracks cannot be listed fails
// (a model of nothing would be worse than the last one).
func loadTasteSignals(c *deezer.Client, uid string) (flowmix.Signals, error) {
	var sig flowmix.Signals
	src := c
	if uid != c.UserID() {
		pc, err := laneProfileClient(c, uid)
		if err != nil {
			return sig, err
		}
		src = pc
	}
	kept, err := src.Favorites()
	if err != nil {
		return sig, err
	}
	sig.Kept = kept
	tasteSleep()
	if a, err := src.FavoriteArtists(); err == nil {
		sig.FavArtists = a
	} else {
		odlog.Debug("flow taste: favorite artists: %v", err)
	}
	tasteSleep()
	if albums, err := src.FavoriteAlbums(); err == nil {
		for _, al := range albums {
			if len(al.Artists) > 0 {
				sig.AlbumArtists = append(sig.AlbumArtists, al.Artists[0])
			}
		}
	} else {
		odlog.Debug("flow taste: saved albums: %v", err)
	}
	tasteSleep()
	if pls, err := src.Playlists(); err == nil {
		for i, p := range pls {
			if i >= tastePlaylists {
				break
			}
			tasteSleep()
			ts, err := src.PlaylistTracks(p.ID)
			if err != nil {
				continue
			}
			if len(ts) > tastePlaylistTracks {
				ts = ts[:tastePlaylistTracks]
			}
			sig.PlaylistTracks = append(sig.PlaylistTracks, ts...)
		}
	} else {
		odlog.Debug("flow taste: playlists: %v", err)
	}
	tasteSleep()
	if top, err := src.UserTopTracks(); err == nil {
		sig.TopTracks = top
	} else {
		odlog.Debug("flow taste: top tracks (public profiles only): %v", err)
	}
	if uid == c.UserID() {
		sig.SeedArtists, sig.SeedTracks, _ = mixSeeds(c)
	}
	sig.Blocked = map[string]bool{}
	for id := range blockStore(c).Rules().Artists {
		sig.Blocked["id:"+id] = true
	}
	return sig, nil
}

// tasteKept patches the session's taste after a Keep (on) or an un-Keep, so
// Discover stops (or starts) sending the track at once. The patch is kept
// while a rebuild runs (it may have read the Kept list before) and saved.
func tasteKept(c *deezer.Client, t deezer.Track, on bool) {
	uid := c.UserID()
	tasteMu.Lock()
	slot := tasteSlots[uid]
	if slot == nil {
		tasteMu.Unlock()
		return
	}
	if slot.done != nil {
		slot.patches = append(slot.patches, keptPatch{t: t, on: on, at: lanesNow()})
		if over := len(slot.patches) - tastePatchMax; over > 0 {
			slot.patches = append([]keptPatch(nil), slot.patches[over:]...)
		}
	}
	patched := slot.taste != nil
	if patched {
		slot.taste = slot.taste.WithKept(t, on)
	}
	tasteMu.Unlock()
	if patched {
		tasteSave(uid)
	}
}

// tasteWarm starts building the tastes a Comfy mix will need (the session's,
// and its profile lanes'), so its first refills find them ready.
func tasteWarm(c *deezer.Client, m flowmix.Mix) {
	if m.EffectiveMode() != flowmix.ModeComfy {
		return
	}
	tasteFor(c, c.UserID())
	for _, l := range m.Lanes {
		if l.Kind == flowmix.KindProfile && l.ProfileID != c.UserID() {
			tasteFor(c, l.ProfileID)
		}
	}
}

// laneJudge is the judge of one lane fetch, with the tastes known now.
func laneJudge(c *deezer.Client, l flowmix.Lane, mode flowmix.Mode, level, step int) flowmix.Judge {
	tv := flowmix.Tastes{tasteFor(c, c.UserID())}
	if l.Kind == flowmix.KindProfile && l.ProfileID != c.UserID() {
		tv = append(tv, tasteFor(c, l.ProfileID))
	}
	return flowmix.Judge{Mode: mode, Taste: tv, Feedback: feedbackFor(c), Now: lanesNow(), Level: level, Rotate: step}
}

// laneArtistTopCached is an artist's top tracks, cached for laneTopTTL (a
// failure for laneTopFailTTL).
func laneArtistTopCached(c *deezer.Client, id string) []deezer.Track {
	now := lanesNow()
	laneTopMu.Lock()
	if e, ok := laneTops[id]; ok {
		ttl := laneTopTTL
		if e.failed {
			ttl = laneTopFailTTL
		}
		if now.Sub(e.at) < ttl {
			laneTopMu.Unlock()
			return e.ts
		}
	}
	laneTopMu.Unlock()
	ts, err := laneArtistTop(c, id)
	if err != nil {
		odlog.Debug("flow mix: top tracks of %s: %v", id, err)
	}
	laneTopMu.Lock()
	defer laneTopMu.Unlock()
	if len(laneTops) >= laneTopMax {
		for k, e := range laneTops {
			if now.Sub(e.at) >= laneTopTTL || e.failed {
				delete(laneTops, k)
			}
		}
		if len(laneTops) >= laneTopMax {
			laneTops = map[string]laneTopEntry{}
		}
	}
	laneTops[id] = laneTopEntry{ts: ts, at: now, failed: err != nil}
	return ts
}

// laneSeedTrack is a seed track, looked up once.
func laneSeedTrack(c *deezer.Client, id string) (deezer.Track, bool) {
	laneTopMu.Lock()
	t, ok := laneTracks[id]
	laneTopMu.Unlock()
	if ok {
		return t, true
	}
	t, err := laneTrack(c, id)
	if err != nil || t.ID == "" {
		return deezer.Track{}, false
	}
	laneTopMu.Lock()
	if len(laneTracks) >= laneTrackMax {
		laneTracks = map[string]deezer.Track{}
	}
	laneTracks[id] = t
	laneTopMu.Unlock()
	return t, true
}

// comfySeedLists are the own tracks of the seeds a Comfy seeds fetch uses:
// a seed artist's top tracks; a seed track, then its artist's top tracks.
func comfySeedLists(c *deezer.Client, l flowmix.Lane, seeds []int) [][]deezer.Track {
	lists := make([][]deezer.Track, 0, len(seeds))
	for _, i := range seeds {
		artist, id := seedAt(l, i)
		if id == "" {
			continue
		}
		if artist {
			lists = append(lists, laneArtistTopCached(c, id))
			continue
		}
		t, ok := laneSeedTrack(c, id)
		if !ok {
			continue
		}
		list := []deezer.Track{t}
		if len(t.Artists) > 0 && t.Artists[0].ID != "" {
			for _, x := range laneArtistTopCached(c, t.Artists[0].ID) {
				if x.ID != t.ID {
					list = append(list, x)
				}
			}
		}
		lists = append(lists, list)
	}
	return lists
}

// run fetches the lane in its mode and passes the batch through the "not for
// me" list and the versions preference (both may look things up), then the
// judge. No lock is held.
func (j *laneJob) run(c *deezer.Client) {
	filter := func(ts []deezer.Track) []deezer.Track { return versionFilter(c, blockFilter(c, ts, ""), "") }
	if j.mode != flowmix.ModeComfy {
		ts, err := laneFetch(c, j.lane, j.step)
		if err != nil {
			j.err = err
			return
		}
		j.fetched = len(ts)
		judge := laneJudge(c, j.lane, flowmix.ModeDiscover, j.level, j.step)
		j.ts = judge.Discover(filter(ts))
		return
	}
	judge := laneJudge(c, j.lane, flowmix.ModeComfy, j.level, j.step)
	if j.fresh {
		j.level = flowmix.StartLevel(flowmix.ModeComfy, j.lane.Kind, judge.Taste)
		judge.Level = j.level
	}
	if j.lane.Kind == flowmix.KindSeeds {
		seeds, round := flowmix.ComfySeedPlan(len(j.lane.Artists)+len(j.lane.Tracks), j.step)
		lists := comfySeedLists(c, j.lane, seeds)
		for _, l := range lists {
			j.fetched += len(l)
		}
		j.ts = filter(judge.ComfySeeds(lists, round))
		return
	}
	if judge.Passthrough() {
		// No taste yet (it is being built) or none at all: Comfy cannot tell
		// familiar from unknown, so the lane plays as sent (minus skipped and
		// cooled-down tracks) until it can.
		ts, err := laneFetch(c, j.lane, j.step)
		if err != nil {
			j.err = err
			return
		}
		j.fetched = len(ts)
		for _, t := range filter(ts) {
			// A few at a time: enough to keep playing, not a stock of unknown
			// tracks that would still play once the taste is ready.
			if !judge.Out(t) && len(j.ts) < flowmix.MaxRun {
				j.ts = append(j.ts, t)
			}
		}
		return
	}
	var fam, adj []deezer.Track
	var vibe []string
	seen := map[string]bool{}
	vibeSeen := map[string]bool{}
	for page := 0; page < flowmix.ComfyMaxPages && len(fam) < flowmix.ComfyWant; page++ {
		raw, err := laneFetch(c, j.lane, j.step)
		if err != nil {
			if page == 0 {
				j.err = err
				return
			}
			break
		}
		j.fetched += len(raw)
		if len(raw) == 0 {
			break
		}
		f, a, v := judge.ComfySplit(filter(raw))
		for _, t := range f {
			if !seen[t.ID] {
				seen[t.ID] = true
				fam = append(fam, t)
			}
		}
		for _, t := range a {
			if !seen[t.ID] {
				seen[t.ID] = true
				adj = append(adj, t)
			}
		}
		for _, k := range v {
			if !vibeSeen[k] {
				vibeSeen[k] = true
				vibe = append(vibe, k)
			}
		}
	}
	anyArtist := j.level >= flowmix.ComfyAnyCoreFrom && len(fam) < flowmix.RelaxBelow
	core := filter(judge.ComfyCore(vibe, seen, anyArtist))
	j.ts = judge.ComfyAssemble(fam, core, adj)
}

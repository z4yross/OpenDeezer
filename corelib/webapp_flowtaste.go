//go:build webapp

package main

// The Comfy and Discover modes of the varied Flow (docs/flow-modes.md).
//
// This file holds what the modes need from the engine:
//   - the taste of each user (flowmix.Taste): the session's, and each Family
//     profile's that a profile lane plays. Built from durable signals read
//     from Deezer (tasteSignals), cached in memory and on disk
//     (<config dir>/flowtaste-<user id>.json), rebuilt in the background when
//     older than flowmix.TasteMaxAge or when the mixes' seeds change, and
//     patched at once on a Keep / un-Keep (tasteKept);
//   - the implicit feedback (flowmix.Feedback, <config dir>/flowfeedback-<user
//     id>.json): every song that stops playing, unless it is off the record,
//     through listenFeedback (services.go);
//   - fetching a lane in a mode (laneJob.run): Discover filters what the lane
//     sends; Comfy filters a flow/profile lane's Flow (more pages when short,
//     plus the known core) and plays a seeds lane from the seeds' own top
//     tracks instead of radios.
//
// No lock of this file is held while Deezer is asked.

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
)

const (
	// tasteWait bounds how long a Comfy lane waits for a first taste.
	tasteWait = 20 * time.Second
	// tastePlaylists, tastePlaylistTracks bound the playlists read.
	tastePlaylists      = 10
	tastePlaylistTracks = 300
	// laneTopTTL, laneTopMax: the artists' top tracks cached for Comfy seeds.
	laneTopTTL = 6 * time.Hour
	laneTopMax = 300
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
	// laneArtistTop, laneTrack: a Comfy seeds lane's sources (tests).
	laneArtistTop = func(c *deezer.Client, id string) ([]deezer.Track, error) { return c.ArtistTop(id) }
	laneTrack     = func(c *deezer.Client, id string) (deezer.Track, error) { return c.Track(id) }

	tasteMu    sync.Mutex
	tasteSlots = map[string]*tasteSlot{} // by user id
	// tasteBuilds counts the builds in flight (tests wait for them).
	tasteBuilds sync.WaitGroup

	feedbackMu    sync.Mutex
	feedbackStore = map[string]*flowmix.Feedback{} // by file path (or "memory|uid")

	laneTopMu  sync.Mutex
	laneTops   = map[string]laneTopEntry{}
	laneTracks = map[string]deezer.Track{}
)

type laneTopEntry struct {
	ts []deezer.Track
	at time.Time
}

// tasteSlot is the taste of one user and its build.
type tasteSlot struct {
	taste    *flowmix.Taste
	loaded   bool          // the disk cache was read
	done     chan struct{} // non-nil while a build runs; closed when it ends
	seeds    string        // the seeds the taste was built with (session only)
	lastFail time.Time
}

func init() {
	// recordListen (services.go) reports every song that stops playing.
	listenFeedback = func(t deezer.Track, kind string, playedMS int64) {
		if kind != "" || t.ID == "" {
			return // episodes are not music taste
		}
		if c := curClient(); c != nil {
			if fb := feedbackFor(c); fb != nil {
				fb.Record(t, playedMS)
			}
		}
	}
}

// tastePath is where a user's taste is cached; "" keeps it in memory.
func tastePath(uid string) string {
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
// profile's), starting a build when there is none, it is stale or (for the
// session) the seeds changed. With wait, a caller that has no taste at all
// waits for the build, up to tasteWait. nil while none is known.
func tasteFor(c *deezer.Client, uid string, wait bool) *flowmix.Taste {
	session := uid == c.UserID()
	seeds := ""
	if session {
		_, _, seeds = mixSeeds(c)
	}
	now := lanesNow()
	tasteMu.Lock()
	slot := tasteSlots[uid]
	if slot == nil {
		slot = &tasteSlot{}
		tasteSlots[uid] = slot
	}
	if !slot.loaded {
		slot.loaded = true
		if p := tastePath(uid); p != "" {
			if t, err := flowmix.LoadTaste(p); err == nil {
				slot.taste = t
				slot.seeds = seeds // the file does not say; the next stale build catches up
			}
		}
	}
	due := slot.taste == nil || slot.taste.Stale(now) || (session && slot.seeds != seeds)
	// A failed build is not retried at once by every refill.
	if due && slot.done == nil && now.Sub(slot.lastFail) > lanesLaneRetry {
		slot.done = make(chan struct{})
		tasteBuilds.Add(1)
		go tasteBuild(c, uid, seeds, slot.done, tasteSignals, tasteRelated)
	}
	t, done := slot.taste, slot.done
	tasteMu.Unlock()
	if t != nil || !wait || done == nil {
		return t
	}
	select {
	case <-done:
	case <-time.After(tasteWait):
	}
	tasteMu.Lock()
	defer tasteMu.Unlock()
	return slot.taste
}

// tasteBuild builds a taste and publishes it.
func tasteBuild(c *deezer.Client, uid, seeds string, done chan struct{},
	signals func(*deezer.Client, string) (flowmix.Signals, error),
	related func(*deezer.Client, string) ([]deezer.Artist, error)) {
	defer tasteBuilds.Done()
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
			if rel, rerr := related(c, id); rerr == nil {
				sig.Related[k] = rel
			}
		}
		t = flowmix.BuildTaste(sig, lanesNow())
		if p := tastePath(uid); p != "" {
			if serr := flowmix.SaveTaste(p, t); serr != nil {
				odlog.Debug("flow taste: save: %v", serr)
			}
		}
		odlog.Info("flow taste: built for %s: %d familiar artists, %d kept tracks", tasteWho(c, uid), t.Familiar(), len(sig.Kept))
	} else {
		odlog.Warn("flow taste: %s: %v", tasteWho(c, uid), err)
	}
	tasteMu.Lock()
	if slot := tasteSlots[uid]; slot != nil && slot.done == done {
		if t != nil {
			slot.taste, slot.seeds = t, seeds
		} else {
			slot.lastFail = lanesNow()
		}
		slot.done = nil
	}
	tasteMu.Unlock()
	close(done)
}

func tasteWho(c *deezer.Client, uid string) string {
	if uid == c.UserID() {
		return "the session"
	}
	return "a profile"
}

// loadTasteSignals reads a user's durable signals. Each signal that fails is
// logged and left out; only a session that cannot even list its Kept tracks
// fails (a model of nothing would be worse than the last one).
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
	if a, err := src.FavoriteArtists(); err == nil {
		sig.FavArtists = a
	} else {
		odlog.Debug("flow taste: favorite artists: %v", err)
	}
	if albums, err := src.FavoriteAlbums(); err == nil {
		for _, al := range albums {
			if len(al.Artists) > 0 {
				sig.AlbumArtists = append(sig.AlbumArtists, al.Artists[0])
			}
		}
	} else {
		odlog.Debug("flow taste: saved albums: %v", err)
	}
	if pls, err := src.Playlists(); err == nil {
		for i, p := range pls {
			if i >= tastePlaylists {
				break
			}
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
// Discover stops (or starts) sending the track at once.
func tasteKept(c *deezer.Client, t deezer.Track, on bool) {
	tasteMu.Lock()
	defer tasteMu.Unlock()
	if slot := tasteSlots[c.UserID()]; slot != nil && slot.taste != nil {
		slot.taste = slot.taste.WithKept(t, on)
	}
}

// laneJudge is the judge of one lane fetch. A Comfy flow/profile lane waits
// for a first taste (it cannot tell familiar from unknown without one); a
// Comfy seeds lane and a Discover lane take what is known.
func laneJudge(c *deezer.Client, l flowmix.Lane, mode flowmix.Mode, level int) flowmix.Judge {
	wait := mode == flowmix.ModeComfy && l.Kind != flowmix.KindSeeds
	tv := flowmix.Tastes{tasteFor(c, c.UserID(), wait)}
	if l.Kind == flowmix.KindProfile && l.ProfileID != c.UserID() {
		tv = append(tv, tasteFor(c, l.ProfileID, wait))
	}
	return flowmix.Judge{Mode: mode, Taste: tv, Feedback: feedbackFor(c), Now: lanesNow(), Level: level}
}

// tasteWarm starts building the tastes a Comfy mix will need (the session's,
// and its profile lanes'), so its first refill does not wait for them.
func tasteWarm(c *deezer.Client, m flowmix.Mix) {
	if m.EffectiveMode() != flowmix.ModeComfy {
		return
	}
	tasteFor(c, c.UserID(), false)
	for _, l := range m.Lanes {
		if l.Kind == flowmix.KindProfile && l.ProfileID != c.UserID() {
			tasteFor(c, l.ProfileID, false)
		}
	}
}

// laneArtistTopCached is an artist's top tracks, cached for laneTopTTL.
func laneArtistTopCached(c *deezer.Client, id string) []deezer.Track {
	now := lanesNow()
	laneTopMu.Lock()
	if e, ok := laneTops[id]; ok && now.Sub(e.at) < laneTopTTL {
		laneTopMu.Unlock()
		return e.ts
	}
	laneTopMu.Unlock()
	ts, err := laneArtistTop(c, id)
	if err != nil {
		odlog.Debug("flow mix: top tracks of %s: %v", id, err)
		return nil
	}
	laneTopMu.Lock()
	defer laneTopMu.Unlock()
	if len(laneTops) >= laneTopMax {
		for k, e := range laneTops {
			if now.Sub(e.at) >= laneTopTTL {
				delete(laneTops, k)
			}
		}
		if len(laneTops) >= laneTopMax {
			laneTops = map[string]laneTopEntry{}
		}
	}
	laneTops[id] = laneTopEntry{ts: ts, at: now}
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
		judge := laneJudge(c, j.lane, flowmix.ModeDiscover, j.level)
		j.ts = judge.Discover(filter(ts))
		return
	}
	judge := laneJudge(c, j.lane, flowmix.ModeComfy, j.level)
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
		// Nothing is known of the listener's taste: Comfy cannot tell, so the
		// lane plays as sent (minus skipped and cooled-down tracks).
		ts, err := laneFetch(c, j.lane, j.step)
		if err != nil {
			j.err = err
			return
		}
		j.fetched = len(ts)
		for _, t := range filter(ts) {
			if !judge.Out(t) {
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

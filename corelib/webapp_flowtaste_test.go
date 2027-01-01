//go:build webapp

package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/flowmix"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

// tasteTest replaces the taste's Deezer sources and forgets every cached
// taste, feedback, top list and pending mode switch; the cleanup waits for
// the builds in flight.
func tasteTest(t *testing.T, signals func(*deezer.Client, string) (flowmix.Signals, error)) {
	t.Helper()
	prevSig, prevRel, prevTop, prevTrack, prevPace := tasteSignals, tasteRelated, laneArtistTop, laneTrack, tastePace
	prevPath := tastePath
	reset := func() {
		tasteMu.Lock()
		tasteSlots = map[string]*tasteSlot{}
		tasteMu.Unlock()
		feedbackMu.Lock()
		feedbackStore = map[string]*flowmix.Feedback{}
		feedbackMu.Unlock()
		laneTopMu.Lock()
		laneTops, laneTracks = map[string]laneTopEntry{}, map[string]deezer.Track{}
		laneTopMu.Unlock()
		lanesSwitchMu.Lock()
		lanesSwitched = map[string]bool{}
		lanesSwitchMu.Unlock()
		listenStamp.Lock()
		listenStamp.id, listenStamp.flow = "", false
		listenStamp.Unlock()
	}
	tasteBuilds.Wait()
	tasteSaves.Wait()
	reset()
	tasteSignals = signals
	tastePace = 0
	tasteRelated = func(*deezer.Client, string) ([]deezer.Artist, error) { return nil, nil }
	laneArtistTop = func(*deezer.Client, string) ([]deezer.Track, error) { return nil, errors.New("no top tracks here") }
	laneTrack = func(*deezer.Client, string) (deezer.Track, error) {
		return deezer.Track{}, errors.New("no tracks here")
	}
	t.Cleanup(func() {
		tasteBuilds.Wait()
		tasteSaves.Wait()
		tasteSignals, tasteRelated, laneArtistTop, laneTrack, tastePace = prevSig, prevRel, prevTop, prevTrack, prevPace
		tastePath = prevPath
		reset()
	})
}

// tasteReady builds the session's taste and waits for it.
func tasteReady(t *testing.T, c *deezer.Client) *flowmix.Taste {
	t.Helper()
	tasteFor(c, c.UserID())
	tasteBuilds.Wait()
	taste := tasteFor(c, c.UserID())
	if taste == nil {
		t.Fatal("no taste was built")
	}
	return taste
}

func mtr(id, artist string) deezer.Track {
	return deezer.Track{ID: id, Name: id, DurationMS: 200_000, Artists: []deezer.Artist{{ID: artist, Name: artist}}}
}

// familiarSignals: favorite artists fav0..fav11 (enough not to be a cold
// start), Kept tracks of fav0 and of "keptonly".
func familiarSignals(*deezer.Client, string) (flowmix.Signals, error) {
	sig := flowmix.Signals{}
	for i := 0; i < 12; i++ {
		sig.FavArtists = append(sig.FavArtists, deezer.Artist{ID: fmt.Sprintf("fav%d", i)})
	}
	for i := 0; i < 6; i++ {
		sig.Kept = append(sig.Kept, mtr(fmt.Sprintf("kept-fav0-%d", i), "fav0"), mtr(fmt.Sprintf("kept-ko-%d", i), "keptonly"))
	}
	return sig, nil
}

// flowBatches scripts a flow lane: every fetch sends 4 tracks of familiar
// artists (rotating), 6 of unknown ones and one of an artist near a
// favorite, all new. With gate set, a fetch first waits for it to close
// (and says so on entered).
type flowBatches struct {
	mu      sync.Mutex
	n       int
	kept    bool // also send a Kept track every time
	gate    chan struct{}
	entered chan struct{}
}

func (f *flowBatches) fetch(_ *deezer.Client, l flowmix.Lane, _ int) ([]deezer.Track, error) {
	f.mu.Lock()
	gate, entered := f.gate, f.entered
	f.mu.Unlock()
	if gate != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []deezer.Track
	for i := 0; i < 4; i++ {
		f.n++
		out = append(out, mtr(fmt.Sprintf("fam-%d", f.n), fmt.Sprintf("fav%d", f.n%12)))
	}
	for i := 0; i < 6; i++ {
		f.n++
		out = append(out, mtr(fmt.Sprintf("unk-%d", f.n), fmt.Sprintf("stranger%d", f.n)))
	}
	f.n++
	out = append(out, mtr(fmt.Sprintf("adj-%d", f.n), fmt.Sprintf("near%d", f.n%12)))
	if f.kept {
		out = append(out, mtr(fmt.Sprintf("kept-fav0-%d", f.n%6), "fav0"))
	}
	return out, nil
}

// pull asks the mix for tracks n times (as refills do) and returns them all.
func pull(t *testing.T, c *deezer.Client, mixID string, n int) []deezer.Track {
	t.Helper()
	var all []deezer.Track
	for i := 0; i < n; i++ {
		ts, err := lanesNext(c, mixID)
		if err != nil {
			t.Fatalf("lanesNext: %v", err)
		}
		all = append(all, ts...)
	}
	return all
}

func TestComfyFlowLaneKeepsFamiliar(t *testing.T) {
	eng, _, _ := lanesTest(t)
	tasteTest(t, familiarSignals)
	// Every favorite has a related artist "near<i>": the adjacent set.
	tasteRelated = func(_ *deezer.Client, id string) ([]deezer.Artist, error) {
		return []deezer.Artist{{ID: "near" + strings.TrimPrefix(id, "fav")}}, nil
	}
	fb := &flowBatches{}
	laneFetch = fb.fetch
	m := createMix(t, eng, webapi.Mix{Name: "Comfy", Learn: true, Mode: "comfy", Lanes: []webapi.MixLane{{Kind: "flow", Label: "My Flow"}}})
	if m.Mode != "comfy" {
		t.Fatalf("saved mode %q", m.Mode)
	}
	c := curClient()
	tasteReady(t, c)
	if err := lanesStart(c, m.ID); err != nil {
		t.Fatal(err)
	}
	got := pull(t, c, m.ID, 12)
	if len(got) < 20 {
		t.Fatalf("only %d tracks", len(got))
	}
	adjacent := 0
	for _, tr := range got {
		switch {
		case strings.HasPrefix(tr.ID, "unk-"):
			t.Fatalf("an unknown artist in Comfy: %s", tr.ID)
		case strings.HasPrefix(tr.Artists[0].ID, "near"):
			adjacent++
		}
	}
	if share := float64(adjacent) / float64(len(got)); adjacent == 0 || share > 0.3 {
		t.Fatalf("adjacent share %.2f (%d of %d)", share, adjacent, len(got))
	}
}

// Nothing waits for a taste: a Comfy mix starts at once while its taste is
// built in the background, and filters once it is ready.
func TestComfyNeverWaitsForTheTaste(t *testing.T) {
	eng, _, _ := lanesTest(t)
	release := make(chan struct{})
	tasteTest(t, func(c *deezer.Client, uid string) (flowmix.Signals, error) {
		<-release
		return familiarSignals(c, uid)
	})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	fb := &flowBatches{}
	laneFetch = fb.fetch
	m := createMix(t, eng, webapi.Mix{Name: "Comfy", Learn: true, Mode: "comfy", Lanes: []webapi.MixLane{{Kind: "flow", Label: "My Flow"}}})
	c := curClient()
	if err := lanesStart(c, m.ID); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	first, err := lanesNext(c, m.ID)
	if err != nil || len(first) == 0 {
		t.Fatalf("the start: %d tracks, %v", len(first), err)
	}
	if time.Since(began) > 2*time.Second {
		t.Fatalf("the start waited %v for the taste", time.Since(began))
	}
	close(release)
	tasteBuilds.Wait()
	for _, tr := range pull(t, c, m.ID, 6) {
		if strings.HasPrefix(tr.ID, "unk-") {
			t.Fatalf("an unknown artist once the taste was ready: %s", tr.ID)
		}
	}
}

func TestComfySeedsLanePlaysTheSeedsOwnTracks(t *testing.T) {
	eng, src, _ := lanesTest(t)
	tasteTest(t, familiarSignals)
	var mu sync.Mutex
	asked := map[string]int{}
	laneArtistTop = func(_ *deezer.Client, id string) ([]deezer.Track, error) {
		mu.Lock()
		asked[id]++
		mu.Unlock()
		if id == "broken" {
			return nil, errors.New("down")
		}
		var out []deezer.Track
		for i := 0; i < 20; i++ {
			out = append(out, mtr(fmt.Sprintf("top-%s-%d", id, i), id))
		}
		return out, nil
	}
	laneTrack = func(_ *deezer.Client, id string) (deezer.Track, error) { return mtr(id, "trackartist"), nil }
	artists := []webapi.MixSeed{{ID: "broken"}}
	for i := 0; i < 12; i++ {
		artists = append(artists, webapi.MixSeed{ID: fmt.Sprintf("s%d", i)})
	}
	m := createMix(t, eng, webapi.Mix{Name: "Seeds", Learn: true, Mode: "comfy", Lanes: []webapi.MixLane{
		{Kind: "seeds", Label: "Alt", Artists: artists, Tracks: []webapi.MixSeed{{ID: "900"}}},
	}})
	c := curClient()
	if err := lanesStart(c, m.ID); err != nil {
		t.Fatal(err)
	}
	got := pull(t, c, m.ID, 20)
	if src.count("") != 0 {
		t.Fatalf("Comfy asked for radios: %v", src.calls)
	}
	if len(got) < 20 {
		t.Fatalf("only %d tracks", len(got))
	}
	byArtist := map[string]int{}
	sawSeedTrack := false
	for _, tr := range got {
		byArtist[tr.Artists[0].ID]++
		if tr.ID == "900" {
			sawSeedTrack = true
		}
		if !strings.HasPrefix(tr.ID, "top-") && tr.ID != "900" {
			t.Fatalf("a track from elsewhere: %s", tr.ID)
		}
	}
	if !sawSeedTrack || len(byArtist) < 10 {
		t.Fatalf("seed track %v, %d artists: %v", sawSeedTrack, len(byArtist), byArtist)
	}
	mu.Lock()
	defer mu.Unlock()
	// Cached: once each, a failure included (it is not asked again at once).
	for id, n := range asked {
		if n > 1 {
			t.Fatalf("top tracks of %s asked %d times", id, n)
		}
	}
}

// MixSetMode changes the mode and leaves the lanes, the name and learn alone.
func TestMixSetModeKeepsTheRest(t *testing.T) {
	eng, _, _ := lanesTest(t)
	m := createMix(t, eng, webapi.Mix{Name: "Seeds", Lanes: []webapi.MixLane{
		{Kind: "flow", Label: "My Flow", Weight: 3},
		{Kind: "seeds", Label: "Radio", Artists: []webapi.MixSeed{{ID: "27", Name: "A"}}},
	}})
	got, err := eng.MixSetMode(m.ID, "comfy")
	if err != nil {
		t.Fatal(err)
	}
	if got.Mode != "comfy" || got.Name != "Seeds" || got.Learn || len(got.Lanes) != 2 || got.Lanes[0].Weight != 3 || len(got.Lanes[1].Artists) != 1 {
		t.Fatalf("after comfy: %+v", got)
	}
	all, err := eng.Mixes()
	if err != nil || len(all.Mixes) != 1 || all.Mixes[0].Mode != "comfy" {
		t.Fatalf("saved: %+v %v", all.Mixes, err)
	}
	if got, err = eng.MixSetMode(m.ID, "discover"); err != nil || got.Mode != "discover" {
		t.Fatalf("back to discover: %+v %v", got, err)
	}
	var se *webapi.StatusError
	if _, err := eng.MixSetMode("nope", "comfy"); !errors.As(err, &se) || se.Code != 404 {
		t.Fatalf("unknown mix: %v", err)
	}
	if _, err := eng.MixSetMode(m.ID, "loud"); !errors.As(err, &se) || se.Code != 400 {
		t.Fatalf("unknown mode: %v", err)
	}
}

func TestDiscoverDropsKeptTracks(t *testing.T) {
	eng, _, _ := lanesTest(t)
	tasteTest(t, familiarSignals)
	fb := &flowBatches{kept: true}
	laneFetch = fb.fetch
	m := createMix(t, eng, webapi.Mix{Name: "Disc", Learn: true, Lanes: []webapi.MixLane{{Kind: "flow", Label: "My Flow"}}})
	if m.Mode != "discover" {
		t.Fatalf("default mode %q", m.Mode)
	}
	c := curClient()
	tasteReady(t, c)
	if err := lanesStart(c, m.ID); err != nil {
		t.Fatal(err)
	}
	got := pull(t, c, m.ID, 8)
	unknown := 0
	for _, tr := range got {
		if strings.HasPrefix(tr.ID, "kept-") {
			t.Fatalf("a Kept track in Discover: %s", tr.ID)
		}
		if strings.HasPrefix(tr.ID, "unk-") {
			unknown++
		}
	}
	if unknown == 0 {
		t.Fatal("Discover sent nothing new")
	}
	// Un-keeping lets it back at once; keeping takes one out at once.
	tasteKept(c, mtr("kept-fav0-1", "fav0"), false)
	tasteKept(c, mtr("fam-2", "fav2"), true)
	if tv := tasteFor(c, c.UserID()); tv.Kept("kept-fav0-1") || !tv.Kept("fam-2") {
		t.Fatal("Keep did not reach the taste")
	}
}

// A Keep made while a rebuild reads the Kept list survives the rebuild.
func TestKeepSurvivesARebuild(t *testing.T) {
	lanesTest(t)
	release := make(chan struct{})
	var builds atomic.Int32
	tasteTest(t, func(c *deezer.Client, uid string) (flowmix.Signals, error) {
		if builds.Add(1) > 1 {
			<-release
		}
		return familiarSignals(c, uid)
	})
	c := curClient()
	tasteReady(t, c)
	// Make the taste stale, start the rebuild, Keep while it runs.
	tasteMu.Lock()
	tasteSlots[c.UserID()].taste.Built = lanesNow().Add(-2 * flowmix.TasteMaxAge)
	tasteMu.Unlock()
	tasteFor(c, c.UserID())
	waitFor(t, "the rebuild", func() bool { return builds.Load() == 2 })
	tasteKept(c, mtr("new-keep", "fav3"), true)
	tasteKept(c, mtr("kept-fav0-0", "fav0"), false)
	close(release)
	tasteBuilds.Wait()
	tv := tasteFor(c, c.UserID())
	if !tv.Kept("new-keep") || tv.Kept("kept-fav0-0") {
		t.Fatal("the rebuild undid a Keep")
	}
}

// Saves of a taste run one at a time and the file ends as the newest taste,
// however many Keeps race.
func TestTasteSavesEndWithTheNewest(t *testing.T) {
	lanesTest(t)
	tasteTest(t, familiarSignals)
	path := filepath.Join(t.TempDir(), "flowtaste-test.json")
	tastePath = func(string) string { return path }
	c := curClient()
	tasteReady(t, c)
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tasteKept(c, mtr(fmt.Sprintf("race-%d", i), "fav1"), true)
		}(i)
	}
	wg.Wait()
	tasteSaves.Wait()
	back, err := flowmix.LoadTaste(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		if !back.Kept(fmt.Sprintf("race-%d", i)) {
			t.Fatalf("the file lost race-%d: an older save landed last", i)
		}
	}
}

// Seeds edited are built into the taste once they settle, and a taste read
// back from disk knows which seeds it was built with.
func TestTasteSeedsSettleAndPersist(t *testing.T) {
	eng, _, advance := lanesTest(t)
	var builds atomic.Int32
	tasteTest(t, func(c *deezer.Client, uid string) (flowmix.Signals, error) {
		builds.Add(1)
		return familiarSignals(c, uid)
	})
	c := curClient()
	m := createMix(t, eng, webapi.Mix{Name: "S", Learn: true, Lanes: []webapi.MixLane{{Kind: "seeds", Label: "A", Artists: []webapi.MixSeed{{ID: "1"}}}}})
	built := tasteReady(t, c)
	if built.Seeds == "" {
		t.Fatal("the taste does not say its seeds")
	}
	m.Lanes[0].Artists = append(m.Lanes[0].Artists, webapi.MixSeed{ID: "2"})
	if _, err := eng.MixUpdate(m.ID, m); err != nil {
		t.Fatal(err)
	}
	tasteFor(c, c.UserID())
	tasteBuilds.Wait()
	if builds.Load() != 1 {
		t.Fatal("an edit rebuilt the taste before the seeds settled")
	}
	advance(tasteSeedSettle + time.Second)
	tasteFor(c, c.UserID())
	tasteBuilds.Wait()
	if builds.Load() != 2 || !strings.Contains(tasteFor(c, c.UserID()).Seeds, "a2") {
		t.Fatalf("settled seeds were not built in: %d builds", builds.Load())
	}
	// A taste whose seeds match is not rebuilt (as one read back from disk,
	// whose file carries them: flowmix TestTasteSaveLoad).
	tasteFor(c, c.UserID())
	tasteBuilds.Wait()
	if builds.Load() != 2 {
		t.Fatal("a taste with the current seeds was rebuilt")
	}
}

// A Comfy flow lane whose Flow has nothing familiar relaxes, then falls back
// to the listener's Kept tracks (the mix does not stop), and goes back to the
// strict rules once its Flow is familiar again.
func TestComfyRelaxesAndTightensBack(t *testing.T) {
	eng, _, _ := lanesTest(t)
	tasteTest(t, familiarSignals)
	var familiar atomic.Bool
	n := 0
	laneFetch = func(*deezer.Client, flowmix.Lane, int) ([]deezer.Track, error) {
		var out []deezer.Track
		for i := 0; i < 10; i++ {
			n++
			if familiar.Load() {
				out = append(out, mtr(fmt.Sprintf("fam-%d", n), fmt.Sprintf("fav%d", n%12)))
			} else {
				out = append(out, mtr(fmt.Sprintf("unk-%d", n), fmt.Sprintf("stranger%d", n)))
			}
		}
		return out, nil
	}
	m := createMix(t, eng, webapi.Mix{Name: "Comfy", Learn: true, Mode: "comfy", Lanes: []webapi.MixLane{{Kind: "flow", Label: "My Flow"}}})
	c := curClient()
	tasteReady(t, c)
	if err := lanesStart(c, m.ID); err != nil {
		t.Fatal(err)
	}
	var got []deezer.Track
	for i := 0; i < 20 && len(got) == 0; i++ {
		ts, err := lanesNext(c, m.ID)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, ts...)
	}
	if len(got) == 0 {
		t.Fatal("the Comfy mix stalled")
	}
	for _, tr := range got {
		if !strings.HasPrefix(tr.ID, "kept-") {
			t.Fatalf("not a Kept track: %s", tr.ID)
		}
	}
	level := func() int {
		lanesMu.Lock()
		defer lanesMu.Unlock()
		return lanes.relax["l1"].Level
	}
	if level() < flowmix.ComfyAnyCoreFrom {
		t.Fatalf("level %d", level())
	}
	familiar.Store(true)
	for i := 0; i < 20 && level() > 0; i++ {
		pull(t, c, m.ID, 1)
	}
	if level() != 0 {
		t.Fatalf("the lane did not tighten back: level %d", level())
	}
}

// A mode switch while a refill of the old mode waits on its fetch: the
// switch does not wait for it, and nothing that fetch brings reaches the
// queue or the new run.
func TestMixModeSwitchDropsTheOldModeInFlight(t *testing.T) {
	for i := 0; i < 3; i++ {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			eng, _, advance := lanesTest(t)
			tasteTest(t, familiarSignals)
			fb := &flowBatches{}
			laneFetch = fb.fetch
			m := createMix(t, eng, webapi.Mix{Name: "Me", Learn: true, Lanes: []webapi.MixLane{{Kind: "flow", Label: "My Flow"}}})
			c := curClient()
			tasteReady(t, c)
			if err := lanesStart(c, m.ID); err != nil {
				t.Fatal(err)
			}
			first := pull(t, c, m.ID, 1)
			if len(first) < 3 {
				t.Fatalf("only %d tracks", len(first))
			}
			user := mtr("mine", "me")
			queueMu.Lock()
			engineQ.Set(append(append([]deezer.Track(nil), first...), user), 0)
			engineQ.SetSource(queue.Source{Kind: queue.SourceFlowLanes, ID: m.ID})
			next, _ := engineQ.PeekNext()
			queueMu.Unlock()

			// The next refill (Discover) blocks on its fetch.
			gate, entered := make(chan struct{}), make(chan struct{}, 1)
			fb.mu.Lock()
			fb.gate, fb.entered = gate, entered
			fb.mu.Unlock()
			advance(endlessMinGap)
			refilled := make(chan endlessOutcome, 1)
			go func() { refilled <- endlessRefill(false) }()
			<-entered

			m.Mode = "comfy"
			switched := make(chan error, 1)
			go func() { _, err := eng.MixUpdate(m.ID, m); switched <- err }()
			select {
			case err := <-switched:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("the switch waited for the fetch")
			}
			fb.mu.Lock()
			fb.gate = nil
			fb.mu.Unlock()
			close(gate)
			// The dropped fetch is "changed", not an empty batch: no back-off.
			if out := <-refilled; out.reason != webapi.MoreChanged || out.wait != 0 || out.added != 0 {
				t.Fatalf("the refill of the replaced run: %+v", out)
			}
			// It counted as no failure. (It kicked the refiller, which may have
			// refilled already: a success, whose normal gap is no back-off.)
			endlessMu.Lock()
			fails := endless.fails
			endlessMu.Unlock()
			if fails != 0 {
				t.Fatalf("the replaced run's refill counted as a failure: %d", fails)
			}

			// The next refill drops what the old mode handed out and fills in
			// the new (or the refiller did so already).
			advance(endlessMinGap)
			endlessStep()
			queueMu.Lock()
			rows := append([]deezer.Track(nil), engineQ.Tracks()...)
			queueMu.Unlock()
			if len(rows) < 3 || rows[0].ID != first[0].ID || rows[1].ID != next.ID {
				t.Fatalf("the playing or the next row went: %v", trackIDs(rows))
			}
			mine := false
			for _, r := range rows[2:] {
				if r.ID == "mine" {
					mine = true
					continue
				}
				if !strings.HasPrefix(r.ID, "fam-") && !strings.HasPrefix(r.ID, "adj-") && !strings.HasPrefix(r.ID, "kept-") {
					t.Fatalf("a row of the old mode stayed: %s in %v", r.ID, trackIDs(rows))
				}
			}
			if !mine {
				t.Fatal("the listener's row went")
			}
			lanesMu.Lock()
			mode := lanes.mix.EffectiveMode()
			lanesMu.Unlock()
			if mode != flowmix.ModeComfy {
				t.Fatalf("the run plays %s", mode)
			}
		})
	}
}

func trackIDs(ts []deezer.Track) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.ID
	}
	return out
}

func TestMixModeOnTheWire(t *testing.T) {
	eng, _, _ := lanesTest(t)
	tasteTest(t, familiarSignals)
	m := createMix(t, eng, webapi.Mix{Name: "Me", Learn: true, Lanes: []webapi.MixLane{{Kind: "flow", Label: "My Flow"}}})
	c := curClient()
	m.Mode = "comfy"
	if saved, err := eng.MixUpdate(m.ID, m); err != nil || saved.Mode != "comfy" {
		t.Fatalf("update: %+v %v", saved, err)
	}
	// A mode the engine does not know is refused.
	m.Mode = "loud"
	if _, err := eng.MixUpdate(m.ID, m); err == nil {
		t.Fatal("an unknown mode was saved")
	}
	// A client that does not know modes keeps the stored one.
	m.Mode = ""
	m.Name = "Me renamed"
	if saved, err := eng.MixUpdate(m.ID, m); err != nil || saved.Mode != "comfy" || saved.Name != "Me renamed" {
		t.Fatalf("omitted mode: %q %q %v", saved.Mode, saved.Name, err)
	}
	if got, _ := mixStore(c).Get(m.ID); got.EffectiveMode() != flowmix.ModeComfy {
		t.Fatalf("stored mode after a PUT without mode: %q", got.Mode)
	}
	m.Mode = "discover"
	if saved, err := eng.MixUpdate(m.ID, m); err != nil || saved.Mode != "discover" {
		t.Fatalf("explicit discover: %q %v", saved.Mode, err)
	}
	m.Mode = ""
	if saved, err := eng.MixUpdate(m.ID, m); err != nil || saved.Mode != "discover" {
		t.Fatalf("omitted mode on a discover mix: %q %v", saved.Mode, err)
	}
}

// The feedback hears songs played from Flow or a mix only, counts the audio
// heard (a seek forward is not listening), and ignores a double tap.
func TestListenFeedbackFlowOnlyAndHeardTime(t *testing.T) {
	lanesTest(t)
	tasteTest(t, familiarSignals)
	c := curClient()
	fb := feedbackFor(c)
	var wall atomic.Int64
	wall.Store(time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC).UnixNano())
	prevNow := feedbackNow
	feedbackNow = func() time.Time { return time.Unix(0, wall.Load()) }
	t.Cleanup(func() { feedbackNow = prevNow })
	elapse := func(d time.Duration) { wall.Add(int64(d)) }
	play := func(src queue.Source, tr deezer.Track) {
		queueMu.Lock()
		engineQ.SetSource(src)
		queueMu.Unlock()
		feedbackStampTrack(tr)
	}
	mix := queue.Source{Kind: queue.SourceFlowLanes, ID: "m1"}

	// Heard 10 s, sought to near the end, Next 5 s later: a skip, not a play.
	play(mix, mtr("seeked", "x"))
	elapse(10 * time.Second)
	feedbackSeek(10_000, 190_000)
	elapse(5 * time.Second)
	listenFeedback(mtr("seeked", "x"), "", 195_000)
	waitFor(t, "the seeked song", func() bool { return !fb.LastPlayed("seeked").IsZero() })
	if fb.TrackScore("seeked") >= 0 {
		t.Fatalf("a seek to the end counted as a play: %v", fb.TrackScore("seeked"))
	}

	// Played through from Flow: a complete play.
	play(queue.Source{Kind: queue.SourceFlow}, mtr("full", "y"))
	elapse(200 * time.Second)
	listenFeedback(mtr("full", "y"), "", 200_000)
	waitFor(t, "the full song", func() bool { return fb.TrackScore("full") > 0 })

	// A double tap: nothing at all.
	play(mix, mtr("tap", "z"))
	elapse(500 * time.Millisecond)
	listenFeedback(mtr("tap", "z"), "", 500)

	// From an album: says nothing of the modes.
	play(queue.Source{}, mtr("album", "w"))
	elapse(5 * time.Second)
	listenFeedback(mtr("album", "w"), "", 5_000)

	// An episode: not music taste.
	play(mix, mtr("ep", "v"))
	elapse(5 * time.Second)
	listenFeedback(mtr("ep", "v"), "episode", 5_000)

	time.Sleep(50 * time.Millisecond)
	for _, id := range []string{"tap", "album", "ep"} {
		if !fb.LastPlayed(id).IsZero() || fb.TrackScore(id) != 0 {
			t.Fatalf("%s was recorded", id)
		}
	}

	// recordListen does not report an off-the-record play.
	play(mix, mtr("private", "x"))
	elapse(5 * time.Second)
	prev := listenPrivate
	listenPrivate = func(deezer.Track) bool { return true }
	recordListen(mtr("private", "x"), "", 5_000)
	listenPrivate = prev
	time.Sleep(20 * time.Millisecond)
	if !fb.LastPlayed("private").IsZero() {
		t.Fatal("a private play was recorded")
	}
	play(mix, mtr("public", "x"))
	elapse(200 * time.Second)
	recordListen(mtr("public", "x"), "", 200_000)
	waitFor(t, "the feedback", func() bool { return fb.TrackScore("public") > 0 })
}

//go:build webapp

package main

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/flowmix"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

// tasteTest replaces the taste's Deezer sources and forgets every cached
// taste, feedback and top list; the cleanup waits for the builds in flight.
func tasteTest(t *testing.T, signals func(*deezer.Client, string) (flowmix.Signals, error)) {
	t.Helper()
	prevSig, prevRel, prevTop, prevTrack := tasteSignals, tasteRelated, laneArtistTop, laneTrack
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
	}
	tasteBuilds.Wait()
	reset()
	tasteSignals = signals
	tasteRelated = func(*deezer.Client, string) ([]deezer.Artist, error) { return nil, nil }
	laneArtistTop = func(*deezer.Client, string) ([]deezer.Track, error) { return nil, errors.New("no top tracks here") }
	laneTrack = func(*deezer.Client, string) (deezer.Track, error) {
		return deezer.Track{}, errors.New("no tracks here")
	}
	t.Cleanup(func() {
		tasteBuilds.Wait()
		tasteSignals, tasteRelated, laneArtistTop, laneTrack = prevSig, prevRel, prevTop, prevTrack
		reset()
	})
}

func mtr(id, artist string) deezer.Track {
	return deezer.Track{ID: id, Name: id, DurationMS: 200_000, Artists: []deezer.Artist{{ID: artist, Name: artist}}}
}

// familiarSignals: favorite artists fav0..fav11 (enough not to be a cold
// start), Kept tracks of fav0 and of "keptonly", and "rel" adjacent to fav0.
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
// artists (rotating), 6 of unknown ones and one adjacent, all new.
type flowBatches struct {
	mu    sync.Mutex
	n     int
	calls map[string]int
	kept  bool // also send a Kept track every time
}

func (f *flowBatches) fetch(_ *deezer.Client, l flowmix.Lane, _ int) ([]deezer.Track, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[string(l.Kind)]++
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

func TestComfySeedsLanePlaysTheSeedsOwnTracks(t *testing.T) {
	eng, src, _ := lanesTest(t)
	tasteTest(t, familiarSignals)
	var mu sync.Mutex
	asked := map[string]int{}
	laneArtistTop = func(_ *deezer.Client, id string) ([]deezer.Track, error) {
		mu.Lock()
		asked[id]++
		mu.Unlock()
		var out []deezer.Track
		for i := 0; i < 20; i++ {
			out = append(out, mtr(fmt.Sprintf("top-%s-%d", id, i), id))
		}
		return out, nil
	}
	laneTrack = func(_ *deezer.Client, id string) (deezer.Track, error) { return mtr(id, "trackartist"), nil }
	var artists []webapi.MixSeed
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
	got := pull(t, c, m.ID, 15)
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
	for id, n := range asked {
		if n > 1 {
			t.Fatalf("top tracks of %s asked %d times (not cached)", id, n)
		}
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
	// Discover does not wait for a taste: build it first.
	tasteFor(c, c.UserID(), true)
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
	if tv := tasteFor(c, c.UserID(), false); tv.Kept("kept-fav0-1") || !tv.Kept("fam-2") {
		t.Fatal("Keep did not reach the taste")
	}
}

// A Comfy flow lane whose Flow has nothing familiar relaxes, then falls back
// to the listener's Kept tracks: the mix does not stop.
func TestComfyRelaxesInsteadOfStalling(t *testing.T) {
	eng, _, _ := lanesTest(t)
	tasteTest(t, familiarSignals)
	n := 0
	laneFetch = func(*deezer.Client, flowmix.Lane, int) ([]deezer.Track, error) {
		var out []deezer.Track
		for i := 0; i < 10; i++ {
			n++
			out = append(out, mtr(fmt.Sprintf("unk-%d", n), fmt.Sprintf("stranger%d", n)))
		}
		return out, nil
	}
	m := createMix(t, eng, webapi.Mix{Name: "Comfy", Learn: true, Mode: "comfy", Lanes: []webapi.MixLane{{Kind: "flow", Label: "My Flow"}}})
	c := curClient()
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
	lanesMu.Lock()
	level := lanes.levels["l1"]
	lanesMu.Unlock()
	if level < flowmix.ComfyAnyCoreFrom {
		t.Fatalf("level %d", level)
	}
}

func TestMixModeSwitchRestartsTheLanes(t *testing.T) {
	eng, _, _ := lanesTest(t)
	tasteTest(t, familiarSignals)
	fb := &flowBatches{}
	laneFetch = fb.fetch
	m := createMix(t, eng, webapi.Mix{Name: "Me", Learn: true, Lanes: []webapi.MixLane{{Kind: "flow", Label: "My Flow"}}})
	c := curClient()
	if err := lanesStart(c, m.ID); err != nil {
		t.Fatal(err)
	}
	first := pull(t, c, m.ID, 3)
	if len(first) < 5 {
		t.Fatalf("only %d tracks", len(first))
	}
	user := deezer.Track{ID: "mine", Artists: []deezer.Artist{{ID: "me"}}}
	queueMu.Lock()
	engineQ.Set(append(append([]deezer.Track(nil), first...), user), 0)
	engineQ.SetSource(queue.Source{Kind: queue.SourceFlowLanes, ID: m.ID})
	queueMu.Unlock()

	m.Mode = "comfy"
	saved, err := eng.MixUpdate(m.ID, m)
	if err != nil || saved.Mode != "comfy" {
		t.Fatalf("update: %+v %v", saved, err)
	}
	queueMu.Lock()
	rows := append([]deezer.Track(nil), engineQ.Tracks()...)
	queueMu.Unlock()
	// The playing row and the next stay, the user's row stays, the rest went.
	if len(rows) != 3 || rows[0].ID != first[0].ID || rows[1].ID != first[1].ID || rows[2].ID != "mine" {
		t.Fatalf("rows after the switch: %d", len(rows))
	}
	got := pull(t, c, m.ID, 4)
	lanesMu.Lock()
	mode := lanes.mix.EffectiveMode()
	lanesMu.Unlock()
	if mode != flowmix.ModeComfy {
		t.Fatalf("the run plays %s", mode)
	}
	for _, tr := range got {
		if strings.HasPrefix(tr.ID, "unk-") {
			t.Fatalf("Comfy after the switch sent %s", tr.ID)
		}
	}
	// A mode the engine does not know is refused.
	m.Mode = "loud"
	if _, err := eng.MixUpdate(m.ID, m); err == nil {
		t.Fatal("an unknown mode was saved")
	}
	// A client that does not know modes keeps the stored one, and a stored
	// file with no mode is read as Discover.
	m.Mode = ""
	m.Name = "Me renamed"
	if saved, err := eng.MixUpdate(m.ID, m); err != nil || saved.Mode != "comfy" || saved.Name != "Me renamed" {
		t.Fatalf("omitted mode: %q %q %v", saved.Mode, saved.Name, err)
	}
	if got, _ := mixStore(c).Get(m.ID); got.EffectiveMode() != flowmix.ModeComfy {
		t.Fatalf("stored mode after a PUT without mode: %q", got.Mode)
	}
	// Saying discover switches back.
	m.Mode = "discover"
	if saved, err := eng.MixUpdate(m.ID, m); err != nil || saved.Mode != "discover" {
		t.Fatalf("explicit discover: %q %v", saved.Mode, err)
	}
	m.Mode = ""
	if saved, err := eng.MixUpdate(m.ID, m); err != nil || saved.Mode != "discover" {
		t.Fatalf("omitted mode on a discover mix: %q %v", saved.Mode, err)
	}
}

func TestListenFeedbackRecordsSkipsOnTheRecord(t *testing.T) {
	lanesTest(t)
	tasteTest(t, familiarSignals)
	c := curClient()
	listenFeedback(mtr("skipped", "x"), "", 3_000)
	listenFeedback(mtr("ep", "x"), "episode", 3_000)
	fb := feedbackFor(c)
	if fb.TrackScore("skipped") >= 0 || !fb.LastPlayed("ep").IsZero() {
		t.Fatalf("skip %v, episode %v", fb.TrackScore("skipped"), fb.LastPlayed("ep"))
	}
	// recordListen does not report an off-the-record play.
	prev := listenPrivate
	listenPrivate = func(deezer.Track) bool { return true }
	recordListen(mtr("private", "x"), "", 3_000)
	listenPrivate = prev
	time.Sleep(20 * time.Millisecond)
	if !fb.LastPlayed("private").IsZero() {
		t.Fatal("a private play was recorded")
	}
	recordListen(mtr("public", "x"), "", 200_000)
	waitFor(t, "the feedback", func() bool { return fb.TrackScore("public") > 0 })
}

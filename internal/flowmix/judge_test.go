package flowmix

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

func ids(ts []deezer.Track) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.ID
	}
	return out
}

func has(ts []deezer.Track, id string) bool {
	for _, t := range ts {
		if t.ID == id {
			return true
		}
	}
	return false
}

// A taste with: "fav" (favorite artist, 0.70, with Kept tracks), "loved"
// (very familiar, 0.92), "kept1" (one Kept track, 0.33), "rel" adjacent to
// fav, and many other unknown artists.
func judgeTaste() *Taste {
	return BuildTaste(Signals{
		FavArtists:  []deezer.Artist{{ID: "fav"}, {ID: "loved"}},
		SeedArtists: []Seed{{ID: "loved"}},
		Kept: []deezer.Track{
			tr("kf1", "fav"), tr("kf2", "fav"), tr("kf3", "fav"),
			tr("kl1", "loved"), tr("kl2", "loved"),
			tr("kk1", "kept1"),
		},
		Related: map[string][]deezer.Artist{"id:fav": {{ID: "rel"}}, "id:loved": {{ID: "rel2"}}},
	}, t0)
}

func TestDiscoverDropsKeptAndDownWeightsFamiliar(t *testing.T) {
	j := Judge{Mode: ModeDiscover, Taste: judgeTaste(), Now: t0}
	batch := []deezer.Track{
		tr("kl1", "loved"), // Kept: out
		tr("l1", "loved"),  // very familiar: capped and last
		tr("l2", "loved"),
		tr("u1", "u1"), tr("u2", "u2"), tr("u3", "u3"), tr("f1", "fav"),
	}
	got := j.Discover(batch)
	if has(got, "kl1") {
		t.Fatal("a Kept track in Discover")
	}
	// 6 left, of which 3 very familiar (fav is 0.91, loved 0.95): at most
	// 20% of 6 = 1, the least familiar of them, ranked last.
	if len(got) != 4 || got[0].ID != "u1" || got[3].ID != "f1" || has(got, "l1") || has(got, "l2") {
		t.Fatalf("discover order: %v", ids(got))
	}
	// Relaxed: no cap from level 1; Kept tracks back only when fully relaxed.
	j.Level = 1
	if got := j.Discover(batch); !has(got, "l2") || has(got, "kl1") {
		t.Fatalf("level 1: %v", ids(got))
	}
	j.Level = 2
	if got := j.Discover(batch); has(got, "kl1") {
		t.Fatalf("level 2 let a Kept track in: %v", ids(got))
	}
	j.Level = MaxLevel
	if got := j.Discover(batch); !has(got, "kl1") {
		t.Fatalf("level 3: %v", ids(got))
	}
}

// Every Kept track stays out of Discover and can be un-kept, however long
// the library (the tracks kept whole for the core are bounded, the ids not).
func TestKeptBeyondTheCoreBound(t *testing.T) {
	var sig Signals
	for i := 0; i < maxKeptIndexed+1500; i++ {
		sig.Kept = append(sig.Kept, tr("k"+itoa(i), "a"+itoa(i%300)))
	}
	taste := BuildTaste(sig, t0)
	last := "k" + itoa(maxKeptIndexed+1499)
	if !taste.Kept(last) {
		t.Fatal("a Kept track past the bound is not Kept")
	}
	j := Judge{Mode: ModeDiscover, Taste: taste, Now: t0, Level: 1}
	if got := j.Discover([]deezer.Track{tr(last, "a1"), tr("new", "zz")}); has(got, last) {
		t.Fatal("Discover sent a Kept track past the bound")
	}
	less := taste.WithKept(tr(last, "a1"), false)
	if less.Kept(last) {
		t.Fatal("un-Keep past the bound did not count")
	}
	// The ids survive the file.
	path := filepath.Join(t.TempDir(), "flowtaste-1.json")
	if err := SaveTaste(path, less); err != nil {
		t.Fatal(err)
	}
	back, err := LoadTaste(path)
	if err != nil {
		t.Fatal(err)
	}
	if back.Kept(last) || !back.Kept("k"+itoa(maxKeptIndexed+10)) || !back.Kept("k0") {
		t.Fatal("the Kept ids did not survive the file")
	}
}

// The known core moves along an artist's Kept tracks from fetch to fetch.
func TestComfyCoreRotates(t *testing.T) {
	j := Judge{Mode: ModeComfy, Taste: judgeTaste(), Now: t0}
	first := j.ComfyCore([]string{"id:fav"}, map[string]bool{}, false)
	j.Rotate = 1
	second := j.ComfyCore([]string{"id:fav"}, map[string]bool{}, false)
	if len(first) != ComfyCorePerArtist || len(second) != ComfyCorePerArtist || first[0].ID == second[0].ID {
		t.Fatalf("core did not move: %v then %v", ids(first), ids(second))
	}
}

func TestComfyKeepsFamiliarAndSomeAdjacent(t *testing.T) {
	j := Judge{Mode: ModeComfy, Taste: judgeTaste(), Now: t0}
	var batch []deezer.Track
	for i := 0; i < 6; i++ {
		batch = append(batch, tr("f"+itoa(i), "fav"), tr("u"+itoa(i), "unknown"+itoa(i)))
	}
	batch = append(batch, tr("r1", "rel"), tr("r2", "rel"), tr("k1x", "kept1"))
	fam, adj, vibe := j.ComfySplit(batch)
	if len(fam) != 6 || len(adj) != 2 {
		t.Fatalf("split: familiar %v adjacent %v", ids(fam), ids(adj))
	}
	for _, x := range append(fam, adj...) {
		if x.Artists[0].ID[0] == 'u' {
			t.Fatalf("an unknown artist kept: %s", x.ID)
		}
	}
	if len(vibe) != 1 || vibe[0] != "id:fav" {
		t.Fatalf("vibe: %v", vibe)
	}
	core := j.ComfyCore(vibe, map[string]bool{"kf1": true}, false)
	if len(core) != ComfyCorePerArtist || has(core, "kf1") {
		t.Fatalf("core: %v", ids(core))
	}
	out := j.ComfyAssemble(fam, core, adj)
	// 8 familiar: 15/85 of 8 rounds to 1 adjacent.
	nAdj := 0
	for _, x := range out {
		if x.Artists[0].ID == "rel" {
			nAdj++
		}
	}
	if len(out) != 9 || nAdj != 1 {
		t.Fatalf("assembled %d tracks with %d adjacent: %v", len(out), nAdj, ids(out))
	}
	if out[len(out)-1].Artists[0].ID == "rel" && len(out) > 2 {
		t.Fatalf("the adjacent track is not spread: %v", ids(out))
	}
	// One Kept track (0.33) is under level 0's threshold but over level 2's.
	if has(fam, "k1x") {
		t.Fatal("level 0 kept a barely known artist as familiar")
	}
	j.Level = 2
	fam2, _, _ := j.ComfySplit(batch)
	if !has(fam2, "k1x") {
		t.Fatal("level 2 did not relax the threshold")
	}
}

func TestComfyCoreAnyArtistWhenShort(t *testing.T) {
	j := Judge{Mode: ModeComfy, Taste: judgeTaste(), Now: t0, Level: ComfyAnyCoreFrom}
	core := j.ComfyCore(nil, map[string]bool{}, true)
	if len(core) != ComfyCoreMax {
		t.Fatalf("core of any artist: %v", ids(core))
	}
	// The listener's most liked artist first.
	if core[0].Artists[0].ID != "loved" {
		t.Fatalf("core order: %v", ids(core))
	}
}

// fakeFeedback scripts the feedback.
type fakeFeedback struct {
	score  map[string]float64
	adjust map[string]float64
	played map[string]time.Time
}

func (f fakeFeedback) TrackScore(id string) float64    { return f.score[id] }
func (f fakeFeedback) ArtistAdjust(key string) float64 { return f.adjust[key] }
func (f fakeFeedback) LastPlayed(id string) time.Time  { return f.played[id] }

func TestCooldownAndSkipsInBothModes(t *testing.T) {
	fb := fakeFeedback{
		score: map[string]float64{"skipped": -1, "old-skip": -0.2},
		played: map[string]time.Time{
			"today": t0.Add(-10 * time.Hour), "recent": t0.Add(-30 * time.Hour),
			"days": t0.Add(-60 * time.Hour), "long": t0.Add(-100 * time.Hour),
		},
	}
	batch := []deezer.Track{tr("skipped", "fav"), tr("old-skip", "fav"), tr("today", "fav"), tr("recent", "fav"), tr("days", "fav"), tr("long", "fav")}
	for _, mode := range []Mode{ModeComfy, ModeDiscover} {
		j := Judge{Mode: mode, Taste: judgeTaste(), Feedback: fb, Now: t0}
		var got []deezer.Track
		if mode == ModeComfy {
			got, _, _ = j.ComfySplit(batch)
		} else {
			j.Level = 1 // no familiar cap: this test is about the cooldown
			got = j.Discover(batch)
		}
		if has(got, "skipped") || has(got, "recent") || has(got, "days") || !has(got, "old-skip") || !has(got, "long") {
			t.Fatalf("%s level 0/1: %v", mode, ids(got))
		}
		// Relaxed: the cooldown shrinks to 48 h then 24 h, never less.
		j.Level = 2
		if mode == ModeComfy {
			got, _, _ = j.ComfySplit(batch)
		} else {
			got = j.Discover(batch)
		}
		if !has(got, "days") || has(got, "recent") {
			t.Fatalf("%s level 2: %v", mode, ids(got))
		}
		j.Level = 3
		if mode == ModeComfy {
			got, _, _ = j.ComfySplit(batch)
		} else {
			got = j.Discover(batch)
		}
		if !has(got, "recent") || has(got, "skipped") || has(got, "today") {
			t.Fatalf("%s level 3: %v", mode, ids(got))
		}
	}
}

func TestFeedbackNudgesButDoesNotDecide(t *testing.T) {
	taste := judgeTaste()
	// "kept1" (0.33) liked a lot lately: +0.15 makes 0.48, familiar at level 0.
	j := Judge{Mode: ModeComfy, Taste: taste, Now: t0, Feedback: fakeFeedback{adjust: map[string]float64{"id:kept1": FeedbackWeight}}}
	if fam, _, _ := j.ComfySplit([]deezer.Track{tr("x", "kept1")}); len(fam) != 1 {
		t.Fatal("positive feedback did not count")
	}
	// An unknown artist with the full adjustment is still not familiar.
	j.Feedback = fakeFeedback{adjust: map[string]float64{"id:stranger": FeedbackWeight}}
	if fam, _, _ := j.ComfySplit([]deezer.Track{tr("y", "stranger")}); len(fam) != 0 {
		t.Fatal("feedback alone made an unknown artist familiar")
	}
}

func TestRelaxationLevels(t *testing.T) {
	r := Relax{}
	for i := 0; i < 5; i++ {
		r = r.Next(0)
	}
	if r.Level != MaxLevel {
		t.Fatalf("dry fetches: %+v", r)
	}
	// A full fetch tightens at once.
	if got := r.Next(TightenFrom); got.Level != MaxLevel-1 {
		t.Fatalf("a full fetch: %+v", got)
	}
	// Middling fetches (a Comfy flow lane adds 3 to 5) tighten after a few in
	// a row, all the way back to the strict rules.
	for i := 0; i < MaxLevel*TightenAfter; i++ {
		r = r.Next(RelaxBelow)
	}
	if r.Level != 0 {
		t.Fatalf("a healthy lane did not tighten back: %+v", r)
	}
	// A dry fetch breaks the streak.
	r = Relax{Level: 2, Streak: TightenAfter - 1}.Next(1)
	if r.Level != 3 || r.Streak != 0 {
		t.Fatalf("dry after a streak: %+v", r)
	}
	thin := BuildTaste(Signals{FavArtists: []deezer.Artist{{ID: "a"}}}, t0)
	if StartLevel(ModeComfy, KindFlow, thin) != MaxLevel || StartLevel(ModeComfy, KindSeeds, thin) != 0 || StartLevel(ModeDiscover, KindFlow, thin) != 0 {
		t.Fatal("a thin taste does not start relaxed")
	}
	if StartLevel(ModeComfy, KindFlow, Tastes(nil)) != 0 {
		t.Fatal("an empty taste is passthrough, not relaxed")
	}
	if !(Judge{Mode: ModeComfy}).Passthrough() {
		t.Fatal("no taste is not passthrough")
	}
}

func TestComfySeeds(t *testing.T) {
	seeds, round := ComfySeedPlan(10, 0)
	if len(seeds) != ComfySeedsPerFetch || seeds[0] != 0 || round != 0 {
		t.Fatalf("plan step 0: %v %d", seeds, round)
	}
	seeds, round = ComfySeedPlan(10, 3) // seeds 12..15 mod 10
	if seeds[0] != 2 || seeds[3] != 5 || round != 1 {
		t.Fatalf("plan step 3: %v %d", seeds, round)
	}
	if s, _ := ComfySeedPlan(2, 5); len(s) != 2 {
		t.Fatalf("plan of 2 seeds: %v", s)
	}

	top := func(artist string, n int) []deezer.Track {
		var out []deezer.Track
		for i := 0; i < n; i++ {
			out = append(out, tr(artist+itoa(i), artist))
		}
		return out
	}
	fb := fakeFeedback{played: map[string]time.Time{"A1": t0.Add(-time.Hour)}}
	j := Judge{Mode: ModeComfy, Feedback: fb, Now: t0}
	got := j.ComfySeeds([][]deezer.Track{top("A", 10), top("B", 10), nil}, 0)
	// Interleaved, A1 on cooldown so A3 comes in.
	want := []string{"A0", "B0", "A2", "B1", "A3", "B2"}
	if len(got) != len(want) {
		t.Fatalf("seeds batch: %v", ids(got))
	}
	for i := range want {
		if got[i].ID != want[i] {
			t.Fatalf("seeds batch: %v, want %v", ids(got), want)
		}
	}
	// The next round plays deeper cuts.
	if got := j.ComfySeeds([][]deezer.Track{top("A", 10)}, 1); got[0].ID != "A3" {
		t.Fatalf("round 1: %v", ids(got))
	}
}

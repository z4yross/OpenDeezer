package flowmix

import (
	"errors"
	"math"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

var t0 = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

func tr(id, artist string) deezer.Track {
	return deezer.Track{ID: id, Name: "t" + id, DurationMS: 200_000, Artists: []deezer.Artist{{ID: artist, Name: "a" + artist}}}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-3 }

func TestTasteAffinityFromSignals(t *testing.T) {
	taste := BuildTaste(Signals{
		FavArtists:     []deezer.Artist{{ID: "fav"}},
		Kept:           []deezer.Track{tr("k1", "two"), tr("k2", "two"), tr("k3", "one")},
		AlbumArtists:   []deezer.Artist{{ID: "alb"}, {ID: "alb"}, {ID: "alb"}}, // capped at 3 points
		PlaylistTracks: []deezer.Track{tr("p1", "pl")},
		TopTracks:      []deezer.Track{tr("top1", "one")},
		SeedArtists:    []Seed{{ID: "seed"}},
		SeedTracks:     []Seed{{ID: "st1"}},
	}, t0)
	cases := map[string]float64{
		"fav":  1 - math.Exp(-3/2.5),   // 0.70
		"two":  1 - math.Exp(-2/2.5),   // 0.55
		"one":  1 - math.Exp(-2/2.5),   // a Kept track and a top track
		"alb":  1 - math.Exp(-3/2.5),   // three albums capped at 3
		"pl":   1 - math.Exp(-0.5/2.5), // 0.18
		"seed": 1 - math.Exp(-2.5/2.5), // 0.63
		"none": 0,
	}
	for id, want := range cases {
		if got := taste.ArtistAffinity("id:" + id); !near(got, want) {
			t.Errorf("artist %s: affinity %.3f, want %.3f", id, got, want)
		}
	}
	if taste.TrackAffinity("k1") != 1 || taste.TrackAffinity("st1") != 1 || taste.TrackAffinity("top1") != 0.8 || taste.TrackAffinity("p1") != 0.6 {
		t.Errorf("track affinities: k1 %v st1 %v top1 %v p1 %v", taste.TrackAffinity("k1"), taste.TrackAffinity("st1"), taste.TrackAffinity("top1"), taste.TrackAffinity("p1"))
	}
	if !taste.Kept("k1") || taste.Kept("p1") {
		t.Error("kept set")
	}
	if got := len(taste.KeptBy("id:two")); got != 2 {
		t.Errorf("kept by artist: %d", got)
	}
	// fav (3) and alb (3) lead; ties break by key.
	if top := taste.TopArtists(2); len(top) != 2 || top[0] != "id:alb" || top[1] != "id:fav" {
		t.Errorf("top artists: %v", top)
	}
}

func TestTasteBlockedAndAdjacent(t *testing.T) {
	taste := BuildTaste(Signals{
		FavArtists: []deezer.Artist{{ID: "fav"}, {ID: "nope"}},
		Kept:       []deezer.Track{tr("k1", "nope")},
		Blocked:    map[string]bool{"id:nope": true, "id:rel-blocked": true},
		Related: map[string][]deezer.Artist{
			"id:fav": {{ID: "rel1"}, {ID: "rel-blocked"}, {ID: "fav"}},
		},
	}, t0)
	if taste.ArtistAffinity("id:nope") != 0 || taste.Kept("k1") {
		t.Error("a blocked artist counts")
	}
	if !taste.Adjacent("id:rel1") || taste.Adjacent("id:rel-blocked") || taste.Adjacent("id:fav") {
		t.Errorf("adjacent set: rel1 %v blocked %v fav %v", taste.Adjacent("id:rel1"), taste.Adjacent("id:rel-blocked"), taste.Adjacent("id:fav"))
	}
}

func TestTasteWithKept(t *testing.T) {
	base := BuildTaste(Signals{Kept: []deezer.Track{tr("k1", "a")}}, t0)
	more := base.WithKept(tr("k2", "a"), true)
	if base.Kept("k2") {
		t.Fatal("WithKept changed the original")
	}
	if !more.Kept("k2") || more.ArtistAffinity("id:a") <= base.ArtistAffinity("id:a") || len(more.KeptBy("id:a")) != 2 {
		t.Fatal("keeping a track did not count")
	}
	less := more.WithKept(tr("k1", "a"), false)
	if less.Kept("k1") || len(less.KeptBy("id:a")) != 1 || less.TrackAffinity("k1") != 0 {
		t.Fatal("un-keeping a track did not count")
	}
	if more.WithKept(tr("k2", "a"), true) != more {
		t.Fatal("keeping a kept track made a copy")
	}
}

func TestTastesUnion(t *testing.T) {
	a := BuildTaste(Signals{FavArtists: []deezer.Artist{{ID: "x"}}}, t0)
	b := BuildTaste(Signals{Kept: []deezer.Track{tr("k", "y")}}, t0)
	u := Tastes{a, nil, b}
	if u.ArtistAffinity("id:x") != a.ArtistAffinity("id:x") || !u.Kept("k") || u.Empty() {
		t.Fatal("union")
	}
	if !(Tastes{nil}).Empty() || !(Tastes(nil)).Empty() {
		t.Fatal("an empty union is not empty")
	}
}

func TestTasteBounds(t *testing.T) {
	var sig Signals
	for i := 0; i < maxTasteArtists+50; i++ {
		sig.PlaylistTracks = append(sig.PlaylistTracks, tr("p"+itoa(i), "a"+itoa(i)))
	}
	sig.FavArtists = []deezer.Artist{{ID: "fav"}}
	taste := BuildTaste(sig, t0)
	if len(taste.points) != maxTasteArtists {
		t.Fatalf("%d artists kept", len(taste.points))
	}
	if taste.ArtistAffinity("id:fav") == 0 {
		t.Fatal("the bound dropped the strongest artist")
	}
}

var itoa = strconv.Itoa

func TestTasteSaveLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flowtaste-1.json")
	taste := BuildTaste(Signals{
		FavArtists: []deezer.Artist{{ID: "fav"}},
		Kept:       []deezer.Track{tr("k1", "fav")},
		Related:    map[string][]deezer.Artist{"id:fav": {{ID: "rel"}}},
	}, t0)
	taste.Seeds = "a1,t2"
	if err := SaveTaste(path, taste); err != nil {
		t.Fatal(err)
	}
	back, err := LoadTaste(path)
	if err != nil {
		t.Fatal(err)
	}
	if !back.Built.Equal(t0) || !near(back.ArtistAffinity("id:fav"), taste.ArtistAffinity("id:fav")) ||
		!back.Kept("k1") || !back.Adjacent("id:rel") || back.TrackAffinity("k1") != 1 || back.Seeds != "a1,t2" {
		t.Fatal("the taste did not survive the file")
	}
	if !back.Stale(t0.Add(TasteMaxAge+time.Minute)) || back.Stale(t0.Add(time.Hour)) {
		t.Fatal("staleness")
	}
	if _, err := LoadTaste(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Fatal("a missing file loaded")
	}
}

func TestMixModeValidate(t *testing.T) {
	m := Mix{Name: "x", Lanes: []Lane{{Kind: KindFlow}}}
	if err := Validate(&m); err != nil || m.Mode != "" || m.EffectiveMode() != ModeDiscover {
		t.Fatalf("no mode: %v %q", err, m.Mode)
	}
	m.Mode = "Comfy"
	if err := Validate(&m); err != nil || m.Mode != ModeComfy {
		t.Fatalf("comfy: %v %q", err, m.Mode)
	}
	m.Mode = "discover"
	if err := Validate(&m); err != nil || m.Mode != "" {
		t.Fatalf("discover is stored as the default: %v %q", err, m.Mode)
	}
	m.Mode = "loud"
	if err := Validate(&m); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an unknown mode: %v", err)
	}
	// The mode survives the file.
	path := filepath.Join(t.TempDir(), "mixes.json")
	st, _ := Open(path)
	saved, err := st.Create(Mix{Name: "c", Mode: ModeComfy, Lanes: []Lane{{Kind: KindFlow}}})
	if err != nil {
		t.Fatal(err)
	}
	st2, _ := Open(path)
	if got, _ := st2.Get(saved.ID); got.EffectiveMode() != ModeComfy {
		t.Fatalf("mode after reopen: %q", got.Mode)
	}
}

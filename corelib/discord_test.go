package main

import (
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/audio"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/control"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/history"
)

const smallCover = "https://e-cdns-images.dzcdn.net/images/cover/abc/250x250-000000-80-0-0.jpg"
const bigCover = "https://e-cdns-images.dzcdn.net/images/cover/abc/500x500-000000-80-0-0.jpg"

func TestLocalDiscordState(t *testing.T) {
	tr := deezer.Track{
		ID: "3135556", Name: "Song", AlbumName: "Album", DurationMS: 200000,
		Artists: []deezer.Artist{{Name: "A"}, {Name: "B"}}, ArtworkURL: smallCover,
	}
	ds := localDiscordState(tr, "", audio.Playing, 5000)
	if ds.Status != "playing" || ds.Title != "Song" || ds.Artist != "A, B" || ds.Album != "Album" ||
		ds.PositionMS != 5000 || ds.DurationMS != 200000 {
		t.Fatalf("state = %+v", ds)
	}
	if ds.CoverURL != bigCover {
		t.Fatalf("cover = %q, want the 500x500 variant", ds.CoverURL)
	}
	if ds.TrackID != "3135556" {
		t.Fatalf("track id = %q", ds.TrackID)
	}

	ep := localDiscordState(tr, history.KindEpisode, audio.Paused, 0)
	if ep.Status != "paused" || ep.TrackID != "" {
		t.Fatalf("episode state = %+v, want paused without a track id", ep)
	}
}

func TestRemoteDiscordState(t *testing.T) {
	ds := remoteDiscordState(control.State{
		State: "playing", PositionMS: 1000, DurationMS: 1,
		Track: &control.Track{ID: "42", Title: "Song", Artist: "A", Album: "Al", DurationMS: 90000, ArtworkURL: smallCover, Kind: control.KindTrack},
	})
	if ds.Status != "playing" || ds.Title != "Song" || ds.DurationMS != 90000 || ds.CoverURL != bigCover || ds.TrackID != "42" {
		t.Fatalf("state = %+v", ds)
	}
	if s := remoteDiscordState(control.State{State: "loading"}); s.Status != "stopped" || s.Title != "" {
		t.Fatalf("no track = %+v", s)
	}
}

// TestRemoteDiscordStateEpisode: a remote podcast episode, or a remote that
// does not say what it plays (a peer built before Track.Kind), gets no
// "Open in Deezer" track link; the cover still shows.
func TestRemoteDiscordStateEpisode(t *testing.T) {
	for _, kind := range []string{control.KindEpisode, ""} {
		ds := remoteDiscordState(control.State{
			State: "playing",
			Track: &control.Track{ID: "600123456", Title: "Episode 12", ArtworkURL: smallCover, Kind: kind},
		})
		if ds.TrackID != "" {
			t.Errorf("kind %q: track id %q, want none", kind, ds.TrackID)
		}
		if ds.CoverURL != bigCover || ds.Title != "Episode 12" {
			t.Errorf("kind %q: state = %+v", kind, ds)
		}
	}
}

// TestDiscordSwitchStartupKeepsPatch: a PATCH /api/discord that lands before
// the first login's startServices is not overwritten by the file value.
func TestDiscordSwitchStartupKeepsPatch(t *testing.T) {
	config.SetBaseDir(t.TempDir())
	t.Cleanup(func() { config.SetBaseDir("") })
	prevOn, prevSet := discordOn.Load(), discordSet
	t.Cleanup(func() {
		discordMu.Lock()
		discordOn.Store(prevOn)
		discordSet = prevSet
		discordMu.Unlock()
	})
	discordMu.Lock()
	discordSet = false
	discordMu.Unlock()

	if err := setDiscordEnabled(false); err != nil {
		t.Fatal(err)
	}
	// Whatever the file says by the time startServices runs, the switch the
	// owner just set wins.
	if err := config.SaveDiscordSettings(config.DiscordSettings{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	initDiscordSwitch()
	if discordOn.Load() {
		t.Fatal("startup load overwrote the switch set before it")
	}

	// With nothing set yet, startup loads the file.
	discordMu.Lock()
	discordSet = false
	discordMu.Unlock()
	initDiscordSwitch()
	if !discordOn.Load() {
		t.Fatal("startup did not load the persisted switch")
	}
}

// TestSetDiscordEnabled: the switch persists, clears the presence while off
// and wakes the ticker so the change shows without waiting for its tick.
func TestSetDiscordEnabled(t *testing.T) {
	config.SetBaseDir(t.TempDir())
	t.Cleanup(func() { config.SetBaseDir("") })
	prev := discordOn.Load()
	t.Cleanup(func() { discordOn.Store(prev) })
	drain := func() bool {
		select {
		case <-discordKick:
			return true
		default:
			return false
		}
	}
	drain()

	if err := setDiscordEnabled(false); err != nil {
		t.Fatal(err)
	}
	if discordOn.Load() || config.LoadDiscordSettings().Enabled {
		t.Fatal("off not applied or not persisted")
	}
	if !drain() {
		t.Fatal("turning off must kick the ticker")
	}
	// Off: whatever plays, the presence is cleared (the player is not read).
	if s := discordState(nil); s.Status != "stopped" || s.Title != "" {
		t.Fatalf("off state = %+v", s)
	}

	if err := setDiscordEnabled(true); err != nil {
		t.Fatal(err)
	}
	if !discordOn.Load() || !config.LoadDiscordSettings().Enabled {
		t.Fatal("on not applied or not persisted")
	}
	if !drain() {
		t.Fatal("turning on must kick the ticker")
	}
}

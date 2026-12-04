//go:build webapp

package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezerlogin"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/ytvideo"
)

type fakeYT struct {
	cs  []ytvideo.Candidate
	err error
	n   int
	key string // the key of the last searcher asked for
}

func (f *fakeYT) Search(context.Context, string) ([]ytvideo.Candidate, error) {
	f.n++
	return f.cs, f.err
}
func (f *fakeYT) Videos(_ context.Context, ids []string) ([]ytvideo.Candidate, error) {
	for _, c := range f.cs {
		if c.VideoID == ids[0] {
			return []ytvideo.Candidate{c}, f.err
		}
	}
	return nil, f.err
}

func withPodcastVideo(t *testing.T, yt *fakeYT) {
	t.Helper()
	dir := t.TempDir()
	config.SetBaseDir(dir)
	t.Setenv("OPENDEEZER_YOUTUBE_API_KEY", "")
	oldS, oldM := ytSearcher, ytMeta
	ytSearcher = func(key string) ytvideo.Searcher { yt.key = key; return yt }
	ytMeta = func(id string) (deezer.Episode, error) {
		return deezer.Episode{ID: id, Title: "Episode one", PodcastName: "The Show", DurationMS: 1800000, ArtworkURL: "https://x/a.jpg"}, nil
	}
	ytOnce, ytFinder = sync.Once{}, nil
	ytMetas.m = nil
	oldU := ytUserID
	ytUserID = func() string { return "u1" }
	ytPositions.by = nil
	t.Cleanup(func() {
		ytUserID = oldU
		ytPositions.by = nil
		config.SetBaseDir("")
		ytMetas.m = nil
		ytSearcher, ytMeta = oldS, oldM
		ytOnce, ytFinder = sync.Once{}, nil
	})
}

func TestPodcastVideoWorksWithoutAKeyAndTurnsOff(t *testing.T) {
	match := ytvideo.Candidate{VideoID: "aaaaaaaaaaa", Title: "The Show - Episode one", Channel: "The Show", DurationSec: 1810, Embeddable: true}
	yt := &fakeYT{cs: []ytvideo.Candidate{match}}
	withPodcastVideo(t, yt)
	e := &webEngine{}
	if st := e.PodcastVideoStatus(); !st.Configured || st.HasKey || st.Search != "web" {
		t.Fatalf("status without a key = %+v", st)
	}
	v, err := e.EpisodeVideo(context.Background(), "1")
	if err != nil || !v.Configured || v.VideoID != match.VideoID || yt.n != 1 || yt.key != "" {
		t.Fatalf("EpisodeVideo without a key = %+v %v (%d searches, key %q)", v, err, yt.n, yt.key)
	}

	// The real searcher without a key is the shared keyless one.
	if s, ok := ytSearcherDefault("").(*ytvideo.Web); !ok || s != ytWeb {
		t.Fatalf("keyless searcher = %T", ytSearcherDefault(""))
	}
	if _, ok := ytSearcherDefault("AIzaKey").(*ytvideo.API); !ok {
		t.Fatal("a key does not use the Data API")
	}

	if err := e.SetPodcastVideosEnabled(false); err != nil {
		t.Fatal(err)
	}
	if st := e.PodcastVideoStatus(); st.Configured {
		t.Fatal("still on after turning off")
	}
	v, err = e.EpisodeVideo(context.Background(), "2")
	if err != nil || v.Configured || v.VideoID != "" || yt.n != 1 {
		t.Fatalf("EpisodeVideo while off = %+v %v (%d searches)", v, err, yt.n)
	}
	on := true
	if _, err := e.SetEpisodeVideo(context.Background(), "1", webapi.EpisodeVideoPatch{UseAudio: &on}); !isStatus(err, http.StatusBadRequest) {
		t.Fatalf("SetEpisodeVideo while off = %v", err)
	}
	if err := e.SetPodcastVideosEnabled(true); err != nil || !e.PodcastVideoStatus().Configured {
		t.Fatalf("turning on: %v", err)
	}

	// Keyless failures become fixed text.
	for _, want := range []error{ytvideo.ErrLayout, ytvideo.ErrRateLimited, ytvideo.ErrBackoff} {
		yt.err = want
		if _, err := e.EpisodeVideo(context.Background(), "3"); !isStatus(err, http.StatusBadGateway) {
			t.Errorf("%v: err = %v", want, err)
		}
	}
}

func TestPodcastVideoFindsRemembersAndCorrects(t *testing.T) {
	match := ytvideo.Candidate{VideoID: "aaaaaaaaaaa", Title: "The Show - Episode one", Channel: "The Show", DurationSec: 1810, Embeddable: true}
	other := ytvideo.Candidate{VideoID: "dQw4w9WgXcQ", Title: "Something else", Channel: "X", DurationSec: 200, Embeddable: true}
	yt := &fakeYT{cs: []ytvideo.Candidate{match, other}}
	withPodcastVideo(t, yt)
	e := &webEngine{}
	if err := e.SetYouTubeAPIKey("AIzaKey"); err != nil {
		t.Fatal(err)
	}
	dir, _ := config.Dir()
	if b, err := os.ReadFile(filepath.Join(dir, "youtube-api-key.txt")); err != nil || strings.TrimSpace(string(b)) != "AIzaKey" {
		t.Fatalf("key file: %q %v", b, err)
	}
	v, err := e.EpisodeVideo(context.Background(), "7")
	if err != nil || !v.Configured || v.VideoID != match.VideoID || !v.Confident || v.Source != "search" ||
		v.Episode == nil || v.Episode.Title != "Episode one" || v.Episode.Show != "The Show" {
		t.Fatalf("EpisodeVideo = %+v %v", v, err)
	}
	e.EpisodeVideo(context.Background(), "7")
	if yt.n != 1 {
		t.Fatalf("searched %d times", yt.n)
	}

	// The video's position is saved per user and comes back with the match.
	if err := e.SetEpisodeVideoPosition("7", match.VideoID, 321); err != nil {
		t.Fatal(err)
	}
	if v, _ := e.EpisodeVideo(context.Background(), "7"); v.ResumeSec != 321 {
		t.Fatalf("resumeSec = %v", v.ResumeSec)
	}
	if _, err := os.Stat(filepath.Join(dir, "youtube-positions-u1.json")); err != nil {
		t.Fatalf("positions file: %v", err)
	}
	ytUserID = func() string { return "u2" } // another Family profile
	if v, _ := e.EpisodeVideo(context.Background(), "7"); v.ResumeSec != 0 {
		t.Fatalf("another user resumes at %v", v.ResumeSec)
	}
	ytUserID = func() string { return "u1" }
	e.SetEpisodeVideoPosition("7", "", -1)
	if v, _ := e.EpisodeVideo(context.Background(), "7"); v.ResumeSec != 0 {
		t.Fatalf("cleared position resumes at %v", v.ResumeSec)
	}
	ytUserID = func() string { return "" }
	if err := e.SetEpisodeVideoPosition("7", match.VideoID, 1); err == nil {
		t.Fatal("saved a position while signed out")
	}
	ytUserID = func() string { return "u1" }

	link := "https://youtu.be/" + other.VideoID
	v, err = e.SetEpisodeVideo(context.Background(), "7", webapi.EpisodeVideoPatch{Link: &link})
	if err != nil || v.VideoID != other.VideoID || v.Source != "link" || !v.Confident {
		t.Fatalf("SetEpisodeVideo(link) = %+v %v", v, err)
	}
	on := true
	if v, err = e.SetEpisodeVideo(context.Background(), "7", webapi.EpisodeVideoPatch{UseAudio: &on}); err != nil || !v.UseAudio {
		t.Fatalf("SetEpisodeVideo(useAudio) = %+v %v", v, err)
	}
	if _, err := e.SetEpisodeVideo(context.Background(), "8", webapi.EpisodeVideoPatch{UseAudio: &on}); err == nil {
		t.Fatal("useAudio on an unknown episode succeeded")
	}
	bad := "https://example.com/x"
	if _, err := e.SetEpisodeVideo(context.Background(), "7", webapi.EpisodeVideoPatch{Link: &bad}); !isStatus(err, http.StatusBadRequest) {
		t.Fatalf("bad link err = %v", err)
	}

	if err := e.ForgetEpisodeVideo("7"); err != nil {
		t.Fatal(err)
	}
	e.EpisodeVideo(context.Background(), "7")
	if yt.n != 2 {
		t.Fatalf("a forgotten episode was not searched again (%d)", yt.n)
	}

	// Quota errors become fixed text, never the key.
	yt.err = ytvideo.ErrQuota
	_, err = e.EpisodeVideo(context.Background(), "9")
	if !isStatus(err, http.StatusBadGateway) || strings.Contains(err.Error(), "AIzaKey") {
		t.Fatalf("quota err = %v", err)
	}

	if st := e.PodcastVideoStatus(); !st.HasKey || st.Search != "api" || yt.key != "AIzaKey" {
		t.Fatalf("status with a key = %+v (searched with %q)", st, yt.key)
	}
	if err := e.SetYouTubeAPIKey(""); err != nil {
		t.Fatalf("removing the key: %v", err)
	}
	if st := e.PodcastVideoStatus(); !st.Configured || st.HasKey || st.Search != "web" {
		t.Fatalf("status after removing the key = %+v", st)
	}
}

func TestYouTubeSignInWindow(t *testing.T) {
	withPodcastVideo(t, &fakeYT{})
	e := &webEngine{}
	old := youTubeSignIn
	t.Cleanup(func() { youTubeSignIn = old })

	youTubeSignIn = nil
	if err := e.StartYouTubeSignIn(); !isStatus(err, http.StatusNotFound) || e.PodcastVideoStatus().SignIn.Available {
		t.Fatalf("without a window: %v", err)
	}

	release := make(chan error)
	runs := 0
	youTubeSignIn = func(context.Context) error { runs++; return <-release }
	if err := e.StartYouTubeSignIn(); err != nil {
		t.Fatal(err)
	}
	if err := e.StartYouTubeSignIn(); err != nil { // already open: nothing new
		t.Fatal(err)
	}
	if st := e.PodcastVideoStatus().SignIn; !st.Available || !st.Open {
		t.Fatalf("open window status = %+v", st)
	}
	release <- deezerlogin.ErrClosed
	waitFor(t, "the window to close", func() bool { return !e.PodcastVideoStatus().SignIn.Open })
	if st := e.PodcastVideoStatus().SignIn; st.Last != "closed" || runs != 1 {
		t.Fatalf("after close: %+v (%d runs)", st, runs)
	}
	e.StartYouTubeSignIn()
	release <- nil
	waitFor(t, "the window to close", func() bool { return !e.PodcastVideoStatus().SignIn.Open })
	if st := e.PodcastVideoStatus().SignIn; st.Last != "signed_in" {
		t.Fatalf("after sign-in: %+v", st)
	}
}

func isStatus(err error, code int) bool {
	var se *webapi.StatusError
	return errors.As(err, &se) && se.Code == code
}

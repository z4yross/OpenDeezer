//go:build webapp

package main

import (
	"errors"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/podmarks"
)

func TestPodStepRecordsSteadyPlaybackOnly(t *testing.T) {
	var last podSample
	var w []podSample
	play := func(id string, seq uint64, pos int64) podNow {
		return podNow{id: id, seq: seq, playing: true, pos: pos, dur: 3_600_000}
	}

	// The first sample of an episode is only remembered.
	last, w = podStep(last, play("1", 7, 60_000))
	if len(w) != 0 {
		t.Fatalf("first sample written: %+v", w)
	}
	// Steady playback is written.
	last, w = podStep(last, play("1", 7, 65_000))
	if len(w) != 1 || w[0].id != "1" || w[0].pos != 65_000 {
		t.Fatalf("steady sample: %+v", w)
	}
	// A new play swaps the stream before it names the item: the old id with the
	// new stream's position (and a new play sequence) is not written...
	last, w = podStep(last, play("1", 8, 300))
	if len(w) != 0 {
		t.Fatalf("a sample across a play was written: %+v", w)
	}
	// ...nor the first sample of the new item.
	last, w = podStep(last, play("2", 8, 5_300))
	if len(w) != 0 {
		t.Fatalf("first sample of the next episode written: %+v", w)
	}
	last, w = podStep(last, play("2", 8, 10_300))
	if len(w) != 1 || w[0].id != "2" {
		t.Fatalf("steady again: %+v", w)
	}
	// A seek back waits one period, then is written.
	last, w = podStep(last, play("2", 8, 1_000))
	if len(w) != 0 {
		t.Fatalf("a jump back written at once: %+v", w)
	}
	last, w = podStep(last, play("2", 8, 6_000))
	if len(w) != 1 || w[0].pos != 6_000 {
		t.Fatalf("after the seek: %+v", w)
	}
	// Paused: nothing written, the sample is dropped.
	last, w = podStep(last, podNow{id: "2", seq: 8, paused: true})
	if len(w) != 0 || last.id != "" {
		t.Fatalf("paused: %+v %+v", w, last)
	}
}

func TestPodStepMarksAnEpisodeThatEndedBetweenSamples(t *testing.T) {
	near := podSample{id: "5", seq: 1, pos: 26_000, dur: 30_000} // a 30 s clip, 4 s left
	// It finished: nothing plays any more.
	if _, w := podStep(near, podNow{seq: 1}); len(w) != 1 || w[0].id != "5" || w[0].pos != 30_000 {
		t.Fatalf("finished: %+v", w)
	}
	// The next item started.
	if _, w := podStep(near, podNow{id: "6", seq: 2, playing: true, pos: 100, dur: 600_000}); len(w) != 1 || w[0].id != "5" {
		t.Fatalf("moved on: %+v", w)
	}
	// Paused there: not heard to the end.
	if _, w := podStep(near, podNow{id: "5", seq: 1, paused: true}); len(w) != 0 {
		t.Fatalf("paused near the end: %+v", w)
	}
	// Left far from the end: no mark.
	far := podSample{id: "5", seq: 1, pos: 10_000, dur: 30_000}
	if _, w := podStep(far, podNow{seq: 1}); len(w) != 0 {
		t.Fatalf("stopped early: %+v", w)
	}
}

func TestPodMarksResumeMS(t *testing.T) {
	config.SetBaseDir(t.TempDir())
	t.Cleanup(func() { config.SetBaseDir("") })
	prevUser, prevFetch := podMarksUserID, podBookmarksFetch
	t.Cleanup(func() {
		podMarksUserID, podBookmarksFetch = prevUser, prevFetch
		podBookmarksMu.Lock()
		podBookmarksUser, podBookmarks = "", nil
		podBookmarksMu.Unlock()
	})
	podMarksUserID = func(*deezer.Client) string { return "777" }
	fetches := 0
	podBookmarksFetch = func(*deezer.Client) ([]deezer.EpisodeProgress, error) {
		fetches++
		return []deezer.EpisodeProgress{
			{Episode: deezer.Episode{ID: "10"}, PositionMS: 1_200_000},
			{Episode: deezer.Episode{ID: "11"}, PositionMS: 600_000, Played: true},
			{Episode: deezer.Episode{ID: "12"}, PositionMS: 900_000},
		}, nil
	}
	c := &deezer.Client{}
	st := podMarksStore(c)
	_ = st.Record("10", 300_000, 3_600_000) // Deezer is further: 20 min
	_ = st.Record("13", 2_000_000, 3_600_000)
	_ = st.SetPlayed("12", false) // marked unplayed here: from the start

	for _, tc := range []struct {
		id   string
		want int64
	}{
		{"10", 1_200_000 - podmarks.ResumeLeadMS}, // Deezer's 20 min, a little early
		{"11", 0},         // played on Deezer
		{"12", 0},         // marked unplayed by hand
		{"13", 1_995_000}, // only here
		{"14", 0},         // never started
	} {
		if got := podMarksResumeMS(c, tc.id, 3_600_000); got != tc.want {
			t.Errorf("resume %s: %d, want %d", tc.id, got, tc.want)
		}
	}
	if fetches != 1 {
		t.Errorf("Deezer's bookmarks are read once and kept: %d reads", fetches)
	}
	if got := podMarksResumeMS(c, "not-an-id", 0); got != 0 {
		t.Errorf("bad id: %d", got)
	}

	// Deezer failing or slow leaves this machine's marks.
	podBookmarksMu.Lock()
	podBookmarks = nil
	podBookmarksMu.Unlock()
	podBookmarksFetch = func(*deezer.Client) ([]deezer.EpisodeProgress, error) { return nil, errors.New("offline") }
	if got := podMarksResumeMS(c, "13", 0); got != 1_995_000 {
		t.Errorf("offline, length from the mark: %d", got)
	}
}

// A local mark that is played, or set by hand, answers alone: the start
// neither asks Deezer nor waits for it.
func TestPodMarksResumeSkipsDeezerWhenTheMarkDecides(t *testing.T) {
	config.SetBaseDir(t.TempDir())
	t.Cleanup(func() { config.SetBaseDir("") })
	prevUser, prevFetch := podMarksUserID, podBookmarksFetch
	t.Cleanup(func() {
		podMarksUserID, podBookmarksFetch = prevUser, prevFetch
		podBookmarksMu.Lock()
		podBookmarksUser, podBookmarks = "", nil
		podBookmarksMu.Unlock()
	})
	podMarksUserID = func(*deezer.Client) string { return "779" }
	asked := 0
	podBookmarksFetch = func(*deezer.Client) ([]deezer.EpisodeProgress, error) {
		asked++
		time.Sleep(podBookmarksWait) // a slow Deezer
		return nil, errors.New("slow")
	}
	c := &deezer.Client{}
	st := podMarksStore(c)
	_ = st.Record("20", 3_590_000, 3_600_000) // heard to the end here
	_ = st.Record("21", 900_000, 3_600_000)
	_ = st.SetPlayed("21", false) // unplayed by hand
	_ = st.Record("22", 900_000, 3_600_000)
	_ = st.SetPlayed("22", true) // played by hand

	start := time.Now()
	for _, id := range []string{"20", "21", "22"} {
		if got := podMarksResumeMS(c, id, 3_600_000); got != 0 {
			t.Errorf("resume %s: %d, want 0", id, got)
		}
	}
	if asked != 0 {
		t.Errorf("Deezer was asked %d times", asked)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("waited %v", d)
	}
}

func TestPodBookmarkWaitIsBounded(t *testing.T) {
	prevUser, prevFetch := podMarksUserID, podBookmarksFetch
	release := make(chan struct{})
	t.Cleanup(func() {
		close(release)
		podMarksUserID, podBookmarksFetch = prevUser, prevFetch
		podBookmarksMu.Lock()
		podBookmarksUser, podBookmarks = "", nil
		podBookmarksMu.Unlock()
	})
	podMarksUserID = func(*deezer.Client) string { return "778" }
	podBookmarksFetch = func(*deezer.Client) ([]deezer.EpisodeProgress, error) {
		<-release
		return nil, errors.New("late")
	}
	start := time.Now()
	if w := podBookmark(&deezer.Client{}, "10"); w != nil {
		t.Fatalf("no answer, no bookmark: %+v", w)
	}
	if d := time.Since(start); d > podBookmarksWait+time.Second {
		t.Fatalf("waited %v", d)
	}
}

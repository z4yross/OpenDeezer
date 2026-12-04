//go:build webapp

package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/podmarks"
)

// The route reads a show Deezer's bookmarks name deeper than the others,
// keeps its answer for a minute unless the marks or the follows change, and
// stops when the client goes away.
func TestPodcastNextUpCacheAndLimits(t *testing.T) {
	config.SetBaseDir(t.TempDir())
	t.Cleanup(func() { config.SetBaseDir("") })
	prevUser, prevFetch, prevFollowed, prevEps, prevNow := podMarksUserID, podBookmarksFetch, nextUpFollowed, nextUpEpisodes, nextUpNow
	prevClient := client
	t.Cleanup(func() {
		podMarksUserID, podBookmarksFetch, nextUpFollowed, nextUpEpisodes, nextUpNow = prevUser, prevFetch, prevFollowed, prevEps, prevNow
		mu.Lock()
		client = prevClient
		mu.Unlock()
		podBookmarksMu.Lock()
		podBookmarksUser, podBookmarks = "", nil
		podBookmarksMu.Unlock()
		nextUpMu.Lock()
		nextUpCached.list = nil
		nextUpMu.Unlock()
	})
	mu.Lock()
	client = &deezer.Client{}
	mu.Unlock()
	podMarksUserID = func(*deezer.Client) string { return "782" }
	podBookmarksFetch = func(*deezer.Client) ([]deezer.EpisodeProgress, error) {
		return []deezer.EpisodeProgress{{Episode: deezer.Episode{ID: "101", PodcastID: "10"}, Played: true}}, nil
	}
	nextUpFollowed = func(*deezer.Client) ([]deezer.Podcast, error) {
		return []deezer.Podcast{{ID: "10", Name: "A"}, {ID: "20", Name: "B"}}, nil
	}
	clock := time.Unix(1000, 0)
	nextUpNow = func() time.Time { return clock }
	var mu2 sync.Mutex
	limits := map[string]int{}
	reads := 0
	nextUpEpisodes = func(_ *deezer.Client, id string, limit int, done func([]deezer.Episode) bool) ([]deezer.Episode, error) {
		mu2.Lock()
		limits[id] = limit
		reads++
		mu2.Unlock()
		eps := []deezer.Episode{{ID: id + "2"}, {ID: id + "1"}}
		done(eps)
		return eps, nil
	}
	ask := func(ctx context.Context) (map[string]any, error) {
		v, err := (&webEngine{}).PodcastNextUp(ctx)
		m, _ := v.(map[string]any)
		return m, err
	}

	m, err := ask(context.Background())
	list, _ := m["nextUp"].([]podcastNextUp)
	if err != nil || len(list) != 2 || list[0].Episode.ID != "102" || list[0].State != podmarks.NextEpisode || list[1].State != podmarks.NextLatest {
		t.Fatalf("answer %+v %v", list, err)
	}
	if limits["10"] != nextUpEpisodesMax || limits["20"] != nextUpEpisodesFirst {
		t.Fatalf("limits %v: the bookmarked show deep, the other one page", limits)
	}

	// Fresh: no reads. Older than the TTL, a follow change or a mark change: read again.
	ask(context.Background())
	if reads != 2 {
		t.Fatalf("%d reads, want the kept answer", reads)
	}
	clock = clock.Add(nextUpTTL)
	ask(context.Background())
	if reads != 4 {
		t.Fatalf("%d reads after the TTL", reads)
	}
	nextUpForget()
	ask(context.Background())
	if reads != 6 {
		t.Fatalf("%d reads after a follow change", reads)
	}
	if err := podMarksStore(curClient()).SetPlayed("202", true); err != nil {
		t.Fatal(err)
	}
	m, _ = ask(context.Background())
	list, _ = m["nextUp"].([]podcastNextUp)
	if reads != 8 || list[1].State != podmarks.NextWaiting {
		t.Fatalf("%d reads, B %+v after marking 202 played", reads, list[1])
	}

	// The client went away: no answer, nothing kept.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	nextUpForget()
	if _, err := ask(ctx); err == nil {
		t.Fatal("answered a client that is gone")
	}
	if reads != 8 {
		t.Fatalf("%d reads for a client that is gone", reads)
	}

	// A show that cannot be read: the others are answered, but the answer is
	// not kept, so the next request reads again.
	failing := true
	nextUpEpisodes = func(_ *deezer.Client, id string, _ int, done func([]deezer.Episode) bool) ([]deezer.Episode, error) {
		mu2.Lock()
		reads++
		mu2.Unlock()
		if id == "20" && failing {
			return nil, errors.New("deezer is down")
		}
		eps := []deezer.Episode{{ID: id + "2"}, {ID: id + "1"}}
		done(eps)
		return eps, nil
	}
	m, err = ask(context.Background())
	list, _ = m["nextUp"].([]podcastNextUp)
	if err != nil || len(list) != 1 || list[0].PodcastID != "10" || reads != 10 {
		t.Fatalf("partial answer %+v %v after %d reads", list, err, reads)
	}
	failing = false
	m, _ = ask(context.Background())
	list, _ = m["nextUp"].([]podcastNextUp)
	if reads != 12 || len(list) != 2 {
		t.Fatalf("the partial answer was kept: %d reads, %+v", reads, list)
	}
	ask(context.Background())
	if reads != 12 {
		t.Fatalf("a whole answer is kept again: %d reads", reads)
	}
}

// Next-up picks per show from the merged marks and fills in what the show's
// list leaves out.
func TestPodcastNextUpPick(t *testing.T) {
	marks := map[string]podmarks.Standing{
		"3": {Known: true, Where: podmarks.Where{Played: true}},
		"5": {Known: true, Where: podmarks.Where{PositionMS: 60_000}, DurationMS: 3_600_000},
	}
	standing := func(e deezer.Episode) podmarks.Standing {
		s := marks[e.ID]
		if s.DurationMS == 0 {
			s.DurationMS = e.DurationMS
		}
		return s
	}
	show := deezer.Podcast{ID: "7", Name: "Show", ArtworkURL: "show.jpg"}
	n := pickNextUp(show, []deezer.Episode{{ID: "4"}, {ID: "3"}, {ID: "2"}}, standing)
	if n == nil || n.Episode.ID != "4" || n.State != podmarks.NextEpisode || n.Episode.PodcastName != "Show" || n.Episode.ArtworkURL != "show.jpg" || n.PodcastID != "7" {
		t.Fatalf("next: %+v", n)
	}
	n = pickNextUp(show, []deezer.Episode{{ID: "6"}, {ID: "5"}, {ID: "3"}}, standing)
	if n == nil || n.Episode.ID != "5" || n.State != podmarks.NextResume || n.PositionMS != 60_000 {
		t.Fatalf("resume: %+v", n)
	}
	n = pickNextUp(show, []deezer.Episode{{ID: "3"}, {ID: "1"}}, standing)
	if n == nil || n.Episode.ID != "3" || n.State != podmarks.NextWaiting {
		t.Fatalf("waiting: %+v", n)
	}
	if pickNextUp(show, nil, standing) != nil {
		t.Fatal("a show without episodes has no next-up")
	}
}

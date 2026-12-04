//go:build webapp

package main

import (
	"errors"
	"fmt"
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/audio"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

func rowIDs(ts []deezer.Track) []string {
	ids := make([]string, len(ts))
	for i, t := range ts {
		ids[i] = t.ID
	}
	return ids
}

// Deezer lists a show newest first; the queue plays it oldest first, the
// cursor on the episode played.
func TestPodcastQueueOrdersOldestFirst(t *testing.T) {
	eps := []deezer.Episode{ // newest first, as the API answers
		{ID: "4", ReleaseDate: "2026-11-28 08:00:00"},
		{ID: "3", ReleaseDate: "2026-11-14 08:00:00"},
		{ID: "2", ReleaseDate: "2026-11-14 07:00:00"},
		{ID: "1", ReleaseDate: "2026-10-31 08:00:00", ArtworkURL: "own.jpg"},
	}
	played := deezer.Episode{ID: "2", PodcastName: "Show", PodcastID: "77", ArtworkURL: "show.jpg", DurationMS: 1234}
	ts, i := podcastQueue(eps, played)
	if got := fmt.Sprint(rowIDs(ts)); got != "[1 2 3 4]" || i != 1 {
		t.Fatalf("queue %s index %d, want [1 2 3 4] index 1", got, i)
	}
	for _, r := range ts {
		if !r.Episode || r.AlbumName != "Show" || r.ArtistLine() != "Show" {
			t.Fatalf("row %+v: want an episode row naming the show", r)
		}
	}
	if ts[0].ArtworkURL != "own.jpg" || ts[2].ArtworkURL != "show.jpg" || ts[1].DurationMS != 1234 {
		t.Fatalf("art/duration fallbacks: %+v", ts)
	}

	// A date missing anywhere: the list's own order, reversed.
	eps[1].ReleaseDate = ""
	ts, i = podcastQueue([]deezer.Episode{{ID: "c"}, {ID: "a", ReleaseDate: "2020-01-01"}, {ID: "b"}}, deezer.Episode{ID: "a"})
	if got := fmt.Sprint(rowIDs(ts)); got != "[b a c]" || i != 1 {
		t.Fatalf("undated: %s %d", got, i)
	}
	// The episode is not in the list: no queue.
	if ts, i := podcastQueue(eps, deezer.Episode{ID: "9"}); ts != nil || i != -1 {
		t.Fatalf("missing episode: %v %d", ts, i)
	}
}

// A long show keeps a window of podcastQueueMax around the episode played.
func TestPodcastQueueWindow(t *testing.T) {
	n := podcastQueueMax + 300
	eps := make([]deezer.Episode, n)
	for k := range n { // newest first: ids count down
		eps[k] = deezer.Episode{ID: fmt.Sprint(n - k), ReleaseDate: fmt.Sprintf("%06d", n-k)}
	}
	for _, c := range []struct {
		played    int // id (1 = oldest)
		first, at int
	}{
		{1, 1, 0}, // the oldest: from the start
		{400, 400 - podcastQueueOlder, podcastQueueOlder}, // in the middle
		{n, n - podcastQueueMax + 1, podcastQueueMax - 1}, // the newest: the window ends with it
	} {
		ts, i := podcastQueue(eps, deezer.Episode{ID: fmt.Sprint(c.played)})
		if len(ts) != podcastQueueMax || ts[0].ID != fmt.Sprint(c.first) || i != c.at || ts[i].ID != fmt.Sprint(c.played) {
			t.Fatalf("played %d: %d rows from %s, index %d", c.played, len(ts), ts[0].ID, i)
		}
	}
}

// stubPodcastQueue replaces the show lookups and the start of playback.
func stubPodcastQueue(t *testing.T, meta deezer.Episode, eps []deezer.Episode, started *[]deezer.Track) {
	t.Helper()
	pm, pe, pr, pp, pl := podcastQueueMeta, podcastQueueEpisodes, podcastQueueResolve, podcastQueuePlay, podcastQueueLater
	t.Cleanup(func() {
		podcastQueueMeta, podcastQueueEpisodes, podcastQueueResolve, podcastQueuePlay, podcastQueueLater = pm, pe, pr, pp, pl
	})
	podcastQueueLater = func(func()) {} // the tests run podcastQueueFill themselves
	podcastQueueMeta = func(_ *deezer.Client, id string) (deezer.Episode, error) {
		if id != meta.ID {
			return deezer.Episode{}, errors.New("unknown")
		}
		return meta, nil
	}
	podcastQueueEpisodes = func(_ *deezer.Client, show string) ([]deezer.Episode, error) {
		if show != meta.PodcastID {
			return nil, errors.New("unknown show")
		}
		return eps, nil
	}
	podcastQueueResolve = func(_ *deezer.Client, tr deezer.Track) (*deezer.StreamPlan, int64, error) {
		if tr.ID == "404" {
			return nil, 0, errors.New("no stream")
		}
		return &deezer.StreamPlan{TrackID: tr.ID}, 0, nil
	}
	podcastQueuePlay = func(_ *audio.Player, tr deezer.Track, _ *deezer.StreamPlan, _ int64) bool {
		*started = append(*started, tr)
		setCurrentEpisode(tr)
		return true
	}
}

func queueVersion() uint64 {
	queueMu.Lock()
	defer queueMu.Unlock()
	return engineQ.Version()
}

// Playing an episode replaces whatever was queued, an endless Flow included,
// with its show, oldest first, the cursor on it.
func TestPlayEpisodeQueuesTheShow(t *testing.T) {
	t.Cleanup(resetEngineQueue)
	t.Cleanup(func() { setCurrentTrack(deezer.Track{}) })
	meta := deezer.Episode{ID: "20", Title: "Second", PodcastID: "7", PodcastName: "Show"}
	eps := []deezer.Episode{
		{ID: "30", ReleaseDate: "2026-03-01"}, {ID: "20", ReleaseDate: "2026-02-01"}, {ID: "10", ReleaseDate: "2026-01-01"},
	}
	var started []deezer.Track
	stubPodcastQueue(t, meta, eps, &started)

	queueMu.Lock()
	engineQ.Set([]deezer.Track{{ID: "f1"}, {ID: "f2"}}, 0)
	engineQ.SetSource(queue.Source{Kind: queue.SourceFlow})
	queueMu.Unlock()

	if !enginePlayEpisode(nil, nil, "20", 5000) {
		t.Fatal("did not start")
	}
	if len(started) != 1 || started[0].ID != "20" || !started[0].Episode || started[0].DurationMS != 5000 {
		t.Fatalf("started %+v", started)
	}
	queueMu.Lock()
	src := engineQ.Source()
	ver := engineQ.Version()
	queueMu.Unlock()
	if src.Endless() {
		t.Fatal("the Flow source survived: the refill would go on")
	}
	podcastQueueFill(nil, "20", ver)

	ts, index, _ := engineQueueSnapshot()
	if got := fmt.Sprint(rowIDs(ts)); got != "[10 20 30]" || index != 1 {
		t.Fatalf("queue %s index %d, want [10 20 30] index 1", got, index)
	}
	if cur, _ := currentTrackSnapshot(); cur.Name != "Second" || cur.AlbumName != "Show" {
		t.Fatalf("now playing not described: %+v", cur)
	}
	queueMu.Lock()
	src = engineQ.Source()
	queueMu.Unlock()
	if src.Endless() {
		t.Fatal("a show's queue has no endless source")
	}
}

// The show's list arrives after the play: when something else was played or
// queued meanwhile, it is dropped.
func TestPodcastQueueFillDropsAStaleList(t *testing.T) {
	t.Cleanup(resetEngineQueue)
	t.Cleanup(func() { setCurrentTrack(deezer.Track{}) })
	meta := deezer.Episode{ID: "20", PodcastID: "7"}
	eps := []deezer.Episode{{ID: "30"}, {ID: "20"}, {ID: "10"}}
	var started []deezer.Track
	stubPodcastQueue(t, meta, eps, &started)

	enginePlayEpisode(nil, nil, "20", 0)
	ver := queueVersion()
	queueMu.Lock()
	engineQ.Set([]deezer.Track{{ID: "song"}}, 0) // the listener started an album
	queueMu.Unlock()
	podcastQueueFill(nil, "20", ver)
	if ts, _, _ := engineQueueSnapshot(); fmt.Sprint(rowIDs(ts)) != "[song]" {
		t.Fatalf("a stale show list replaced the queue: %v", rowIDs(ts))
	}

	// The show cannot be found: the queue stays the one episode.
	enginePlayEpisode(nil, nil, "99", 0)
	podcastQueueFill(nil, "99", queueVersion())
	if ts, _, _ := engineQueueSnapshot(); fmt.Sprint(rowIDs(ts)) != "[99]" {
		t.Fatalf("queue %v, want [99]", rowIDs(ts))
	}
}

// A row added, inserted, removed or moved while the show's list is on its
// way is kept: the list is dropped rather than overwrite the edit.
func TestPodcastQueueFillKeepsAnEdit(t *testing.T) {
	t.Cleanup(resetEngineQueue)
	t.Cleanup(func() { setCurrentTrack(deezer.Track{}) })
	meta := deezer.Episode{ID: "20", PodcastID: "7"}
	eps := []deezer.Episode{{ID: "30"}, {ID: "20"}, {ID: "10"}}
	var started []deezer.Track
	stubPodcastQueue(t, meta, eps, &started)

	enginePlayEpisode(nil, nil, "20", 0)
	ver := queueVersion()
	engineQueueInsertNext([]deezer.Track{{ID: "song"}}) // "play next" during the fill
	podcastQueueFill(nil, "20", ver)
	if ts, i, _ := engineQueueSnapshot(); fmt.Sprint(rowIDs(ts)) != "[20 song]" || i != 0 {
		t.Fatalf("the insert was overwritten: %v at %d", rowIDs(ts), i)
	}

	// Untouched, the same fill goes through.
	resetEngineQueue()
	enginePlayEpisode(nil, nil, "20", 0)
	podcastQueueFill(nil, "20", queueVersion())
	if ts, _, _ := engineQueueSnapshot(); fmt.Sprint(rowIDs(ts)) != "[10 20 30]" {
		t.Fatalf("queue %v, want the show", rowIDs(ts))
	}
}

// A play overtaken by a newer one while its stream resolves starts nothing,
// leaves the queue alone and is no error: POST /api/player/play answers OK.
func TestPlayEpisodeSupersededIsNoError(t *testing.T) {
	t.Cleanup(resetEngineQueue)
	var started []deezer.Track
	stubPodcastQueue(t, deezer.Episode{ID: "20", PodcastID: "7"}, nil, &started)
	prevResolve := podcastQueueResolve
	failing := false
	podcastQueueResolve = func(c *deezer.Client, tr deezer.Track) (*deezer.StreamPlan, int64, error) {
		playSeq.Add(1) // the listener started something else meanwhile
		if failing {
			return nil, 0, errors.New("no stream")
		}
		return prevResolve(c, tr)
	}
	prevClient, prevPlayer := client, player
	mu.Lock()
	client, player = &deezer.Client{}, &audio.Player{}
	mu.Unlock()
	t.Cleanup(func() { mu.Lock(); client, player = prevClient, prevPlayer; mu.Unlock() })
	queueMu.Lock()
	engineQ.Set([]deezer.Track{{ID: "f1"}}, 0)
	queueMu.Unlock()

	for _, f := range []bool{false, true} {
		failing = f
		if err := (&webEngine{}).Play(webapi.PlayRequest{EpisodeID: "20"}); err != nil {
			t.Fatalf("superseded (resolve failing=%v): %v, want no error", f, err)
		}
	}
	if ts, _, _ := engineQueueSnapshot(); fmt.Sprint(rowIDs(ts)) != "[f1]" || len(started) != 0 {
		t.Fatalf("queue %v, started %v: want nothing done", rowIDs(ts), started)
	}

	// Not overtaken, a failed resolve is still an error.
	podcastQueueResolve = func(*deezer.Client, deezer.Track) (*deezer.StreamPlan, int64, error) {
		return nil, 0, errors.New("no stream")
	}
	if err := (&webEngine{}).Play(webapi.PlayRequest{EpisodeID: "20"}); err == nil {
		t.Fatal("a failed start answered OK")
	}
}

// An episode whose stream cannot be resolved leaves the queue as it was.
func TestPlayEpisodeKeepsTheQueueWhenItCannotStart(t *testing.T) {
	t.Cleanup(resetEngineQueue)
	var started []deezer.Track
	stubPodcastQueue(t, deezer.Episode{ID: "20", PodcastID: "7"}, nil, &started)
	queueMu.Lock()
	engineQ.Set([]deezer.Track{{ID: "f1"}, {ID: "f2"}}, 1)
	engineQ.SetSource(queue.Source{Kind: queue.SourceFlow})
	queueMu.Unlock()
	if enginePlayEpisode(nil, nil, "404", 0) {
		t.Fatal("started without a stream")
	}
	ts, i, _ := engineQueueSnapshot()
	queueMu.Lock()
	endless := engineQ.Source().Endless()
	queueMu.Unlock()
	if fmt.Sprint(rowIDs(ts)) != "[f1 f2]" || i != 1 || !endless || len(started) != 0 {
		t.Fatalf("queue %v at %d endless %v started %v: want the Flow queue untouched", rowIDs(ts), i, endless, started)
	}
}

// The auto-advance asks the marks and Deezer's cached bookmarks whether an
// episode was heard, without waiting for Deezer.
func TestPodMarksHeard(t *testing.T) {
	config.SetBaseDir(t.TempDir())
	t.Cleanup(func() { config.SetBaseDir("") })
	prevUser := podMarksUserID
	t.Cleanup(func() {
		podMarksUserID = prevUser
		podBookmarksMu.Lock()
		podBookmarksUser, podBookmarks = "", nil
		podBookmarksMu.Unlock()
	})
	podMarksUserID = func(*deezer.Client) string { return "781" }
	prevClient := client
	mu.Lock()
	client = &deezer.Client{}
	mu.Unlock()
	t.Cleanup(func() { mu.Lock(); client = prevClient; mu.Unlock() })
	c := curClient()
	if err := podMarksStore(c).SetPlayed("1", true); err != nil {
		t.Fatal(err)
	}
	if err := podMarksStore(c).Record("2", 1000, 3_600_000); err != nil {
		t.Fatal(err)
	}
	podRememberBookmarks("781", []deezer.EpisodeProgress{
		{Episode: deezer.Episode{ID: "3"}, Played: true},
		{Episode: deezer.Episode{ID: "2"}, PositionMS: 3_590_000},
	})
	for id, want := range map[string]bool{"1": true, "2": true, "3": true, "4": false} {
		if got := podMarksHeard(deezer.Track{ID: id, DurationMS: 3_600_000, Episode: true}); got != want {
			t.Errorf("episode %s heard=%v, want %v", id, got, want)
		}
	}
}

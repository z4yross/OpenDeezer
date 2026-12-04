//go:build webapp

package main

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

// A show of three episodes, newest first as Deezer lists them.
func videoShow(t *testing.T) *[]deezer.Track {
	t.Helper()
	t.Cleanup(resetEngineQueue)
	t.Cleanup(func() { setCurrentTrack(deezer.Track{}) })
	meta := deezer.Episode{ID: "20", Title: "Second", PodcastID: "7", PodcastName: "Show"}
	eps := []deezer.Episode{
		{ID: "30", ReleaseDate: "2026-03-01"}, {ID: "20", ReleaseDate: "2026-02-01"}, {ID: "10", ReleaseDate: "2026-01-01"},
	}
	var started []deezer.Track
	stubPodcastQueue(t, meta, eps, &started)
	return &started
}

// An episode that plays as its video still makes its show the queue, the
// cursor on it, and the engine plays nothing.
func TestQueueEpisodeLoadsTheShowWithoutPlaying(t *testing.T) {
	started := videoShow(t)
	setCurrentTrack(deezer.Track{ID: "song"}) // what the engine had (paused by the video)
	queueMu.Lock()
	engineQ.Set([]deezer.Track{{ID: "f1"}, {ID: "song"}}, 1)
	engineQ.SetSource(queue.Source{Kind: queue.SourceFlow})
	queueMu.Unlock()

	// An auto-advance of the old queue still resolving must not start after this.
	seq := nextPlaySeq()
	engineQueueEpisode(nil, "20", 5000)
	if !playSuperseded(seq) {
		t.Fatal("loading the show did not supersede an auto-advance in flight")
	}
	podcastQueueFill(nil, "20", queueVersion())

	ts, index, _ := engineQueueSnapshot()
	if got := fmt.Sprint(rowIDs(ts)); got != "[10 20 30]" || index != 1 {
		t.Fatalf("queue %s index %d, want [10 20 30] index 1", got, index)
	}
	queueMu.Lock()
	endless := engineQ.Source().Endless()
	queueMu.Unlock()
	if len(*started) != 0 || endless {
		t.Fatalf("started %v, endless source %v: want nothing played and Flow gone", *started, endless)
	}
	if cur := currentTrack(); cur.ID != "song" {
		t.Fatalf("now playing changed to %q", cur.ID)
	}

	// The same episode again (the video restarted, or the UI stepped onto it):
	// the queue stays as it is.
	gen := queueVersion()
	engineQueueEpisode(nil, "20", 5000)
	if queueVersion() != gen {
		t.Fatal("loading the current row again replaced the queue")
	}
}

// Playing the episode that is the queue's current row (the next episode has
// no video) plays that row and keeps the show's queue.
func TestPlayEpisodeOnTheCurrentRowKeepsTheQueue(t *testing.T) {
	started := videoShow(t)
	engineQueueEpisode(nil, "20", 0)
	podcastQueueFill(nil, "20", queueVersion())
	if tr, _, moved := engineQueueStep(webapi.StepNext); !moved || tr.ID != "30" {
		t.Fatalf("step: %q %v", tr.ID, moved)
	}
	gen := queueVersion()
	if !enginePlayEpisode(nil, nil, "30", 0) {
		t.Fatal("did not start")
	}
	if queueVersion() != gen {
		t.Fatal("the queue was replaced")
	}
	if len(*started) != 1 || (*started)[0].ID != "30" || (*started)[0].AlbumName != "Show" {
		t.Fatalf("started %+v, want the queued row of episode 30", *started)
	}
}

// The cursor steps through the show without playing; next-unheard goes past
// heard episodes and stays put when every episode left was heard.
func TestQueueStep(t *testing.T) {
	t.Cleanup(resetEngineQueue)
	stubHeard(t, "e2", "e3", "e5")
	queueMu.Lock()
	engineQ.Set(episodes("e1", "e2", "e3", "e4", "e5"), 0)
	queueMu.Unlock()

	if tr, i, moved := engineQueueStep(webapi.StepNextUnheard); !moved || tr.ID != "e4" || i != 3 {
		t.Fatalf("next-unheard: %q %d %v, want e4 3", tr.ID, i, moved)
	}
	if tr, i, moved := engineQueueStep(webapi.StepNextUnheard); moved || tr.ID != "e4" || i != 3 {
		t.Fatalf("all heard: %q %d %v, want to stay on e4", tr.ID, i, moved)
	}
	if tr, _, moved := engineQueueStep(webapi.StepNext); !moved || tr.ID != "e5" {
		t.Fatalf("next plays heard ones too: %q %v", tr.ID, moved)
	}
	if tr, _, moved := engineQueueStep(webapi.StepPrev); !moved || tr.ID != "e4" {
		t.Fatalf("prev: %q %v", tr.ID, moved)
	}

	res, err := (&webEngine{}).QueueStep(webapi.StepNext)
	var wire struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
	}
	if err != nil || !res.Moved || res.Index != 4 || json.Unmarshal(res.Track, &wire) != nil || wire.ID != "e5" || wire.Kind != "episode" {
		t.Fatalf("QueueStep: %+v %s %v", res, res.Track, err)
	}

	resetEngineQueue()
	res, err = (&webEngine{}).QueueStep(webapi.StepNext)
	if err != nil || res.Moved || string(res.Track) != "null" {
		t.Fatalf("empty queue: %+v %s %v", res, res.Track, err)
	}
}

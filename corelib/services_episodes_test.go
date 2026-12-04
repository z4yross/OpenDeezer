package main

import (
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
)

// stubHeard makes episodeHeard answer from a set of ids for one test.
func stubHeard(t *testing.T, ids ...string) {
	t.Helper()
	heard := map[string]bool{}
	for _, id := range ids {
		heard[id] = true
	}
	prev := episodeHeard
	episodeHeard = func(tr deezer.Track) bool { return heard[tr.ID] }
	t.Cleanup(func() { episodeHeard = prev })
}

func episodes(ids ...string) []deezer.Track {
	ts := make([]deezer.Track, len(ids))
	for i, id := range ids {
		ts[i] = deezer.Track{ID: id, Episode: true}
	}
	return ts
}

// A show's queue keeps the episodes already heard, but the auto-advance goes
// past them to the next one not heard.
func TestEngineQueueAdvanceSkipsHeardEpisodes(t *testing.T) {
	t.Cleanup(resetEngineQueue)
	stubHeard(t, "e2", "e3", "e5")
	queueMu.Lock()
	engineQ.Set(episodes("e1", "e2", "e3", "e4", "e5"), 0)
	queueMu.Unlock()

	next, ok := engineQueueAdvance("e1")
	if !ok || next.ID != "e4" {
		t.Fatalf("after e1: %q ok=%v, want e4 (e2 and e3 were heard)", next.ID, ok)
	}
	if engineQueueIndex() != 3 {
		t.Fatalf("cursor at %d, want 3", engineQueueIndex())
	}
	// Only e5 is left and it was heard: playback ends, the cursor stays on e4.
	if _, ok := engineQueueAdvance("e4"); ok {
		t.Fatal("advanced although every episode left was heard")
	}
	if engineQueueIndex() != 3 {
		t.Fatalf("cursor moved to %d after giving up, want 3", engineQueueIndex())
	}
	// The heard ones stay in the queue.
	if ts, _, _ := engineQueueSnapshot(); len(ts) != 5 {
		t.Fatalf("queue has %d rows, want 5", len(ts))
	}
	// Neither the episodes gone past nor the give-up left anything in the
	// history: previous goes back to e1, the episode actually left.
	queueMu.Lock()
	engineQ.Prev()
	back, _ := engineQ.Current()
	queueMu.Unlock()
	if back.ID != "e1" {
		t.Fatalf("prev went to %q, want e1", back.ID)
	}
}

// Repeat-one replays the episode even when it was heard; repeat-all wraps
// past the heard ones and never loops forever.
func TestEngineQueueAdvanceHeardEpisodesRepeat(t *testing.T) {
	t.Cleanup(resetEngineQueue)
	stubHeard(t, "e1", "e2", "e3")
	queueMu.Lock()
	engineQ.Set(episodes("e1", "e2", "e3"), 0)
	engineQ.SetRepeat(queue.RepeatOne)
	queueMu.Unlock()
	if next, ok := engineQueueAdvance("e1"); !ok || next.ID != "e1" {
		t.Fatalf("repeat-one: %q ok=%v", next.ID, ok)
	}

	queueMu.Lock()
	engineQ.SetRepeat(queue.RepeatAll)
	queueMu.Unlock()
	if _, ok := engineQueueAdvance("e1"); ok {
		t.Fatal("repeat-all with every episode heard must stop")
	}

	stubHeard(t, "e2", "e3")
	queueMu.Lock()
	engineQ.Set(episodes("e1", "e2", "e3"), 1)
	engineQ.SetRepeat(queue.RepeatAll)
	queueMu.Unlock()
	if next, ok := engineQueueAdvance("e2"); !ok || next.ID != "e1" {
		t.Fatalf("repeat-all wrap: %q ok=%v, want e1", next.ID, ok)
	}
}

// Songs never ask whether they were heard.
func TestEngineQueueAdvanceSongsUnaffected(t *testing.T) {
	t.Cleanup(resetEngineQueue)
	prev := episodeHeard
	episodeHeard = func(deezer.Track) bool { t.Fatal("asked about a song"); return true }
	t.Cleanup(func() { episodeHeard = prev })
	queueMu.Lock()
	engineQ.Set([]deezer.Track{{ID: "1"}, {ID: "2"}}, 0)
	queueMu.Unlock()
	if next, ok := engineQueueAdvance("1"); !ok || next.ID != "2" {
		t.Fatalf("song advance: %q ok=%v", next.ID, ok)
	}
}

// An episode row keeps its kind through the queue's wire form (the UI and
// other Connect devices send rows back with a queue edit).
func TestTrackFromWireKeepsEpisodeKind(t *testing.T) {
	ts, err := queueTracksFromJSON(`[{"id":"1","name":"Ep","kind":"episode"},{"id":"2","name":"Song"}]`)
	if err != nil || len(ts) != 2 {
		t.Fatalf("decode: %v %v", ts, err)
	}
	if !ts[0].Episode || ts[1].Episode {
		t.Fatalf("kinds: %+v", ts)
	}
	ep := deezer.Episode{ID: "9", Title: "x"}.AsTrack()
	if !ep.Episode {
		t.Fatal("AsTrack must mark the row an episode")
	}
}

// setCurrentEpisode marks the now-playing row an episode, so its wire form
// says so too.
func TestSetCurrentEpisodeMarksTheRow(t *testing.T) {
	t.Cleanup(func() { setCurrentTrack(deezer.Track{}) })
	setCurrentEpisode(deezer.Track{ID: "5"})
	if cur, _ := currentTrackSnapshot(); !cur.Episode {
		t.Fatal("not marked")
	}
}

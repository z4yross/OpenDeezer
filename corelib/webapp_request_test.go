//go:build webapp

package main

import (
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
)

// o325: what a guest picks waits its turn. A request sent to the queue goes
// behind the requests made before it and ahead of the rest of the queue, the
// playing row stays the playing row, and "next" keeps its own meaning.
func TestQueueRequestWaitsItsTurn(t *testing.T) {
	h, _ := webTestEngine(t)
	t.Cleanup(resetEngineQueue)
	prev := requestStartsPlayback
	requestStartsPlayback = func() bool { return false } // music is playing
	t.Cleanup(func() { requestStartsPlayback = prev })
	loadPlaying(richTracks(3), 0, queue.Source{})
	first := queueIDs()

	for _, body := range []string{
		`{"tracks":[{"id":"901","name":"a"}],"request":true}`,
		`{"tracks":[{"id":"902","name":"b"}],"request":true}`,
		`{"tracks":[{"id":"901","name":"a"}],"request":true}`, // tapped twice: once in the queue
	} {
		if code, out := webDo(t, h, "POST", "/api/queue/add", body); code != 200 {
			t.Fatalf("request %s: %d %v", body, code, out)
		}
	}
	ids := seqIDs("t", 3)
	if want := ids[0] + ",901,902," + ids[1] + "," + ids[2]; queueIDs() != want {
		t.Fatalf("queue = %s, want %s (was %s)", queueIDs(), want, first)
	}
	if engineQueueIndex() != 0 {
		t.Fatalf("a request moved the cursor to %d", engineQueueIndex())
	}

	if code, out := webDo(t, h, "POST", "/api/queue/add", `{"tracks":[{"id":"903"}],"next":true,"request":true}`); code != 400 {
		t.Fatalf("next with request: %d %v", code, out)
	}
}

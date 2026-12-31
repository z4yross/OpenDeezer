//go:build webapp

package main

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/control"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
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

// Two guests tap within the second an idle player needs to resolve its first
// stream: the music starts once, with one of the two, and the other waits
// behind it. Neither is skipped.
func TestQueueRequestStartsTheMusicOnce(t *testing.T) {
	h, _ := webTestEngine(t)
	t.Cleanup(resetEngineQueue)
	resetEngineQueue()
	var stopped atomic.Bool
	stopped.Store(true)
	var plays []string
	prevStart, prevPlay := requestStartsPlayback, requestPlay
	requestStartsPlayback = stopped.Load
	requestPlay = func(tr deezer.Track) error {
		time.Sleep(50 * time.Millisecond) // the stream resolves; the player is still stopped
		plays = append(plays, tr.ID)      // under requestMu
		stopped.Store(false)
		return nil
	}
	t.Cleanup(func() { requestStartsPlayback, requestPlay = prevStart, prevPlay })

	var wg sync.WaitGroup
	for _, id := range []string{"901", "902"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body := `{"tracks":[{"id":"` + id + `","name":"x"}],"request":true}`
			if code, out := webDo(t, h, "POST", "/api/queue/add", body); code != 200 {
				t.Errorf("request %s: %d %v", id, code, out)
			}
		}()
	}
	wg.Wait()
	if len(plays) != 1 {
		t.Fatalf("the music started %d times (%v), want once", len(plays), plays)
	}
	other := "902"
	if plays[0] == "902" {
		other = "901"
	}
	if want := plays[0] + "," + other; queueIDs() != want || engineQueueIndex() != 0 {
		t.Fatalf("queue = %s at %d, want %s at 0", queueIDs(), engineQueueIndex(), want)
	}
}

// A stopped player with requests still waiting (the queue was stopped by
// hand): a new request starts the one that waited longest, not itself.
func TestQueueRequestStartsWithTheOldestWaiting(t *testing.T) {
	h, _ := webTestEngine(t)
	t.Cleanup(resetEngineQueue)
	var stopped atomic.Bool
	var played string
	prevStart, prevPlay := requestStartsPlayback, requestPlay
	requestStartsPlayback = stopped.Load
	requestPlay = func(tr deezer.Track) error { played = tr.ID; return nil }
	t.Cleanup(func() { requestStartsPlayback, requestPlay = prevStart, prevPlay })
	loadPlaying(richTracks(2), 0, queue.Source{})

	add := func(id string) {
		t.Helper()
		if code, out := webDo(t, h, "POST", "/api/queue/add", `{"tracks":[{"id":"`+id+`"}],"request":true}`); code != 200 {
			t.Fatalf("request %s: %d %v", id, code, out)
		}
	}
	add("901")
	stopped.Store(true)
	add("902")
	if played != "901" || engineQueueIndex() != 1 {
		t.Fatalf("played %q at %d, want 901 at 1 (queue %s)", played, engineQueueIndex(), queueIDs())
	}
	// Asking again for one that waits, while stopped, starts the music too.
	played = ""
	add("902")
	if played != "902" || engineQueueIndex() != 2 {
		t.Fatalf("played %q at %d, want 902 at 2 (queue %s)", played, engineQueueIndex(), queueIDs())
	}
}

// Playback routed to a device of the older remote control: a request is sent
// to that device's queue. When it cannot be reached the guest gets the error;
// the local queue, which nobody hears, is left alone.
func TestQueueRequestGoesToTheRoutedDevice(t *testing.T) {
	h, _ := webTestEngine(t)
	t.Cleanup(resetEngineQueue)
	loadPlaying(richTracks(2), 0, queue.Source{})
	before := queueIDs()
	rc := control.NewClient("http://127.0.0.1:1", "", "") // nothing listens there
	mu.Lock()
	prev := remoteCli
	remoteCli = rc
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		remoteCli = prev
		mu.Unlock()
	})
	code, out := webDo(t, h, "POST", "/api/queue/add", `{"tracks":[{"id":"901"}],"request":true}`)
	if code == 200 {
		t.Fatalf("a request the routed device never got was confirmed: %v", out)
	}
	if queueIDs() != before {
		t.Fatalf("the request went to the local queue: %s", queueIDs())
	}
}

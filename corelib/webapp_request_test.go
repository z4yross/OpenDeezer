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
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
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
	var playsMu sync.Mutex
	var plays []string
	prevStart, prevPlay := requestStartsPlayback, requestPlay
	requestStartsPlayback = stopped.Load
	requestPlay = func(tr deezer.Track) error {
		time.Sleep(50 * time.Millisecond) // the stream resolves; the player is still stopped
		playsMu.Lock()
		plays = append(plays, tr.ID)
		playsMu.Unlock()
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

// Between two tracks the player is stopped while the next one resolves, and
// so it is during a jump. A request made in that gap queues behind the row on
// its way; it does not start itself and drop that row.
func TestQueueRequestDoesNotStartOverARowOnItsWay(t *testing.T) {
	h, _ := webTestEngine(t)
	t.Cleanup(resetEngineQueue)
	played := ""
	prevStart, prevPlay := requestStartsPlayback, requestPlay
	requestStartsPlayback = func() bool { return true } // stopped: the gap between two tracks
	requestPlay = func(tr deezer.Track) error { played = tr.ID; return nil }
	t.Cleanup(func() { requestStartsPlayback, requestPlay = prevStart, prevPlay })
	loadPlaying(richTracks(3), 1, queue.Source{}) // the cursor is on the row that resolves

	startsInFlight.Add(1) // the advance (or a jump) resolving its stream
	code, out := webDo(t, h, "POST", "/api/queue/add", `{"tracks":[{"id":"901"}],"request":true}`)
	startsInFlight.Add(-1)
	if code != 200 {
		t.Fatalf("request: %d %v", code, out)
	}
	ids := seqIDs("t", 3)
	if played != "" || engineQueueIndex() != 1 {
		t.Fatalf("the request started %q and moved the cursor to %d", played, engineQueueIndex())
	}
	if want := ids[0] + "," + ids[1] + ",901," + ids[2]; queueIDs() != want {
		t.Fatalf("queue = %s, want %s", queueIDs(), want)
	}
	if startsInFlight.Load() != 0 {
		t.Fatalf("starts in flight = %d after the request", startsInFlight.Load())
	}
}

// Two guests ask within the same second on an idle player. The first claims
// the start, the second only queues behind it; then the first cannot be
// started. The second is played instead of waiting for ever, and the guest
// who asked for the first gets the error.
func TestQueueRequestPlaysTheNextWhenTheStartFails(t *testing.T) {
	h, _ := webTestEngine(t)
	t.Cleanup(resetEngineQueue)
	resetEngineQueue()
	var stopped atomic.Bool
	stopped.Store(true)
	var plays []string
	second := 0
	prevStart, prevPlay := requestStartsPlayback, requestPlay
	requestStartsPlayback = stopped.Load
	requestPlay = func(tr deezer.Track) error {
		plays = append(plays, tr.ID)
		if tr.ID == "901" {
			// While 901 resolves, the second guest asks: a start is under way, so it queues.
			second, _ = webDo(t, h, "POST", "/api/queue/add", `{"tracks":[{"id":"902"}],"request":true}`)
			return webapi.Upstreamf("could not start track 901")
		}
		stopped.Store(false)
		return nil
	}
	t.Cleanup(func() { requestStartsPlayback, requestPlay = prevStart, prevPlay })

	code, _ := webDo(t, h, "POST", "/api/queue/add", `{"tracks":[{"id":"901"}],"request":true}`)
	if code == 200 {
		t.Fatal("the request that could not be started was confirmed")
	}
	if second != 200 {
		t.Fatalf("the second request: %d", second)
	}
	if len(plays) != 2 || plays[1] != "902" {
		t.Fatalf("plays = %v, want 901 then 902", plays)
	}
	if queueIDs() != "901,902" || engineQueueIndex() != 1 {
		t.Fatalf("queue = %s at %d, want 901,902 at 1", queueIDs(), engineQueueIndex())
	}
	if startsInFlight.Load() != 0 {
		t.Fatalf("starts in flight = %d afterwards", startsInFlight.Load())
	}
}

// A run of requests that cannot be played ends: after the failed start a few
// of the waiting ones are tried, not all of them for ever.
func TestQueueRequestFailedStartsAreBounded(t *testing.T) {
	h, _ := webTestEngine(t)
	t.Cleanup(resetEngineQueue)
	resetEngineQueue()
	var plays []string
	prevStart, prevPlay := requestStartsPlayback, requestPlay
	requestStartsPlayback = func() bool { return true }
	requestPlay = func(tr deezer.Track) error {
		plays = append(plays, tr.ID)
		if len(plays) == 1 {
			for _, id := range []string{"902", "903", "904", "905", "906"} {
				webDo(t, h, "POST", "/api/queue/add", `{"tracks":[{"id":"`+id+`"}],"request":true}`)
			}
		}
		return webapi.Upstreamf("could not start track %s", tr.ID)
	}
	t.Cleanup(func() { requestStartsPlayback, requestPlay = prevStart, prevPlay })

	webDo(t, h, "POST", "/api/queue/add", `{"tracks":[{"id":"901"}],"request":true}`)
	if len(plays) != 1+maxRequestSkips {
		t.Fatalf("%d starts tried (%v), want %d", len(plays), plays, 1+maxRequestSkips)
	}
	if startsInFlight.Load() != 0 {
		t.Fatalf("starts in flight = %d afterwards", startsInFlight.Load())
	}
}

// A track ends and the next one cannot be started; a guest asks for a song
// while the auto-advance retries. The request queues behind the track being
// retried (a run is a start in flight, its waits included), and when the run
// gives that track up and skips it, the request is the row it plays.
func TestQueueRequestIsReachedWhenTheAdvanceSkipsAFailedTrack(t *testing.T) {
	h, _ := webTestEngine(t)
	t.Cleanup(resetEngineQueue)
	prevSleep := autoAdvanceSleep
	autoAdvanceSleep = func(time.Duration) {}
	t.Cleanup(func() { autoAdvanceSleep = prevSleep })
	requestPlayed := ""
	prevStart, prevPlay := requestStartsPlayback, requestPlay
	requestStartsPlayback = func() bool { return true } // stopped all along: nothing starts
	requestPlay = func(tr deezer.Track) error { requestPlayed = tr.ID; return nil }
	t.Cleanup(func() { requestStartsPlayback, requestPlay = prevStart, prevPlay })

	ids := seqIDs("t", 3)
	loadPlaying(richTracks(3), 1, queue.Source{}) // the advance moved onto the row that will not start
	failing := ids[1]
	var tried []string
	asked := 0
	try := func(tr deezer.Track, _ uint64) bool {
		tried = append(tried, tr.ID)
		if tr.ID != failing {
			return true
		}
		if len(tried) == 1 {
			asked, _ = webDo(t, h, "POST", "/api/queue/add", `{"tracks":[{"id":"901"}],"request":true}`)
		}
		return false
	}
	if !autoAdvanceRun(richTracks(3)[1], nextPlaySeq(), 0, try) {
		t.Fatalf("the run started nothing (tried %v)", tried)
	}
	if asked != 200 {
		t.Fatalf("the request made during the retry: %d", asked)
	}
	if requestPlayed != "" {
		t.Fatalf("the request started itself (%s) over the track being retried", requestPlayed)
	}
	if want := []string{failing, failing, "901"}; len(tried) != 3 || tried[2] != "901" {
		t.Fatalf("tried %v, want %v", tried, want)
	}
	if want := ids[0] + "," + ids[1] + ",901," + ids[2]; queueIDs() != want || engineQueueIndex() != 2 {
		t.Fatalf("queue = %s at %d, want %s at 2", queueIDs(), engineQueueIndex(), want)
	}
	if startsInFlight.Load() != 0 {
		t.Fatalf("starts in flight = %d after the run", startsInFlight.Load())
	}
}

// A retry that a pause holds back makes the player a paused one for requests
// (requestStartsPlayback reads this), until something else plays.
func TestAutoAdvanceHasHeld(t *testing.T) {
	webTestEngine(t)
	t.Cleanup(resetEngineQueue)
	loadPlaying(richTracks(2), 0, queue.Source{})
	if autoAdvanceHasHeld() {
		t.Fatal("a hold is reported with no retry")
	}
	autoAdvanceRetrySet(richTracks(2)[0], nextPlaySeq())
	if !autoAdvanceHold() {
		t.Fatal("nothing to hold")
	}
	t.Cleanup(func() { autoAdvanceResumeHeld() })
	if !autoAdvanceHasHeld() {
		t.Fatal("the held track is not reported")
	}
	playSeq.Add(1) // something else played since: the hold is over
	if autoAdvanceHasHeld() {
		t.Fatal("a superseded hold still counts")
	}
}

//go:build webapp

package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/party"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
)

func queueIDs() string {
	ts, _, _ := engineQueueSnapshot()
	ids := make([]string, len(ts))
	for i, t := range ts {
		ids[i] = t.ID
	}
	return strings.Join(ids, ",")
}

// The real handler: the desktop UI needs the client header, a LAN caller a
// session, and the engine API is closed to both without them.
func TestWebServerAuthLayer(t *testing.T) {
	h := webTestHandler(t)
	do := func(remote, host string, client bool) int {
		req := httptest.NewRequest("GET", "http://"+host+"/api/player", nil)
		req.RemoteAddr = remote
		if client {
			req.Header.Set("X-OpenDeezer-Client", "1")
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr.Code
	}
	if c := do("127.0.0.1:5000", "127.0.0.1:7655", false); c != 403 {
		t.Fatalf("loopback without the client header: %d", c)
	}
	if c := do("127.0.0.1:5000", "127.0.0.1:7655", true); c != 200 {
		t.Fatalf("loopback with the client header: %d", c)
	}
	if c := do("192.168.1.50:5000", "192.168.1.10:7655", true); c != 401 {
		t.Fatalf("LAN caller without a session: %d", c)
	}
}

// The engine side of the party coordinator, on the real engine queue.
func TestPartyPlaybackAdapter(t *testing.T) {
	_ = webTestHandler(t) // no session, empty queue
	e := &webEngine{}
	if !e.Idle() || e.HasNext() {
		t.Fatal("an empty engine must be idle with nothing queued")
	}
	queueMu.Lock()
	engineQ.Set([]deezer.Track{{ID: "1"}, {ID: "2"}}, 0)
	engineQ.SetShuffle(true)
	engineQ.SetRepeat(queue.RepeatOne)
	queueMu.Unlock()

	entry := party.Track{ID: "50", Title: "Fifty", Artist: "A", DurationSec: 200}
	if err := e.EnsureNext(entry); err != nil {
		t.Fatal(err)
	}
	if got := queueIDs(); got != "1,50,2" {
		t.Fatalf("queue after EnsureNext: %s", got)
	}
	queueMu.Lock()
	next, ok := engineQ.PeekNext()
	shuffle, repeat, ver := engineQ.Shuffle(), engineQ.Repeat(), engineQ.Version()
	queueMu.Unlock()
	if !ok || next.ID != "50" || next.Name != "Fifty" || next.DurationMS != 200_000 || shuffle || repeat == queue.RepeatOne {
		t.Fatalf("the entry must be the deterministic next (what the preloader arms): %+v ok=%v shuffle=%v repeat=%v", next, ok, shuffle, repeat)
	}
	if cand, ok := preloadCandidate(); ok && cand.ID != "50" {
		t.Fatalf("preload candidate: %+v", cand)
	}
	// Idempotent: a second call changes nothing (so it cannot loop on its own
	// notification).
	if err := e.EnsureNext(entry); err != nil {
		t.Fatal(err)
	}
	queueMu.Lock()
	ver2 := engineQ.Version()
	queueMu.Unlock()
	if queueIDs() != "1,50,2" || ver2 != ver {
		t.Fatalf("EnsureNext is not idempotent: %s (version %d -> %d)", queueIDs(), ver, ver2)
	}
	if !e.HasNext() {
		t.Fatal("HasNext")
	}
	e.Unqueue("50")
	e.Unqueue("1") // the playing row is never removed
	if got := queueIDs(); got != "1,2" {
		t.Fatalf("queue after Unqueue: %s", got)
	}
	if _, err := e.AppendFlow(); err == nil {
		t.Fatal("AppendFlow without a session must fail")
	}
	if _, err := e.TrackInfo("1"); err == nil {
		t.Fatal("TrackInfo without a session must fail")
	}
}

// Security review, finding 2b: during an advance the cursor moves onto the
// party's entry before the stream is resolved. EnsureNext in that window must
// not insert a second copy.
func TestEnsureNextDuringAnAdvance(t *testing.T) {
	_ = webTestHandler(t)
	e := &webEngine{}
	entry := party.Track{ID: "50", Title: "Fifty"}
	queueMu.Lock()
	engineQ.Set([]deezer.Track{{ID: "1"}, {ID: "50"}, {ID: "2"}}, 1) // cursor on the entry
	queueMu.Unlock()
	setCurrentTrack(deezer.Track{ID: "1"}) // still audible: 50 has not started
	if err := e.EnsureNext(entry); err != nil {
		t.Fatal(err)
	}
	if got := queueIDs(); got != "1,50,2" {
		t.Fatalf("EnsureNext during the advance duplicated the entry: %s", got)
	}
	// Once it plays, the same track proposed again is a new row.
	setCurrentTrack(deezer.Track{ID: "50"})
	if err := e.EnsureNext(entry); err != nil {
		t.Fatal(err)
	}
	if got := queueIDs(); got != "1,50,50,2" {
		t.Fatalf("a re-proposal of the playing track must be queued: %s", got)
	}
}

// Finding 2a, wiring only: engineTrackFailed forwards to the web server with
// and without a party and ignores tracks without an id. What the coordinator
// does with the report is covered in internal/webhost with a fake engine; a
// real failed play needs a session and an audio device.
func TestEngineTrackFailedHook(t *testing.T) {
	h := webTestHandler(t)
	code, body := webDo(t, h, "POST", "/api/party", `{"rules":{"flowFill":false}}`)
	if code != 200 {
		t.Fatalf("create party: %d %v", code, body)
	}
	srv := webHandler.Load()
	if srv == nil {
		t.Fatal("no web server")
	}
	engineTrackFailed(deezer.Track{})
	engineTrackFailed(deezer.Track{ID: "50"})
	engineTrackStarted(deezer.Track{ID: "51"})
	code, body = webDo(t, h, "GET", "/api/party/snapshot", "")
	if code != 200 || body["failed"] == nil {
		t.Fatalf("snapshot: %d %v", code, body)
	}
	if code, _ := webDo(t, h, "DELETE", "/api/party", ""); code != 200 {
		t.Fatalf("end party: %d", code)
	}
	engineTrackFailed(deezer.Track{ID: "50"})
}

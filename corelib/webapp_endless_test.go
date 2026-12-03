//go:build webapp

package main

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
)

// fakeSource stands in for Deezer: each fetch returns the next scripted batch
// (or error) and records the call.
type fakeSource struct {
	mu      sync.Mutex
	next    int // id of the next generated track
	size    int // tracks per generated batch
	err     error
	batches [][]deezer.Track // scripted batches, used before generated ones
	calls   []string         // "kind/id/seed" per fetch
}

func (f *fakeSource) fetch(_ *deezer.Client, src queue.Source, seed string) ([]deezer.Track, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, src.Kind+"/"+src.ID+"/"+seed)
	if f.err != nil {
		return nil, f.err
	}
	if len(f.batches) > 0 {
		b := f.batches[0]
		f.batches = f.batches[1:]
		return b, nil
	}
	out := make([]deezer.Track, f.size)
	for i := range out {
		out[i] = deezer.Track{ID: strconv.Itoa(f.next)}
		f.next++
	}
	return out, nil
}

func (f *fakeSource) set(fn func()) {
	f.mu.Lock()
	fn()
	f.mu.Unlock()
}

func (f *fakeSource) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func tracksOf(ids ...string) []deezer.Track {
	out := make([]deezer.Track, len(ids))
	for i, id := range ids {
		out[i] = deezer.Track{ID: id}
	}
	return out
}

// endlessTest prepares a logged-in engine without a player, a fake source and
// a clock the test moves. The refiller goroutine may run next to the test's
// own endlessStep calls: both take endlessMu and read the same fake clock, and
// a step is idempotent at a given instant, so the outcome is the same.
func endlessTest(t *testing.T) (http.Handler, *fakeSource, func(time.Duration)) {
	t.Helper()
	h, _ := webTestEngine(t)
	setTestClient(deezer.New("not-a-real-arl"))
	f := &fakeSource{next: 1000, size: 12}
	var now atomic.Int64
	now.Store(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	endlessMu.Lock()
	prevFetch, prevNow := endlessFetch, endlessNow
	endlessFetch = f.fetch
	endlessNow = func() time.Time { return time.Unix(0, now.Load()) }
	endless = endlessState{}
	endlessMu.Unlock()
	t.Cleanup(func() {
		endlessMu.Lock()
		endlessFetch, endlessNow = prevFetch, prevNow
		endless = endlessState{}
		endlessMu.Unlock()
	})
	return h, f, func(d time.Duration) { now.Add(int64(d)) }
}

// loadEndless replaces the queue with ids, cursor at index, from src.
func loadEndless(src queue.Source, index int, ids ...string) {
	queueMu.Lock()
	engineQ.Set(tracksOf(ids...), index)
	engineQ.SetSource(src)
	queueMu.Unlock()
}

func queueState() (ids string, index int, src queue.Source, version uint64) {
	queueMu.Lock()
	defer queueMu.Unlock()
	return queueIDs2(), engineQ.Index(), engineQ.Source(), engineQ.Version()
}

// queueIDs2 is queueIDs for callers that hold queueMu.
func queueIDs2() string {
	var parts []string
	for _, t := range engineQ.Tracks() {
		parts = append(parts, t.ID)
	}
	return strings.Join(parts, ",")
}

var flowSrc = queue.Source{Kind: queue.SourceFlow}

// seqIDs returns n ids: prefix1, prefix2, ...
func seqIDs(prefix string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = prefix + strconv.Itoa(i+1)
	}
	return out
}

// The owner's bug: Flow at the end of its first batch. The queue is topped up
// before it runs out, without duplicates, and only when it is low.
func TestEndlessRefillsNearTheEnd(t *testing.T) {
	_, f, advance := endlessTest(t)
	// Exactly endlessLowWater tracks after the cursor: not low yet.
	start := seqIDs("s", endlessLowWater+1)
	loadEndless(flowSrc, 0, start...)
	endlessStep()
	if f.count() != 0 {
		t.Fatalf("%d tracks left: nothing to fetch yet", endlessLowWater)
	}
	queueMu.Lock()
	engineQ.SetIndex(1) // one below the low-water mark
	queueMu.Unlock()
	// A batch that repeats queued rows, itself, and an id-less entry, and is
	// long enough to lift the queue over the mark again.
	f.set(func() { f.batches = [][]deezer.Track{tracksOf("s4", "6", "6", "", "s1", "7", "8")} })
	_, _, _, before := queueState()
	endlessStep()
	ids, index, src, after := queueState()
	if ids != strings.Join(start, ",")+",6,7,8" || index != 1 || src != flowSrc || after == before {
		t.Fatalf("after refill: %s index %d src %+v version %d -> %d", ids, index, src, before, after)
	}
	if f.count() != 1 || f.calls[0] != "flow//" {
		t.Fatalf("fetches: %v", f.calls)
	}
	// Enough again: further checks do not fetch, whatever the time.
	advance(time.Hour)
	endlessStep()
	if f.count() != 1 {
		t.Fatalf("refilled a queue that is not low: %v", f.calls)
	}
	// Walk to the end: it keeps going and never repeats a track.
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		queueMu.Lock()
		moved := engineQ.Next()
		cur, _ := engineQ.Current()
		queueMu.Unlock()
		if !moved {
			t.Fatalf("the queue ran out after %d tracks", i)
		}
		if seen[cur.ID] {
			t.Fatalf("track %s played twice", cur.ID)
		}
		seen[cur.ID] = true
		advance(endlessMinGap)
		endlessStep()
	}
}

func TestEndlessBacksOffOnFailure(t *testing.T) {
	_, f, advance := endlessTest(t)
	loadEndless(flowSrc, 0, "1")
	f.set(func() { f.err = errors.New("gw: https://example.invalid/?api_token=secret failed") })
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 2 * time.Minute, 2 * time.Minute}
	for i, w := range want {
		if got := endlessStep(); got != w {
			t.Fatalf("failure %d: retry in %v, want %v", i+1, got, w)
		}
		if f.count() != i+1 {
			t.Fatalf("failure %d: %d fetches", i+1, f.count())
		}
		// Kicks during the back-off do not fetch.
		advance(w - time.Second)
		for k := 0; k < 50; k++ {
			endlessStep()
		}
		if f.count() != i+1 {
			t.Fatalf("fetched during the back-off after failure %d", i+1)
		}
		advance(time.Second)
	}
	f.set(func() { f.err = nil })
	endlessStep()
	if ids, _, _, _ := queueState(); !strings.HasPrefix(ids, "1,1000,") {
		t.Fatalf("no refill once the source works again: %s", ids)
	}
	// The failure streak is over: the next low queue fetches after the gap.
	queueMu.Lock()
	engineQ.SetIndex(engineQ.Len() - 1)
	queueMu.Unlock()
	n := f.count()
	advance(endlessMinGap)
	endlessStep()
	if f.count() != n+1 {
		t.Fatal("back-off was not reset by a success")
	}
}

// A source with nothing new: back off, then repeat old tracks rather than
// stop, but never one that is playing or still to come.
func TestEndlessStaleSourceRepeatsInsteadOfStopping(t *testing.T) {
	_, f, advance := endlessTest(t)
	loadEndless(flowSrc, 2, "1", "2", "3", "4")
	same := tracksOf("1", "2", "3", "4")
	f.set(func() { f.batches = [][]deezer.Track{same, same, same, same} })
	for i := 0; i < endlessStaleAfter; i++ {
		wait := endlessStep()
		if wait < endlessRetryMin {
			t.Fatalf("stale batch %d: retry in %v", i+1, wait)
		}
		if ids, _, _, _ := queueState(); ids != "1,2,3,4" {
			t.Fatalf("stale batch %d was appended: %s", i+1, ids)
		}
		advance(wait)
	}
	endlessStep()
	if ids, index, _, _ := queueState(); ids != "1,2,3,4,1,2" || index != 2 {
		t.Fatalf("relaxed refill: %s index %d", ids, index)
	}
}

func TestEndlessClearedByFiniteQueue(t *testing.T) {
	h, f, _ := endlessTest(t)
	// Long enough not to be low: the refiller goroutine, woken by the
	// requests below, must have no reason to fetch while the source is set.
	long := seqIDs("l", endlessLowWater+2)
	loadEndless(flowSrc, 0, long...)
	code, body := webDo(t, h, "GET", "/api/queue", "")
	src, _ := body["source"].(map[string]any)
	if code != 200 || src["kind"] != "flow" || src["endless"] != true {
		t.Fatalf("queue body: %d %v", code, body)
	}
	code, body = webDo(t, h, "GET", "/api/player", "")
	src, _ = body["queueSource"].(map[string]any)
	if code != 200 || src["kind"] != "flow" || src["endless"] != true {
		t.Fatalf("player body: %d %v", code, body)
	}

	// Replacing the queue with an explicit list ends the source.
	code, body = webDo(t, h, "PUT", "/api/queue", `{"tracks":[{"id":"7"}],"index":0}`)
	src, _ = body["source"].(map[string]any)
	if code != 200 || src["kind"] != "" || src["endless"] != false {
		t.Fatalf("after PUT: %d %v", code, body)
	}
	endlessStep()
	if f.count() != 0 {
		t.Fatalf("a finite queue was refilled: %v", f.calls)
	}

	// So does clearing it, and loading a finite list for playback.
	loadEndless(flowSrc, 0, long...)
	if code, _ = webDo(t, h, "DELETE", "/api/queue", ""); code != 200 {
		t.Fatalf("DELETE: %d", code)
	}
	if _, _, s, _ := queueState(); s.Endless() {
		t.Fatal("clear kept the source")
	}
	loadEndless(flowSrc, 0, long...)
	engineLoadAndPlay(nil, nil, nil, 0) // album / playlist / single track path
	if _, _, s, _ := queueState(); s.Endless() {
		t.Fatal("a finite load kept the source")
	}
	endlessStep()
	if f.count() != 0 {
		t.Fatalf("fetches: %v", f.calls)
	}

	// User edits keep it, and their rows stay where they were put. The queue
	// is long enough that the edits themselves do not start a refill.
	rows := seqIDs("r", endlessLowWater+2)
	loadEndless(flowSrc, 0, rows...)
	if code, _ = webDo(t, h, "POST", "/api/queue/add", `{"tracks":{"id":"u1"},"next":true}`); code != 200 {
		t.Fatalf("add next: %d", code)
	}
	if code, _ = webDo(t, h, "POST", "/api/queue/add", `{"tracks":{"id":"u2"}}`); code != 200 {
		t.Fatalf("add: %d", code)
	}
	if f.count() != 0 {
		t.Fatalf("a queue that is not low was refilled: %v", f.calls)
	}
	queueMu.Lock()
	engineQ.SetIndex(4)
	queueMu.Unlock()
	endlessStep()
	want := "r1,u1," + strings.Join(rows[1:], ",") + ",u2,1000,1001"
	if ids, _, s, _ := queueState(); !strings.HasPrefix(ids, want) || s != flowSrc {
		t.Fatalf("after user edits: %s %+v", ids, s)
	}
}

// A batch fetched for a queue that was replaced meanwhile is dropped.
func TestEndlessDropsBatchForReplacedQueue(t *testing.T) {
	_, f, _ := endlessTest(t)
	loadEndless(flowSrc, 0, "1")
	endlessMu.Lock()
	endlessFetch = func(c *deezer.Client, src queue.Source, seed string) ([]deezer.Track, error) {
		loadEndless(flowSrc, 0, "50") // the user started Flow again during the fetch
		return f.fetch(c, src, seed)
	}
	endlessMu.Unlock()
	endlessStep()
	if ids, _, _, _ := queueState(); ids != "50" && !strings.HasPrefix(ids, "50,1012") {
		t.Fatalf("a stale batch reached the new queue: %s", ids)
	}
}

func TestEndlessLoggedOutAndRouted(t *testing.T) {
	_, f, advance := endlessTest(t)
	loadEndless(flowSrc, 0, "1")
	setTestClient(nil)
	for i := 0; i < 5; i++ {
		if d := endlessStep(); d != 0 {
			t.Fatalf("logged out: retry scheduled in %v", d)
		}
		advance(time.Minute)
	}
	if f.count() != 0 {
		t.Fatalf("fetched while logged out: %v", f.calls)
	}
	// Logout empties the queue, which ends the source.
	resetPlayback()
	if ids, _, s, _ := queueState(); ids != "" || s.Endless() {
		t.Fatalf("after logout: %q %+v", ids, s)
	}
	// A session that ends during the fetch: the batch is dropped.
	c := deezer.New("not-a-real-arl")
	setTestClient(c)
	loadEndless(flowSrc, 0, "1")
	endlessMu.Lock()
	endlessFetch = func(cl *deezer.Client, src queue.Source, seed string) ([]deezer.Track, error) {
		setTestClient(nil)
		return f.fetch(cl, src, seed)
	}
	endlessMu.Unlock()
	endlessStep()
	if ids, _, _, _ := queueState(); ids != "1" {
		t.Fatalf("a batch was appended after the session ended: %s", ids)
	}
}

func TestEndlessUnderShuffleAndRepeat(t *testing.T) {
	_, f, advance := endlessTest(t)
	loadEndless(flowSrc, 0, "1", "2", "3", "4", "5", "6")
	queueMu.Lock()
	engineQ.SetShuffle(true)
	engineQ.SetRepeat(queue.RepeatAll) // must not stop the refills, nor wrap
	queueMu.Unlock()
	t.Cleanup(resetEngineQueue)
	seen := map[string]bool{"1": true}
	for i := 0; i < 150; i++ {
		endlessStep()
		advance(endlessMinGap)
		queueMu.Lock()
		moved := engineQ.Next()
		cur, _ := engineQ.Current()
		left := engineQ.Remaining()
		queueMu.Unlock()
		if !moved {
			t.Fatalf("shuffle ran out after %d tracks", i)
		}
		if seen[cur.ID] {
			t.Fatalf("track %s played twice under shuffle (step %d)", cur.ID, i)
		}
		seen[cur.ID] = true
		if left >= endlessLowWater+f.size {
			t.Fatalf("over-filled: %d left", left)
		}
	}
	if f.count() < 10 {
		t.Fatalf("only %d refills in 150 tracks", f.count())
	}
	// repeat: one stays on its track; a refill still tops the queue up.
	loadEndless(flowSrc, 1, "a", "b")
	queueMu.Lock()
	engineQ.SetShuffle(false)
	engineQ.SetRepeat(queue.RepeatOne)
	queueMu.Unlock()
	advance(time.Hour)
	endlessStep()
	if ids, index, _, _ := queueState(); !strings.HasPrefix(ids, "a,b,") || index != 1 {
		t.Fatalf("repeat one: %s index %d", ids, index)
	}
}

func TestEndlessTrimKeepsTheCursor(t *testing.T) {
	_, f, advance := endlessTest(t)
	f.set(func() { f.size = 50 })
	loadEndless(flowSrc, 0, "s1", "s2")
	setCurrentTrack(deezer.Track{ID: "s1"})
	maxLen := 0
	for i := 0; i < 1500; i++ {
		endlessStep()
		advance(endlessMinGap)
		queueMu.Lock()
		prev, _ := engineQ.Current()
		peek, hasNext := engineQ.PeekNext()
		moved := engineQ.Next()
		cur, _ := engineQ.Current()
		n := engineQ.Len()
		queueMu.Unlock()
		if !moved || !hasNext || peek.ID != cur.ID || cur.ID == prev.ID {
			t.Fatalf("step %d: moved=%v next=%q cur=%q prev=%q", i, moved, peek.ID, cur.ID, prev.ID)
		}
		maxLen = max(maxLen, n)
	}
	if maxLen > endlessMaxQueue || maxLen <= endlessTrimTo {
		t.Fatalf("queue length peaked at %d (cap %d, trim to %d)", maxLen, endlessMaxQueue, endlessTrimTo)
	}
	// The trim removed played rows only, and they are not fetched back.
	ids, index, _, _ := queueState()
	if strings.HasPrefix(ids, "s1,") || index < 100 {
		t.Fatalf("history was not trimmed: index %d", index)
	}
	queueMu.Lock()
	ok := engineQ.Prev()
	queueMu.Unlock()
	if !ok {
		t.Fatal("Prev must still work after a trim")
	}
}

func TestEndlessMixSeeds(t *testing.T) {
	_, f, advance := endlessTest(t)
	loadEndless(queue.Source{Kind: queue.SourceMixTrack, ID: "9"}, 0, "9", "10")
	endlessStep()
	// A track mix continues from the last queued track.
	if f.count() != 1 || f.calls[0] != "mix_track/9/10" {
		t.Fatalf("track mix fetch: %v", f.calls)
	}
	// An artist mix asks the artist again, and falls back to the last queued
	// track when that brings nothing new.
	loadEndless(queue.Source{Kind: queue.SourceMixArtist, ID: "77"}, 0, "20", "21")
	f.set(func() { f.calls, f.batches = nil, [][]deezer.Track{tracksOf("20", "21")} })
	advance(time.Hour)
	wait := endlessStep()
	advance(wait)
	endlessStep()
	if len(f.calls) != 2 || f.calls[0] != "mix_artist/77/" || f.calls[1] != "mix_artist/77/21" {
		t.Fatalf("artist mix fetches: %v", f.calls)
	}
	if ids, _, _, _ := queueState(); !strings.HasPrefix(ids, "20,21,") || len(ids) < 10 {
		t.Fatalf("artist mix was not continued: %s", ids)
	}
}

// Party mode has its own Flow fill. While a party is active the refiller does
// not fetch and the source is cleared, so a batch is appended once, not twice.
func TestEndlessNotDoubledInPartyMode(t *testing.T) {
	h, f, advance := endlessTest(t)
	loadEndless(flowSrc, 0, "1")
	if code, body := webDo(t, h, "POST", "/api/party", `{"rules":{"flowFill":false}}`); code != 200 {
		t.Fatalf("create party: %d %v", code, body)
	}
	t.Cleanup(func() { webDo(t, h, "DELETE", "/api/party", "") })
	endlessStep()
	if ids, _, s, _ := queueState(); ids != "1" || s.Endless() || f.count() != 0 {
		t.Fatalf("party active: queue %s source %+v fetches %v", ids, s, f.calls)
	}
	// The party's own fill: one batch, deduped against the queue.
	loadEndless(flowSrc, 0, "1", "2")
	f.set(func() { f.batches = [][]deezer.Track{tracksOf("2", "3", "4")} })
	e := &webEngine{}
	got, err := e.AppendFlow()
	if err != nil || strings.Join(got, ",") != "3,4" {
		t.Fatalf("AppendFlow: %v %v", got, err)
	}
	advance(time.Hour)
	endlessStep()
	if ids, _, s, _ := queueState(); ids != "1,2,3,4" || s.Endless() || f.count() != 1 {
		t.Fatalf("after the party fill: queue %s source %+v fetches %v", ids, s, f.calls)
	}
	// Flow with nothing new must not stall the party: old tracks come back.
	queueMu.Lock()
	engineQ.SetIndex(3)
	queueMu.Unlock()
	f.set(func() { f.batches = [][]deezer.Track{tracksOf("1", "2", "4")} })
	if got, err = e.AppendFlow(); err != nil || strings.Join(got, ",") != "1,2" {
		t.Fatalf("AppendFlow with a stale Flow: %v %v", got, err)
	}
	// A queued party entry also takes the queue over.
	setTestClient(nil) // EnsureNext then uses the party's own metadata, no lookup
	loadEndless(flowSrc, 0, "1")
	if err := e.EnsureNext(partyTrack(deezer.Track{ID: "60"})); err != nil {
		t.Fatal(err)
	}
	if _, _, s, _ := queueState(); s.Endless() {
		t.Fatal("EnsureNext kept the endless source")
	}
}

// morePost calls POST /api/queue/more and returns the fields of its answer.
func morePost(t *testing.T, h http.Handler) (added int, reason string, retryMS int, tracks int) {
	t.Helper()
	code, body := webDo(t, h, "POST", "/api/queue/more", "")
	if code != 200 {
		t.Fatalf("POST /api/queue/more: %d %v", code, body)
	}
	q, _ := body["queue"].(map[string]any)
	ts, _ := q["tracks"].([]any)
	a, _ := body["added"].(float64)
	r, _ := body["retryAfterMs"].(float64)
	reason, _ = body["reason"].(string)
	return int(a), reason, int(r), len(ts)
}

// A client scrolled to the end of the list: the next batch comes on request,
// long before the queue is low, through the refiller's own gap and dedupe.
func TestEndlessMoreOnRequest(t *testing.T) {
	h, f, advance := endlessTest(t)
	start := seqIDs("s", endlessLowWater+20)
	loadEndless(flowSrc, 0, start...)
	endlessStep()
	if f.count() != 0 {
		t.Fatal("the queue is not low: the refiller must not fetch")
	}
	// The batch repeats a queued row: only the new tracks are appended.
	f.set(func() { f.batches = [][]deezer.Track{tracksOf("s3", "m1", "m2")} })
	added, reason, retry, n := morePost(t, h)
	if added != 2 || reason != "" || retry != int(endlessMinGap.Milliseconds()) || n != len(start)+2 {
		t.Fatalf("first request: added %d reason %q retry %d ms, %d tracks", added, reason, retry, n)
	}
	if ids, index, src, _ := queueState(); !strings.HasSuffix(ids, ",s30,m1,m2") || index != 0 || src != flowSrc {
		t.Fatalf("after the request: %s index %d src %+v", ids, index, src)
	}
	// Asking again at once is answered without a fetch.
	for i := 0; i < 20; i++ {
		if added, reason, retry, _ = morePost(t, h); added != 0 || reason != "wait" || retry <= 0 {
			t.Fatalf("inside the gap: added %d reason %q retry %d ms", added, reason, retry)
		}
	}
	if f.count() != 1 {
		t.Fatalf("fetched inside the gap: %v", f.calls)
	}
	advance(endlessMinGap)
	if added, reason, _, _ = morePost(t, h); added != f.size || reason != "" {
		t.Fatalf("after the gap: added %d reason %q", added, reason)
	}
	// The refiller still has nothing to do, and the request did not change
	// what it fetches for.
	advance(time.Hour)
	endlessStep()
	if f.count() != 2 {
		t.Fatalf("fetches: %v", f.calls)
	}
}

// Requests cannot grow the queue without bound.
func TestEndlessMoreIsCapped(t *testing.T) {
	h, f, advance := endlessTest(t)
	f.set(func() { f.size = 50 })
	loadEndless(flowSrc, 0, "s1")
	for i := 0; i < 40; i++ {
		morePost(t, h)
		advance(endlessMinGap)
	}
	queueMu.Lock()
	left, n := engineQ.Remaining(), engineQ.Len()
	queueMu.Unlock()
	if left < endlessMaxAhead || left >= endlessMaxAhead+f.size || n > endlessMaxQueue {
		t.Fatalf("%d tracks waiting, %d rows (cap %d waiting, %d rows)", left, n, endlessMaxAhead, endlessMaxQueue)
	}
	fetches := f.count()
	if added, reason, _, _ := morePost(t, h); added != 0 || reason != "full" || f.count() != fetches {
		t.Fatalf("at the cap: added %d reason %q, %d fetches (was %d)", added, reason, f.count(), fetches)
	}
	// Playing on makes room again.
	queueMu.Lock()
	engineQ.SetIndex(60)
	queueMu.Unlock()
	if added, reason, _, _ := morePost(t, h); added != f.size || reason != "" {
		t.Fatalf("below the cap: added %d reason %q", added, reason)
	}
}

func TestEndlessMoreWhenThereIsNoMore(t *testing.T) {
	h, f, advance := endlessTest(t)

	// A finite queue: nothing is fetched and the queue is untouched.
	queueMu.Lock()
	engineQ.Set(tracksOf("1", "2"), 0)
	queueMu.Unlock()
	if added, reason, retry, n := morePost(t, h); added != 0 || reason != "not_endless" || retry != 0 || n != 2 {
		t.Fatalf("finite queue: added %d reason %q retry %d, %d tracks", added, reason, retry, n)
	}

	// A source with nothing new, then one that fails: the reason and the
	// engine's back-off, which the next request respects.
	loadEndless(flowSrc, 0, seqIDs("s", endlessLowWater+5)...)
	f.set(func() { f.batches = [][]deezer.Track{tracksOf("s1", "s2")} })
	added, reason, retry, _ := morePost(t, h)
	if added != 0 || reason != "nothing_new" || retry != int(endlessRetryMin.Milliseconds()) {
		t.Fatalf("stale source: added %d reason %q retry %d ms", added, reason, retry)
	}
	if _, reason, _, _ = morePost(t, h); reason != "wait" || f.count() != 1 {
		t.Fatalf("during the back-off: reason %q, fetches %v", reason, f.calls)
	}
	advance(endlessRetryMin)
	f.set(func() { f.err = errors.New("gw: https://example.invalid/?api_token=secret failed") })
	code, body := webDo(t, h, "POST", "/api/queue/more", "")
	if code != 200 || body["reason"] != "failed" || strings.Contains(fmt.Sprint(body), "secret") {
		t.Fatalf("failing source: %d %v", code, body)
	}
	f.set(func() { f.err = nil })

	// A queue replaced during the fetch keeps its own rows.
	advance(time.Hour)
	loadEndless(flowSrc, 0, seqIDs("q", endlessLowWater+5)...)
	endlessMu.Lock()
	endlessFetch = func(c *deezer.Client, src queue.Source, seed string) ([]deezer.Track, error) {
		queueMu.Lock()
		engineQ.Set(tracksOf("50"), 0) // an album was started during the fetch
		queueMu.Unlock()
		return f.fetch(c, src, seed)
	}
	endlessMu.Unlock()
	if added, reason, _, n := morePost(t, h); added != 0 || reason != "changed" || n != 1 {
		t.Fatalf("replaced queue: added %d reason %q, %d tracks", added, reason, n)
	}
	endlessMu.Lock()
	endlessFetch = f.fetch
	endlessMu.Unlock()

	// A party owns the queue: no fetch, and the source ends.
	loadEndless(flowSrc, 0, seqIDs("p", endlessLowWater+5)...)
	if code, body := webDo(t, h, "POST", "/api/party", `{"rules":{"flowFill":false}}`); code != 200 {
		t.Fatalf("create party: %d %v", code, body)
	}
	t.Cleanup(func() { webDo(t, h, "DELETE", "/api/party", "") })
	fetches := f.count()
	if added, reason, _, _ := morePost(t, h); added != 0 || reason != "not_endless" || f.count() != fetches {
		t.Fatalf("party: added %d reason %q fetches %v", added, reason, f.calls)
	}
	if _, _, s, _ := queueState(); s.Endless() {
		t.Fatal("the request kept the endless source during a party")
	}
	webDo(t, h, "DELETE", "/api/party", "")

	// Logged out: 401, like the other routes that need the session.
	setTestClient(nil)
	loadEndless(flowSrc, 0, "1")
	if code, _ := webDo(t, h, "POST", "/api/queue/more", ""); code != 401 {
		t.Fatalf("logged out: %d, want 401", code)
	}
	if f.count() != fetches {
		t.Fatalf("fetched while logged out: %v", f.calls)
	}
}

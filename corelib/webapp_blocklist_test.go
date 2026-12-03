//go:build webapp

package main

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/blocklist"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

// blockFixture is the endless test engine plus fake lookups: albumGenres maps
// an album to its genre ids, a missing album fails its lookup.
type blockFixture struct {
	h       http.Handler
	src     *fakeSource
	advance func(time.Duration)

	mu          sync.Mutex
	albumGenres map[string][]string
	genreCalls  []string
	trackCalls  []string
	tracks      map[string]deezer.Track
	skips       int
	// Artwork lookups: cards by "kind:id" (missing = the lookup fails), the
	// genre list (nil = the lookup fails), and what was asked.
	cards      map[string]deezer.Card
	genreList  []deezer.Card
	cardCalls  []string
	genreLists int
}

// The refiller goroutine may run next to a test (see endlessTest), so these
// tests script the source before the queue turns endless and assert on what
// ended up in the queue and on the number of fetches, never on which caller
// did the fetch.
func blockTest(t *testing.T) *blockFixture {
	t.Helper()
	h, src, advance := endlessTest(t)
	f := &blockFixture{h: h, src: src, advance: advance, albumGenres: map[string][]string{}, tracks: map[string]deezer.Track{}, cards: map[string]deezer.Card{}}
	prevGenres, prevTrack, prevSkip, prevUser := blockAlbumGenres, blockTrackLookup, blockSkipNow, blockUserID
	prevCards, prevCard, prevWait := blockGenreCards, blockCardLookup, blockArtWait
	resetArt := func() {
		blockGenreList.mu.Lock()
		blockGenreList.list, blockGenreList.at = nil, time.Time{}
		blockGenreList.mu.Unlock()
		blockArtMu.Lock()
		blockArtBusy, blockArtFailed = map[*blocklist.Store]bool{}, map[string]time.Time{}
		blockArtMu.Unlock()
	}
	resetArt()
	blockArtWait = func() {}
	blockGenreCards = func(*deezer.Client) ([]deezer.Card, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.genreLists++
		if f.genreList == nil {
			return nil, errors.New("offline")
		}
		return f.genreList, nil
	}
	blockCardLookup = func(_ *deezer.Client, kind blocklist.Kind, id string) (deezer.Card, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.cardCalls = append(f.cardCalls, string(kind)+":"+id)
		card, ok := f.cards[string(kind)+":"+id]
		if !ok {
			return deezer.Card{}, errors.New("not found")
		}
		return card, nil
	}
	prevCache, prevFacts := blockGenres, blockFacts
	blockGenres = blocklist.NewGenreCache(100, 4)
	blockFacts = &trackFacts{}
	blockUserID = func(*deezer.Client) string { return "4242" }
	blockAlbumGenres = func(_ *deezer.Client, album string) ([]deezer.Genre, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.genreCalls = append(f.genreCalls, album)
		ids, ok := f.albumGenres[album]
		if !ok {
			return nil, errors.New("lookup failed")
		}
		out := []deezer.Genre{}
		for _, id := range ids {
			out = append(out, deezer.Genre{ID: id, Name: "Genre " + id})
		}
		return out, nil
	}
	blockTrackLookup = func(_ *deezer.Client, id string) (deezer.Track, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.trackCalls = append(f.trackCalls, id)
		tr, ok := f.tracks[id]
		if !ok {
			return deezer.Track{}, errors.New("not found")
		}
		return tr, nil
	}
	// The skip, without an audio device: move the cursor like engineNext.
	blockSkipNow = func() bool {
		queueMu.Lock()
		engineQ.Next()
		cur, _ := engineQ.Current()
		queueMu.Unlock()
		setCurrentTrack(cur)
		f.mu.Lock()
		f.skips++
		f.mu.Unlock()
		return true
	}
	t.Cleanup(func() {
		blockArtJobs.Wait() // before the config directory goes away
		blockGenreCards, blockCardLookup, blockArtWait = prevCards, prevCard, prevWait
		resetArt()
		blockAlbumGenres, blockTrackLookup, blockSkipNow, blockUserID = prevGenres, prevTrack, prevSkip, prevUser
		blockGenres, blockFacts = prevCache, prevFacts
		setCurrentTrack(deezer.Track{})
	})
	return f
}

func (f *blockFixture) genreLookups() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.genreCalls)
}

// rich builds a gw-style track: album id and credits known.
func rich(id, album string, artists ...string) deezer.Track {
	t := deezer.Track{ID: id, Name: "Track " + id, AlbumID: album}
	for i, a := range artists {
		art := deezer.Artist{ID: a, Name: "Artist " + a}
		if i == 0 {
			t.Artists = []deezer.Artist{art}
		}
		t.Credits = append(t.Credits, art)
	}
	return t
}

func (f *blockFixture) block(t *testing.T, kind, id, name string) map[string]any {
	t.Helper()
	code, body := webDo(t, f.h, "POST", "/api/blocklist", `{"kind":"`+kind+`","id":"`+id+`","name":"`+name+`"}`)
	if code != 200 {
		t.Fatalf("block %s %s: status %d %v", kind, id, code, body)
	}
	return body
}

func loadTracks(src queue.Source, index int, ts ...deezer.Track) {
	queueMu.Lock()
	engineQ.Set(ts, index)
	engineQ.SetSource(src)
	queueMu.Unlock()
}

// Blocked tracks and artists (also a featured one) never enter the queue from
// a refill, and nothing is looked up for them.
func TestBlocklistFiltersRefills(t *testing.T) {
	f := blockTest(t)
	f.block(t, "track", "b1", "Bad song")
	f.block(t, "artist", "a9", "Bad artist")
	f.src.set(func() {
		f.src.batches = [][]deezer.Track{{
			rich("n1", "alb1", "a1"),
			rich("b1", "alb1", "a1"),
			rich("n2", "alb2", "a2", "a9"), // a9 is featured
			rich("n3", "alb2", "a9"),
			rich("n4", "alb3", "a3"),
		}}
	})
	loadEndless(flowSrc, 0, "s1", "s2")
	endlessStep()
	if ids, _, _, _ := queueState(); ids != "s1,s2,n1,n4" {
		t.Errorf("queue = %s, want s1,s2,n1,n4", ids)
	}
	if n := f.genreLookups(); n != 0 {
		t.Errorf("%d album lookups with no genre blocked, want 0", n)
	}
}

// The owner's "not in the mood for this genre": tracks of a blocked genre are
// dropped; a track whose album cannot be looked up passes; albums are looked
// up once.
func TestBlocklistFiltersByGenreAndSurvivesLookupFailures(t *testing.T) {
	f := blockTest(t)
	f.albumGenres = map[string][]string{"alb1": {"116"}, "alb2": {"152", "116"}, "alb3": {"85"}, "alb5": {}}
	f.block(t, "genre", "116", "Rap/Hip Hop")
	batch := []deezer.Track{
		rich("r1", "alb1", "a1"),
		rich("r2", "alb2", "a2"),
		rich("k1", "alb3", "a3"),
		rich("k2", "alb4", "a4"), // lookup fails: not filtered
		rich("k3", "alb5", "a5"), // no genre at all
		{ID: "k4"},               // no album known
		rich("k5", "alb3", "a6"), // same album as k1: one lookup
	}
	f.src.set(func() { f.src.batches = [][]deezer.Track{batch} })
	loadEndless(flowSrc, 0, "s1")
	endlessStep()
	if ids, _, _, _ := queueState(); ids != "s1,k1,k2,k3,k4,k5" {
		t.Fatalf("queue = %s, want s1,k1,k2,k3,k4,k5", ids)
	}
	if n := f.genreLookups(); n != 5 {
		t.Errorf("%d album lookups, want 5 (one per album)", n)
	}
	// The next batch: known albums cost nothing, the failed one is retried.
	f.mu.Lock()
	f.albumGenres["alb4"] = []string{"116"}
	f.mu.Unlock()
	f.src.set(func() {
		f.src.batches = [][]deezer.Track{{rich("r3", "alb1", "a1"), rich("r4", "alb4", "a4"), rich("k6", "alb3", "a3")}}
	})
	queueMu.Lock()
	engineQ.SetIndex(4) // one track left: low again
	queueMu.Unlock()
	f.advance(endlessMinGap)
	endlessStep()
	if ids, _, _, _ := queueState(); ids != "s1,k1,k2,k3,k4,k5,k6" {
		t.Fatalf("queue after the second batch = %s, want only k6 added", ids)
	}
	if n := f.genreLookups(); n != 6 {
		t.Errorf("%d album lookups after the second batch, want 6", n)
	}
	// Switched off again: the genre comes back, the entry stays.
	if code, body := webDo(t, f.h, "PATCH", "/api/blocklist/genre/116", `{"enabled":false}`); code != 200 {
		t.Fatalf("disable: %d %v", code, body)
	}
	f.src.set(func() { f.src.batches = [][]deezer.Track{{rich("r5", "alb1", "a1")}} })
	f.advance(endlessMinGap)
	endlessStep()
	if ids, _, _, _ := queueState(); !strings.HasSuffix(ids, ",k6,r5") {
		t.Errorf("after disabling the genre: queue = %s, want r5 added", ids)
	}
	_, body := webDo(t, f.h, "GET", "/api/blocklist", "")
	if es, _ := body["entries"].([]any); len(es) != 1 || es[0].(map[string]any)["enabled"] != false {
		t.Errorf("the disabled entry must stay on the list: %v", body)
	}
}

// A batch that is blocked whole: nothing is appended, the answer is
// "nothing_new" with a back-off, and no fetch happens before it is over.
func TestBlocklistFullyFilteredBatchBacksOff(t *testing.T) {
	f := blockTest(t)
	f.block(t, "artist", "a9", "Bad artist")
	bad := func(ids ...string) []deezer.Track {
		out := make([]deezer.Track, len(ids))
		for i, id := range ids {
			out[i] = rich(id, "alb", "a9")
		}
		return out
	}
	f.src.set(func() { f.src.batches = [][]deezer.Track{bad("x1", "x2"), bad("x3"), {rich("ok1", "alb", "a1")}} })
	loadEndless(flowSrc, 0, "s1")
	state := func(when string, fetches int, queue string) {
		t.Helper()
		if ids, _, _, _ := queueState(); ids != queue || f.src.count() != fetches {
			t.Fatalf("%s: queue %s after %d fetches, want %s after %d", when, ids, f.src.count(), queue, fetches)
		}
	}

	endlessStep()
	state("fully filtered batch", 1, "s1")
	// No hot loop: steps inside the wait fetch nothing, and the wait is the retry one.
	for i := 0; i < 5; i++ {
		if out := endlessRefill(false); out.reason != webapi.MoreWait {
			t.Fatalf("inside the back-off: %+v, want wait", out)
		}
	}
	f.advance(endlessRetryMin - time.Millisecond)
	endlessStep()
	state("just before the retry", 1, "s1")
	f.advance(time.Millisecond)
	endlessStep()
	state("second filtered batch", 2, "s1")
	// The wait doubled.
	f.advance(endlessRetryMin)
	endlessStep()
	state("inside the doubled wait", 2, "s1")
	f.advance(endlessRetryMin)
	endlessStep()
	state("third batch", 3, "s1,ok1")
}

// Blocking while an endless queue plays: upcoming matches go, played rows
// stay, and the playing track is skipped when it is the one blocked.
func TestBlocklistAddPrunesAndSkips(t *testing.T) {
	f := blockTest(t)
	rows := []deezer.Track{
		rich("p1", "alb", "a9"), // played
		rich("cur", "alb", "a9"),
		rich("u1", "alb", "a1"),
		rich("u2", "alb", "a2", "a9"),
		rich("u3", "alb", "a3"),
		rich("u4", "alb", "a9"),
	}
	// The source is down: the queue holds only what the test puts in it.
	f.src.set(func() { f.src.err = errors.New("offline") })
	loadTracks(flowSrc, 1, rows...)
	setCurrentTrack(rows[1])
	_, _, _, before := queueState()

	body := f.block(t, "artist", "a9", "Bad artist")
	if body["removed"] != float64(2) || body["skipped"] != true {
		t.Errorf("answer: removed %v skipped %v, want 2 and true", body["removed"], body["skipped"])
	}
	ids, index, src, after := queueState()
	if ids != "p1,cur,u1,u3" || index != 2 || !src.Endless() {
		t.Errorf("queue = %s at %d (endless %v); want p1,cur,u1,u3 at 2", ids, index, src.Endless())
	}
	if after == before {
		t.Error("the queue version did not change")
	}
	if f.skips != 1 {
		t.Errorf("%d skips, want 1", f.skips)
	}

	// Blocking something that is not playing skips nothing.
	body = f.block(t, "track", "u3", "Track u3")
	if body["removed"] != float64(1) || body["skipped"] != false || f.skips != 1 {
		t.Errorf("blocking an upcoming track: %v, skips %d", body, f.skips)
	}
	// Switching an entry back on prunes, and never skips.
	loadTracks(flowSrc, 0, rich("cur", "alb", "a5"), rich("u9", "alb", "a5"))
	setCurrentTrack(rich("cur", "alb", "a5"))
	f.block(t, "artist", "a7", "Other")
	webDo(t, f.h, "PATCH", "/api/blocklist", `{"enabled":false}`)
	loadTracks(flowSrc, 0, rich("cur", "alb", "a7"), rich("u9", "alb", "a7"), rich("u8", "alb", "a1"))
	setCurrentTrack(rich("cur", "alb", "a7"))
	code, body := webDo(t, f.h, "PATCH", "/api/blocklist/artist/a7", `{"enabled":true}`)
	if ids, index, _, _ := queueState(); code != 200 || ids != "cur,u8" || index != 0 || body["skipped"] != false || f.skips != 1 {
		t.Errorf("re-enable: %d %v, queue %s at %d, skips %d", code, body, ids, index, f.skips)
	}
}

// With nothing left to skip to, the source is asked for a batch first.
func TestBlocklistSkipRefillsAnEmptyTail(t *testing.T) {
	f := blockTest(t)
	loadTracks(flowSrc, 0, rich("cur", "alb", "a9"), rich("u1", "alb", "a9"))
	setCurrentTrack(rich("cur", "alb", "a9"))
	f.src.set(func() { f.src.batches = [][]deezer.Track{{rich("n1", "alb", "a1"), rich("n2", "alb", "a9")}} })
	body := f.block(t, "artist", "a9", "Bad artist")
	ids, index, _, _ := queueState()
	if ids != "cur,n1" || index != 1 || body["skipped"] != true {
		t.Errorf("queue = %s at %d, answer %v; want cur,n1 at 1 and skipped", ids, index, body)
	}
}

// What the listener plays on purpose is never touched: a finite queue keeps
// blocked rows and the playing track, and rows he adds stay.
func TestBlocklistLeavesChosenMusicAlone(t *testing.T) {
	f := blockTest(t)
	f.albumGenres = map[string][]string{"alb": {"116"}}
	rows := []deezer.Track{rich("c1", "alb", "a9"), rich("c2", "alb", "a9"), rich("c3", "alb", "a9")}
	loadTracks(queue.Source{}, 0, rows...) // an album, a playlist: no source
	setCurrentTrack(rows[0])
	for _, e := range [][2]string{{"artist", "a9"}, {"track", "c2"}, {"genre", "116"}} {
		body := f.block(t, e[0], e[1], "x")
		if body["removed"] != float64(0) || body["skipped"] != false {
			t.Errorf("blocking %v on a finite queue: %v", e, body)
		}
	}
	if ids, index, _, _ := queueState(); ids != "c1,c2,c3" || index != 0 || f.skips != 0 {
		t.Errorf("finite queue = %s at %d, skips %d; want it untouched", ids, index, f.skips)
	}
	// Adding a blocked track to the queue by hand works, also on Flow.
	loadEndless(flowSrc, 0, seqIDs("s", endlessLowWater+2)...)
	code, body := webDo(t, f.h, "POST", "/api/queue/add", `{"tracks":[{"id":"c2","artistId":"a9"}],"next":true}`)
	if code != 200 {
		t.Fatalf("queue add: %d %v", code, body)
	}
	endlessStep()
	if ids, _, _, _ := queueState(); !strings.HasPrefix(ids, "s1,c2,s2") {
		t.Errorf("a row added by hand was filtered: %s", ids)
	}
	code, _ = webDo(t, f.h, "PUT", "/api/queue", `{"tracks":[{"id":"c2"},{"id":"c1","artistId":"a9"}],"index":0}`)
	if ids, _, _, _ := queueState(); code != 200 || ids != "c2,c1" {
		t.Errorf("an explicit queue was filtered: %d %s", code, ids)
	}
}

// The batch a source starts with is filtered too; a batch blocked whole is
// asked for again, a bounded number of times; the seed of a track mix stays.
func TestBlocklistStartBatch(t *testing.T) {
	f := blockTest(t)
	c := curClient()
	f.block(t, "artist", "a9", "Bad artist")
	f.block(t, "track", "seed", "Seed")
	f.src.set(func() {
		f.src.batches = [][]deezer.Track{
			{rich("x1", "alb", "a9")},
			{rich("x2", "alb", "a9"), rich("ok", "alb", "a1")},
		}
	})
	ts, err := endlessStart(c, flowSrc)
	if err != nil || len(ts) != 1 || ts[0].ID != "ok" || f.src.count() != 2 {
		t.Fatalf("flow start: %v, %v after %d fetches", ts, err, f.src.count())
	}
	f.src.set(func() {
		f.src.batches = [][]deezer.Track{{rich("seed", "alb", "a9"), rich("m1", "alb", "a9"), rich("m2", "alb", "a2")}}
	})
	ts, err = endlessStart(c, queue.Source{Kind: queue.SourceMixTrack, ID: "seed"})
	if err != nil || len(ts) != 2 || ts[0].ID != "seed" || ts[1].ID != "m2" {
		t.Fatalf("track mix start: %v, %v; want the seed and m2", ts, err)
	}
	// Everything blocked, every time: a clear 400 after a bounded number of fetches.
	before := f.src.count()
	f.src.set(func() {
		for i := 0; i < 10; i++ {
			f.src.batches = append(f.src.batches, []deezer.Track{rich("z", "alb", "a9")})
		}
	})
	_, err = endlessStart(c, queue.Source{Kind: queue.SourceMixArtist, ID: "a9"})
	var se *webapi.StatusError
	if !errors.As(err, &se) || se.Code != 400 || f.src.count()-before != blockStartAttempts {
		t.Errorf("fully blocked start: %v after %d fetches, want a 400 after %d", err, f.src.count()-before, blockStartAttempts)
	}
	// A source error is passed on as it is.
	f.src.set(func() { f.src.batches, f.src.err = nil, errors.New("boom") })
	if _, err := endlessStart(c, flowSrc); err == nil || errors.As(err, &se) && se.Code == 400 && err.Error() != "boom" {
		t.Errorf("source error: %v", err)
	}
}

// GET /api/flow and the mixes as lists (what a browser that plays the music
// itself queues from) are filtered the same way.
func TestBlocklistFiltersRecommendedLists(t *testing.T) {
	f := blockTest(t)
	f.block(t, "artist", "a9", "Bad artist")
	batch := []deezer.Track{rich("7", "alb", "a9"), rich("8", "alb", "a1"), rich("9", "alb", "a2", "a9")}
	for path, want := range map[string]string{
		"/api/flow":         "8",
		"/api/mix/artist/5": "8",
		"/api/mix/track/7":  "7,8", // the seed stays
	} {
		f.src.set(func() { f.src.batches = [][]deezer.Track{batch} })
		code, body := webDo(t, f.h, "GET", path, "")
		var got []string
		for _, tr := range body["tracks"].([]any) {
			got = append(got, tr.(map[string]any)["id"].(string))
		}
		if code != 200 || strings.Join(got, ",") != want {
			t.Errorf("GET %s: %d tracks %v, want %s", path, code, got, want)
		}
	}
	// A browser's own queue: which of these are blocked now?
	code, body := webDo(t, f.h, "POST", "/api/blocklist/check", `{"trackIds":["7","8","9","unknown"]}`)
	blocked, _ := body["blocked"].([]any)
	if code != 200 || len(blocked) != 2 || blocked[0] != "7" || blocked[1] != "9" {
		t.Errorf("check: %d %v, want 7 and 9", code, body)
	}
}

// What a track offers to block: itself, every credited artist, the genres of
// its album. A failed genre lookup leaves the rest valid.
func TestBlocklistOptions(t *testing.T) {
	f := blockTest(t)
	f.albumGenres = map[string][]string{"alb1": {"116", "152"}}
	f.tracks["55"] = rich("55", "alb1", "a1", "a2")
	f.tracks["66"] = rich("66", "albX", "a1")
	f.block(t, "artist", "a2", "Artist a2")
	f.block(t, "genre", "152", "Rock")

	code, body := webDo(t, f.h, "GET", "/api/blocklist/options/55", "")
	artists, _ := body["artists"].([]any)
	genres, _ := body["genres"].([]any)
	if code != 200 || len(artists) != 2 || len(genres) != 2 || body["genresKnown"] != true {
		t.Fatalf("options: %d %v", code, body)
	}
	if a := artists[1].(map[string]any); a["id"] != "a2" || a["name"] != "Artist a2" || a["blocked"] != true {
		t.Errorf("featured artist = %v", a)
	}
	if g := genres[0].(map[string]any); g["id"] != "116" || g["name"] != "Genre 116" || g["blocked"] != false {
		t.Errorf("genre 0 = %v", g)
	}
	if g := genres[1].(map[string]any); g["blocked"] != true {
		t.Errorf("genre 1 = %v", g)
	}
	if tr := body["track"].(map[string]any); tr["id"] != "55" || tr["name"] != "Track 55" || tr["blocked"] != false {
		t.Errorf("track = %v", tr)
	}
	// Asked again: nothing is looked up twice.
	webDo(t, f.h, "GET", "/api/blocklist/options/55", "")
	if len(f.trackCalls) != 1 || f.genreLookups() != 1 {
		t.Errorf("%d track lookups, %d album lookups; want 1 and 1", len(f.trackCalls), f.genreLookups())
	}
	// The genre lookup fails: track and artists still answer.
	code, body = webDo(t, f.h, "GET", "/api/blocklist/options/66", "")
	if a, _ := body["artists"].([]any); code != 200 || len(a) != 1 || body["genresKnown"] != false || len(body["genres"].([]any)) != 0 {
		t.Errorf("options with a failed genre lookup: %d %v", code, body)
	}
	// The track lookup fails too: the answer is still a 200 with what is known.
	code, body = webDo(t, f.h, "GET", "/api/blocklist/options/77", "")
	if code != 200 || body["genresKnown"] != false || len(body["artists"].([]any)) != 0 {
		t.Errorf("options for an unknown track: %d %v", code, body)
	}
}

// The list is stored per Deezer user under the config dir, is announced in
// the player state, and needs a session.
func TestBlocklistPersistsPerUserAndAnnouncesChanges(t *testing.T) {
	f := blockTest(t)
	_, st := webDo(t, f.h, "GET", "/api/player", "")
	v0 := st["blocklistVersion"]
	f.block(t, "genre", "116", "Rap/Hip Hop")
	_, st = webDo(t, f.h, "GET", "/api/player", "")
	if st["blocklistVersion"] == v0 || st["blocklistVersion"] == float64(0) {
		t.Errorf("blocklistVersion %v -> %v: want a change", v0, st["blocklistVersion"])
	}
	dir, _ := config.Dir()
	raw, err := os.ReadFile(filepath.Join(dir, "blocklist-4242.json"))
	if err != nil || !strings.Contains(string(raw), `"116"`) {
		t.Fatalf("stored file: %q, %v", raw, err)
	}
	// A restart: the cache of open lists is gone, the file is read again.
	blockMu.Lock()
	blockStores = map[string]*blocklist.Store{}
	blockMu.Unlock()
	_, body := webDo(t, f.h, "GET", "/api/blocklist", "")
	if es, _ := body["entries"].([]any); len(es) != 1 || es[0].(map[string]any)["name"] != "Rap/Hip Hop" {
		t.Errorf("after a restart: %v", body)
	}
	// Another user has a list of their own.
	blockUserID = func(*deezer.Client) string { return "777" }
	_, body = webDo(t, f.h, "GET", "/api/blocklist", "")
	if es, _ := body["entries"].([]any); len(es) != 0 {
		t.Errorf("another user sees %v", body)
	}
	blockUserID = func(*deezer.Client) string { return "4242" }
	if code, body := webDo(t, f.h, "DELETE", "/api/blocklist/genre/999", ""); code != 404 {
		t.Errorf("removing a missing entry: %d %v, want 404", code, body)
	}
	if code, _ := webDo(t, f.h, "DELETE", "/api/blocklist/genre/116", ""); code != 200 {
		t.Errorf("remove: %d", code)
	}
	// Logged out: 401, and the state says version 0.
	setTestClient(nil)
	if code, _ := webDo(t, f.h, "GET", "/api/blocklist", ""); code != 401 {
		t.Errorf("logged out: %d, want 401", code)
	}
	if _, st := webDo(t, f.h, "GET", "/api/player", ""); st["blocklistVersion"] != float64(0) {
		t.Errorf("logged out blocklistVersion = %v", st["blocklistVersion"])
	}
}

// A browser that plays the music itself sends skip:false: the engine prunes
// its queue and leaves its own playback alone.
func TestBlocklistAddWithoutSkip(t *testing.T) {
	f := blockTest(t)
	f.src.set(func() { f.src.err = errors.New("offline") })
	rows := []deezer.Track{rich("cur", "alb", "a9"), rich("u1", "alb", "a9"), rich("u2", "alb", "a1")}
	loadTracks(flowSrc, 0, rows...)
	setCurrentTrack(rows[0])
	code, body := webDo(t, f.h, "POST", "/api/blocklist", `{"kind":"artist","id":"a9","name":"Bad artist","skip":false}`)
	if code != 200 || body["skipped"] != false || body["removed"] != float64(1) {
		t.Fatalf("add with skip:false: %d %v", code, body)
	}
	if ids, index, _, _ := queueState(); ids != "cur,u2" || index != 0 || f.skips != 0 {
		t.Errorf("queue = %s at %d, %d skips; want cur,u2 at 0 and no skip", ids, index, f.skips)
	}
}

const (
	testCover  = "https://cdn-images.dzcdn.net/images/cover/c1/250x250-000000-80-0-0.jpg"
	testArtist = "https://cdn-images.dzcdn.net/images/artist/a1/250x250-000000-80-0-0.jpg"
	testGenre  = "https://cdn-images.dzcdn.net/images/misc/g1/250x250-000000-80-0-0.jpg"
)

func entryByID(body map[string]any, kind, id string) map[string]any {
	es, _ := body["entries"].([]any)
	for _, e := range es {
		if m, _ := e.(map[string]any); m["kind"] == kind && m["id"] == id {
			return m
		}
	}
	return nil
}

// Artwork is stored when an entry is added: what the client sends, else what
// the engine holds (the playing track, the cached genre list). An image that
// is not Deezer's is not stored.
func TestBlocklistStoresArtworkOnAdd(t *testing.T) {
	f := blockTest(t)
	f.genreList = []deezer.Card{{ID: "116", Name: "Rap/Hip Hop", ImageURL: testGenre}, {ID: "152", Name: "Rock", ImageURL: "https://evil.example/r.jpg"}}

	code, body := webDo(t, f.h, "POST", "/api/blocklist",
		`{"kind":"track","id":"9","name":"One","subtitle":"Metallica","image":"`+testCover+`","skip":false}`)
	if e := entryByID(body, "track", "9"); code != 200 || e["image"] != testCover || e["subtitle"] != "Metallica" {
		t.Fatalf("track sent with art: %d %v", code, body)
	}

	playing := rich("10", "alb", "a1")
	playing.ArtworkURL = testCover
	setCurrentTrack(playing)
	_, body = webDo(t, f.h, "POST", "/api/blocklist", `{"kind":"track","id":"10","name":"Track 10","image":"https://evil.example/x.jpg","skip":false}`)
	if e := entryByID(body, "track", "10"); e["image"] != testCover || e["subtitle"] != "Artist a1" {
		t.Errorf("playing track without usable art: %v", e)
	}

	code, gs := webDo(t, f.h, "GET", "/api/blocklist/genres", "")
	list, _ := gs["genres"].([]any)
	if code != 200 || len(list) != 2 {
		t.Fatalf("genres: %d %v", code, gs)
	}
	if g := list[1].(map[string]any); g["id"] != "152" || g["image"] != "" {
		t.Errorf("a genre picture that is not Deezer's is dropped: %v", g)
	}
	_, body = webDo(t, f.h, "POST", "/api/blocklist", `{"kind":"genre","id":"116","name":"Rap/Hip Hop"}`)
	if e := entryByID(body, "genre", "116"); e["image"] != testGenre {
		t.Errorf("genre from the cached list: %v", e)
	}
	blockArtJobs.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.cardCalls) != 0 {
		t.Errorf("lookups for entries that had their art: %v", f.cardCalls)
	}
}

// Entries without artwork (an old file) get it in the background: the list
// is answered at once, the art is saved, the version changes, and a failed
// lookup is not repeated at once.
func TestBlocklistBackfillsArtwork(t *testing.T) {
	f := blockTest(t)
	dir, _ := config.Dir()
	old := `{"version":1,"entries":[
		{"kind":"artist","id":"27","name":"Daft Punk","enabled":true,"addedAt":"2026-11-01T10:00:00Z"},
		{"kind":"track","id":"9","name":"One","enabled":false,"addedAt":"2026-11-01T10:00:00Z"},
		{"kind":"genre","id":"116","name":"Rap/Hip Hop","enabled":true,"addedAt":"2026-11-01T10:00:00Z"},
		{"kind":"genre","id":"464","name":"Sub-genre","enabled":true,"addedAt":"2026-11-01T10:00:00Z"},
		{"kind":"artist","id":"404","name":"Gone","enabled":true,"addedAt":"2026-11-01T10:00:00Z"}]}`
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "blocklist-4242.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	f.genreList = []deezer.Card{{ID: "116", Name: "Rap/Hip Hop", ImageURL: testGenre}}
	f.cards["artist:27"] = deezer.Card{ID: "27", Name: "Daft Punk", ImageURL: testArtist}
	f.cards["track:9"] = deezer.Card{ID: "9", Name: "One", Subtitle: "Metallica", ImageURL: testCover}
	f.cards["genre:464"] = deezer.Card{ID: "464", Name: "Sub-genre"} // answered, no picture

	code, body := webDo(t, f.h, "GET", "/api/blocklist", "")
	if es, _ := body["entries"].([]any); code != 200 || len(es) != 5 {
		t.Fatalf("old file: %d %v", code, body)
	}
	v0 := body["version"]
	blockArtJobs.Wait()

	_, body = webDo(t, f.h, "GET", "/api/blocklist", "")
	if body["version"] == v0 {
		t.Error("the version did not change once artwork was filled in")
	}
	if e := entryByID(body, "artist", "27"); e["image"] != testArtist {
		t.Errorf("artist: %v", e)
	}
	if e := entryByID(body, "track", "9"); e["image"] != testCover || e["subtitle"] != "Metallica" || e["enabled"] != false {
		t.Errorf("track: %v", e)
	}
	if e := entryByID(body, "genre", "116"); e["image"] != testGenre {
		t.Errorf("genre: %v", e)
	}
	if e := entryByID(body, "genre", "464"); e["image"] != nil {
		t.Errorf("genre without a picture: %v", e)
	}
	blockArtJobs.Wait()
	f.mu.Lock()
	calls := strings.Join(f.cardCalls, ",")
	f.mu.Unlock()
	// The genre on the genre list needs no lookup of its own; the failed
	// artist is not asked for again by the second read.
	if strings.Count(calls, "artist:404") != 1 || strings.Contains(calls, "genre:116") || strings.Count(calls, "artist:27") != 1 {
		t.Errorf("lookups: %s", calls)
	}

	// Saved: a restart reads the art from the file and looks nothing up.
	raw, _ := os.ReadFile(filepath.Join(dir, "blocklist-4242.json"))
	if !strings.Contains(string(raw), testArtist) || !strings.Contains(string(raw), testCover) {
		t.Errorf("file after the backfill: %s", raw)
	}
	blockMu.Lock()
	blockStores = map[string]*blocklist.Store{}
	blockMu.Unlock()
	blockArtMu.Lock()
	blockArtFailed = map[string]time.Time{}
	blockArtMu.Unlock()
	webDo(t, f.h, "GET", "/api/blocklist", "")
	blockArtJobs.Wait()
	f.mu.Lock()
	after := strings.Join(f.cardCalls, ",")
	f.mu.Unlock()
	if strings.TrimPrefix(after, calls) != ",artist:404" {
		t.Errorf("after a restart only the failed entry is asked for again: %q", strings.TrimPrefix(after, calls))
	}
}

// The genre list is fetched once and reused; with nothing cached a failure
// is a 502, and a stale list beats none.
func TestBlocklistGenreList(t *testing.T) {
	f := blockTest(t)
	if code, _ := webDo(t, f.h, "GET", "/api/blocklist/genres", ""); code != 502 {
		t.Errorf("no list and Deezer down: %d, want 502", code)
	}
	f.mu.Lock()
	f.genreList = []deezer.Card{{ID: "132", Name: "Pop", ImageURL: testGenre}}
	f.mu.Unlock()
	for i := 0; i < 3; i++ {
		code, body := webDo(t, f.h, "GET", "/api/blocklist/genres", "")
		if gs, _ := body["genres"].([]any); code != 200 || len(gs) != 1 {
			t.Fatalf("genres: %d %v", code, body)
		}
	}
	f.mu.Lock()
	lists := f.genreLists
	f.genreList = nil
	f.mu.Unlock()
	if lists != 2 {
		t.Errorf("genre list fetched %d times, want 2 (one failure, then cached)", lists)
	}
	blockGenreList.mu.Lock()
	blockGenreList.at = time.Now().Add(-2 * blockGenreListTTL)
	blockGenreList.mu.Unlock()
	if code, body := webDo(t, f.h, "GET", "/api/blocklist/genres", ""); code != 200 {
		t.Errorf("stale list while Deezer is down: %d %v", code, body)
	}
	setTestClient(nil)
	if code, _ := webDo(t, f.h, "GET", "/api/blocklist/genres", ""); code != 401 {
		t.Errorf("logged out: %d, want 401", code)
	}
}

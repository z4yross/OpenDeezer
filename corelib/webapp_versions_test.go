//go:build webapp

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/audio"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/versions"
)

// versionFixture is the blocklist fixture plus fake song.getData and search.
type versionFixture struct {
	*blockFixture
	vmu      sync.Mutex
	songs    map[string]deezer.Track   // song.getData answers; missing = the lookup fails
	results  map[string][]deezer.Track // search answers by "artist / title" or "title"
	lookups  []string
	searches []string
}

func versionTest(t *testing.T) *versionFixture {
	t.Helper()
	f := &versionFixture{blockFixture: blockTest(t), songs: map[string]deezer.Track{}, results: map[string][]deezer.Track{}}
	prevLookup, prevFacts, prevSearch := versionLookup, versionSongFacts, versionSearch
	reset := func() {
		versionMu.Lock()
		versionStores = map[string]*versions.Store{}
		versionMu.Unlock()
		versionTracks = &trackCache{max: versionCacheMax}
		versionLight = &lightCache{max: versionCacheMax}
	}
	reset()
	versionLookup = func(_ *deezer.Client, id string) (deezer.Track, error) {
		f.vmu.Lock()
		defer f.vmu.Unlock()
		f.lookups = append(f.lookups, id)
		tr, ok := f.songs[id]
		if !ok {
			return deezer.Track{}, errors.New("not found")
		}
		return tr, nil
	}
	versionSongFacts = func(c *deezer.Client, id string) (deezer.SongFacts, error) {
		tr, err := versionLookup(c, id)
		if err != nil {
			return deezer.SongFacts{}, err
		}
		shape := "absent"
		roles := map[string][]string{}
		if tr.ComposersKnown {
			shape = "object"
			if len(tr.Composers) > 0 {
				roles["composer"] = tr.Composers
			}
		}
		return deezer.SongFacts{Track: tr, Keys: []string{"SNG_ID", "SNG_TITLE"}, ContributorsShape: shape, Roles: roles}, nil
	}
	versionSearch = func(_ *deezer.Client, artist, title string) ([]deezer.Track, error) {
		f.vmu.Lock()
		defer f.vmu.Unlock()
		q := versionQuery(artist, title)
		f.searches = append(f.searches, q)
		return f.results[q], nil
	}
	t.Cleanup(func() {
		versionLookup, versionSongFacts, versionSearch = prevLookup, prevFacts, prevSearch
		reset()
	})
	return f
}

// song builds a gw-style track; with composers its contributor list is known.
func song(id, title, artistID, artist string, composers ...string) deezer.Track {
	return deezer.Track{
		ID: id, Name: title, Artists: []deezer.Artist{{ID: artistID, Name: artist}},
		ArtworkURL:     "https://cdn-images.dzcdn.net/images/cover/" + id + "/250x250.jpg",
		Composers:      composers,
		ComposersKnown: composers != nil,
	}
}

func bare(t deezer.Track) deezer.Track { t.Composers, t.ComposersKnown = nil, false; return t }

var (
	cohen    = song("c1", "Hallelujah", "10", "Leonard Cohen", "Leonard Cohen")
	buckley  = song("b2", "Hallelujah", "20", "Jeff Buckley", "Leonard Cohen")
	cale     = song("x3", "Hallelujah", "30", "John Cale", "Leonard Cohen")
	paramore = song("p4", "Hallelujah", "40", "Paramore", "Hayley Williams")
)

func (f *versionFixture) known(ts ...deezer.Track) {
	f.vmu.Lock()
	defer f.vmu.Unlock()
	for _, tr := range ts {
		f.songs[tr.ID] = tr
	}
}

func (f *versionFixture) put(t *testing.T, body string) map[string]any {
	t.Helper()
	code, out := webDo(t, f.h, "POST", "/api/versions", body)
	if code != 200 {
		t.Fatalf("POST /api/versions %s: %d %v", body, code, out)
	}
	return out
}

// "Prefer the original": the covers in a refill are replaced by the preferred
// recording at their position; another song of the same title passes; a
// replacement already queued is not queued twice.
func TestVersionsPreferSwapsRefills(t *testing.T) {
	f := versionTest(t)
	f.known(cohen, buckley, cale, paramore)
	f.put(t, `{"trackId":"b2","mode":"prefer","preferId":"c1"}`)

	f.src.set(func() {
		f.src.batches = [][]deezer.Track{
			{rich("n1", "alb", "a1"), cale, rich("n2", "alb", "a2"), paramore},
			{buckley, rich("n3", "alb", "a3")},
		}
	})
	loadEndless(flowSrc, 0, "s1", "s2")
	endlessStep()
	if ids, _, _, _ := queueState(); ids != "s1,s2,n1,c1,n2,p4" {
		t.Errorf("queue = %s, want s1,s2,n1,c1,n2,p4", ids)
	}
	f.advance(endlessMinGap)
	endlessStep()
	if ids, _, _, _ := queueState(); ids != "s1,s2,n1,c1,n2,p4,n3" {
		t.Errorf("queue = %s: the preferred recording is queued once", ids)
	}
}

// A preferred recording that cannot be read is not swapped in: the one Deezer
// sent stays.
func TestVersionsUnreadablePreferenceSkipsTheSwap(t *testing.T) {
	f := versionTest(t)
	f.known(cohen, buckley)
	f.put(t, `{"trackId":"b2","mode":"prefer","preferId":"c1"}`)
	f.vmu.Lock()
	delete(f.songs, "c1")
	f.vmu.Unlock()
	versionTracks = &trackCache{max: versionCacheMax}

	f.src.set(func() { f.src.batches = [][]deezer.Track{{buckley, rich("n1", "alb", "a1")}} })
	loadEndless(flowSrc, 0, "s1")
	endlessStep()
	if ids, _, _, _ := queueState(); ids != "s1,b2,n1" {
		t.Errorf("queue = %s, want s1,b2,n1", ids)
	}
}

// "No covers": recordings by other artists that share a songwriter are
// dropped, also when the batch came without songwriters (they are read once,
// for titles on the list only); the original artist and an unrelated song of
// the same title stay.
func TestVersionsNoCoversDropsCovers(t *testing.T) {
	f := versionTest(t)
	cohenLive := song("c9", "Hallelujah (Live in London)", "10", "Leonard Cohen")
	f.known(cohen, buckley, cale, paramore, cohenLive)
	f.put(t, `{"trackId":"c1","mode":"noCovers"}`)
	f.vmu.Lock()
	f.lookups = nil
	f.vmu.Unlock()

	f.src.set(func() {
		f.src.batches = [][]deezer.Track{{bare(buckley), rich("n1", "alb", "a1"), cale, bare(paramore), cohenLive, cohen}}
	})
	loadEndless(flowSrc, 0, "s1")
	endlessStep()
	if ids, _, _, _ := queueState(); ids != "s1,n1,p4,c9,c1" {
		t.Errorf("queue = %s, want s1,n1,p4,c9,c1", ids)
	}
	f.vmu.Lock()
	defer f.vmu.Unlock()
	if got := strings.Join(f.lookups, ","); got != "b2,p4,c9" {
		t.Errorf("lookups %s, want b2,p4,c9 (titles on the list that came without songwriters)", got)
	}
}

// Without songwriters anywhere, "no covers" recognises nothing (title alone
// never decides), while a preference still links the artists it names.
func TestVersionsWithoutSongwritersOnlyLinkArtists(t *testing.T) {
	f := versionTest(t)
	f.known(bare(cohen), bare(buckley), bare(cale))
	f.put(t, `{"trackId":"b2","mode":"prefer","preferId":"c1"}`)

	f.src.set(func() { f.src.batches = [][]deezer.Track{{bare(cale), bare(buckley), rich("n1", "alb", "a1")}} })
	loadEndless(flowSrc, 0, "s1")
	endlessStep()
	if ids, _, _, _ := queueState(); ids != "s1,x3,c1,n1" {
		t.Errorf("queue = %s, want s1,x3,c1,n1 (Cale unrecognised, Buckley linked by artist)", ids)
	}
}

// Setting a preference applies to the upcoming rows of an endless queue; the
// playing and played rows stay; a finite queue is left alone.
func TestVersionsAddAppliesToTheQueue(t *testing.T) {
	f := versionTest(t)
	f.known(cohen, buckley, cale, paramore)
	f.src.set(func() { f.src.err = errors.New("offline") })
	loadTracks(flowSrc, 1, buckley, cale, rich("u1", "alb", "a1"), buckley, cale, paramore)
	setCurrentTrack(cale)

	body := f.put(t, `{"trackId":"x3","mode":"prefer","preferId":"c1"}`)
	if body["swapped"] != float64(1) || body["removed"] != float64(1) {
		t.Errorf("answer: swapped %v removed %v, want 1 and 1", body["swapped"], body["removed"])
	}
	if ids, index, _, _ := queueState(); ids != "b2,x3,u1,c1,p4" || index != 1 {
		t.Errorf("queue = %s at %d, want b2,x3,u1,c1,p4 at 1", ids, index)
	}

	// The same song again, "no covers": replaces the entry, drops nothing left.
	body = f.put(t, `{"trackId":"c1","mode":"noCovers"}`)
	if es, _ := body["entries"].([]any); len(es) != 1 || es[0].(map[string]any)["mode"] != "noCovers" {
		t.Errorf("entries %v: one song, one entry", body["entries"])
	}

	// A finite queue (an album) is not touched.
	loadTracks(queue.Source{}, 0, cohen, buckley, cale)
	if body = f.put(t, `{"trackId":"c1","mode":"noCovers"}`); body["removed"] != float64(0) {
		t.Errorf("finite queue: %v", body)
	}
	if ids, _, _, _ := queueState(); ids != "c1,b2,x3" {
		t.Errorf("finite queue = %s", ids)
	}
}

// swapPlayer stands in for the audio player of versionReplaceCurrent.
type swapPlayer struct {
	state   audio.State
	fail    bool
	started []string
	halted  int
}

func fakeSwapPlayer(t *testing.T) *swapPlayer {
	t.Helper()
	sp := &swapPlayer{state: audio.Playing}
	prevState, prevStart, prevHalt := versionPlayerState, versionStart, versionHalt
	versionPlayerState = func() audio.State { return sp.state }
	versionStart = func(tr deezer.Track) bool {
		if sp.fail {
			return false
		}
		sp.started = append(sp.started, tr.ID)
		setCurrentTrack(tr)
		return true
	}
	versionHalt = func() { sp.halted++; sp.state = audio.Stopped }
	t.Cleanup(func() {
		versionPlayerState, versionStart, versionHalt = prevState, prevStart, prevHalt
		dropPendingResume()
		setCurrentTrack(deezer.Track{})
		loadTracks(queue.Source{}, 0)
	})
	return sp
}

// "Prefer the original" picked from the menu of the playing track: the
// playing row becomes the preferred recording, which starts; the rest of
// the queue (a finite one too) stays as it was.
func TestVersionsReplaceSwapsThePlayingTrack(t *testing.T) {
	f := versionTest(t)
	sp := fakeSwapPlayer(t)
	f.known(cohen, buckley, cale)
	u0, u1 := rich("u0", "alb", "a1"), rich("u1", "alb", "a1")
	loadTracks(queue.Source{}, 1, u0, buckley, u1)
	setCurrentTrack(buckley)
	_, _, _, before := queueState()

	body := f.put(t, `{"trackId":"b2","mode":"prefer","preferId":"c1","replace":"engine"}`)
	if body["replaced"] != true || body["replacement"].(map[string]any)["id"] != "c1" {
		t.Fatalf("answer: %v", body)
	}
	if ids, index, _, after := queueState(); ids != "u0,c1,u1" || index != 1 || after == before {
		t.Errorf("queue = %s at %d, want u0,c1,u1 at 1 (a new version)", ids, index)
	}
	if strings.Join(sp.started, ",") != "c1" || currentTrack().ID != "c1" {
		t.Errorf("started %v, playing %s", sp.started, currentTrack().ID)
	}

	// "Prefer this version" on what plays now: nothing to swap.
	body = f.put(t, `{"trackId":"c1","mode":"prefer","replace":"engine"}`)
	if body["replaced"] != nil || body["replacement"] != nil || len(sp.started) != 1 {
		t.Errorf("prefer this version: %v", body)
	}

	// Without "replace" (another client), the playing track stays.
	loadTracks(queue.Source{}, 0, buckley, u1)
	setCurrentTrack(buckley)
	body = f.put(t, `{"trackId":"b2","mode":"prefer","preferId":"c1"}`)
	if ids, _, _, _ := queueState(); ids != "b2,u1" || body["replaced"] != nil || body["replacement"] != nil {
		t.Errorf("without replace: queue %s, %v", ids, body)
	}
	// "answer": the caller plays the music (this browser, a Connect device); only the answer.
	body = f.put(t, `{"trackId":"b2","mode":"prefer","preferId":"c1","replace":"answer"}`)
	if ids, _, _, _ := queueState(); ids != "b2,u1" || body["replaced"] != nil || body["replacement"].(map[string]any)["id"] != "c1" {
		t.Errorf("answer only: queue %s, %v", ids, body)
	}
	if code, _ := webDo(t, f.h, "POST", "/api/versions", `{"trackId":"b2","mode":"prefer","replace":"yes"}`); code != 400 {
		t.Errorf("bad replace: %d, want 400", code)
	}

	// The new recording cannot be started: the row goes back, the old one plays on.
	sp.fail = true
	body = f.put(t, `{"trackId":"b2","mode":"prefer","preferId":"c1","replace":"engine"}`)
	if ids, _, _, _ := queueState(); ids != "b2,u1" || body["replaced"] != nil || currentTrack().ID != "b2" {
		t.Errorf("failed start: queue %s, playing %s, %v", ids, currentTrack().ID, body)
	}

	// Stopped: what would replace it is said, nothing is swapped.
	sp.fail, sp.state = false, audio.Stopped
	body = f.put(t, `{"trackId":"b2","mode":"prefer","preferId":"c1","replace":"engine"}`)
	if ids, _, _, _ := queueState(); ids != "b2,u1" || body["replaced"] != nil || body["replacement"] == nil {
		t.Errorf("stopped: queue %s, %v", ids, body)
	}
}

// "No covers" chosen while a cover plays, paused: the cover's row becomes
// the songwriter's own recording, shown paused at the start; it opens on the
// next play. The covers still to come in Flow go.
func TestVersionsReplaceNoCoversPaused(t *testing.T) {
	f := versionTest(t)
	sp := fakeSwapPlayer(t)
	sp.state = audio.Paused
	f.known(cohen, buckley, cale)
	f.results["Leonard Cohen / Hallelujah"] = []deezer.Track{bare(cohen)}
	f.src.set(func() { f.src.err = errors.New("offline") })
	loadTracks(flowSrc, 0, cale, rich("u1", "alb", "a1"), buckley)
	setCurrentTrack(cale)

	body := f.put(t, `{"trackId":"x3","mode":"noCovers","replace":"engine"}`)
	if body["replaced"] != true || body["replacement"].(map[string]any)["id"] != "c1" || body["removed"] != float64(1) {
		t.Fatalf("answer: %v", body)
	}
	es := body["entries"].([]any)
	if len(es) != 1 || es[0].(map[string]any)["subtitle"] != "Leonard Cohen" {
		t.Errorf("the entry keeps the original: %v", es)
	}
	if ids, index, src, _ := queueState(); ids != "c1,u1" || index != 0 || src != flowSrc {
		t.Errorf("queue = %s at %d (%v), want c1,u1 at 0 from Flow", ids, index, src)
	}
	if len(sp.started) != 0 || sp.halted != 1 {
		t.Errorf("paused: started %v, halted %d", sp.started, sp.halted)
	}
	code, st := webDo(t, f.h, "GET", "/api/player", "")
	if tr, _ := st["track"].(map[string]any); code != 200 || st["state"] != "paused" || tr["id"] != "c1" || st["positionMs"] != float64(0) {
		t.Errorf("player: %d %v", code, st)
	}
	if pr, ok := pendingResume(); !ok || pr.track.ID != "c1" || !pr.inQueue {
		t.Errorf("pending %v %v: the next play opens the original", pr, ok)
	}
}

// The lists a browser queues from are filtered too, and the seed of a track
// mix stays what the listener asked for.
func TestVersionsFilterRecommendedLists(t *testing.T) {
	f := versionTest(t)
	f.known(cohen, buckley, cale)
	f.put(t, `{"trackId":"b2","mode":"prefer","preferId":"c1"}`)
	for path, want := range map[string]string{
		"/api/flow":         "c1,n1",
		"/api/mix/track/b2": "b2,c1,n1",
	} {
		f.src.set(func() { f.src.batches = [][]deezer.Track{{buckley, cale, rich("n1", "alb", "a1")}} })
		code, body := webDo(t, f.h, "GET", path, "")
		var got []string
		for _, tr := range body["tracks"].([]any) {
			got = append(got, tr.(map[string]any)["id"].(string))
		}
		if code != 200 || strings.Join(got, ",") != want {
			t.Errorf("GET %s: %d %v, want %s", path, code, got, want)
		}
	}
}

func TestVersionsListPersistsPerUser(t *testing.T) {
	f := versionTest(t)
	f.known(cohen, buckley, paramore)
	body := f.put(t, `{"trackId":"b2","mode":"prefer","preferId":"c1"}`)
	entry := body["entries"].([]any)[0].(map[string]any)
	id := entry["id"].(string)
	if entry["songKey"] != "hallelujah" || entry["preferId"] != "c1" || entry["enabled"] != true || entry["title"] != "Hallelujah" ||
		entry["subtitle"] != "Leonard Cohen" || entry["image"] == "" {
		t.Errorf("entry %v", entry)
	}
	dir, _ := config.Dir()
	if raw, err := os.ReadFile(filepath.Join(dir, "versions-4242.json")); err != nil || !strings.Contains(string(raw), `"c1"`) {
		t.Fatalf("stored file: %q, %v", raw, err)
	}
	versionMu.Lock()
	versionStores = map[string]*versions.Store{}
	versionMu.Unlock()
	if _, body := webDo(t, f.h, "GET", "/api/versions", ""); len(body["entries"].([]any)) != 1 {
		t.Errorf("after a restart: %v", body)
	}
	if code, body := webDo(t, f.h, "PATCH", "/api/versions/"+id, `{"enabled":false}`); code != 200 || body["entries"].([]any)[0].(map[string]any)["enabled"] != false {
		t.Errorf("switch off: %d %v", code, body)
	}
	// Another song of the same title is not a version of this one.
	if code, _ := webDo(t, f.h, "POST", "/api/versions", `{"trackId":"b2","mode":"prefer","preferId":"zz"}`); code != 502 {
		t.Errorf("unreadable preferred track: %d, want 502", code)
	}
	f.known(song("o5", "Other Song", "10", "Leonard Cohen"))
	if code, _ := webDo(t, f.h, "POST", "/api/versions", `{"trackId":"b2","mode":"prefer","preferId":"o5"}`); code != 400 {
		t.Errorf("preferring another song: %d, want 400", code)
	}
	if code, _ := webDo(t, f.h, "DELETE", "/api/versions/"+id, ""); code != 200 {
		t.Errorf("remove: %d", code)
	}
	if code, _ := webDo(t, f.h, "DELETE", "/api/versions/"+id, ""); code != 404 {
		t.Errorf("remove again: %d, want 404", code)
	}
	blockUserID = func(*deezer.Client) string { return "777" }
	f.put(t, `{"trackId":"b2","mode":"noCovers"}`)
	blockUserID = func(*deezer.Client) string { return "4242" }
	if _, body := webDo(t, f.h, "GET", "/api/versions", ""); len(body["entries"].([]any)) != 0 {
		t.Errorf("another user's entry shows: %v", body)
	}
	setTestClient(nil)
	if code, _ := webDo(t, f.h, "GET", "/api/tracks/b2/versions", ""); code != 401 {
		t.Errorf("logged out: %d, want 401", code)
	}
}

// The report on one track: a cover of a song its songwriter recorded is
// "likely cover", with the original; candidates are the same song key only,
// the original first; the light form searches once and is cached.
func TestTrackVersionsReport(t *testing.T) {
	f := versionTest(t)
	cohenLive := song("c9", "Hallelujah (Live)", "10", "Leonard Cohen")
	f.known(cohen, buckley, cale, paramore, cohenLive)
	f.results["Leonard Cohen / Hallelujah"] = []deezer.Track{bare(cohenLive), bare(cohen), song("zz", "Suzanne", "10", "Leonard Cohen")}
	f.results["Jeff Buckley / Hallelujah"] = []deezer.Track{bare(buckley)}
	f.results["Hallelujah"] = []deezer.Track{bare(paramore), bare(cale), bare(cohen)}

	code, body := webDo(t, f.h, "GET", "/api/tracks/b2/versions?candidates=0", "")
	if code != 200 || body["likely"] != "cover" || body["songKey"] != "hallelujah" || body["candidates"] != nil {
		t.Fatalf("light: %d %v", code, body)
	}
	if orig, _ := body["original"].(map[string]any); orig["artist"] != "Leonard Cohen" {
		t.Errorf("original %v", body["original"])
	}
	diag := body["diagnostics"].(map[string]any)
	if diag["contributorsShape"] != "object" || len(diag["searches"].([]any)) != 1 {
		t.Errorf("diagnostics %v", diag)
	}
	n := len(f.searches)
	webDo(t, f.h, "GET", "/api/tracks/b2/versions?candidates=0", "")
	if len(f.searches) != n {
		t.Error("the light answer is cached")
	}

	_, body = webDo(t, f.h, "GET", "/api/tracks/b2/versions", "")
	var got []string
	for _, c := range body["candidates"].([]any) {
		c := c.(map[string]any)
		got = append(got, c["id"].(string)+":"+c["relation"].(string))
	}
	// Cohen's two (originals), Cale (cover, read with song.getData), Paramore
	// (another song: same title only, still offered to pick by hand).
	if strings.Join(got, " ") != "c9:cover c1:cover x3:cover p4:" {
		t.Errorf("candidates %v", got)
	}

	// The same artist's live take: "likely version", no search needed.
	f.known(song("b7", "Hallelujah (Live at Sin-é)", "20", "Jeff Buckley", "Leonard Cohen"))
	if _, body = webDo(t, f.h, "GET", "/api/tracks/b7/versions?candidates=0", ""); body["likely"] != "cover" && body["likely"] != "version" {
		t.Errorf("live take: %v", body["likely"])
	}

	// Without songwriters: no cover is recognised, and nothing is searched
	// for the light answer.
	f.known(bare(cale))
	versionTracks = &trackCache{max: versionCacheMax}
	n = len(f.searches)
	_, body = webDo(t, f.h, "GET", "/api/tracks/x3/versions?candidates=0", "")
	if body["likely"] != "" || len(f.searches) != n || body["track"].(map[string]any)["composersKnown"] != false {
		t.Errorf("without songwriters: %v, %d searches", body, len(f.searches)-n)
	}

	// A rule shows on the tracks of its song.
	f.put(t, `{"trackId":"b2","mode":"prefer","preferId":"c1"}`)
	if _, body = webDo(t, f.h, "GET", "/api/tracks/b2/versions?candidates=0", ""); body["rule"] == nil {
		t.Error("no rule on the report")
	}
	// A track nobody can read: 502.
	if code, _ := webDo(t, f.h, "GET", "/api/tracks/nope/versions", ""); code != 502 {
		t.Errorf("unreadable: %d, want 502", code)
	}
}

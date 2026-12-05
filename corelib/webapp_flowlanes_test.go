//go:build webapp

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/blocklist"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/flowmix"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/spotify"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

// laneSource scripts the lanes: every fetch of a lane returns n fresh tracks,
// each by its own artist of that lane. A lane label in fail fails.
type laneSource struct {
	mu    sync.Mutex
	n     int
	next  map[string]int
	calls []string // "label#step"
	fail  map[string]bool
	// oneArtist: every track of that lane is by the same artist id.
	oneArtist map[string]string
}

func (s *laneSource) count(prefix string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// waitFor polls cond for up to 5 s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (s *laneSource) fetch(_ *deezer.Client, l flowmix.Lane, step int) ([]deezer.Track, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, fmt.Sprintf("%s#%d", l.Label, step))
	if s.fail[l.Label] {
		return nil, errors.New("lane down")
	}
	out := make([]deezer.Track, s.n)
	for i := range out {
		k := s.next[l.Label]
		s.next[l.Label]++
		artist := fmt.Sprintf("%s-artist-%d", l.Label, k)
		if a := s.oneArtist[l.Label]; a != "" {
			artist = a
		}
		out[i] = deezer.Track{
			ID:      fmt.Sprintf("%s-%d", l.Label, k),
			Artists: []deezer.Artist{{ID: artist, Name: "x"}},
		}
	}
	return out, nil
}

// lanesTest prepares a logged-in engine with scripted lanes, two Family
// profiles and a clock the test moves.
func lanesTest(t *testing.T) (*webEngine, *laneSource, func(time.Duration)) {
	t.Helper()
	_, eng := webTestEngine(t)
	c := deezer.New("not-a-real-arl")
	setTestClient(c)
	src := &laneSource{n: 8, next: map[string]int{}, fail: map[string]bool{}, oneArtist: map[string]string{}}
	var now atomic.Int64
	now.Store(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	clock := func() time.Time { return time.Unix(0, now.Load()) }
	prevFetch, prevProfiles, prevNow, prevLanesNow := laneFetch, lanesProfiles, endlessNow, lanesNow
	prevSleep := lanesSleep
	lanesSleep = func(time.Duration) {}
	tasteTest(t, func(*deezer.Client, string) (flowmix.Signals, error) { return flowmix.Signals{}, nil })
	laneFetch = src.fetch
	lanesProfiles = func(*deezer.Client) []deezer.Profile {
		return []deezer.Profile{{ID: "1", Name: "Andrés", Admin: true, Current: true}, {ID: "2", Name: "bot"}, {ID: "4", Name: "Mercurio"}, {ID: "5", Name: "zayda"}}
	}
	endlessMu.Lock()
	endlessNow, lanesNow = clock, clock
	endless = endlessState{}
	endlessMu.Unlock()
	lanesMu.Lock()
	lanes = lanesRun{}
	lanesMu.Unlock()
	t.Cleanup(func() {
		// Taste builds read lanesNow: let them finish before it is put back
		// (this cleanup runs before tasteTest's).
		tasteBuilds.Wait()
		tasteSaves.Wait()
		endlessMu.Lock()
		laneFetch, lanesProfiles, endlessNow, lanesNow = prevFetch, prevProfiles, prevNow, prevLanesNow
		lanesSleep = prevSleep
		endless = endlessState{}
		endlessMu.Unlock()
		lanesMu.Lock()
		lanes = lanesRun{}
		lanesMu.Unlock()
	})
	return eng, src, func(d time.Duration) { now.Add(int64(d)) }
}

func createMix(t *testing.T, eng *webEngine, m webapi.Mix) webapi.Mix {
	t.Helper()
	saved, err := eng.MixCreate(m)
	if err != nil {
		t.Fatalf("create mix: %v", err)
	}
	return saved
}

// The varied Flow interleaves its lanes under both diversity rules, labels
// every row with its lane, and keeps the gw calls to one lane per refill.
func TestFlowLanesRefillInterleaves(t *testing.T) {
	eng, src, advance := lanesTest(t)
	m := createMix(t, eng, webapi.Mix{Name: "Metal + Techno", Learn: true, Lanes: []webapi.MixLane{
		{Kind: "flow", Label: "My Flow"},
		{Kind: "profile", ProfileID: "2", Label: "Techno"},
		{Kind: "seeds", Label: "Chill", Artists: []webapi.MixSeed{{ID: "27"}}},
	}})
	c := curClient()
	if err := lanesStart(c, m.ID); err != nil {
		t.Fatal(err)
	}
	first, err := endlessStart(c, queue.Source{Kind: queue.SourceFlowLanes, ID: m.ID})
	if err != nil || len(first) == 0 {
		t.Fatalf("start: %d tracks, %v", len(first), err)
	}
	// Playback starts after one fetch; the other lanes follow in the background.
	if len(first) > flowmix.MaxRun {
		t.Fatalf("the start handed out %d tracks of one lane", len(first))
	}
	waitFor(t, "the other lanes", func() bool { return src.count("") == 3 })
	queueMu.Lock()
	engineQ.Set(first, 0)
	engineQ.SetSource(queue.Source{Kind: queue.SourceFlowLanes, ID: m.ID})
	queueMu.Unlock()

	for i := 0; i < 40; i++ {
		queueMu.Lock()
		engineQ.Next()
		queueMu.Unlock()
		calls := src.count("")
		advance(endlessMinGap)
		endlessStep()
		if got := src.count("") - calls; got > 1 {
			t.Fatalf("a refill fetched %d lanes", got)
		}
	}
	queueMu.Lock()
	rows := append([]deezer.Track(nil), engineQ.Tracks()...)
	queueMu.Unlock()
	if len(rows) < 50 {
		t.Fatalf("only %d rows", len(rows))
	}
	run, last := 0, ""
	per := map[string]int{}
	for i, r := range rows {
		if r.Lane == "" {
			t.Fatalf("row %d (%s) has no lane", i, r.ID)
		}
		per[r.Lane]++
		if r.Lane == last {
			run++
		} else {
			last, run = r.Lane, 1
		}
		if run > flowmix.MaxRun {
			t.Fatalf("row %d: %d in a row from %s", i, run, r.Lane)
		}
		for j := max(0, i-flowmix.ArtistWindow+1); j < i; j++ {
			if flowmix.ArtistKey(rows[j]) == flowmix.ArtistKey(r) {
				t.Fatalf("row %d: artist again within %d rows", i, flowmix.ArtistWindow)
			}
		}
	}
	if per["My Flow"] == 0 || per["Techno"] == 0 || per["Chill"] == 0 {
		t.Fatalf("lanes: %v", per)
	}
	// The wire queue says where each row came from.
	q, _ := eng.Queue()
	b, _ := json.Marshal(q)
	if !strings.Contains(string(b), `"lane":"Techno"`) {
		t.Fatalf("queue rows carry no lane: %.200s", b)
	}
}

// A lane that fails is set aside; the others keep playing.
func TestFlowLanesFailingLaneDoesNotStall(t *testing.T) {
	eng, src, advance := lanesTest(t)
	src.fail["Techno"] = true
	m := createMix(t, eng, webapi.Mix{Name: "x", Learn: true, Lanes: []webapi.MixLane{
		{Kind: "flow", Label: "My Flow"},
		{Kind: "profile", ProfileID: "2", Label: "Techno"},
	}})
	c := curClient()
	if err := lanesStart(c, m.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := lanesNext(c, m.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the background fetch", func() bool {
		lanesMu.Lock()
		defer lanesMu.Unlock()
		return len(lanes.pending) == 0
	})
	total := 0
	for i := 0; i < 5; i++ {
		ts, err := lanesNext(c, m.ID)
		if err != nil {
			t.Fatalf("refill %d: %v", i, err)
		}
		total += len(ts)
		advance(endlessMinGap)
	}
	if total < 20 {
		t.Fatalf("only %d tracks with one lane down", total)
	}
	waitFor(t, "the background fetch", func() bool { return src.count("Techno") >= 1 })
	if techno := src.count("Techno"); techno != 1 {
		t.Fatalf("the failing lane was asked %d times within its retry delay: %v", techno, src.calls)
	}
}

// A lane whose every track is on the Not for me list brings nothing; the mix
// goes on with the other lane instead of stopping after three tracks, and the
// empty lane is not asked at every refill.
func TestFlowLanesLaneEmptiedByNotForMe(t *testing.T) {
	eng, src, advance := lanesTest(t)
	src.oneArtist["Techno"] = "666"
	c := curClient()
	if _, err := blockStore(c).Add(blocklist.KindArtist, "666", "Blocked"); err != nil {
		t.Fatal(err)
	}
	m := createMix(t, eng, webapi.Mix{Name: "x", Learn: true, Lanes: []webapi.MixLane{
		{Kind: "flow", Label: "My Flow"},
		{Kind: "profile", ProfileID: "2", Label: "Techno"},
	}})
	if err := lanesStart(c, m.ID); err != nil {
		t.Fatal(err)
	}
	total := 0
	for i := 0; i < 12; i++ {
		ts, err := lanesNext(c, m.ID)
		if err != nil {
			t.Fatalf("refill %d: %v", i, err)
		}
		for _, tr := range ts {
			if tr.Lane != "My Flow" {
				t.Fatalf("a blocked track came through: %+v", tr)
			}
		}
		total += len(ts)
		if i == 0 {
			waitFor(t, "the background fetch", func() bool { return src.count("Techno") == 1 })
		}
		advance(endlessMinGap)
	}
	if total < 50 {
		t.Fatalf("only %d tracks with one lane filtered out whole", total)
	}
	if n := src.count("Techno"); n > 5 {
		t.Fatalf("the empty lane was fetched %d times in 12 refills", n)
	}
}

// A big mix whose first lanes answer at once and the others only later: the
// refills made meanwhile hand out a few tracks each instead of filling the
// queue from the first lanes, and once every lane is in, each lane that
// brings tracks gets its turn. GET /api/mixes says how each lane is doing.
func TestFlowLanesBigMixEveryLanePlays(t *testing.T) {
	eng, src, advance := lanesTest(t)
	src.n = 12
	labels := []string{"Alternativo", "Rock", "Pop", "Electro", "Rap/Hip Hop", "Latino", "Dance", "R&B", "Rock Latino", "More of your taste"}
	ls := []webapi.MixLane{
		{Kind: "flow", Label: "My Flow"},
		{Kind: "profile", ProfileID: "2", Label: "Techno"},
		{Kind: "profile", ProfileID: "4", Label: "Chill"},
	}
	for i, l := range labels {
		ls = append(ls, webapi.MixLane{Kind: "seeds", Label: l, Artists: []webapi.MixSeed{{ID: fmt.Sprint(100 + i)}}})
	}
	m := createMix(t, eng, webapi.Mix{Name: "Big", Learn: true, Lanes: ls})
	empty := map[string]bool{"R&B": true, "Rock Latino": true}
	release := make(chan struct{})
	var releaseOnce sync.Once
	open := func() { releaseOnce.Do(func() { close(release) }) }
	defer open()
	laneFetch = func(c *deezer.Client, l flowmix.Lane, step int) ([]deezer.Track, error) {
		if l.Label != "My Flow" && l.Label != "Techno" {
			<-release // slow lanes: a profile signing in, radios
		}
		if empty[l.Label] {
			src.mu.Lock()
			src.calls = append(src.calls, fmt.Sprintf("%s#%d", l.Label, step))
			src.mu.Unlock()
			return nil, nil
		}
		return src.fetch(c, l, step)
	}
	c := curClient()
	if err := lanesStart(c, m.ID); err != nil {
		t.Fatal(err)
	}
	queueMu.Lock()
	engineQ.Set(nil, 0)
	engineQ.SetSource(queue.Source{Kind: queue.SourceFlowLanes, ID: m.ID})
	queueMu.Unlock()

	// What the bug looked like: refills (low water, or the queue view asking
	// for more) while only My Flow and Techno have answered.
	var early []deezer.Track
	for i := 0; i < 4; i++ {
		ts, err := lanesNext(c, m.ID)
		if err != nil {
			t.Fatalf("refill %d: %v", i, err)
		}
		if len(ts) > flowmix.MaxRun {
			t.Fatalf("refill %d handed out %d tracks while the lanes warm up", i, len(ts))
		}
		early = append(early, ts...)
		if i == 0 {
			waitFor(t, "Techno", func() bool { return src.count("Techno") == 1 })
		}
		advance(endlessMinGap)
	}
	if n := src.count("My Flow"); n != 1 {
		t.Fatalf("My Flow was fetched %d times while the other lanes warmed up", n)
	}
	if p, _ := eng.Mixes(); p.Playing == nil || p.Playing.Lanes[2].State != webapi.LaneLoading {
		t.Fatalf("playing while warming: %+v", p.Playing)
	}

	open()
	waitFor(t, "every lane", func() bool {
		lanesMu.Lock()
		defer lanesMu.Unlock()
		return len(lanes.pending) == 0
	})
	per := map[string]int{}
	firstBatch := map[string]bool{}
	for i := 0; i < 6; i++ {
		ts, err := lanesNext(c, m.ID)
		if err != nil {
			t.Fatalf("refill %d: %v", i, err)
		}
		if len(ts) != lanesBatch {
			t.Fatalf("refill %d after the warm-up: %d tracks", i, len(ts))
		}
		for _, tr := range ts {
			per[tr.Lane]++
			if i == 0 {
				firstBatch[tr.Lane] = true
			}
		}
		advance(endlessMinGap)
	}
	if len(firstBatch) < 10 {
		t.Fatalf("the first full batch came from %d lanes: %v", len(firstBatch), firstBatch)
	}
	fair := 6 * lanesBatch / (len(ls) - len(empty))
	for _, l := range ls {
		got := per[l.Label]
		if empty[l.Label] {
			if got != 0 {
				t.Fatalf("empty lane %s handed out %d", l.Label, got)
			}
			continue
		}
		if got < fair/2 || got > 2*fair {
			t.Fatalf("lane %s: %d tracks of %d (fair share %d): %v", l.Label, got, 6*lanesBatch, fair, per)
		}
	}

	got, err := eng.Mixes()
	if err != nil || got.Playing == nil || got.Playing.MixID != m.ID || len(got.Playing.Lanes) != len(ls) {
		t.Fatalf("playing %+v %v", got.Playing, err)
	}
	for _, l := range got.Playing.Lanes {
		want := webapi.LaneOK
		if empty[l.Label] {
			want = webapi.LaneEmpty
		}
		if l.State != want || l.At == "" {
			t.Fatalf("lane %s: %+v, want %s", l.Label, l, want)
		}
		if want == webapi.LaneOK && l.Fetched != 12 {
			t.Fatalf("lane %s: %+v", l.Label, l)
		}
	}
}

func TestFlowMixesProfilesAndSuggestion(t *testing.T) {
	eng, _, _ := lanesTest(t)
	got, err := eng.Mixes()
	if err != nil {
		t.Fatal(err)
	}
	labels := map[string]webapi.MixProfile{}
	for _, p := range got.Profiles {
		labels[p.Name] = p
	}
	if _, self := labels["Andrés"]; self || labels["bot"].Label != "Techno" || labels["Mercurio"].Label != "Chill" || !labels["zayda"].Hidden {
		t.Fatalf("profiles %+v", got.Profiles)
	}
	if got.Suggestion == nil || got.Suggestion.Name != "Metal + Techno + Chill" {
		t.Fatalf("suggestion %+v", got.Suggestion)
	}
	// A hidden profile cannot be a lane.
	_, err = eng.MixCreate(webapi.Mix{Name: "x", Lanes: []webapi.MixLane{{Kind: "profile", ProfileID: "5", Label: "z"}}})
	var se *webapi.StatusError
	if !errors.As(err, &se) || se.Code != 400 {
		t.Fatalf("hidden profile lane: %v", err)
	}
	// Nor can a stranger's id.
	if _, err := eng.MixCreate(webapi.Mix{Name: "x", Lanes: []webapi.MixLane{{Kind: "profile", ProfileID: "99"}}}); err == nil {
		t.Fatal("a profile of another account was accepted")
	}
	label := "Hard techno"
	if got, err = eng.MixProfileSet("2", webapi.MixProfilePatch{Label: &label}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.MixProfileSet("1", webapi.MixProfilePatch{Label: &label}); err == nil {
		t.Fatal("the session's own user is not a profile lane")
	}
	// Deleting the mix that plays makes the queue finite.
	m := createMix(t, eng, *got.Suggestion)
	loadEndless(queue.Source{Kind: queue.SourceFlowLanes, ID: m.ID}, 0, "1", "2")
	if err := eng.MixDelete(m.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, src, _ := queueState(); src.Endless() {
		t.Fatalf("source after delete: %+v", src)
	}
}

// Private mode and a mix that does not learn keep plays off the record; likes
// are a separate path and are not affected.
func TestPrivateModeSkipsReports(t *testing.T) {
	eng, _, _ := lanesTest(t)
	var reports atomic.Int32
	prevReport, prevNow := reportPlay, privateNow
	reportPlay = func(*deezer.Client, string) { reports.Add(1) }
	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	privateNow = func() time.Time { return clock }
	t.Cleanup(func() {
		reportPlay, privateNow = prevReport, prevNow
		setPrivate(false)
	})
	wait := func() { time.Sleep(50 * time.Millisecond) }

	engineTrackStarted(deezer.Track{ID: "1"})
	wait()
	if reports.Load() != 1 || listenPrivate(deezer.Track{ID: "1"}) {
		t.Fatalf("not private: %d reports", reports.Load())
	}
	st := eng.SetPrivate(true)
	if !st.On || st.EndsAt != clock.Add(6*time.Hour).UnixMilli() || !eng.PlayerState().Private.On {
		t.Fatalf("on: %+v", st)
	}
	engineTrackStarted(deezer.Track{ID: "2"})
	wait()
	if reports.Load() != 1 || !listenPrivate(deezer.Track{ID: "2"}) {
		t.Fatalf("private mode reported a play (%d)", reports.Load())
	}
	// The decision is the one taken at the start: track 1 started public and
	// stays so for its history entry while private mode is on now.
	if listenPrivate(deezer.Track{ID: "1"}) != true {
		// Track 1 is not the stamped track any more: what holds now applies.
		t.Fatal("an unstamped track does not follow private mode now")
	}
	// It ends by itself after six hours.
	clock = clock.Add(6*time.Hour + time.Second)
	if eng.PrivateStatus().On || listenPrivate(deezer.Track{}) {
		t.Fatal("private mode outlived its six hours")
	}
	// Track 2 started private: it stays private for its history entry.
	if !listenPrivate(deezer.Track{ID: "2"}) {
		t.Fatal("the stamp of track 2 was lost when private mode ended")
	}
	engineTrackStarted(deezer.Track{ID: "3"})
	wait()
	if reports.Load() != 2 {
		t.Fatalf("after the end: %d reports", reports.Load())
	}

	// A mix saved with learn off is private while it plays.
	m := createMix(t, eng, webapi.Mix{Name: "quiet", Learn: false, Lanes: []webapi.MixLane{{Kind: "flow"}}})
	loadEndless(queue.Source{Kind: queue.SourceFlowLanes, ID: m.ID}, 0, "1", "2")
	if !eng.PlayerState().Private.NoLearn || !listenPrivate(deezer.Track{}) {
		t.Fatal("a no-learn mix is not private")
	}
	engineTrackStarted(deezer.Track{ID: "4"})
	wait()
	if reports.Load() != 2 {
		t.Fatalf("a no-learn mix reported a play (%d)", reports.Load())
	}
	// Turning it off by hand.
	eng.SetPrivate(true)
	if eng.SetPrivate(false).On {
		t.Fatal("still on")
	}

	// Toggled mid-track: the start decides. Track 5 starts public, private
	// mode comes on while it plays: its history entry is still written.
	loadEndless(queue.Source{}, 0, "5")
	engineTrackStarted(deezer.Track{ID: "5"})
	eng.SetPrivate(true)
	if listenPrivate(deezer.Track{ID: "5"}) {
		t.Fatal("private mode turned on mid-track changed the started track")
	}
	eng.SetPrivate(false)
}

// The rows of a mix that does not learn keep that when the mix is deleted
// while they wait in the queue.
func TestNoLearnSurvivesMixDelete(t *testing.T) {
	eng, _, _ := lanesTest(t)
	var reports atomic.Int32
	prevReport := reportPlay
	reportPlay = func(*deezer.Client, string) { reports.Add(1) }
	t.Cleanup(func() { reportPlay = prevReport })
	m := createMix(t, eng, webapi.Mix{Name: "quiet", Learn: false, Lanes: []webapi.MixLane{{Kind: "flow"}}})
	c := curClient()
	if err := lanesStart(c, m.ID); err != nil {
		t.Fatal(err)
	}
	ts, err := lanesNext(c, m.ID)
	if err != nil || len(ts) == 0 || !ts[0].NoLearn {
		t.Fatalf("rows %+v %v", ts, err)
	}
	queueMu.Lock()
	engineQ.Set(ts, 0)
	engineQ.SetSource(queue.Source{Kind: queue.SourceFlowLanes, ID: m.ID})
	queueMu.Unlock()
	if err := eng.MixDelete(m.ID); err != nil {
		t.Fatal(err)
	}
	queueMu.Lock()
	next := engineQ.Tracks()[1]
	queueMu.Unlock()
	engineTrackStarted(next)
	time.Sleep(50 * time.Millisecond)
	if reports.Load() != 0 || !listenPrivate(next) {
		t.Fatalf("a row of a deleted no-learn mix was reported (%d)", reports.Load())
	}
}

// fakeSpotifyDeezer answers the match from memory.
type fakeSpotifyDeezer struct{}

func (fakeSpotifyDeezer) ByISRC(string) (deezer.Track, error) {
	return deezer.Track{}, errors.New("no")
}
func (fakeSpotifyDeezer) Search(artist, title string) ([]deezer.Track, error) {
	return []deezer.Track{{ID: "100", Name: "One", AlbumID: "9", Artists: []deezer.Artist{{ID: "27", Name: "Metallica"}}}}, nil
}
func (fakeSpotifyDeezer) SearchArtists(name string) ([]deezer.ArtistInfo, error) {
	return []deezer.ArtistInfo{{ID: "27", Name: "Metallica"}}, nil
}
func (fakeSpotifyDeezer) ArtistTop(string) ([]deezer.Track, error) {
	return []deezer.Track{{ID: "100", AlbumID: "9"}}, nil
}
func (fakeSpotifyDeezer) AlbumGenres(string) ([]deezer.Genre, error) {
	return []deezer.Genre{{ID: "464", Name: "Metal"}}, nil
}

func TestSpotifyImportFlow(t *testing.T) {
	eng, _, _ := lanesTest(t)
	prevEx, prevRead, prevDz, prevPort := spotifyExchange, spotifyReadTaste, spotifyDeezer, servePort.Load()
	var gotVerifier atomic.Value
	spotifyExchange = func(_ context.Context, _, code, verifier string) (spotify.Token, error) {
		gotVerifier.Store(verifier)
		if code != "good" {
			return spotify.Token{}, &spotify.Error{Msg: "Spotify refused the sign-in"}
		}
		return spotify.Token{AccessToken: "secret-access-token"}, nil
	}
	spotifyReadTaste = func(_ context.Context, tok spotify.Token) (spotify.Taste, error) {
		if tok.AccessToken != "secret-access-token" {
			return spotify.Taste{}, spotify.ErrUnauthorized
		}
		return spotify.Taste{Artists: []spotify.Artist{{Name: "Metallica"}}, Tracks: []spotify.Track{{Name: "One", Artists: []string{"Metallica"}}}}, nil
	}
	spotifyDeezer = func(*deezer.Client) spotify.Deezer { return fakeSpotifyDeezer{} }
	t.Cleanup(func() {
		spotifyExchange, spotifyReadTaste, spotifyDeezer = prevEx, prevRead, prevDz
		servePort.Store(prevPort)
		eng.SpotifyCancel()
	})

	// Another port cannot receive Spotify's redirect: a clear refusal.
	servePort.Store(7700)
	_, err := eng.SpotifyStart()
	var se *webapi.StatusError
	if !errors.As(err, &se) || se.Code != 409 || !strings.Contains(se.Error(), "7655") || !strings.Contains(se.Error(), "7700") {
		t.Fatalf("other port: %v", err)
	}

	servePort.Store(7655)
	start, err := eng.SpotifyStart()
	if err != nil || !strings.HasPrefix(start.AuthorizeURL, "https://accounts.spotify.com/authorize?") {
		t.Fatalf("start: %+v %v", start, err)
	}
	state := urlParam(t, start.AuthorizeURL, "state")
	if _, err := eng.SpotifyCallback("good", "wrong-state", ""); err == nil {
		t.Fatal("a wrong state was accepted")
	}
	if _, err := eng.SpotifyCallback("bad", state, ""); err == nil {
		t.Fatal("a refused exchange is not an error")
	}
	// The sign-in is used up: the same state cannot be replayed.
	if _, err := eng.SpotifyCallback("good", state, ""); err == nil {
		t.Fatal("a used state was accepted again")
	}

	start, _ = eng.SpotifyStart()
	state = urlParam(t, start.AuthorizeURL, "state")
	if strings.Contains(start.AuthorizeURL, gotVerifier.Load().(string)) {
		t.Fatal("the verifier leaked into the authorize URL")
	}
	if _, err := eng.SpotifyCallback("good", state, ""); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for eng.SpotifyStatus().State != "done" {
		if time.Now().After(deadline) {
			t.Fatalf("import did not finish: %+v", eng.SpotifyStatus())
		}
		time.Sleep(10 * time.Millisecond)
	}
	b, _ := json.Marshal(eng.SpotifyStatus())
	mixes, _ := eng.Mixes()
	mb, _ := json.Marshal(mixes)
	for _, body := range []string{string(b), string(mb)} {
		if strings.Contains(body, "secret-access-token") || strings.Contains(body, gotVerifier.Load().(string)) {
			t.Fatalf("a secret reached an answer: %s", body)
		}
	}
	if mixes.Import == nil || len(mixes.Import.Lanes) != 1 || mixes.Import.Lanes[0].Label != "Metal" ||
		mixes.Import.Artists != 1 || mixes.Import.Tracks != 1 {
		t.Fatalf("import %+v", mixes.Import)
	}

	// The Deezer session changed between the start and the callback: the
	// import is not stored for the wrong account.
	start, _ = eng.SpotifyStart()
	spot.mu.Lock()
	spot.userID = "another-user"
	spot.mu.Unlock()
	_, err = eng.SpotifyCallback("good", urlParam(t, start.AuthorizeURL, "state"), "")
	if !errors.As(err, &se) || se.Code != 409 || eng.SpotifyStatus().State != "error" {
		t.Fatalf("account changed: %v %+v", err, eng.SpotifyStatus())
	}

	// A cancelled sign-in at Spotify imports nothing and says so.
	start, _ = eng.SpotifyStart()
	msg, err := eng.SpotifyCallback("", urlParam(t, start.AuthorizeURL, "state"), "access_denied")
	if err != nil || !strings.Contains(msg, "cancelled") || eng.SpotifyStatus().State != "error" {
		t.Fatalf("denied: %q %v %+v", msg, err, eng.SpotifyStatus())
	}
}

func urlParam(t *testing.T, raw, key string) string {
	t.Helper()
	_, q, _ := strings.Cut(raw, "?")
	for _, kv := range strings.Split(q, "&") {
		if k, v, _ := strings.Cut(kv, "="); k == key {
			return v
		}
	}
	t.Fatalf("no %s in %s", key, raw)
	return ""
}

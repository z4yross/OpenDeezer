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
		out[i] = deezer.Track{
			ID:      fmt.Sprintf("%s-%d", l.Label, k),
			Artists: []deezer.Artist{{ID: fmt.Sprintf("%s-artist-%d", l.Label, k), Name: "x"}},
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
	src := &laneSource{n: 8, next: map[string]int{}, fail: map[string]bool{}}
	var now atomic.Int64
	now.Store(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano())
	clock := func() time.Time { return time.Unix(0, now.Load()) }
	prevFetch, prevProfiles, prevNow, prevLanesNow := laneFetch, lanesProfiles, endlessNow, lanesNow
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
		endlessMu.Lock()
		laneFetch, lanesProfiles, endlessNow, lanesNow = prevFetch, prevProfiles, prevNow, prevLanesNow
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
	if len(src.calls) != 3 {
		t.Fatalf("the start fetches every lane once: %v", src.calls)
	}
	queueMu.Lock()
	engineQ.Set(first, 0)
	engineQ.SetSource(queue.Source{Kind: queue.SourceFlowLanes, ID: m.ID})
	queueMu.Unlock()

	for i := 0; i < 40; i++ {
		queueMu.Lock()
		engineQ.Next()
		queueMu.Unlock()
		calls := len(src.calls)
		advance(endlessMinGap)
		endlessStep()
		if got := len(src.calls) - calls; got > 1 {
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
	techno := 0
	for _, call := range src.calls {
		if strings.HasPrefix(call, "Techno") {
			techno++
		}
	}
	if techno != 1 {
		t.Fatalf("the failing lane was asked %d times within its retry delay: %v", techno, src.calls)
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
	if reports.Load() != 1 || listenPrivate() {
		t.Fatalf("not private: %d reports", reports.Load())
	}
	st := eng.SetPrivate(true)
	if !st.On || st.EndsAt != clock.Add(6*time.Hour).UnixMilli() || !eng.PlayerState().Private.On {
		t.Fatalf("on: %+v", st)
	}
	engineTrackStarted(deezer.Track{ID: "2"})
	wait()
	if reports.Load() != 1 || !listenPrivate() {
		t.Fatalf("private mode reported a play (%d)", reports.Load())
	}
	// It ends by itself after six hours.
	clock = clock.Add(6*time.Hour + time.Second)
	if eng.PrivateStatus().On || listenPrivate() {
		t.Fatal("private mode outlived its six hours")
	}
	engineTrackStarted(deezer.Track{ID: "3"})
	wait()
	if reports.Load() != 2 {
		t.Fatalf("after the end: %d reports", reports.Load())
	}

	// A mix saved with learn off is private while it plays.
	m := createMix(t, eng, webapi.Mix{Name: "quiet", Learn: false, Lanes: []webapi.MixLane{{Kind: "flow"}}})
	loadEndless(queue.Source{Kind: queue.SourceFlowLanes, ID: m.ID}, 0, "1", "2")
	if !eng.PlayerState().Private.NoLearn || !listenPrivate() {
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

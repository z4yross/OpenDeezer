//go:build webapp

package main

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/connect"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/control"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

// webTestEngine is webTestHandler plus the engine adapter, with no audio
// player either (the state before the first login).
func webTestEngine(t *testing.T) (http.Handler, *webEngine) {
	t.Helper()
	config.SetBaseDir(t.TempDir())
	t.Setenv("DEEZER_ARL", "")
	t.Setenv("OPENDEEZER_DOWNLOAD_DIR", "")
	t.Setenv("OPENDEEZER_DISABLE_ADS", "")
	mu.Lock()
	prevClient, prevPlayer := client, player
	client, player = nil, nil
	mu.Unlock()
	resetEngineQueue()
	setCurrentTrack(deezer.Track{})
	clearPreloadedTrack()
	// Connect is on by default in the app; here a signed-in fake user must not
	// open sockets. The Connect tests turn it back on themselves.
	connectOffByDefault.Store(true)
	prevAcct := connectAccountFor
	connectAccountFor = func(uid string) connect.Account { return connectAccount{uid: uid} } // no Deezer
	h, eng := newWebHandler(nil)
	t.Cleanup(func() {
		connectOffByDefault.Store(false)
		connectAccountFor = prevAcct
		if old := webHandler.Swap(nil); old != nil {
			old.Close()
		}
		// The Connect sync is asked for with every server and runs a moment
		// later: stopped here, or it would open its store (connect.json) in
		// the config directory of whichever test runs by then.
		stopConnect()
		config.SetBaseDir("")
		mu.Lock()
		client, player = prevClient, prevPlayer
		mu.Unlock()
		resetEngineQueue()
		setCurrentTrack(deezer.Track{})
		clearPreloadedTrack()
	})
	return h, eng
}

func setTestClient(c *deezer.Client) {
	mu.Lock()
	client = c
	mu.Unlock()
}

// Finding 3: before the first login there is no audio player; commands that
// need it must say so instead of answering 200 and doing nothing.
func TestWebAPIPlayerCommandsBeforeLogin(t *testing.T) {
	h, _ := webTestEngine(t)
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/api/player/pause", ""},
		{"POST", "/api/player/resume", ""},
		{"POST", "/api/player/toggle", ""},
		{"POST", "/api/player/stop", ""},
		{"POST", "/api/player/next", ""},
		{"POST", "/api/player/prev", ""},
		{"POST", "/api/player/seek", `{"positionMs":1000}`},
		{"POST", "/api/player/volume", `{"volume":0.3}`},
		{"POST", "/api/player/sleep", `{"minutes":10}`},
		{"POST", "/api/player/sleep", `{"endOfTrack":true}`},
		{"DELETE", "/api/player/sleep", ""},
	} {
		if code, body := webDo(t, h, tc.method, tc.path, tc.body); code != 401 || body["error"] != "not logged in" {
			t.Errorf("%s %s: %d %v, want 401 not logged in", tc.method, tc.path, code, body)
		}
	}
	// A session without a player (cannot happen in practice, but next/prev must
	// not walk the cursor silently either way).
	webDo(t, h, "PUT", "/api/queue", `{"tracks":[{"id":"1"},{"id":"2"}],"index":0}`)
	if code, _ := webDo(t, h, "POST", "/api/player/next", ""); code != 401 {
		t.Fatalf("next without a session: %d, want 401", code)
	}
	if engineQueueIndex() != 0 {
		t.Fatalf("a rejected next moved the queue cursor to %d", engineQueueIndex())
	}
	// Queue-level state still applies without a player.
	if code, body := webDo(t, h, "POST", "/api/player/shuffle", `{"on":true}`); code != 200 || body["shuffle"] != true {
		t.Fatalf("shuffle: %d %v", code, body)
	}
	if code, body := webDo(t, h, "POST", "/api/player/repeat", `{"mode":"one"}`); code != 200 || body["repeat"] != "one" {
		t.Fatalf("repeat: %d %v", code, body)
	}
}

// Finding 4: a null tracks value must not wipe the queue and an out-of-range
// index must not be clamped.
func TestWebAPIQueueSetRejectsNullAndOutOfRange(t *testing.T) {
	h, eng := webTestEngine(t)
	if code, body := webDo(t, h, "PUT", "/api/queue", `{"tracks":[{"id":"1"},{"id":"2"},{"id":"3"}],"index":1}`); code != 200 {
		t.Fatalf("seed queue: %d %v", code, body)
	}
	intact := func(when string) {
		t.Helper()
		ts, idx, _ := engineQueueSnapshot()
		if len(ts) != 3 || idx != 1 {
			t.Fatalf("%s: queue is now %d tracks at index %d, want the original 3 at 1", when, len(ts), idx)
		}
	}
	for _, body := range []string{
		`{"tracks":null}`, `{"tracks":null,"index":0}`, `{"index":0}`, `{"tracks":{"id":"9"},"index":0}`,
		`{"tracks":[{"id":"9"}],"index":1}`, `{"tracks":[{"id":"8"},{"id":"9"}],"index":50}`,
		`{"tracks":[],"index":3}`, `{"tracks":[{"id":"9"}],"index":-1}`,
	} {
		if code, resp := webDo(t, h, "PUT", "/api/queue", body); code != 400 {
			t.Errorf("PUT /api/queue %s: %d %v, want 400", body, code, resp)
		}
		intact("after " + body)
	}
	// The adapter refuses on its own too (other hosts may call it directly).
	for _, tc := range []struct {
		tracks string
		index  int
	}{{"null", 0}, {"", 0}, {`{"id":"9"}`, 0}, {`[{"id":"9"}]`, 4}, {`[{"id":"9"},{"name":"dropped: no id"}]`, 1}} {
		if err := eng.QueueSet(json.RawMessage(tc.tracks), tc.index); err == nil {
			t.Errorf("QueueSet(%q, %d) succeeded", tc.tracks, tc.index)
		}
		intact("after direct QueueSet " + tc.tracks)
	}
	if err := eng.QueueSet(json.RawMessage(`[]`), 0); err != nil {
		t.Fatalf("an explicit empty array clears the queue: %v", err)
	}
	if ts, _, _ := engineQueueSnapshot(); len(ts) != 0 {
		t.Fatalf("queue not cleared: %d tracks", len(ts))
	}
}

// Finding 7: settings are refused while logged out and a rejected patch
// changes nothing, including the persisted files.
func TestWebAPISettingsRejectedPatchChangesNothing(t *testing.T) {
	h, _ := webTestEngine(t)
	dir := t.TempDir()
	q, _ := json.Marshal(dir)
	wantDir := config.LoadDownloadDir()
	unchanged := func(when string) {
		t.Helper()
		if got := config.LoadDownloadDir(); got != wantDir {
			t.Fatalf("%s: downloadDir changed to %q", when, got)
		}
		if got := config.LoadMedia().MediaCacheMB; got != 0 {
			t.Fatalf("%s: mediaCacheMb changed to %d", when, got)
		}
		if config.LoadAdsDisabled() {
			t.Fatalf("%s: adsDisabled changed", when)
		}
	}
	valid := `{"downloadDir":` + string(q) + `,"mediaCacheMb":64,"adsDisabled":true}`
	if code, body := webDo(t, h, "PATCH", "/api/settings", valid); code != 401 {
		t.Fatalf("logged-out patch: %d %v, want 401", code, body)
	}
	unchanged("logged out")

	// With a session: invalid values are a 400, and one bad field keeps the
	// valid ones in the same patch from being applied.
	setTestClient(deezer.New("not-a-real-arl"))
	for _, body := range []string{
		`{"mediaCacheMb":-1}`,
		`{"crossfadeMs":99999999}`,
		`{"downloadDir":"relative\\\\path"}`,
		`{"downloadDir":` + string(q) + `,"adsDisabled":true,"mediaCacheMb":-7}`,
		`{"adsDisabled":true,"mediaCacheMb":64,"quality":9}`,
	} {
		if code, resp := webDo(t, h, "PATCH", "/api/settings", body); code != 400 {
			t.Errorf("PATCH %s: %d %v, want 400", body, code, resp)
		}
		unchanged("after " + body)
	}
	// A session but no player: still nothing is applied (player-level fields
	// in the same patch could not be).
	if code, body := webDo(t, h, "PATCH", "/api/settings", valid); code != 401 {
		t.Fatalf("patch without a player: %d %v, want 401", code, body)
	}
	unchanged("no player")
}

// Finding 5: logout must also end the services that hold the session's
// client. The control server is closed, and the next login brings it back.
func TestWebAPILogoutClosesControlServer(t *testing.T) {
	h, eng := webTestEngine(t)
	old := deezer.New("old-arl")
	setTestClient(old)
	srv := control.New(control.Config{Addr: "127.0.0.1:0"}, engineState, engineAccount, engineCommands(), old)
	if err := srv.Start(); err != nil {
		t.Fatalf("start control server: %v", err)
	}
	addr := srv.Addr()
	waitServing(t, addr)
	mu.Lock()
	ctrlSrv, ctrlCfg, ctrlSrvUserID = srv, control.Config{Addr: "127.0.0.1:0"}, old.Account().UserID
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		s := ctrlSrv
		ctrlSrv, ctrlCfg, ctrlSrvUserID = nil, control.Config{}, ""
		mu.Unlock()
		if s != nil {
			s.Close()
		}
	})

	if code, body := webDo(t, h, "POST", "/api/auth/logout", ""); code != 200 || body["loggedIn"] != false {
		t.Fatalf("logout: %d %v", code, body)
	}
	if getCtrlSrv() != nil {
		t.Fatal("the control server is still published after logout")
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err != nil {
			break // closed: nothing serves the old session any more
		}
		conn.Close()
		if time.Now().After(deadline) {
			t.Fatalf("control server still accepts connections on %s after logout", addr)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if curClient() != nil {
		t.Fatal("client still set after logout")
	}

	// The next login restarts it on the same address around the new client.
	fresh := deezer.New("new-arl")
	setTestClient(fresh)
	eng.loginMu.Lock()
	eng.resumeControl(fresh)
	eng.loginMu.Unlock()
	resumed := getCtrlSrv()
	if resumed == nil || resumed == srv {
		t.Fatal("the control server was not restarted after the next login")
	}
	if resumed.Addr() != addr {
		t.Fatalf("control server resumed on %s, want %s", resumed.Addr(), addr)
	}
	waitServing(t, addr)
	// A second resume is a no-op.
	eng.loginMu.Lock()
	eng.resumeControl(fresh)
	eng.loginMu.Unlock()
	if getCtrlSrv() != resumed {
		t.Fatal("resumeControl replaced a running server")
	}
}

// Finding 9: a failed re-login while a session is active must not leave
// loggedIn:true next to a loginError.
func TestFailedLoginStatus(t *testing.T) {
	if got := failedLoginStatus(webapi.LoginExpired, false); got != webapi.LoginExpired {
		t.Fatalf("logged out: %q, want the failure kind", got)
	}
	if got := failedLoginStatus(webapi.LoginNetwork, true); got != "" {
		t.Fatalf("session still active: %q, want no loginError", got)
	}
	_, eng := webTestEngine(t)
	setTestClient(deezer.New("not-a-real-arl"))
	eng.loginErr.Store(failedLoginStatus(webapi.LoginExpired, curClient() != nil))
	if st := eng.AuthStatus(); !st.LoggedIn || st.LoginError != "" {
		t.Fatalf("AuthStatus = %+v, want loggedIn with no loginError", st)
	}
}

// Finding 10: the ARL file is replaced atomically and leaves no temp files.
func TestSaveStoredARLIsAtomic(t *testing.T) {
	webTestEngine(t)
	// The directory is listed below: the Connect sync this server asked for
	// must not create connect.json in it meanwhile.
	stopConnect()
	path, err := arlPath()
	if err != nil {
		t.Fatal(err)
	}
	for _, arl := range []string{"first-not-a-real-arl", "second-not-a-real-arl"} {
		if err := saveStoredARL(arl); err != nil {
			t.Fatalf("saveStoredARL: %v", err)
		}
		if got := storedARL(); got != arl {
			t.Fatalf("storedARL() = %q, want %q", got, arl)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "arl.txt" {
			t.Errorf("leftover file next to arl.txt: %s", e.Name())
		}
	}
	// A failed write (the target is a directory) must leave no temp file and
	// must not put the ARL in the error.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "keep"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err = saveStoredARL("third-not-a-real-arl")
	if err == nil {
		t.Fatal("saveStoredARL over a non-empty directory succeeded")
	}
	if got := err.Error(); len(got) == 0 || containsARL(got, "third-not-a-real-arl") {
		t.Fatalf("error leaks the ARL: %q", got)
	}
	entries, _ = os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("temp file left behind after a failed write: %v", entries)
	}
}

func containsARL(s, arl string) bool {
	for i := 0; i+len(arl) <= len(s); i++ {
		if s[i:i+len(arl)] == arl {
			return true
		}
	}
	return false
}

// Part B: the track armed for a gapless/crossfade transition is the engine
// queue's deterministic next, and only while playback sits on the queue.
func TestPreloadCandidate(t *testing.T) {
	webTestEngine(t)
	tracks := []deezer.Track{{ID: "1", DurationMS: 1000}, {ID: "2", DurationMS: 2000}, {ID: "3"}}
	set := func(index int) {
		queueMu.Lock()
		engineQ.Set(tracks, index)
		queueMu.Unlock()
		setCurrentTrack(tracks[index])
	}
	want := func(when, id string) {
		t.Helper()
		got, ok := preloadCandidate()
		if (id == "") == ok || got.ID != id {
			t.Fatalf("%s: candidate = %q (ok=%v), want %q", when, got.ID, ok, id)
		}
	}
	want("empty queue", "")
	set(0)
	want("first of three", "2")
	if got, _ := preloadCandidate(); got.DurationMS != 2000 {
		t.Fatalf("candidate lost its duration: %+v", got)
	}
	set(2)
	want("last track, repeat off", "")
	engineSetRepeat("all")
	want("last track, repeat all", "1")
	engineSetRepeat("one")
	want("repeat one", "")
	engineSetRepeat("off")
	set(0)
	engineSetShuffle(true)
	want("shuffle", "")
	engineSetShuffle(false)
	want("shuffle off again", "2")
	setCurrentTrack(deezer.Track{ID: "77"})
	want("playing something that is not the queue's row", "")
	setCurrentEpisode(tracks[0])
	want("an episode", "")
}

// Part B: a track started by the engine queue is reported to Deezer exactly
// once, including a gapless promote, which never goes through a play call.
func TestEngineQueueStartsAreReported(t *testing.T) {
	webTestEngine(t)
	reported := make(chan string, 8)
	prev := reportPlay
	reportPlay = func(_ *deezer.Client, id string) { reported <- id }
	t.Cleanup(func() { reportPlay = prev })
	expect := func(when, id string) {
		t.Helper()
		select {
		case got := <-reported:
			if got != id {
				t.Fatalf("%s: reported %q, want %q", when, got, id)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: no play was reported", when)
		}
	}
	none := func(when string) {
		t.Helper()
		select {
		case got := <-reported:
			t.Fatalf("%s: unexpected report of %q", when, got)
		case <-time.After(100 * time.Millisecond):
		}
	}

	// No session: nothing to report to.
	engineTrackStarted(deezer.Track{ID: "1"})
	none("logged out")

	setTestClient(deezer.New("not-a-real-arl"))
	engineTrackStarted(deezer.Track{ID: "1"})
	expect("engine play", "1")
	none("engine play is reported once")
	engineTrackStarted(deezer.Track{})
	none("no track id")

	// Gapless promote: the queue owns the finished track, the cursor moves on
	// and the promoted track is the one reported.
	tracks := []deezer.Track{{ID: "1"}, {ID: "2"}, {ID: "3"}}
	queueMu.Lock()
	engineQ.Set(tracks, 0)
	engineQ.SetRepeat(queue.RepeatOff)
	queueMu.Unlock()
	setCurrentTrack(tracks[0])
	setPreloadedTrack(tracks[1])
	if !engineSyncOnGaplessPromote() {
		t.Fatal("the engine queue did not own the promote")
	}
	expect("gapless promote", "2")
	none("promote is reported once")
	if currentTrack().ID != "2" || engineQueueIndex() != 1 {
		t.Fatalf("after promote: now playing %q at index %d", currentTrack().ID, engineQueueIndex())
	}
}

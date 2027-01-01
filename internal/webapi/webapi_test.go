package webapi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeEngine records calls and serves canned values. Methods it does not
// override come from the embedded nil Engine and panic if a test reaches them.
type fakeEngine struct {
	Engine

	mu       sync.Mutex
	calls    []string
	auth     AuthStatus
	state    PlayerState
	queueLen int
	err      error // returned by every recorded call when set
	loginErr error
	gotARL   string
	gotPlay  PlayRequest
	gotDir   string
	more     QueueMoreResult // answer of QueueMore
}

func (f *fakeEngine) rec(name string, args ...any) (any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, strings.TrimSpace(name+" "+strings.TrimSpace(fmt.Sprintln(args...))))
	if f.err != nil {
		return nil, f.err
	}
	return map[string]any{"tracks": []any{}}, nil
}

func (f *fakeEngine) act(name string, args ...any) error {
	_, err := f.rec(name, args...)
	return err
}

func (f *fakeEngine) lastCall() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return ""
	}
	return f.calls[len(f.calls)-1]
}

func (f *fakeEngine) AuthStatus() AuthStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.auth
}

func (f *fakeEngine) Login(arl string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gotARL = arl
	if f.loginErr != nil {
		return f.loginErr
	}
	f.auth = AuthStatus{LoggedIn: true, Account: map[string]any{"userId": "42", "name": "Tester"}}
	return nil
}

func (f *fakeEngine) Logout() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = AuthStatus{}
	return nil
}

func (f *fakeEngine) Home() (any, error)                   { return f.rec("Home") }
func (f *fakeEngine) Flow() (any, error)                   { return f.rec("Flow") }
func (f *fakeEngine) Charts() (any, error)                 { return f.rec("Charts") }
func (f *fakeEngine) Search(q string) (any, error)         { return f.rec("Search", q) }
func (f *fakeEngine) SearchPodcasts(q string) (any, error) { return f.rec("SearchPodcasts", q) }
func (f *fakeEngine) AlbumTracks(id string) (any, error)   { return f.rec("AlbumTracks", id) }
func (f *fakeEngine) PlaylistTracks(id string) (any, error) {
	return f.rec("PlaylistTracks", id)
}
func (f *fakeEngine) Artist(id string) (any, error)          { return f.rec("Artist", id) }
func (f *fakeEngine) ArtistTop(id string) (any, error)       { return f.rec("ArtistTop", id) }
func (f *fakeEngine) TrackMix(id string) (any, error)        { return f.rec("TrackMix", id) }
func (f *fakeEngine) ArtistMix(id string) (any, error)       { return f.rec("ArtistMix", id) }
func (f *fakeEngine) PodcastEpisodes(id string) (any, error) { return f.rec("PodcastEpisodes", id) }
func (f *fakeEngine) Lyrics(id string) (any, error)          { return f.rec("Lyrics", id) }
func (f *fakeEngine) Favorites() (any, error)                { return f.rec("Favorites") }
func (f *fakeEngine) FavoriteIDs() (any, error)              { return f.rec("FavoriteIDs") }
func (f *fakeEngine) Playlists() (any, error)                { return f.rec("Playlists") }
func (f *fakeEngine) HistoryRecent(n int) (any, error)       { return f.rec("HistoryRecent", n) }
func (f *fakeEngine) HistoryStats(n int) (any, error)        { return f.rec("HistoryStats", n) }
func (f *fakeEngine) Download(kind, id string) (any, error)  { return f.rec("Download", kind, id) }
func (f *fakeEngine) AudioDevices() (any, error)             { return f.rec("AudioDevices") }
func (f *fakeEngine) EQ() (any, error)                       { return f.rec("EQ") }
func (f *fakeEngine) CheckUpdate() (any, error)              { return f.rec("CheckUpdate") }
func (f *fakeEngine) CreatePlaylist(t string) (any, error)   { return f.rec("CreatePlaylist", t) }
func (f *fakeEngine) Version() string                        { return "9.9.9" }
func (f *fakeEngine) Settings() Settings                     { return Settings{Quality: 1, Gapless: true} }

func (f *fakeEngine) SetFavorite(id string, liked bool) error { return f.act("SetFavorite", id, liked) }

func (f *fakeEngine) FollowedPodcasts() (any, error)      { return f.rec("FollowedPodcasts") }
func (f *fakeEngine) Podcast(id string) (any, error)      { return f.rec("Podcast", id) }
func (f *fakeEngine) PopularPodcasts() (any, error)       { return f.rec("PopularPodcasts") }
func (f *fakeEngine) LatestPodcastEpisodes() (any, error) { return f.rec("LatestPodcastEpisodes") }
func (f *fakeEngine) PodcastProgress() (any, error)       { return f.rec("PodcastProgress") }
func (f *fakeEngine) PodcastMarks() (any, error)          { return f.rec("PodcastMarks") }
func (f *fakeEngine) SetEpisodePlayed(id string, played bool) error {
	return f.act("SetEpisodePlayed", id, played)
}

func (f *fakeEngine) PodcastNextUp(context.Context) (any, error) {
	return f.rec("PodcastNextUp")
}
func (f *fakeEngine) SetPodcastFollowed(id string, on bool) error {
	return f.act("SetPodcastFollowed", id, on)
}
func (f *fakeEngine) RenamePlaylist(id, t string) error { return f.act("RenamePlaylist", id, t) }
func (f *fakeEngine) DeletePlaylist(id string) error    { return f.act("DeletePlaylist", id) }
func (f *fakeEngine) SetPlaylistTrack(p, t string, on bool) error {
	return f.act("SetPlaylistTrack", p, t, on)
}
func (f *fakeEngine) UpdateSettings(p SettingsPatch) error {
	if p.DownloadDir != nil {
		f.gotDir = *p.DownloadDir
	}
	return f.act("UpdateSettings", p.Quality != nil, p.AudioDevice != nil)
}
func (f *fakeEngine) SetEQ(p json.RawMessage) error { return f.act("SetEQ", string(p)) }

func (f *fakeEngine) PlayerState() PlayerState {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.state
	if st.State == "" {
		st.State = "stopped"
	}
	st.QueueLength = f.queueLen
	return st
}

func (f *fakeEngine) Play(req PlayRequest) error {
	f.mu.Lock()
	f.gotPlay = req
	f.state.State = "playing"
	f.mu.Unlock()
	return f.act("Play")
}

func (f *fakeEngine) Pause() error              { return f.act("Pause") }
func (f *fakeEngine) Resume() error             { return f.act("Resume") }
func (f *fakeEngine) TogglePause() error        { return f.act("TogglePause") }
func (f *fakeEngine) Stop() error               { return f.act("Stop") }
func (f *fakeEngine) Next() error               { return f.act("Next") }
func (f *fakeEngine) Prev() error               { return f.act("Prev") }
func (f *fakeEngine) SeekTo(ms int64) error     { return f.act("SeekTo", ms) }
func (f *fakeEngine) SetVolume(v float64) error { return f.act("SetVolume", v) }
func (f *fakeEngine) SetShuffle(on bool)        { _ = f.act("SetShuffle", on) }
func (f *fakeEngine) SetRepeat(m string)        { _ = f.act("SetRepeat", m) }
func (f *fakeEngine) SetSleepTimer(m int, eot bool) error {
	return f.act("SetSleepTimer", m, eot)
}
func (f *fakeEngine) CancelSleepTimer() error { return f.act("CancelSleepTimer") }

func (f *fakeEngine) Queue() (any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return map[string]any{"version": f.state.QueueVersion, "index": f.state.QueueIndex, "tracks": []any{}}, nil
}
func (f *fakeEngine) QueueSet(t json.RawMessage, i int) error { return f.act("QueueSet", string(t), i) }
func (f *fakeEngine) QueueAdd(r QueueAddRequest) error {
	return f.act("QueueAdd", r.TrackID, string(r.Tracks), r.Next)
}
func (f *fakeEngine) QueueRemove(i int) error  { return f.act("QueueRemove", i) }
func (f *fakeEngine) QueueMove(a, b int) error { return f.act("QueueMove", a, b) }
func (f *fakeEngine) QueueJump(i int) error    { return f.act("QueueJump", i) }
func (f *fakeEngine) QueueClear() error        { return f.act("QueueClear") }
func (f *fakeEngine) QueueStep(to string) (QueueStepResult, error) {
	if err := f.act("QueueStep", to); err != nil {
		return QueueStepResult{}, err
	}
	return QueueStepResult{Moved: true, Index: 1, Track: json.RawMessage(`{"id":"9"}`)}, nil
}

func (f *fakeEngine) QueueMore() (QueueMoreResult, error) {
	if err := f.act("QueueMore"); err != nil {
		return QueueMoreResult{}, err
	}
	return f.more, nil
}

// do runs one request against a fresh handler around f and decodes the body.
func do(t *testing.T, f *fakeEngine, method, path, body string) (int, map[string]any, string) {
	t.Helper()
	return doWith(t, New(f, Options{}), method, path, body, nil)
}

func doWith(t *testing.T, h http.Handler, method, path, body string, hdr map[string]string) (int, map[string]any, string) {
	t.Helper()
	var rd *strings.Reader
	if body != "" {
		rd = strings.NewReader(body)
	} else {
		rd = strings.NewReader("")
	}
	req := httptest.NewRequest(method, "http://127.0.0.1:7655"+path, rd)
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	raw := rr.Body.String()
	var m map[string]any
	if raw != "" {
		if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Fatalf("%s %s: Content-Type = %q, want JSON (body %q)", method, path, ct, raw)
		}
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatalf("%s %s: body is not a JSON object: %v (%q)", method, path, err, raw)
		}
	}
	return rr.Code, m, raw
}

func TestGuardHostAndOrigin(t *testing.T) {
	h := New(&fakeEngine{}, Options{AllowedOrigins: []string{"wails.example", "wails://wails"}})
	cases := []struct {
		name string
		hdr  map[string]string
		want int
	}{
		{"loopback ip", map[string]string{"Host": "127.0.0.1:7655"}, 200},
		{"localhost", map[string]string{"Host": "localhost:7655"}, 200},
		{"localhost no port", map[string]string{"Host": "LOCALHOST"}, 200},
		{"subdomain of localhost", map[string]string{"Host": "wails.localhost"}, 200},
		{"ipv6 loopback", map[string]string{"Host": "[::1]:7655"}, 200},
		{"rebinding host", map[string]string{"Host": "evil.example:7655"}, 403},
		{"rebinding lookalike", map[string]string{"Host": "localhost.evil.example"}, 403},
		{"lan ip host", map[string]string{"Host": "192.168.1.10:7655"}, 403},
		{"empty host", map[string]string{"Host": ""}, 403},
		{"allowlisted host", map[string]string{"Host": "wails.example"}, 200},
		{"same-origin browser", map[string]string{"Origin": "http://127.0.0.1:7655"}, 200},
		{"dev server origin", map[string]string{"Origin": "http://localhost:5173"}, 200},
		{"cross-site origin", map[string]string{"Origin": "https://evil.example"}, 403},
		{"null origin", map[string]string{"Origin": "null"}, 403},
		{"file scheme origin", map[string]string{"Origin": "file://"}, 403},
		{"allowlisted host origin", map[string]string{"Origin": "https://wails.example"}, 200},
		{"allowlisted exact origin", map[string]string{"Origin": "wails://wails"}, 200},
		{"other custom scheme", map[string]string{"Origin": "wails://other"}, 403},
		{"cross-site fetch metadata", map[string]string{"Sec-Fetch-Site": "cross-site"}, 403},
		{"same-origin fetch metadata", map[string]string{"Sec-Fetch-Site": "same-origin"}, 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, body, _ := doWith(t, h, "GET", "/api/auth/status", "", tc.hdr)
			if code != tc.want {
				t.Fatalf("status = %d, want %d (body %v)", code, tc.want, body)
			}
			if tc.want == 403 && body["error"] == nil {
				t.Fatalf("403 without an error body: %v", body)
			}
		})
	}
}

func TestGuardBlocksMutationsToo(t *testing.T) {
	f := &fakeEngine{}
	h := New(f, Options{})
	code, _, _ := doWith(t, h, "POST", "/api/player/pause", "", map[string]string{"Origin": "https://evil.example"})
	if code != 403 {
		t.Fatalf("status = %d, want 403", code)
	}
	if got := f.lastCall(); got != "" {
		t.Fatalf("engine was reached through the guard: %q", got)
	}
}

func TestGuardCORS(t *testing.T) {
	h := New(&fakeEngine{}, Options{})
	req := httptest.NewRequest("OPTIONS", "http://127.0.0.1:7655/api/player/play", nil)
	req.Header.Set("Origin", "http://localhost:5173")
	req.Header.Set("Access-Control-Request-Method", "POST")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("preflight status = %d, want 204", rr.Code)
	}
	if got := rr.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:5173" {
		t.Fatalf("Access-Control-Allow-Origin = %q", got)
	}
	if !strings.Contains(rr.Header().Get("Access-Control-Allow-Methods"), "POST") {
		t.Fatalf("Access-Control-Allow-Methods = %q", rr.Header().Get("Access-Control-Allow-Methods"))
	}

	req = httptest.NewRequest("OPTIONS", "http://127.0.0.1:7655/api/player/play", nil)
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Access-Control-Request-Method", "POST")
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden || rr.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("hostile preflight: status %d, ACAO %q", rr.Code, rr.Header().Get("Access-Control-Allow-Origin"))
	}
}

func TestAuthStatusShape(t *testing.T) {
	code, body, _ := do(t, &fakeEngine{}, "GET", "/api/auth/status", "")
	if code != 200 {
		t.Fatalf("status = %d", code)
	}
	for _, key := range []string{"loggedIn", "loggingIn", "account", "loginError"} {
		if _, ok := body[key]; !ok {
			t.Errorf("missing key %q in %v", key, body)
		}
	}
	if body["loggedIn"] != false || body["account"] != nil {
		t.Fatalf("unexpected logged-out status: %v", body)
	}
}

func TestLoginNeverEchoesARL(t *testing.T) {
	const arl = "s3cr3t-arl-value-0123456789abcdef"
	f := &fakeEngine{}
	code, body, raw := do(t, f, "POST", "/api/auth/login", `{"arl":"  `+arl+`  "}`)
	if code != 200 || body["loggedIn"] != true {
		t.Fatalf("login: status %d body %v", code, body)
	}
	if f.gotARL != arl {
		t.Fatalf("engine got ARL %q, want the trimmed value", f.gotARL)
	}
	if strings.Contains(raw, arl) {
		t.Fatalf("login response leaks the ARL: %s", raw)
	}

	// A malformed body must not be reflected back either.
	code, _, raw = do(t, f, "POST", "/api/auth/login", `{"arl":"`+arl+`"`)
	if code != 400 || strings.Contains(raw, arl) {
		t.Fatalf("malformed login: status %d body %s", code, raw)
	}

	// Failed login: engine error mapped by kind, still no ARL.
	f.loginErr = &LoginError{Kind: LoginExpired, Msg: "the ARL is invalid or expired"}
	code, body, raw = do(t, f, "POST", "/api/auth/login", `{"arl":"`+arl+`"}`)
	if code != 401 || body["kind"] != LoginExpired || strings.Contains(raw, arl) {
		t.Fatalf("expired login: status %d body %s", code, raw)
	}
	f.loginErr = &LoginError{Kind: LoginNetwork, Msg: "Deezer is unreachable"}
	if code, body, _ = do(t, f, "POST", "/api/auth/login", `{"arl":"x"}`); code != 503 || body["kind"] != LoginNetwork {
		t.Fatalf("network login: status %d body %v", code, body)
	}

	if code, _, _ = do(t, f, "POST", "/api/auth/login", `{"arl":"   "}`); code != 400 {
		t.Fatalf("empty arl: status %d, want 400", code)
	}
	if code, _, _ = do(t, f, "POST", "/api/auth/login", ``); code != 400 {
		t.Fatalf("missing body: status %d, want 400", code)
	}
}

func TestLogout(t *testing.T) {
	f := &fakeEngine{auth: AuthStatus{LoggedIn: true}}
	code, body, _ := do(t, f, "POST", "/api/auth/logout", "")
	if code != 200 || body["loggedIn"] != false {
		t.Fatalf("logout: status %d body %v", code, body)
	}
}

func TestErrorMapping(t *testing.T) {
	f := &fakeEngine{err: ErrNotLoggedIn}
	if code, body, _ := do(t, f, "GET", "/api/home", ""); code != 401 || body["error"] != "not logged in" {
		t.Fatalf("not logged in: %d %v", code, body)
	}
	f.err = fmt.Errorf("wrapped: %w", ErrNotLoggedIn)
	if code, _, _ := do(t, f, "GET", "/api/library/tracks", ""); code != 401 {
		t.Fatalf("wrapped not logged in: %d", code)
	}
	f.err = BadRequestf("index 9 out of range")
	if code, body, _ := do(t, f, "POST", "/api/queue/remove", `{"index":9}`); code != 400 || body["error"] != "index 9 out of range" {
		t.Fatalf("bad request: %d %v", code, body)
	}
	f.err = Upstreamf("could not start track 5")
	if code, body, _ := do(t, f, "POST", "/api/queue/jump", `{"index":0}`); code != 502 || body["error"] != "could not start track 5" {
		t.Fatalf("upstream error: %d %v", code, body)
	}
}

// Finding 2: an unclassified engine error must not reach the client. A
// transport error from the Deezer client is a *url.Error whose text holds the
// request URL, api_token included.
func TestUnclassifiedErrorsAreGenericAndRedacted(t *testing.T) {
	const token = "s3cr3tApiToken0123"
	leaky := &url.Error{
		Op:  "Post",
		URL: "https://www.deezer.com/ajax/gw-light.php?method=deezer.pageArtist&input=3&api_version=1.0&api_token=" + token,
		Err: errors.New("dial tcp: lookup www.deezer.com: no such host"),
	}
	var (
		mu     sync.Mutex
		logged []string
	)
	logf := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		logged = append(logged, fmt.Sprintf(format, args...))
	}
	for _, err := range []error{leaky, fmt.Errorf("artist page: %w", leaky), errors.New(leaky.Error())} {
		logged = nil
		f := &fakeEngine{err: err}
		h := New(f, Options{Logf: logf})
		code, body, raw := doWith(t, h, "GET", "/api/artist/27", "", nil)
		if code != 500 || body["error"] != "internal error" {
			t.Fatalf("status %d body %s, want a generic 500", code, raw)
		}
		if strings.Contains(raw, token) || strings.Contains(raw, "deezer.com") {
			t.Fatalf("response leaks the upstream error: %s", raw)
		}
		if len(logged) != 1 || !strings.Contains(logged[0], "no such host") || !strings.Contains(logged[0], "/api/artist/27") {
			t.Fatalf("server log should carry the detail, got %q", logged)
		}
		if strings.Contains(logged[0], token) || strings.Contains(logged[0], "api_token") {
			t.Fatalf("server log leaks the api token: %q", logged[0])
		}
	}
	if got := Redact("x api_token=abc&y=1 arl=zzz"); strings.Contains(got, "abc") || strings.Contains(got, "zzz") {
		t.Fatalf("Redact left a credential: %q", got)
	}
}

// Finding 1: a full-origin allowlist entry matches that exact origin only and
// never widens the Host check.
func TestGuardFullOriginEntriesAreExact(t *testing.T) {
	f := &fakeEngine{}
	h := New(f, Options{AllowedOrigins: []string{"https://app.example:8443", "wails://wails", "bare.example"}})
	cases := []struct {
		name string
		hdr  map[string]string
		want int
	}{
		{"exact origin", map[string]string{"Origin": "https://app.example:8443"}, 200},
		{"exact origin, case and slash", map[string]string{"Origin": "HTTPS://App.Example:8443/"}, 200},
		{"exact custom scheme", map[string]string{"Origin": "wails://wails"}, 200},
		{"other scheme", map[string]string{"Origin": "http://app.example:8443"}, 403},
		{"no port", map[string]string{"Origin": "http://app.example"}, 403},
		{"https default port", map[string]string{"Origin": "https://app.example"}, 403},
		{"other port", map[string]string{"Origin": "https://app.example:9000"}, 403},
		{"custom-scheme host over http", map[string]string{"Origin": "http://wails:81"}, 403},
		{"origin host as Host", map[string]string{"Host": "app.example:8443"}, 403},
		{"custom-scheme host as Host", map[string]string{"Host": "wails"}, 403},
		{"the confirmed exploit", map[string]string{"Host": "wails", "Origin": "http://wails:81"}, 403},
		{"bare entry as Host", map[string]string{"Host": "bare.example:1234"}, 200},
		{"bare entry as origin, any port", map[string]string{"Origin": "http://bare.example:81"}, 200},
		{"origin with a path", map[string]string{"Origin": "https://app.example:8443/x"}, 403},
		{"origin with userinfo", map[string]string{"Origin": "https://u@app.example:8443"}, 403},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, body, _ := doWith(t, h, "POST", "/api/player/pause", "", tc.hdr)
			if code != tc.want {
				t.Fatalf("status = %d, want %d (body %v)", code, tc.want, body)
			}
		})
	}
	// Default ports are equivalent to none.
	g := NewGuard([]string{"https://app.example:443", "http://plain.example"})
	if !g.originAllowed("https://app.example") || !g.originAllowed("http://plain.example:80") {
		t.Fatal("default ports should normalize away")
	}
	if g.originAllowed("http://app.example") || g.hostAllowed("app.example") || g.hostAllowed("plain.example") {
		t.Fatal("full-origin entries widened to another scheme or to Host")
	}
}

// Finding 3: player commands surface the engine's not-logged-in error instead
// of answering 200.
func TestPlayerCommandsReportNotLoggedIn(t *testing.T) {
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/api/player/pause", ""},
		{"POST", "/api/player/resume", ""},
		{"POST", "/api/player/toggle", ""},
		{"POST", "/api/player/stop", ""},
		{"POST", "/api/player/next", ""},
		{"POST", "/api/player/prev", ""},
		{"POST", "/api/player/seek", `{"positionMs":1}`},
		{"POST", "/api/player/volume", `{"volume":0.5}`},
		{"POST", "/api/player/sleep", `{"minutes":5}`},
		{"DELETE", "/api/player/sleep", ""},
	} {
		f := &fakeEngine{err: ErrNotLoggedIn}
		if code, body, _ := do(t, f, tc.method, tc.path, tc.body); code != 401 || body["error"] != "not logged in" {
			t.Errorf("%s %s: %d %v, want 401 not logged in", tc.method, tc.path, code, body)
		}
	}
}

// Findings 4 and 8: queue replacement needs a real array and an in-range
// index; every id in a play / queue body is validated.
func TestQueueAndPlayBodyValidation(t *testing.T) {
	bad := []struct{ method, path, body string }{
		{"PUT", "/api/queue", `{"tracks":null}`},
		{"PUT", "/api/queue", `{"tracks":null,"index":0}`},
		{"PUT", "/api/queue", `{"tracks":{"id":"1"},"index":0}`},
		{"PUT", "/api/queue", `{"tracks":"1","index":0}`},
		{"PUT", "/api/queue", `{"tracks":[{"id":"1"},{"id":"2"}],"index":2}`},
		{"PUT", "/api/queue", `{"tracks":[{"id":"1"}],"index":99}`},
		{"PUT", "/api/queue", `{"tracks":[],"index":1}`},
		{"PUT", "/api/queue", `{"tracks":[{"id":"1"}],"index":-1}`},
		{"PUT", "/api/queue", `{"tracks":[{"id":"../1"}],"index":0}`},
		{"PUT", "/api/queue", `{"tracks":[{"name":"no id"}],"index":0}`},
		{"PUT", "/api/queue", `{"tracks":[{"id":7}],"index":0}`},
		{"POST", "/api/queue/add", `{"tracks":null}`},
		{"POST", "/api/queue/add", `{"tracks":[]}`},
		{"POST", "/api/queue/add", `{"tracks":[{"id":"1 2"}]}`},
		{"POST", "/api/queue/add", `{"tracks":{"id":"a/b"}}`},
		{"POST", "/api/queue/add", `{"tracks":"1"}`},
		{"POST", "/api/player/play", `{"trackId":"../1"}`},
		{"POST", "/api/player/play", `{"albumId":"1 OR 1"}`},
		{"POST", "/api/player/play", `{"playlistId":"1?x=1"}`},
		{"POST", "/api/player/play", `{"episodeId":"1/2"}`},
		{"POST", "/api/player/play", `{"mixTrackId":"1&a"}`},
		{"POST", "/api/player/play", `{"mixArtistId":"%2e"}`},
		{"POST", "/api/player/play", `{"tracks":[{"id":"1"},{"id":"<x>"}]}`},
		{"POST", "/api/player/play", `{"tracks":[{"id":"1"}],"index":1}`},
		{"POST", "/api/player/play", `{"tracks":{"id":"1"}}`},
		{"POST", "/api/player/play", `{"tracks":[]}`},
	}
	for _, tc := range bad {
		f := &fakeEngine{}
		if code, body, _ := do(t, f, tc.method, tc.path, tc.body); code != 400 || body["error"] == nil || f.lastCall() != "" {
			t.Errorf("%s %s %s: status %d call %q, want 400 and no engine call", tc.method, tc.path, tc.body, code, f.lastCall())
		}
	}
	good := []struct{ method, path, body string }{
		{"PUT", "/api/queue", `{"tracks":[],"index":0}`},
		{"PUT", "/api/queue", `{"tracks":[{"id":"1"},{"id":"-2"}],"index":1}`},
		{"POST", "/api/queue/add", `{"tracks":{"id":"1"}}`},
		{"POST", "/api/player/play", `{"tracks":[{"id":"1"},{"id":"2"}],"index":1}`},
		{"POST", "/api/player/play", `{"trackId":"-2001"}`},
	}
	for _, tc := range good {
		if code, body, _ := do(t, &fakeEngine{}, tc.method, tc.path, tc.body); code != 200 {
			t.Errorf("%s %s %s: status %d (%v), want 200", tc.method, tc.path, tc.body, code, body)
		}
	}
}

// Finding 7: the whole settings patch is validated before the engine sees it.
func TestSettingsValidation(t *testing.T) {
	abs := t.TempDir()
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	bad := []string{
		`{"quality":3}`, `{"quality":-1}`,
		`{"crossfadeMs":-1}`, `{"crossfadeMs":12001}`, `{"crossfadeMs":2147483647}`,
		`{"mediaCacheMb":-1}`, `{"mediaCacheMb":1048577}`,
		`{"downloadDir":"relative/dir"}`, `{"downloadDir":"..\\..\\x"}`, `{"downloadDir":"./x"}`,
		`{"downloadDir":` + q(abs+"\x00x") + `}`,
		`{"downloadDir":` + q(abs+strings.Repeat("a", 2000)) + `}`,
		// One bad field rejects the whole patch: the valid ones are not applied.
		`{"gapless":true,"quality":1,"downloadDir":` + q(abs) + `,"mediaCacheMb":-5}`,
	}
	for _, body := range bad {
		f := &fakeEngine{}
		if code, _, _ := do(t, f, "PATCH", "/api/settings", body); code != 400 || f.lastCall() != "" {
			t.Errorf("PATCH %s: status %d call %q, want 400 and no engine call", body, code, f.lastCall())
		}
	}
	f := &fakeEngine{}
	sep := string(filepath.Separator)
	messy := abs + sep + "a" + sep + ".." + sep + "music" + sep
	body := `{"crossfadeMs":12000,"mediaCacheMb":0,"downloadDir":` + q(messy) + `}`
	if code, resp, _ := do(t, f, "PATCH", "/api/settings", body); code != 200 {
		t.Fatalf("valid patch: %d %v", code, resp)
	}
	if want := filepath.Join(abs, "music"); f.gotDir != want {
		t.Fatalf("downloadDir reached the engine as %q, want the cleaned %q", f.gotDir, want)
	}
	if code, _, _ := do(t, &fakeEngine{}, "PATCH", "/api/settings", `{"downloadDir":""}`); code != 200 {
		t.Fatalf("empty downloadDir (reset to default) should be accepted, got %d", code)
	}
	if code, _, _ := do(t, &fakeEngine{err: ErrNotLoggedIn}, "PATCH", "/api/settings", `{"gapless":true}`); code != 401 {
		t.Fatalf("logged-out patch: %d, want 401", code)
	}
}

// noFlushWriter is a ResponseWriter that cannot flush, like a host that
// buffers whole responses.
type noFlushWriter struct {
	hdr  http.Header
	code int
	body strings.Builder
}

func (w *noFlushWriter) Header() http.Header         { return w.hdr }
func (w *noFlushWriter) WriteHeader(code int)        { w.code = code }
func (w *noFlushWriter) Write(b []byte) (int, error) { return w.body.Write(b) }

// Finding 6: without flush support /api/events fails fast with a JSON 501.
func TestEventsWithoutFlushSupport(t *testing.T) {
	h := New(&fakeEngine{}, Options{})
	req := httptest.NewRequest("GET", "http://127.0.0.1:7655/api/events", nil)
	w := &noFlushWriter{hdr: http.Header{}}
	done := make(chan struct{})
	go func() { h.ServeHTTP(w, req); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not return for a writer that cannot flush")
	}
	var body map[string]any
	if w.code != http.StatusNotImplemented || json.Unmarshal([]byte(w.body.String()), &body) != nil ||
		!strings.Contains(fmt.Sprint(body["error"]), "/api/state") {
		t.Fatalf("status %d body %q, want a JSON 501 pointing at /api/state", w.code, w.body.String())
	}
	if ct := w.hdr.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type = %q", ct)
	}
	h.subMu.Lock()
	n := len(h.subs)
	h.subMu.Unlock()
	if n != 0 {
		t.Fatalf("%d subscriber(s) leaked", n)
	}
}

// Finding 6: GET /api/state is the polling alternative, with an ETag.
func TestStatePolling(t *testing.T) {
	f := &fakeEngine{}
	h := New(f, Options{})
	get := func(etag string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "http://127.0.0.1:7655/api/state", nil)
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}
	rr := get("")
	var snap map[string]map[string]any
	if rr.Code != 200 || json.Unmarshal(rr.Body.Bytes(), &snap) != nil {
		t.Fatalf("state: %d %s", rr.Code, rr.Body.String())
	}
	if snap["auth"]["loggedIn"] != false || snap["state"]["state"] != "stopped" || snap["queue"]["tracks"] == nil {
		t.Fatalf("snapshot is missing auth/queue/state: %s", rr.Body.String())
	}
	etag := rr.Header().Get("ETag")
	if etag == "" {
		t.Fatal("no ETag")
	}
	if rr = get(etag); rr.Code != http.StatusNotModified || rr.Body.Len() != 0 {
		t.Fatalf("unchanged poll: %d %q, want an empty 304", rr.Code, rr.Body.String())
	}
	f.mu.Lock()
	f.state.State = "playing"
	f.mu.Unlock()
	if rr = get(etag); rr.Code != 200 || rr.Header().Get("ETag") == etag {
		t.Fatalf("changed poll: %d etag %q, want 200 with a new ETag", rr.Code, rr.Header().Get("ETag"))
	}
	if code, _, _ := doWith(t, h, "GET", "/api/state", "", map[string]string{"Origin": "https://evil.example"}); code != 403 {
		t.Fatalf("state must sit behind the guard, got %d", code)
	}
}

func TestReadRoutes(t *testing.T) {
	cases := []struct{ path, call string }{
		{"/api/home", "Home"},
		{"/api/flow", "Flow"},
		{"/api/charts", "Charts"},
		{"/api/search?q=daft+punk", "Search daft punk"},
		{"/api/search/podcasts?q=news", "SearchPodcasts news"},
		{"/api/album/302127", "AlbumTracks 302127"},
		{"/api/playlist/908622995", "PlaylistTracks 908622995"},
		{"/api/artist/27", "Artist 27"},
		{"/api/artist/27/top", "ArtistTop 27"},
		{"/api/mix/track/3135556", "TrackMix 3135556"},
		{"/api/mix/artist/27", "ArtistMix 27"},
		{"/api/podcast/123", "Podcast 123"},
		{"/api/podcast/123/episodes", "PodcastEpisodes 123"},
		{"/api/lyrics/-2001", "Lyrics -2001"},
		{"/api/library/tracks", "Favorites"},
		{"/api/library/track-ids", "FavoriteIDs"},
		{"/api/library/playlists", "Playlists"},
		{"/api/library/podcasts", "FollowedPodcasts"},
		{"/api/podcasts/popular", "PopularPodcasts"},
		{"/api/podcasts/latest", "LatestPodcastEpisodes"},
		{"/api/podcasts/progress", "PodcastProgress"},
		{"/api/podcasts/marks", "PodcastMarks"},
		{"/api/podcasts/next-up", "PodcastNextUp"},
		{"/api/history", "HistoryRecent 50"},
		{"/api/history?limit=5", "HistoryRecent 5"},
		{"/api/history/stats?days=30", "HistoryStats 30"},
		{"/api/audio/devices", "AudioDevices"},
		{"/api/eq", "EQ"},
		{"/api/update", "CheckUpdate"},
	}
	for _, tc := range cases {
		f := &fakeEngine{}
		code, body, _ := do(t, f, "GET", tc.path, "")
		if code != 200 {
			t.Errorf("GET %s: status %d (%v)", tc.path, code, body)
			continue
		}
		if got := f.lastCall(); got != tc.call {
			t.Errorf("GET %s: engine call %q, want %q", tc.path, got, tc.call)
		}
		if _, ok := body["tracks"]; !ok {
			t.Errorf("GET %s: engine value not passed through: %v", tc.path, body)
		}
	}
}

func TestReadRouteValidation(t *testing.T) {
	for _, path := range []string{
		"/api/search", "/api/search?q=%20", "/api/album/a%20b", "/api/lyrics/1;2",
		"/api/history?limit=abc", "/api/history?limit=-1", "/api/history/stats?days=x",
	} {
		f := &fakeEngine{}
		code, body, _ := do(t, f, "GET", path, "")
		if code != 400 || body["error"] == nil {
			t.Errorf("GET %s: status %d body %v, want 400 with error", path, code, body)
		}
		if got := f.lastCall(); got != "" {
			t.Errorf("GET %s: engine reached with %q", path, got)
		}
	}
}

func TestLibraryWrites(t *testing.T) {
	cases := []struct{ method, path, body, call string }{
		{"PUT", "/api/library/tracks/11", "", "SetFavorite 11 true"},
		{"DELETE", "/api/library/tracks/11", "", "SetFavorite 11 false"},
		{"PUT", "/api/library/podcasts/642032", "", "SetPodcastFollowed 642032 true"},
		{"DELETE", "/api/library/podcasts/642032", "", "SetPodcastFollowed 642032 false"},
		{"PUT", "/api/podcasts/episodes/600202232/played", "", "SetEpisodePlayed 600202232 true"},
		{"DELETE", "/api/podcasts/episodes/600202232/played", "", "SetEpisodePlayed 600202232 false"},
		{"POST", "/api/playlists", `{"title":" Road trip "}`, "CreatePlaylist Road trip"},
		{"PATCH", "/api/playlists/7", `{"title":"Renamed"}`, "RenamePlaylist 7 Renamed"},
		{"DELETE", "/api/playlists/7", "", "DeletePlaylist 7"},
		{"PUT", "/api/playlists/7/tracks/11", "", "SetPlaylistTrack 7 11 true"},
		{"DELETE", "/api/playlists/7/tracks/11", "", "SetPlaylistTrack 7 11 false"},
		{"POST", "/api/downloads/album/302127", "", "Download album 302127"},
		{"POST", "/api/downloads/offline/3135556", "", "Download offline 3135556"},
		{"PATCH", "/api/settings", `{"quality":2}`, "UpdateSettings true false"},
		{"PATCH", "/api/eq", `{"preset":"Rock"}`, "EQ"},
	}
	for _, tc := range cases {
		f := &fakeEngine{}
		code, body, _ := do(t, f, tc.method, tc.path, tc.body)
		if code != 200 {
			t.Errorf("%s %s: status %d (%v)", tc.method, tc.path, code, body)
			continue
		}
		if got := f.lastCall(); got != tc.call {
			t.Errorf("%s %s: engine call %q, want %q", tc.method, tc.path, got, tc.call)
		}
	}
	bad := []struct{ method, path, body string }{
		{"POST", "/api/playlists", `{"title":""}`},
		{"POST", "/api/downloads/video/1", ""},
		{"PATCH", "/api/settings", `{"quality":7}`},
		{"PATCH", "/api/settings", `{"crossfadeMs":-1}`},
	}
	for _, tc := range bad {
		if code, _, _ := do(t, &fakeEngine{}, tc.method, tc.path, tc.body); code != 400 {
			t.Errorf("%s %s %s: status %d, want 400", tc.method, tc.path, tc.body, code)
		}
	}
}

func TestSettingsAndVersionShape(t *testing.T) {
	_, body, _ := do(t, &fakeEngine{}, "GET", "/api/settings", "")
	for _, key := range []string{"quality", "replayGain", "gapless", "crossfadeMs", "adsDisabled", "mediaCacheMb", "downloadDir", "audioDevice", "lyricsFallback", "automix", "automixAvailable"} {
		if _, ok := body[key]; !ok {
			t.Errorf("settings: missing key %q in %v", key, body)
		}
	}
	if _, body, _ = do(t, &fakeEngine{}, "GET", "/api/version", ""); body["version"] != "9.9.9" {
		t.Fatalf("version: %v", body)
	}
}

func TestPlayerStateShape(t *testing.T) {
	code, body, _ := do(t, &fakeEngine{}, "GET", "/api/player", "")
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	for _, key := range []string{
		"state", "positionMs", "durationMs", "volume", "format", "formatLabel", "isPreview", "repeat",
		"shuffle", "track", "kind", "queueIndex", "queueLength", "queueVersion", "sleep", "error",
	} {
		if _, ok := body[key]; !ok {
			t.Errorf("missing key %q in %v", key, body)
		}
	}
	sleep, _ := body["sleep"].(map[string]any)
	for _, key := range []string{"active", "endOfTrack", "remainingMs"} {
		if _, ok := sleep[key]; !ok {
			t.Errorf("sleep: missing key %q in %v", key, sleep)
		}
	}
}

func TestPlay(t *testing.T) {
	f := &fakeEngine{}
	code, body, _ := do(t, f, "POST", "/api/player/play", `{"albumId":"302127","index":3}`)
	if code != 200 || body["state"] != "playing" {
		t.Fatalf("play: status %d body %v", code, body)
	}
	if f.gotPlay.AlbumID != "302127" || f.gotPlay.Index != 3 {
		t.Fatalf("engine got %+v", f.gotPlay)
	}
	if code, _, _ = do(t, f, "POST", "/api/player/play", `{"tracks":[{"id":"1"},{"id":"2"}],"index":1}`); code != 200 {
		t.Fatalf("play tracks: status %d", code)
	}
	if string(f.gotPlay.Tracks) != `[{"id":"1"},{"id":"2"}]` {
		t.Fatalf("tracks not passed through: %s", f.gotPlay.Tracks)
	}
	for _, body := range []string{`{}`, `{"trackId":"1","albumId":"2"}`, `{"trackId":"1","index":-1}`, `{"flow":true,"tracks":[]}`, `nope`} {
		if code, _, _ := do(t, &fakeEngine{}, "POST", "/api/player/play", body); code != 400 {
			t.Errorf("play %s: status %d, want 400", body, code)
		}
	}
}

func TestPlayerCommands(t *testing.T) {
	cases := []struct{ method, path, body, call string }{
		{"POST", "/api/player/pause", "", "Pause"},
		{"POST", "/api/player/resume", "", "Resume"},
		{"POST", "/api/player/toggle", "", "TogglePause"},
		{"POST", "/api/player/stop", "", "Stop"},
		{"POST", "/api/player/next", "", "Next"},
		{"POST", "/api/player/prev", "", "Prev"},
		{"POST", "/api/player/seek", `{"positionMs":42000}`, "SeekTo 42000"},
		{"POST", "/api/player/volume", `{"volume":0.5}`, "SetVolume 0.5"},
		{"POST", "/api/player/volume", `{"volume":0}`, "SetVolume 0"},
		{"POST", "/api/player/shuffle", `{"on":true}`, "SetShuffle true"},
		{"POST", "/api/player/repeat", `{"mode":"one"}`, "SetRepeat one"},
		{"POST", "/api/player/sleep", `{"minutes":30}`, "SetSleepTimer 30 false"},
		{"POST", "/api/player/sleep", `{"endOfTrack":true}`, "SetSleepTimer 0 true"},
		{"DELETE", "/api/player/sleep", "", "CancelSleepTimer"},
	}
	for _, tc := range cases {
		f := &fakeEngine{}
		code, body, _ := do(t, f, tc.method, tc.path, tc.body)
		if code != 200 || body["state"] == nil {
			t.Errorf("%s %s: status %d body %v, want the player state", tc.method, tc.path, code, body)
			continue
		}
		if got := f.lastCall(); got != tc.call {
			t.Errorf("%s %s: engine call %q, want %q", tc.method, tc.path, got, tc.call)
		}
	}
	bad := []struct{ path, body string }{
		{"/api/player/seek", `{}`},
		{"/api/player/seek", `{"positionMs":-5}`},
		{"/api/player/volume", `{"volume":1.5}`},
		{"/api/player/volume", `{}`},
		{"/api/player/shuffle", `{}`},
		{"/api/player/repeat", `{"mode":"sometimes"}`},
		{"/api/player/sleep", `{"minutes":0}`},
	}
	for _, tc := range bad {
		f := &fakeEngine{}
		if code, _, _ := do(t, f, "POST", tc.path, tc.body); code != 400 || f.lastCall() != "" {
			t.Errorf("POST %s %s: status %d call %q, want 400 and no engine call", tc.path, tc.body, code, f.lastCall())
		}
	}
}

func TestQueueRoutes(t *testing.T) {
	cases := []struct{ method, path, body, call string }{
		{"PUT", "/api/queue", `{"tracks":[{"id":"1"}],"index":0}`, `QueueSet [{"id":"1"}] 0`},
		{"DELETE", "/api/queue", "", "QueueClear"},
		{"POST", "/api/queue/add", `{"trackId":"5","next":true}`, "QueueAdd 5  true"},
		{"POST", "/api/queue/add", `{"tracks":[{"id":"5"}]}`, `QueueAdd [{"id":"5"}] false`},
		{"POST", "/api/queue/remove", `{"index":2}`, "QueueRemove 2"},
		{"POST", "/api/queue/move", `{"from":0,"to":3}`, "QueueMove 0 3"},
		{"POST", "/api/queue/jump", `{"index":0}`, "QueueJump 0"},
	}
	for _, tc := range cases {
		f := &fakeEngine{}
		code, body, _ := do(t, f, tc.method, tc.path, tc.body)
		if code != 200 {
			t.Errorf("%s %s: status %d (%v)", tc.method, tc.path, code, body)
			continue
		}
		for _, key := range []string{"version", "index", "tracks"} {
			if _, ok := body[key]; !ok {
				t.Errorf("%s %s: queue body missing %q: %v", tc.method, tc.path, key, body)
			}
		}
		if got := f.lastCall(); got != tc.call {
			t.Errorf("%s %s: engine call %q, want %q", tc.method, tc.path, got, tc.call)
		}
	}
	// More: the engine's outcome and the fresh queue, also when nothing was added.
	for _, more := range []QueueMoreResult{
		{Added: 12, RetryAfterMS: 2000},
		{Reason: MoreNotEndless},
		{Reason: MoreWait, RetryAfterMS: 1500},
	} {
		f := &fakeEngine{more: more}
		code, body, _ := do(t, f, "POST", "/api/queue/more", "")
		q, _ := body["queue"].(map[string]any)
		if code != 200 || body["added"] != float64(more.Added) || body["reason"] != more.Reason ||
			body["retryAfterMs"] != float64(more.RetryAfterMS) || q["tracks"] == nil || f.lastCall() != "QueueMore" {
			t.Errorf("POST /api/queue/more %+v: status %d body %v call %q", more, code, body, f.lastCall())
		}
	}
	f := &fakeEngine{err: ErrNotLoggedIn}
	if code, _, _ := do(t, f, "POST", "/api/queue/more", ""); code != 401 {
		t.Errorf("POST /api/queue/more logged out: status %d, want 401", code)
	}
	bad := []struct{ method, path, body string }{
		{"PUT", "/api/queue", `{"index":0}`},
		{"POST", "/api/queue/add", `{}`},
		{"POST", "/api/queue/add", `{"trackId":"1","tracks":[{"id":"2"}]}`},
		{"POST", "/api/queue/add", `{"trackId":"1","next":true,"request":true}`},
		{"POST", "/api/queue/add", `{"trackId":"../1"}`},
		{"POST", "/api/queue/remove", `{}`},
		{"POST", "/api/queue/remove", `{"index":-1}`},
		{"POST", "/api/queue/move", `{"from":1}`},
	}
	for _, tc := range bad {
		f := &fakeEngine{}
		if code, _, _ := do(t, f, tc.method, tc.path, tc.body); code != 400 || f.lastCall() != "" {
			t.Errorf("%s %s %s: status %d call %q, want 400 and no engine call", tc.method, tc.path, tc.body, code, f.lastCall())
		}
	}
}

func TestUnknownRoutesAreJSON404(t *testing.T) {
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/nope"}, {"GET", "/"}, {"POST", "/api/home"}, {"GET", "/api/player/pause"},
	} {
		code, body, _ := do(t, &fakeEngine{}, tc.method, tc.path, "")
		if code != 404 || body["error"] == nil {
			t.Errorf("%s %s: status %d body %v, want JSON 404", tc.method, tc.path, code, body)
		}
	}
}

// sseEvent reads the next named event from an SSE stream.
func sseEvent(t *testing.T, events <-chan [2]string) (string, map[string]any) {
	t.Helper()
	select {
	case ev, ok := <-events:
		if !ok {
			t.Fatal("event stream closed")
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(ev[1]), &m); err != nil {
			t.Fatalf("event %s: bad JSON %q: %v", ev[0], ev[1], err)
		}
		return ev[0], m
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for an SSE event")
	}
	return "", nil
}

func TestEventsStream(t *testing.T) {
	f := &fakeEngine{}
	h := New(f, Options{})
	srv := httptest.NewServer(h)
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type = %q", ct)
	}
	events := make(chan [2]string, 16)
	go func() {
		defer close(events)
		sc := bufio.NewScanner(resp.Body)
		name := ""
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				events <- [2]string{name, strings.TrimPrefix(line, "data: ")}
			}
		}
	}()

	// On connect: one of each, in a fixed order.
	if name, body := sseEvent(t, events); name != "auth" || body["loggedIn"] != false {
		t.Fatalf("first event = %s %v, want auth", name, body)
	}
	if name, body := sseEvent(t, events); name != "queue" || body["tracks"] == nil {
		t.Fatalf("second event = %s %v, want queue", name, body)
	}
	if name, body := sseEvent(t, events); name != "state" || body["state"] != "stopped" {
		t.Fatalf("third event = %s %v, want state", name, body)
	}

	// A player change + Notify pushes only the state event.
	f.mu.Lock()
	f.state.State = "playing"
	f.mu.Unlock()
	h.Notify()
	if name, body := sseEvent(t, events); name != "state" || body["state"] != "playing" {
		t.Fatalf("after play: %s %v, want state=playing", name, body)
	}

	// A queue content change pushes queue, then the state carrying the version.
	f.mu.Lock()
	f.state.QueueVersion = 7
	f.mu.Unlock()
	h.Notify()
	if name, body := sseEvent(t, events); name != "queue" || body["version"] != float64(7) {
		t.Fatalf("after queue edit: %s %v, want queue version 7", name, body)
	}
	if name, body := sseEvent(t, events); name != "state" || body["queueVersion"] != float64(7) {
		t.Fatalf("after queue edit: %s %v, want state", name, body)
	}

	// A login pushes auth.
	f.mu.Lock()
	f.auth = AuthStatus{LoggedIn: true}
	f.mu.Unlock()
	h.Notify()
	if name, body := sseEvent(t, events); name != "auth" || body["loggedIn"] != true {
		t.Fatalf("after login: %s %v, want auth", name, body)
	}
}

func TestEventsGuarded(t *testing.T) {
	h := New(&fakeEngine{}, Options{})
	code, _, _ := doWith(t, h, "GET", "/api/events", "", map[string]string{"Origin": "https://evil.example"})
	if code != 403 {
		t.Fatalf("status = %d, want 403", code)
	}
}

// Security review of internal/webhost, finding 1: event streams are capped.
// One over the cap is refused; the streams already open are not touched, and a
// closed one frees its slot.
func TestEventStreamsAreCapped(t *testing.T) {
	h := New(&fakeEngine{}, Options{MaxEventStreams: 2})
	srv := httptest.NewServer(h)
	defer srv.Close()

	open := func() *http.Response {
		resp, err := http.Get(srv.URL + "/api/events")
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	first, second := open(), open()
	defer second.Body.Close()
	if first.StatusCode != 200 || second.StatusCode != 200 {
		t.Fatalf("streams under the cap: %d %d", first.StatusCode, second.StatusCode)
	}
	third := open()
	third.Body.Close()
	if third.StatusCode != http.StatusServiceUnavailable || third.Header.Get("Retry-After") == "" {
		t.Fatalf("stream over the cap: %d (Retry-After %q)", third.StatusCode, third.Header.Get("Retry-After"))
	}
	// The first two still deliver.
	buf := make([]byte, 16)
	if n, err := second.Body.Read(buf); n == 0 || err != nil {
		t.Fatalf("an open stream was disturbed: %v", err)
	}
	first.Body.Close()
	deadline := time.Now().Add(3 * time.Second)
	for {
		again := open()
		again.Body.Close()
		if again.StatusCode == 200 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a closed stream did not free its slot")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// ---- blocklist ----

func (f *fakeEngine) blocklist(name string, args ...any) (Blocklist, error) {
	if err := f.act(name, args...); err != nil {
		return Blocklist{}, err
	}
	return Blocklist{Version: 7, Entries: []BlockEntry{{Kind: "genre", ID: "116", Name: "Rap/Hip Hop", Enabled: true}}}, nil
}
func (f *fakeEngine) Blocklist() (Blocklist, error) { return f.blocklist("Blocklist") }
func (f *fakeEngine) BlocklistAdd(r BlockAddRequest) (Blocklist, error) {
	if r.Subtitle != "" || r.Image != "" {
		return f.blocklist("BlocklistAdd", r.Kind, r.ID, r.Name, "|", r.Subtitle, "|", r.Image)
	}
	return f.blocklist("BlocklistAdd", r.Kind, r.ID, r.Name)
}
func (f *fakeEngine) BlocklistRemove(kind, id string) (Blocklist, error) {
	return f.blocklist("BlocklistRemove", kind, id)
}
func (f *fakeEngine) BlocklistSetEnabled(kind, id string, on bool) (Blocklist, error) {
	return f.blocklist("BlocklistSetEnabled", kind, id, on)
}
func (f *fakeEngine) BlocklistSetAllEnabled(kind string, on bool) (Blocklist, error) {
	return f.blocklist("BlocklistSetAllEnabled", kind, on)
}
func (f *fakeEngine) BlocklistOptions(id string) (BlockOptions, error) {
	if err := f.act("BlocklistOptions", id); err != nil {
		return BlockOptions{}, err
	}
	return BlockOptions{Track: BlockChoice{ID: id, Name: "T"}, Artists: []BlockChoice{}, Genres: []BlockChoice{}}, nil
}
func (f *fakeEngine) BlocklistCheck(ids []string) ([]string, error) {
	return nil, f.act("BlocklistCheck", strings.Join(ids, ","))
}
func (f *fakeEngine) BlocklistGenres() ([]BlockGenre, error) {
	if err := f.act("BlocklistGenres"); err != nil {
		return nil, err
	}
	return []BlockGenre{{ID: "116", Name: "Rap/Hip Hop", Image: "https://cdn-images.dzcdn.net/images/misc/x/250x250.jpg"}}, nil
}

func TestBlocklistRoutes(t *testing.T) {
	for _, tc := range []struct{ method, path, body, call string }{
		{"GET", "/api/blocklist", "", "Blocklist"},
		{"POST", "/api/blocklist", `{"kind":"artist","id":"27","name":" Daft Punk "}`, "BlocklistAdd artist 27 Daft Punk"},
		{"POST", "/api/blocklist", `{"kind":"track","id":"-12"}`, "BlocklistAdd track -12"},
		{"POST", "/api/blocklist", `{"kind":"track","id":"9","name":"One","subtitle":" Metallica ","image":" https://cdn-images.dzcdn.net/a.jpg "}`,
			"BlocklistAdd track 9 One | Metallica | https://cdn-images.dzcdn.net/a.jpg"},
		{"DELETE", "/api/blocklist/genre/116", "", "BlocklistRemove genre 116"},
		{"PATCH", "/api/blocklist/genre/116", `{"enabled":false}`, "BlocklistSetEnabled genre 116 false"},
		{"PATCH", "/api/blocklist", `{"kind":"genre","enabled":true}`, "BlocklistSetAllEnabled genre true"},
		{"PATCH", "/api/blocklist", `{"enabled":false}`, "BlocklistSetAllEnabled false"},
	} {
		f := &fakeEngine{}
		code, body, raw := do(t, f, tc.method, tc.path, tc.body)
		entries, _ := body["entries"].([]any)
		if code != 200 || len(entries) != 1 || body["version"] != float64(7) {
			t.Errorf("%s %s: status %d body %s", tc.method, tc.path, code, raw)
			continue
		}
		if _, ok := body["skipped"]; !ok {
			t.Errorf("%s %s: body has no skipped field: %s", tc.method, tc.path, raw)
		}
		if got := f.lastCall(); got != strings.TrimSpace(tc.call) {
			t.Errorf("%s %s: engine call %q, want %q", tc.method, tc.path, got, tc.call)
		}
	}

	f := &fakeEngine{}
	code, body, raw := do(t, f, "GET", "/api/blocklist/options/3135556", "")
	if tr, _ := body["track"].(map[string]any); code != 200 || tr["id"] != "3135556" || body["genresKnown"] != false ||
		f.lastCall() != "BlocklistOptions 3135556" {
		t.Errorf("options: status %d body %s call %q", code, raw, f.lastCall())
	}
	code, body, raw = do(t, f, "GET", "/api/blocklist/genres", "")
	if gs, _ := body["genres"].([]any); code != 200 || len(gs) != 1 || f.lastCall() != "BlocklistGenres" {
		t.Errorf("genres: status %d body %s call %q", code, raw, f.lastCall())
	} else if g, _ := gs[0].(map[string]any); g["id"] != "116" || g["name"] != "Rap/Hip Hop" || g["image"] == "" {
		t.Errorf("genres: row %v", g)
	}
	code, body, raw = do(t, f, "POST", "/api/blocklist/check", `{"trackIds":["1","2"]}`)
	if blocked, ok := body["blocked"].([]any); code != 200 || !ok || len(blocked) != 0 || f.lastCall() != "BlocklistCheck 1,2" {
		t.Errorf("check: status %d body %s call %q (blocked must be an array, never null)", code, raw, f.lastCall())
	}

	longName := strings.Repeat("x", MaxBlockNameLen+1)
	tooMany := `{"trackIds":[` + strings.TrimSuffix(strings.Repeat(`"1",`, MaxBlockCheckIDs+1), ",") + `]}`
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/api/blocklist", ``},
		{"POST", "/api/blocklist", `{"kind":"album","id":"1"}`},
		{"POST", "/api/blocklist", `{"kind":"genre"}`},
		{"POST", "/api/blocklist", `{"kind":"genre","id":"1 2"}`},
		{"POST", "/api/blocklist", `{"kind":"genre","id":"1","name":"` + longName + `"}`},
		{"POST", "/api/blocklist", `{"kind":"genre","id":"1","subtitle":"` + longName + `"}`},
		{"POST", "/api/blocklist", `{"kind":"genre","id":"1","image":"https://cdn-images.dzcdn.net/` + strings.Repeat("x", MaxBlockImageLen) + `"}`},
		{"DELETE", "/api/blocklist/album/1", ""},
		{"DELETE", "/api/blocklist/genre/a%20b", ""},
		{"PATCH", "/api/blocklist/genre/1", `{}`},
		{"PATCH", "/api/blocklist/album/1", `{"enabled":true}`},
		{"PATCH", "/api/blocklist", `{"kind":"genre"}`},
		{"PATCH", "/api/blocklist", `{"kind":"album","enabled":true}`},
		{"GET", "/api/blocklist/options/a%20b", ""},
		{"POST", "/api/blocklist/check", `{"trackIds":["ok","no way"]}`},
		{"POST", "/api/blocklist/check", tooMany},
	} {
		f := &fakeEngine{}
		if code, _, raw := do(t, f, tc.method, tc.path, tc.body); code != 400 || f.lastCall() != "" {
			t.Errorf("%s %s %.40s: status %d (%s), engine call %q; want 400 and no call", tc.method, tc.path, tc.body, code, raw, f.lastCall())
		}
	}

	// Logged out: 401 on every route.
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/api/blocklist", ""},
		{"POST", "/api/blocklist", `{"kind":"genre","id":"1"}`},
		{"DELETE", "/api/blocklist/genre/1", ""},
		{"PATCH", "/api/blocklist/genre/1", `{"enabled":true}`},
		{"PATCH", "/api/blocklist", `{"enabled":true}`},
		{"GET", "/api/blocklist/options/1", ""},
		{"POST", "/api/blocklist/check", `{"trackIds":["1"]}`},
	} {
		f := &fakeEngine{err: ErrNotLoggedIn}
		if code, _, _ := do(t, f, tc.method, tc.path, tc.body); code != 401 {
			t.Errorf("%s %s logged out: status %d, want 401", tc.method, tc.path, code)
		}
	}
}

// ---- versions ----

func (f *fakeEngine) versions(name string, args ...any) (Versions, error) {
	if err := f.act(name, args...); err != nil {
		return Versions{}, err
	}
	return Versions{Version: 3, Entries: []VersionEntry{{ID: "ab12", SongKey: "hurt", Title: "Hurt", Mode: "prefer", PreferID: "4", Composers: []string{}, Enabled: true}}}, nil
}
func (f *fakeEngine) Versions() (Versions, error) { return f.versions("Versions") }
func (f *fakeEngine) VersionsAdd(r VersionAddRequest) (Versions, error) {
	return f.versions("VersionsAdd", r.TrackID, r.Mode, r.PreferID)
}
func (f *fakeEngine) VersionsRemove(id string) (Versions, error) {
	return f.versions("VersionsRemove", id)
}
func (f *fakeEngine) VersionsSetEnabled(id string, on bool) (Versions, error) {
	return f.versions("VersionsSetEnabled", id, on)
}
func (f *fakeEngine) TrackVersions(id string, candidates bool) (TrackVersions, error) {
	if err := f.act("TrackVersions", id, candidates); err != nil {
		return TrackVersions{}, err
	}
	return TrackVersions{Track: VersionTrack{ID: id, Title: "Hurt"}, SongKey: "hurt"}, nil
}

func TestVersionsRoutes(t *testing.T) {
	for _, tc := range []struct{ method, path, body, call string }{
		{"GET", "/api/versions", "", "Versions"},
		{"POST", "/api/versions", `{"trackId":"5","mode":"prefer","preferId":"4"}`, "VersionsAdd 5 prefer 4"},
		{"POST", "/api/versions", `{"trackId":"5","mode":"noCovers"}`, "VersionsAdd 5 noCovers"},
		{"PATCH", "/api/versions/ab12", `{"enabled":false}`, "VersionsSetEnabled ab12 false"},
		{"DELETE", "/api/versions/ab12", "", "VersionsRemove ab12"},
	} {
		f := &fakeEngine{}
		code, body, raw := do(t, f, tc.method, tc.path, tc.body)
		if entries, _ := body["entries"].([]any); code != 200 || len(entries) != 1 || body["version"] != float64(3) {
			t.Errorf("%s %s: status %d body %s", tc.method, tc.path, code, raw)
			continue
		}
		if got := f.lastCall(); got != strings.TrimSpace(tc.call) {
			t.Errorf("%s %s: engine call %q, want %q", tc.method, tc.path, got, tc.call)
		}
	}
	f := &fakeEngine{}
	if code, body, raw := do(t, f, "GET", "/api/tracks/3135556/versions", ""); code != 200 || body["songKey"] != "hurt" || f.lastCall() != "TrackVersions 3135556 true" {
		t.Errorf("track versions: status %d body %s call %q", code, raw, f.lastCall())
	}
	if code, _, _ := do(t, f, "GET", "/api/tracks/3135556/versions?candidates=0", ""); code != 200 || f.lastCall() != "TrackVersions 3135556 false" {
		t.Errorf("track versions, light: status %d call %q", code, f.lastCall())
	}

	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/api/versions", ``},
		{"POST", "/api/versions", `{"trackId":"5","mode":"always"}`},
		{"POST", "/api/versions", `{"mode":"prefer"}`},
		{"POST", "/api/versions", `{"trackId":"a b","mode":"prefer"}`},
		{"POST", "/api/versions", `{"trackId":"5","mode":"prefer","preferId":"x/y"}`},
		{"POST", "/api/versions", `{"trackId":"5","mode":"noCovers","preferId":"4"}`},
		{"PATCH", "/api/versions/ab12", `{}`},
		{"PATCH", "/api/versions/a%20b", `{"enabled":true}`},
		{"DELETE", "/api/versions/a%20b", ""},
		{"GET", "/api/tracks/a%20b/versions", ""},
		{"GET", "/api/tracks/1/versions?candidates=maybe", ""},
	} {
		f := &fakeEngine{}
		if code, _, raw := do(t, f, tc.method, tc.path, tc.body); code != 400 || f.lastCall() != "" {
			t.Errorf("%s %s %.40s: status %d (%s), engine call %q; want 400 and no call", tc.method, tc.path, tc.body, code, raw, f.lastCall())
		}
	}
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/api/versions", ""},
		{"POST", "/api/versions", `{"trackId":"5","mode":"noCovers"}`},
		{"DELETE", "/api/versions/ab12", ""},
		{"GET", "/api/tracks/1/versions", ""},
	} {
		f := &fakeEngine{err: ErrNotLoggedIn}
		if code, _, _ := do(t, f, tc.method, tc.path, tc.body); code != 401 {
			t.Errorf("%s %s logged out: status %d, want 401", tc.method, tc.path, code)
		}
	}
}

// Options.BodyFor has the last word on a body, and a rewrite that fails is a
// 500 the client can read, never the body it was meant to change.
func TestBodyForRewritesOrRefuses(t *testing.T) {
	fail := false
	h := New(&fakeEngine{}, Options{BodyFor: func(r *http.Request) func([]byte) ([]byte, error) {
		if r.Header.Get("X-Guest") == "" {
			return nil
		}
		return func(b []byte) ([]byte, error) {
			if fail {
				return nil, errors.New("no")
			}
			return []byte(`{"rewritten":` + strconv.Itoa(len(b)) + `}`), nil
		}
	}})
	guest := map[string]string{"X-Guest": "1"}
	for _, path := range []string{"/api/queue", "/api/player", "/api/state"} {
		if code, m, raw := doWith(t, h, "GET", path, "", nil); code != 200 || m["rewritten"] != nil {
			t.Errorf("GET %s as it is: %d %s", path, code, raw)
		}
		fail = false
		if code, m, raw := doWith(t, h, "GET", path, "", guest); code != 200 || m["rewritten"] == nil {
			t.Errorf("GET %s rewritten: %d %s", path, code, raw)
		}
		fail = true
		if code, m, raw := doWith(t, h, "GET", path, "", guest); code != 500 || m["error"] != "could not encode response" {
			t.Errorf("GET %s with a failing rewrite: %d %s", path, code, raw)
		}
	}
}

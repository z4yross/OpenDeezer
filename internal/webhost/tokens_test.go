package webhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/websession"
)

// OpenStream makes every fakeEngine an Engine; tests of the audio endpoint
// use streamEngine.
func (f *fakeEngine) OpenStream(context.Context, string, int) (*AudioStream, error) {
	return nil, errors.New("no audio in this fake")
}

func (f *fakeEngine) StreamCached(string, int) (string, bool) { return "", false }

// streamEngine is a fakeEngine that serves one in-memory file as every track.
type streamEngine struct {
	*fakeEngine
	data      []byte
	noSize    bool
	loggedOut bool
	gate      chan struct{} // when set, Copy stops after its first write until it is closed
	busy      bool          // OpenStream answers ErrStreamBusy
	lists     map[string]any

	smu       sync.Mutex
	qualities []int
	nowTrack  any
	resolved  map[string]string // "track/quality" -> format, what StreamCached knows

	active    atomic.Int32 // Copy calls running
	cancelled atomic.Int32 // Copy calls that ended on a cancelled context
}

func (e *streamEngine) PlayerState() webapi.PlayerState {
	st := e.fakeEngine.PlayerState()
	e.smu.Lock()
	defer e.smu.Unlock()
	if e.nowTrack != nil {
		st.State, st.PositionMS, st.DurationMS, st.Track = "playing", 1500, 181500, e.nowTrack
	}
	return st
}

func (e *streamEngine) AuthStatus() webapi.AuthStatus {
	return webapi.AuthStatus{LoggedIn: !e.loggedOut}
}

func (e *streamEngine) StreamCached(id string, quality int) (string, bool) {
	e.smu.Lock()
	defer e.smu.Unlock()
	format, ok := e.resolved[fmt.Sprintf("%s/%d", id, quality)]
	return format, ok
}

// list serves the album and playlist pages from e.lists.
func (e *streamEngine) list(kind, id string) (any, error) {
	if e.loggedOut {
		return nil, webapi.ErrNotLoggedIn
	}
	e.smu.Lock()
	defer e.smu.Unlock()
	e.qualities = append(e.qualities, -100) // a call to the engine, for the tests that count them
	if v, ok := e.lists[kind+"/"+id]; ok {
		return v, nil
	}
	return map[string]any{"tracks": []any{}}, nil
}

func (e *streamEngine) AlbumTracks(id string) (any, error)    { return e.list("album", id) }
func (e *streamEngine) PlaylistTracks(id string) (any, error) { return e.list("playlist", id) }
func (e *streamEngine) Playlists() (any, error) {
	e.smu.Lock()
	defer e.smu.Unlock()
	return e.lists["library"], nil
}

func (e *streamEngine) OpenStream(_ context.Context, id string, quality int) (*AudioStream, error) {
	e.smu.Lock()
	e.qualities = append(e.qualities, quality)
	e.smu.Unlock()
	switch {
	case e.loggedOut:
		return nil, webapi.ErrNotLoggedIn
	case e.busy:
		return nil, ErrStreamBusy
	case id == "404":
		return nil, errors.New("get_url failed: https://media.example/x?api_token=SECRET")
	}
	st := &AudioStream{Format: "MP3_320", ContentType: "audio/mpeg", Size: int64(len(e.data))}
	if quality == 2 {
		st.Format, st.ContentType = "FLAC", "audio/flac"
	}
	if e.noSize {
		st.Size = 0
	}
	e.smu.Lock()
	if e.resolved == nil {
		e.resolved = map[string]string{}
	}
	e.resolved[fmt.Sprintf("%s/%d", id, quality)] = st.Format
	e.smu.Unlock()
	st.Copy = func(ctx context.Context, w io.Writer, offset int64) error {
		e.active.Add(1)
		defer e.active.Add(-1)
		first := true
		for off := int(offset); off < len(e.data); {
			if err := ctx.Err(); err != nil {
				e.cancelled.Add(1)
				return err
			}
			n := min(1000, len(e.data)-off)
			if _, err := w.Write(e.data[off : off+n]); err != nil {
				// Like the real source, a failing writer alone does not end
				// the transfer: the handler has to cancel.
				<-ctx.Done()
				e.cancelled.Add(1)
				return ctx.Err()
			}
			off += n
			if first && e.gate != nil {
				select {
				case <-e.gate:
				case <-ctx.Done():
					e.cancelled.Add(1)
					return ctx.Err()
				}
			}
			first = false
		}
		return nil
	}
	return st, nil
}

func (e *streamEngine) asked() []int {
	e.smu.Lock()
	defer e.smu.Unlock()
	return append([]int{}, e.qualities...)
}

func audioBytes(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte((i*7 + i/256) % 251)
	}
	return b
}

func newStreamServer(t *testing.T, mut func(*Config, *streamEngine)) (*Server, *streamEngine) {
	t.Helper()
	var eng *streamEngine
	s, _ := newTestServer(t, func(c *Config) {
		eng = &streamEngine{fakeEngine: c.Engine.(*fakeEngine), data: audioBytes(10_000)}
		c.Engine = eng
		if mut != nil {
			mut(c, eng)
		}
	})
	return s, eng
}

// mintToken creates a token as the desktop UI and returns its id and secret.
func mintToken(t *testing.T, s *Server, label string, scopes ...string) (id, secret string) {
	t.Helper()
	if len(scopes) == 0 {
		scopes = []string{ScopeControl}
	}
	body, _ := json.Marshal(map[string]any{"label": label, "scopes": scopes})
	r := exec(t, s, local("POST", "/api/remote/tokens", string(body)))
	want(t, r, 200, "mint a token")
	if !strings.HasPrefix(r.str("token"), TokenPrefix) || r.str("id") == "" {
		t.Fatalf("mint answer: %s", r.raw)
	}
	return r.str("id"), r.str("token")
}

func TestTokenLifecycle(t *testing.T) {
	s, _ := newStreamServer(t, nil)

	r := exec(t, s, local("GET", "/api/remote/tokens", ""))
	want(t, r, 200, "list tokens")
	if len(r.body["tokens"].([]any)) != 0 {
		t.Fatalf("tokens before any was minted: %s", r.raw)
	}

	// Scopes are validated and have to be named: nothing is granted by
	// default, and a mistyped field is not read as "no scopes given".
	for what, body := range map[string]string{
		"unknown scope":                `{"label":"x","scopes":["admin"]}`,
		"a known and an unknown one":   `{"label":"x","scopes":["library","admin"]}`,
		"scopes that are not a list":   `{"scopes":"control"}`,
		"no scopes":                    `{"label":"x"}`,
		"an empty list":                `{"label":"x","scopes":[]}`,
		"null scopes":                  `{"label":"x","scopes":null}`,
		"a mistyped field":             `{"label":"x","scope":["library"]}`,
		"an unknown field with scopes": `{"label":"x","scopes":["library"],"admin":true}`,
		"an empty object":              `{}`,
		"no body":                      ``,
		"not JSON":                     `scopes=library`,
		"two documents":                `{"scopes":["library"]}{"scopes":["control"]}`,
	} {
		want(t, exec(t, s, local("POST", "/api/remote/tokens", body)), 400, what)
	}
	if n := len(exec(t, s, local("GET", "/api/remote/tokens", "")).body["tokens"].([]any)); n != 0 {
		t.Fatalf("%d tokens after the refused bodies", n)
	}
	r = exec(t, s, local("POST", "/api/remote/tokens", `{"label":"  Home\tAssistant\u0000  ","scopes":["control"]}`))
	want(t, r, 200, "mint")
	id, token := r.str("id"), r.str("token")
	if len(token) != len(TokenPrefix)+43 || r.str("label") != "Home Assistant" || r.body["lastSeen"] != nil ||
		fmt.Sprint(r.body["scopes"]) != "[control]" || r.body["createdAt"] == nil {
		t.Fatalf("mint answer: %s", r.raw)
	}

	// The list never shows the secret or its hash.
	r = exec(t, s, local("GET", "/api/remote/tokens", ""))
	row := r.body["tokens"].([]any)[0].(map[string]any)
	if row["id"] != id || row["label"] != "Home Assistant" || strings.Contains(r.raw, token) ||
		strings.Contains(r.raw, "hash") || strings.Contains(r.raw, token[len(TokenPrefix):]) {
		t.Fatalf("list: %s", r.raw)
	}
	if exec(t, s, local("GET", "/api/remote", "")).body["tokens"] != float64(1) {
		t.Fatal("remote info does not count the token")
	}

	// It authenticates over the LAN and over loopback, without the client
	// header, in either header.
	r = exec(t, s, phone(lanPhone, token, "GET", "/api/session", ""))
	want(t, r, 200, "whoami over the LAN")
	if r.body["role"] != "integration" || r.body["local"] != false || r.body["tokenId"] != id ||
		r.body["label"] != "Home Assistant" || len(r.str("instanceId")) != 32 {
		t.Fatalf("whoami: %s", r.raw)
	}
	want(t, exec(t, s, call{method: "GET", path: "/api/player", token: token}), 200, "player over loopback")
	req := httptest.NewRequest("GET", "http://"+lanHost+"/api/player", nil)
	req.RemoteAddr = lanPhone + ":40000"
	req.Header.Set("Authorization", "Bearer "+token)
	rr := httptest.NewRecorder()
	s.ServeHTTP(rr, req)
	if rr.Code != 200 {
		t.Fatalf("bearer token: %d", rr.Code)
	}
	row = exec(t, s, local("GET", "/api/remote/tokens", "")).body["tokens"].([]any)[0].(map[string]any)
	if row["lastSeen"] == nil {
		t.Fatal("lastSeen was not recorded")
	}

	// Only the desktop UI manages tokens: not a joined device, not a stranger,
	// not a token.
	device := joinDevice(t, s, lanPhone)
	_, both := mintToken(t, s, "all", ScopeControl, ScopeStream)
	for _, c := range []struct {
		who, token, errCode string
		code                int
	}{
		{"a joined device", device, "forbidden_for_devices", 403},
		{"nobody", "", "session_required", 401},
		{"a token", both, "forbidden_scope", 403},
	} {
		for _, rt := range []struct{ method, path, body string }{
			{"GET", "/api/remote/tokens", ""},
			{"POST", "/api/remote/tokens", `{"label":"evil"}`},
			{"DELETE", "/api/remote/tokens/" + id, ""},
		} {
			r := exec(t, s, phone("192.168.1.61", c.token, rt.method, rt.path, rt.body))
			if r.code != c.code || r.str("error") != c.errCode {
				t.Fatalf("%s %s as %s: %d %s", rt.method, rt.path, c.who, r.code, r.raw)
			}
			if strings.Contains(r.raw, TokenPrefix) {
				t.Fatalf("%s %s as %s: a token in a refusal", rt.method, rt.path, c.who)
			}
		}
	}
	// The same device over a loopback socket, with the header the desktop UI
	// sends, is still a device.
	for _, rt := range [][2]string{{"GET", "/api/remote/tokens"}, {"POST", "/api/remote/tokens"}, {"DELETE", "/api/remote/tokens/" + id}} {
		refusedForDevices(t, exec(t, s, call{method: rt[0], path: rt[1], token: device, client: true}), rt[0]+" "+rt[1]+" as a device on loopback")
	}
	if n := len(exec(t, s, local("GET", "/api/remote/tokens", "")).body["tokens"].([]any)); n != 2 {
		t.Fatalf("%d tokens after the refused attempts", n)
	}

	// A wrong token is not a session.
	r = exec(t, s, phone(lanPhone, TokenPrefix+strings.Repeat("A", 43), "GET", "/api/player", ""))
	if r.code != 401 || r.str("error") != "invalid_token" {
		t.Fatalf("unknown token: %d %s", r.code, r.raw)
	}

	// Revocation.
	want(t, exec(t, s, local("DELETE", "/api/remote/tokens/"+id, "")), 200, "revoke")
	r = exec(t, s, phone(lanPhone, token, "GET", "/api/player", ""))
	if r.code != 401 || r.str("error") != "invalid_token" {
		t.Fatalf("revoked token: %d %s", r.code, r.raw)
	}
	r = exec(t, s, local("DELETE", "/api/remote/tokens/"+id, ""))
	if r.code != 404 || r.str("error") != "no_such_token" {
		t.Fatalf("revoke twice: %d %s", r.code, r.raw)
	}
	want(t, exec(t, s, phone(lanPhone, both, "GET", "/api/player", "")), 200, "the other token")

	// The number of tokens is bounded.
	for i := 1; i < maxTokens; i++ {
		mintToken(t, s, fmt.Sprintf("t%d", i))
	}
	r = exec(t, s, local("POST", "/api/remote/tokens", `{"label":"one too many","scopes":["control"]}`))
	if r.code != 409 || r.str("error") != "too_many_tokens" {
		t.Fatalf("token cap: %d %s", r.code, r.raw)
	}
}

func TestTokensSurviveARestart(t *testing.T) {
	dir := t.TempDir()
	cfg := func(c *Config, _ *streamEngine) { c.StateDir = dir }

	s1, _ := newStreamServer(t, cfg)
	id, token := mintToken(t, s1, "HA", ScopeControl, ScopeStream)
	joinKey := syncOn(t, s1)
	device := joinDevice(t, s1, "192.168.1.51")
	want(t, exec(t, s1, phone("192.168.1.51", device, "GET", "/api/player", "")), 200, "a device before the restart")
	gone, goneToken := mintToken(t, s1, "old")
	instance := exec(t, s1, phone(lanPhone, token, "GET", "/api/session", "")).str("instanceId")
	want(t, exec(t, s1, local("DELETE", "/api/remote/tokens/"+gone, "")), 200, "revoke")

	// On disk: hashes only, nothing else next to the file.
	path := filepath.Join(dir, stateFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), token) || strings.Contains(string(raw), token[len(TokenPrefix):]) ||
		!strings.Contains(string(raw), `"hash"`) || strings.Contains(string(raw), gone) {
		t.Fatalf("state file: %s", raw)
	}
	// Neither the join key nor a device session is written to this file (they
	// have their own, web-join.json: see joinstate_test.go).
	if strings.Contains(string(raw), joinKey) || strings.Contains(string(raw), device) || strings.Contains(string(raw), "192.168.1.51") {
		t.Fatal("the state file holds the join key or a device session")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 || entries[0].Name() != joinFileName || entries[1].Name() != stateFileName {
		t.Fatalf("leftovers next to the state file: %v", entries)
	}
	if fi, err := os.Stat(path); err == nil && os.PathSeparator == '/' && fi.Mode().Perm() != 0o600 {
		t.Fatalf("state file mode %v", fi.Mode().Perm())
	}
	s1.Close()

	s2, _ := newStreamServer(t, cfg)
	r := exec(t, s2, phone(lanPhone, token, "GET", "/api/session", ""))
	want(t, r, 200, "the token after a restart")
	if r.body["tokenId"] != id || r.str("instanceId") != instance || fmt.Sprint(r.body["scopes"]) != "[control stream]" {
		t.Fatalf("whoami after a restart: %s", r.raw)
	}
	want(t, exec(t, s2, phone(lanPhone, goneToken, "GET", "/api/session", "")), 401, "a revoked token after a restart")
	row := exec(t, s2, local("GET", "/api/remote/tokens", "")).body["tokens"].([]any)[0].(map[string]any)
	if row["lastSeen"] == nil || row["label"] != "HA" {
		t.Fatalf("token row after a restart: %v", row)
	}
	// The link and the device it let in come back too (joinstate_test.go).
	if len(s2.Sessions().Sessions()) != 1 || !s2.Sessions().JoinOpen() {
		t.Fatal("the session or the join key did not survive the restart")
	}
	want(t, exec(t, s2, phone("192.168.1.51", device, "GET", "/api/player", "")), 200, "a device token after a restart")
	want(t, exec(t, s2, local("POST", "/api/remote/sync", `{"enabled":false}`)), 200, "switch joining off")
	want(t, exec(t, s2, phone("192.168.1.51", device, "GET", "/api/player", "")), 401, "a device token once joining is off")
	want(t, exec(t, s2, phone("192.168.1.51", "", "POST", "/api/sync/join", joinBody(joinKey))), 401, "the old link once joining is off")
	s2.Close()

	// An unreadable file means no tokens, not a crash.
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s3, _ := newStreamServer(t, cfg)
	want(t, exec(t, s3, phone(lanPhone, token, "GET", "/api/session", "")), 401, "token after the file was destroyed")
	mintToken(t, s3, "new")

	// Without a state directory nothing is written anywhere.
	s4, _ := newStreamServer(t, nil)
	mintToken(t, s4, "memory")
}

func TestKeepLANSurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	cfg := func(c *Config, _ *streamEngine) { c.StateDir = dir }
	lanOf := func(s *Server) map[string]any {
		return exec(t, s, local("GET", "/api/remote", "")).body["lan"].(map[string]any)
	}

	s1, _ := newStreamServer(t, cfg)
	if lan := lanOf(s1); lan["enabled"] != false || lan["keep"] != false {
		t.Fatalf("defaults: %v", lan)
	}
	// Enabling alone does not persist anything.
	want(t, exec(t, s1, local("POST", "/api/remote/lan", `{"enabled":true}`)), 200, "enable")
	if lanOf(s1)["keep"] != false {
		t.Fatal("keep was set by a plain enable")
	}
	// A joined device cannot make the exposure permanent (nor touch LAN access
	// at all).
	device := joinDevice(t, s1, lanPhone)
	refusedForDevices(t, exec(t, s1, phone(lanPhone, device, "POST", "/api/remote/lan", `{"enabled":true,"keep":true}`)), "keep from a device")
	if lanOf(s1)["keep"] != false {
		t.Fatal("keep was set by a device")
	}
	var r reply
	want(t, exec(t, s1, local("POST", "/api/remote/lan", `{"enabled":false,"keep":true}`)), 400, "keep without enabled")
	r = exec(t, s1, local("POST", "/api/remote/lan", `{"enabled":true,"keep":true}`))
	want(t, r, 200, "enable and keep")
	if lan := r.body["lan"].(map[string]any); lan["enabled"] != true || lan["keep"] != true {
		t.Fatalf("after keep: %s", r.raw)
	}
	_, token := mintToken(t, s1, "HA")
	s1.Close()

	// Restart: LAN access is back before New returns, and the token works on
	// the LAN listener itself.
	s2, _ := newStreamServer(t, cfg)
	lan := lanOf(s2)
	if lan["enabled"] != true || lan["keep"] != true {
		t.Fatalf("after a restart: %v", lan)
	}
	req, _ := http.NewRequest("GET", lan["url"].(string)+"/api/session", nil)
	req.Header.Set(websession.SessionHeader, token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("token on the restored LAN listener: %d", resp.StatusCode)
	}
	// A device may not turn LAN access off either; with "keep" on, switching
	// joining off leaves the listener to the integrations.
	device = joinDevice(t, s2, lanPhone)
	refusedForDevices(t, exec(t, s2, phone(lanPhone, device, "POST", "/api/remote/lan", `{"enabled":false}`)), "disable from a device")
	r = exec(t, s2, local("POST", "/api/remote/sync", `{"enabled":false}`))
	want(t, r, 200, "switch joining off")
	if lan := r.body["lan"].(map[string]any); lan["enabled"] != true || lan["keep"] != true || r.body["sync"].(map[string]any)["enabled"] != false {
		t.Fatalf("after switching joining off with keep on: %s", r.raw)
	}
	want(t, exec(t, s2, phone(lanPhone, device, "GET", "/api/player", "")), 401, "the device after joining was switched off")
	want(t, exec(t, s2, phone(lanPhone, token, "GET", "/api/player", "")), 200, "the token after joining was switched off")
	// The desktop UI turning LAN access off clears the setting. Tokens stay.
	want(t, exec(t, s2, local("POST", "/api/remote/lan", `{"enabled":false}`)), 200, "disable")
	if lan := lanOf(s2); lan["enabled"] != false || lan["keep"] != false {
		t.Fatalf("after disabling: %v", lan)
	}
	s2.Close()

	s3, _ := newStreamServer(t, cfg)
	if lan := lanOf(s3); lan["enabled"] != false || lan["keep"] != false {
		t.Fatalf("LAN came back after it was turned off: %v", lan)
	}
	want(t, exec(t, s3, call{method: "GET", path: "/api/session", token: token}), 200, "the token is still there")
	// keep:false alone turns the setting off and leaves LAN access on.
	want(t, exec(t, s3, local("POST", "/api/remote/lan", `{"enabled":true,"keep":true}`)), 200, "keep again")
	r = exec(t, s3, local("POST", "/api/remote/lan", `{"enabled":true,"keep":false}`))
	if lan := r.body["lan"].(map[string]any); lan["enabled"] != true || lan["keep"] != false {
		t.Fatalf("keep off: %s", r.raw)
	}
}

func TestKeepLANRetriesWhenTheNetworkIsLate(t *testing.T) {
	old := lanRestoreDelays
	lanRestoreDelays = []time.Duration{20 * time.Millisecond, 20 * time.Millisecond, 20 * time.Millisecond}
	t.Cleanup(func() { lanRestoreDelays = old })
	dir := t.TempDir()

	s1, _ := newStreamServer(t, func(c *Config, _ *streamEngine) { c.StateDir = dir })
	want(t, exec(t, s1, local("POST", "/api/remote/lan", `{"enabled":true,"keep":true}`)), 200, "keep")
	s1.Close()

	var tries atomic.Int32
	s2, _ := newStreamServer(t, func(c *Config, _ *streamEngine) {
		c.StateDir = dir
		c.Listen = func(network, addr string) (net.Listener, error) {
			if tries.Add(1) <= 2 {
				return nil, errors.New("network is down")
			}
			return net.Listen(network, addr)
		}
	})
	waitFor(t, "LAN access to come back", func() bool { return s2.lanInfo().Enabled })
	if n := tries.Load(); n != 3 {
		t.Fatalf("%d listen attempts", n)
	}
}

// apiRoutes is every route of the API with what each scope is meant to reach.
// It is written out, not derived from the matchers: it is the specification
// the matchers are checked against.
var apiRoutes = []struct {
	method, path    string
	control, stream bool
}{
	// engine: auth
	{"GET", "/api/auth/status", true, false},
	{"POST", "/api/auth/login", false, false},
	{"POST", "/api/auth/logout", false, false},
	{"GET", "/api/auth/profiles", false, false},
	{"POST", "/api/auth/profile", false, false},
	{"GET", "/api/auth/web-login", false, false},
	{"POST", "/api/auth/web-login", false, false},
	{"DELETE", "/api/auth/web-login", false, false},
	// engine: browse and search
	{"GET", "/api/home", true, false},
	{"GET", "/api/flow", true, false},
	{"GET", "/api/charts", true, false},
	{"GET", "/api/search?q=x", true, false},
	{"GET", "/api/search/podcasts?q=x", true, false},
	{"GET", "/api/album/1", true, false},
	{"GET", "/api/playlist/1", true, false},
	{"GET", "/api/artist/1", true, false},
	{"GET", "/api/artist/1/top", true, false},
	{"GET", "/api/mix/track/1", true, false},
	{"GET", "/api/mix/artist/1", true, false},
	{"GET", "/api/podcast/1", true, false},
	{"GET", "/api/podcast/1/episodes", true, false},
	{"GET", "/api/lyrics/1", true, false},
	{"GET", "/api/track/1", true, true},
	{"GET", "/api/album/1/header", true, false},
	{"GET", "/api/playlist/1/header", true, false},
	{"GET", "/api/tracks/1/album-facts", true, false},
	// engine: library (read only for a token)
	{"GET", "/api/library/tracks", true, false},
	{"GET", "/api/library/track-ids", true, false},
	{"GET", "/api/library/playlists", true, false},
	{"GET", "/api/library/podcasts", true, false},
	{"PUT", "/api/library/podcasts/1", false, false},
	{"DELETE", "/api/library/podcasts/1", false, false},
	{"GET", "/api/podcasts/popular", true, false},
	{"GET", "/api/podcasts/latest", true, false},
	{"GET", "/api/podcasts/progress", true, false},
	{"GET", "/api/podcasts/marks", true, false},
	{"GET", "/api/podcasts/next-up", true, false},
	{"PUT", "/api/podcasts/episodes/1/played", false, false},
	{"DELETE", "/api/podcasts/episodes/1/played", false, false},
	{"PUT", "/api/library/tracks/1", false, false},
	{"DELETE", "/api/library/tracks/1", false, false},
	{"POST", "/api/playlists", false, false},
	{"PATCH", "/api/playlists/1", false, false},
	{"DELETE", "/api/playlists/1", false, false},
	{"PUT", "/api/playlists/1/tracks/2", false, false},
	{"DELETE", "/api/playlists/1/tracks/2", false, false},
	// engine: history, downloads
	{"GET", "/api/history", false, false},
	{"GET", "/api/history/stats", false, false},
	{"POST", "/api/downloads/track/1", false, false},
	{"POST", "/api/downloads/album/1", false, false},
	{"POST", "/api/downloads/playlist/1", false, false},
	{"POST", "/api/downloads/offline/1", false, false},
	// engine: player and queue
	{"GET", "/api/player", true, false},
	{"GET", "/api/state", true, false},
	{"GET", "/api/events", true, false},
	{"POST", "/api/player/play", true, false},
	{"POST", "/api/player/pause", true, false},
	{"POST", "/api/player/resume", true, false},
	{"POST", "/api/player/toggle", true, false},
	{"POST", "/api/player/stop", true, false},
	{"POST", "/api/player/next", true, false},
	{"POST", "/api/player/prev", true, false},
	{"POST", "/api/player/seek", true, false},
	{"POST", "/api/player/volume", true, false},
	{"POST", "/api/player/shuffle", true, false},
	{"POST", "/api/player/repeat", true, false},
	{"POST", "/api/player/sleep", true, false},
	{"DELETE", "/api/player/sleep", true, false},
	{"GET", "/api/queue", true, false},
	{"PUT", "/api/queue", true, false},
	{"DELETE", "/api/queue", true, false},
	{"POST", "/api/queue/add", true, false},
	{"POST", "/api/queue/remove", true, false},
	{"POST", "/api/queue/move", true, false},
	{"POST", "/api/queue/jump", true, false},
	{"POST", "/api/queue/more", true, false},
	{"POST", "/api/queue/step", false, false}, // the computer's own video player
	// engine: the "not for me" list is the host's alone (owner's decision):
	// no token reads it, adds to it or changes it.
	{"GET", "/api/blocklist", false, false},
	{"POST", "/api/blocklist", false, false},
	{"GET", "/api/blocklist/genres", false, false},
	{"GET", "/api/blocklist/options/1", false, false},
	{"POST", "/api/blocklist/check", false, false},
	{"PATCH", "/api/blocklist", false, false},
	{"PATCH", "/api/blocklist/genre/1", false, false},
	{"DELETE", "/api/blocklist/genre/1", false, false},
	{"GET", "/api/versions", false, false},
	{"POST", "/api/versions", false, false},
	{"PATCH", "/api/versions/ab12", false, false},
	{"DELETE", "/api/versions/ab12", false, false},
	{"GET", "/api/tracks/1/versions", false, false},
	// engine: settings and the rest
	{"GET", "/api/settings", true, false},
	{"PATCH", "/api/settings", false, false},
	{"GET", "/api/audio/devices", false, false},
	{"GET", "/api/eq", false, false},
	{"PATCH", "/api/eq", false, false},
	// Discord Rich Presence is the owner's profile: the host's alone.
	{"GET", "/api/discord", false, false},
	{"PATCH", "/api/discord", false, false},
	// Ambient lights: the integration that drives the lights mirrors the
	// switch both ways.
	{"GET", "/api/ambient", true, false},
	{"PATCH", "/api/ambient", true, false},
	{"GET", "/api/version", true, false},
	{"GET", "/api/update", false, false},
	// The varied Flow, private mode and the Spotify import are the owner's:
	// the host's alone (they name the Family profiles, the owner's taste and
	// record, and hold Spotify tokens).
	{"GET", "/api/mixes", false, false},
	{"POST", "/api/mixes", false, false},
	{"PUT", "/api/mixes/m1", false, false},
	{"PUT", "/api/mixes/m1/mode", false, false},
	{"DELETE", "/api/mixes/m1", false, false},
	{"PATCH", "/api/mixes/profiles/5", false, false},
	{"GET", "/api/private", false, false},
	{"PUT", "/api/private", false, false},
	{"GET", "/api/spotify/import", false, false},
	{"POST", "/api/spotify/import", false, false},
	{"DELETE", "/api/spotify/import", false, false},
	{"GET", "/api/spotify/callback", false, false},
	// engine: Connect (the owner's other devices) is the host's alone: no
	// token sees the devices, pairs one or moves playback between them.
	{"GET", "/api/connect", false, false},
	{"PATCH", "/api/connect", false, false},
	{"POST", "/api/connect/reset", false, false},
	{"POST", "/api/connect/join", false, false},
	{"DELETE", "/api/connect/join", false, false},
	{"POST", "/api/connect/requests/0123456789abcdef", false, false},
	{"DELETE", "/api/connect/requests/0123456789abcdef", false, false},
	{"POST", "/api/connect/devices/0123456789abcdef/command", false, false},
	{"GET", "/api/connect/devices/0123456789abcdef/queue", false, false},
	{"POST", "/api/connect/transfer", false, false},
	{"POST", "/api/connect/devices/0123456789abcdef/invite", false, false},
	{"DELETE", "/api/connect/devices/0123456789abcdef/invite", false, false},
	{"GET", "/api/connect/devices/0123456789abcdef/invite", false, false},
	{"GET", "/api/no-such-route", false, false},
	// sessions
	{"POST", "/api/sync/join", false, false},
	{"GET", "/api/session", true, true},
	{"DELETE", "/api/session", false, false},
	{"POST", "/api/sse-ticket", true, false},
	// remote control administration
	{"GET", "/api/remote", false, false},
	{"POST", "/api/remote/lan", false, false},
	{"POST", "/api/remote/sync", false, false},
	{"POST", "/api/remote/sync/regenerate", false, false},
	{"GET", "/api/remote/sessions", false, false},
	{"DELETE", "/api/remote/sessions", false, false},
	{"DELETE", "/api/remote/sessions/abc", false, false},
	{"GET", "/api/remote/tokens", false, false},
	{"POST", "/api/remote/tokens", false, false},
	{"DELETE", "/api/remote/tokens/abc", false, false},
	// audio
	{"GET", "/api/stream/1", false, true},
	{"HEAD", "/api/stream/1", false, true},
	{"GET", "/api/stream/2", false, true},
	{"POST", "/api/stream/1", false, false},
	{"POST", "/api/stream-url", false, true},
	{"GET", "/api/now-playing", true, true},
}

// libraryReach is every route the library scope is meant to reach, written
// out like apiRoutes: read only, the music alone.
var libraryReach = map[string]bool{
	"GET /api/session":           true,
	"GET /api/auth/status":       true,
	"GET /api/version":           true,
	"GET /api/search?q=x":        true,
	"GET /api/charts":            true,
	"GET /api/album/1":           true,
	"GET /api/playlist/1":        true,
	"GET /api/artist/1":          true,
	"GET /api/artist/1/top":      true,
	"GET /api/track/1":           true,
	"GET /api/album/1/header":    true,
	"GET /api/playlist/1/header": true,
	"GET /api/library/tracks":    true,
	"GET /api/library/playlists": true,
}

// outcome sends one request from the LAN and reports what became of it. The
// fake engine panics on every method it does not implement, so a panic means
// the request got past every gate, which is what "reached" says.
func outcome(t *testing.T, s *Server, method, target, token string) (code int, errCode string, reached bool) {
	t.Helper()
	var body io.Reader
	if method != "GET" && method != "HEAD" && method != "DELETE" {
		body = strings.NewReader(`{}`)
	}
	// Cancelled from the start, so a stream that is let in ends at once.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(method, "http://"+lanHost+target, body).WithContext(ctx)
	req.RemoteAddr = lanPhone + ":40000"
	if token != "" {
		req.Header.Set(websession.SessionHeader, token)
	}
	rr := httptest.NewRecorder()
	func() {
		defer func() {
			switch v := recover(); v {
			case nil:
			case errReached:
				reached = true
			default:
				panic(v) // a real fault, not the fake engine saying it was reached
			}
		}()
		s.ServeHTTP(rr, req)
	}()
	if reached {
		return 0, "", true
	}
	var m map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &m)
	errCode, _ = m["error"].(string)
	switch errCode {
	case "forbidden_scope", "forbidden_role", "forbidden_for_devices", "session_required", "invalid_token",
		"invalid_signature", "invalid_session", "client_header_required":
		return rr.Code, errCode, false
	}
	return rr.Code, errCode, true
}

func TestTokenScopesRouteByRoute(t *testing.T) {
	// A clock that moves on with every reading keeps the per-token request
	// limiter out of the picture: this test is about the gates.
	var ticks atomic.Int64
	start := time.Now()
	s, _ := newStreamServer(t, func(c *Config, _ *streamEngine) {
		c.Sessions.Clock = func() time.Time { return start.Add(time.Duration(ticks.Add(1)) * 100 * time.Millisecond) }
	})
	_, control := mintToken(t, s, "control", ScopeControl)
	_, stream := mintToken(t, s, "stream", ScopeStream)
	_, both := mintToken(t, s, "both", ScopeStream, ScopeControl)
	_, library := mintToken(t, s, "library", ScopeLibrary)
	_, source := mintToken(t, s, "source", ScopeLibrary, ScopeStream)

	// A signed URL for track 1, minted by the stream token.
	r := exec(t, s, phone(lanPhone, stream, "POST", "/api/stream-url", `{"trackId":"1"}`))
	want(t, r, 200, "sign a URL")
	signedQuery := r.str("path")[strings.Index(r.str("path"), "?")+1:]

	check := func(who, method, path, token string, allowed bool) {
		t.Helper()
		code, errCode, reached := outcome(t, s, method, path, token)
		if reached != allowed {
			t.Errorf("%s: %s %s: reached=%v, want %v (status %d %q)", who, method, path, reached, allowed, code, errCode)
			return
		}
		if !allowed && (code != 403 || errCode != "forbidden_scope") {
			t.Errorf("%s: %s %s refused with %d %q, want 403 forbidden_scope", who, method, path, code, errCode)
		}
	}
	seen := map[string]bool{}
	for _, rt := range apiRoutes {
		seen[rt.method+" "+rt.path] = true
		check("control token", rt.method, rt.path, control, rt.control)
		check("stream token", rt.method, rt.path, stream, rt.stream)
		check("control+stream token", rt.method, rt.path, both, rt.control || rt.stream)
		lib := libraryReach[rt.method+" "+rt.path]
		check("library token", rt.method, rt.path, library, lib)
		check("library+stream token", rt.method, rt.path, source, lib || rt.stream)
		if lib && (rt.method != "GET" || !rt.control) {
			t.Errorf("library scope lists %s %s: it is read only and never wider than control", rt.method, rt.path)
		}

		// A signature adds exactly one thing: GET/HEAD of its own track. On
		// every other route it changes nothing about an anonymous request.
		sep := "?"
		if strings.Contains(rt.path, "?") {
			sep = "&"
		}
		signed := rt.path + sep + signedQuery
		code, errCode, reached := outcome(t, s, rt.method, signed, "")
		if rt.path == "/api/stream/1" && rt.method != "POST" {
			if !reached {
				t.Errorf("signed URL: %s %s refused (%d %q)", rt.method, rt.path, code, errCode)
			}
			continue
		}
		aCode, aErr, aReached := outcome(t, s, rt.method, rt.path, "")
		if rt.path == "/api/stream/2" { // the signature of another track
			aCode, aErr = 401, "invalid_signature"
		}
		if reached != aReached || code != aCode || errCode != aErr {
			t.Errorf("signed URL on %s %s: %d %q reached=%v; without it: %d %q reached=%v",
				rt.method, rt.path, code, errCode, reached, aCode, aErr, aReached)
		}
		if reached && rt.path != "/api/sync/join" { // the one public route: 401 invalid_key from its handler
			t.Errorf("signed URL reached %s %s", rt.method, rt.path)
		}
	}

	// Every route a scope lists is in the table above, so nothing can be
	// opened to tokens without this test saying what it is.
	for key := range libraryReach {
		if !seen[key] {
			t.Errorf("libraryReach names %s, which is not in apiRoutes", key)
		}
	}
	if got := libraryRoutes.Len(); got != len(libraryReach) {
		t.Errorf("the library scope lists %d routes, libraryReach %d", got, len(libraryReach))
	}
	for _, m := range []*websession.Matcher{controlRoutes, streamScopeRoutes, libraryRoutes} {
		n := 0
		for _, rt := range apiRoutes {
			path, _, _ := strings.Cut(rt.path, "?")
			if rt.method != "HEAD" && rt.path != "/api/stream/2" && m.Match(rt.method, path) {
				n++
			}
		}
		if got := m.Len(); n != got {
			t.Errorf("a scope lists %d routes, the table covers %d of them", got, n)
		}
	}
	if len(seen) != len(apiRoutes) {
		t.Error("duplicate rows in apiRoutes")
	}
}

func TestTokenFailuresLockTheAddressOut(t *testing.T) {
	now := time.Now()
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	s, _ := newStreamServer(t, func(c *Config, _ *streamEngine) { c.Sessions.Clock = clock })
	_, token := mintToken(t, s, "HA", ScopeControl, ScopeStream)
	const attacker = "192.168.1.66"
	signed := exec(t, s, phone(lanPhone, token, "POST", "/api/stream-url", `{"trackId":"1"}`)).str("path")
	forged := "/api/stream/1?exp=9999999999&sig=AAAA"

	bad := TokenPrefix + strings.Repeat("B", 43)
	for i := 0; i < tokenMaxFailures; i++ {
		r := exec(t, s, phone(attacker, bad, "GET", "/api/player", ""))
		if r.code != 401 || r.str("error") != "invalid_token" {
			t.Fatalf("guess %d: %d %s", i, r.code, r.raw)
		}
	}
	// Locked out: further guesses are refused without being looked at...
	r := exec(t, s, phone(attacker, bad, "GET", "/api/player", ""))
	if r.code != 429 || r.str("error") != "rate_limited" || r.header.Get("Retry-After") == "" {
		t.Fatalf("a guess after the lockout: %d %s", r.code, r.raw)
	}
	// ...but the lockout is on misses only. An integration that shares the
	// address (same machine, same NAT) keeps working: ten bad requests from
	// its address must not take it offline.
	want(t, exec(t, s, phone(attacker, token, "GET", "/api/player", "")), 200, "the valid token from the locked-out address")
	ticket := exec(t, s, phone(attacker, token, "POST", "/api/sse-ticket", "")).str("ticket")
	if !strings.HasPrefix(ticket, tokenTicketPrefix) {
		t.Fatal("no ticket for the valid token from the locked-out address")
	}
	if rr := fetch(s, "HEAD", signed, attacker, nil); rr.Code != 200 {
		t.Fatalf("a valid signed URL from the locked-out address: %d", rr.Code)
	}
	// Token guesses and forged signatures are counted apart: the address can
	// still present a (bad) signature and be told so.
	if rr := fetch(s, "GET", forged, attacker, nil); rr.Code != 401 {
		t.Fatalf("first forged signature from an address locked out of token guesses: %d", rr.Code)
	}
	// Nobody else is affected, and loopback is never locked out.
	want(t, exec(t, s, phone(lanPhone, bad, "GET", "/api/player", "")), 401, "a guess from another address")
	for i := 0; i < tokenMaxFailures+2; i++ {
		want(t, exec(t, s, call{method: "GET", path: "/api/player", token: bad}), 401, "loopback guess")
	}
	want(t, exec(t, s, call{method: "GET", path: "/api/player", token: token}), 200, "loopback after wrong guesses")

	// Bad tickets count with the tokens.
	const second = "192.168.1.67"
	for i := 0; i < tokenMaxFailures; i++ {
		want(t, exec(t, s, phone(second, "", "GET", "/api/events?ticket="+tokenTicketPrefix+"nope", "")), 401, "forged ticket")
	}
	want(t, exec(t, s, phone(second, bad, "GET", "/api/player", "")), 429, "a token guess after ten forged tickets")
	want(t, exec(t, s, phone(second, token, "GET", "/api/player", "")), 200, "the valid token after ten forged tickets")

	// Forged signatures have their own counter and their own lockout, which
	// leaves valid URLs and valid tokens alone as well.
	const third = "192.168.1.68"
	for i := 0; i < tokenMaxFailures; i++ {
		if rr := fetch(s, "GET", forged, third, nil); rr.Code != 401 {
			t.Fatalf("forged signature %d: %d", i, rr.Code)
		}
	}
	if rr := fetch(s, "GET", forged, third, nil); rr.Code != 429 || rr.Header().Get("Retry-After") == "" {
		t.Fatalf("a forged signature after the lockout: %d", rr.Code)
	}
	if rr := fetch(s, "HEAD", signed, third, nil); rr.Code != 200 {
		t.Fatalf("a valid signed URL after ten forged ones: %d", rr.Code)
	}
	want(t, exec(t, s, phone(third, token, "GET", "/api/player", "")), 200, "the valid token after ten forged signatures")
	want(t, exec(t, s, phone(third, bad, "GET", "/api/player", "")), 401, "a token guess is not locked out by forged signatures")

	mu.Lock()
	now = now.Add(tokenLockout + time.Second)
	mu.Unlock()
	want(t, exec(t, s, phone(attacker, bad, "GET", "/api/player", "")), 401, "a guess after the lockout ended")
	if rr := fetch(s, "GET", forged, third, nil); rr.Code != 401 {
		t.Fatalf("a forged signature after the lockout ended: %d", rr.Code)
	}
}

func TestTokenRequestsAreRateLimited(t *testing.T) {
	now := time.Now()
	s, _ := newStreamServer(t, func(c *Config, _ *streamEngine) { c.Sessions.Clock = func() time.Time { return now } })
	_, token := mintToken(t, s, "HA")
	limited := 0
	for i := 0; i < 80; i++ {
		if r := exec(t, s, phone(lanPhone, token, "GET", "/api/player", "")); r.code == 429 {
			limited++
			if r.header.Get("Retry-After") == "" {
				t.Fatal("no Retry-After")
			}
		}
	}
	if limited != 20 {
		t.Fatalf("%d of 80 requests in one instant were limited, want 20", limited)
	}
	// The owner is not.
	for i := 0; i < 80; i++ {
		want(t, exec(t, s, local("GET", "/api/player", "")), 200, "the desktop UI")
	}
}

func TestTokenEventStream(t *testing.T) {
	s, _ := newStreamServer(t, nil)
	ts := httptest.NewServer(s)
	defer ts.Close()
	id, token := mintToken(t, s, "HA")
	_, streamOnly := mintToken(t, s, "speakers", ScopeStream)

	// With the header, no ticket is needed.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resp, direct := openStream(t, ctx, ts.URL+"/api/events", token)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream with the token header: %d", resp.StatusCode)
	}
	if ev, _ := nextEvent(direct); ev != "auth" {
		t.Fatalf("first event %q", ev)
	}

	// With a ticket, for clients that cannot send headers.
	r := postJSON(t, ts.URL+"/api/sse-ticket", token, "")
	want(t, r, 200, "mint a ticket")
	ticket := r.str("ticket")
	if !strings.HasPrefix(ticket, tokenTicketPrefix) || r.body["expiresAt"] == nil {
		t.Fatalf("ticket answer: %s", r.raw)
	}
	resp, br := openStream(t, ctx, ts.URL+"/api/events?ticket="+ticket, "")
	if resp.StatusCode != 200 {
		t.Fatalf("stream with a ticket: %d", resp.StatusCode)
	}
	if ev, _ := nextEvent(br); ev != "auth" {
		t.Fatalf("first event %q", ev)
	}
	resp2, _ := openStream(t, context.Background(), ts.URL+"/api/events?ticket="+ticket, "")
	if resp2.StatusCode != 401 {
		t.Fatalf("a ticket worked twice: %d", resp2.StatusCode)
	}
	// A ticket opens event streams and nothing else.
	r2 := postJSON(t, ts.URL+"/api/sse-ticket", token, "")
	want(t, exec(t, s, phone(lanPhone, "", "GET", "/api/player?ticket="+r2.str("ticket"), "")), 401, "a ticket on another route")
	// Nor is it a local ticket, whatever prefix is put in front of it.
	want(t, exec(t, s, call{method: "GET", path: "/api/events?ticket=" + localTicketPrefix + r2.str("ticket")}), 401, "a token ticket dressed as a local one")
	// A token without the control scope gets neither.
	want(t, postJSON(t, ts.URL+"/api/sse-ticket", streamOnly, ""), 403, "ticket for a stream-only token")
	resp3, _ := openStream(t, context.Background(), ts.URL+"/api/events", streamOnly)
	if resp3.StatusCode != 403 {
		t.Fatalf("event stream for a stream-only token: %d", resp3.StatusCode)
	}

	// Revoking the token ends both streams and its pending tickets.
	pending := postJSON(t, ts.URL+"/api/sse-ticket", token, "").str("ticket")
	want(t, exec(t, s, local("DELETE", "/api/remote/tokens/"+id, "")), 200, "revoke")
	for _, stream := range []io.Reader{direct, br} {
		eof := make(chan struct{})
		go func() {
			_, _ = io.Copy(io.Discard, stream)
			close(eof)
		}()
		select {
		case <-eof:
		case <-time.After(3 * time.Second):
			t.Fatal("an event stream survived its token")
		}
	}
	want(t, exec(t, s, phone(lanPhone, "", "GET", "/api/events?ticket="+pending, "")), 401, "ticket of a revoked token")
}

// A program on the same computer that uses this player as its source of music
// (a DJ app) holds a library+stream token: it browses and fetches audio over
// loopback, without the client header, and reaches nothing of the player.
func TestLibraryTokenIsASourceAndNothingElse(t *testing.T) {
	s, eng := newStreamServer(t, func(_ *Config, e *streamEngine) {
		e.lists = map[string]any{
			"album/302127": map[string]any{"tracks": []any{map[string]any{"id": "3135556", "name": "Harder, Better, Faster, Stronger"}}},
			"library":      map[string]any{"playlists": []any{map[string]any{"id": "908622995", "name": "Set"}}},
		}
	})
	body := `{"label":"DJ app","scopes":["stream","library"]}`
	r := exec(t, s, local("POST", "/api/remote/tokens", body))
	want(t, r, 200, "mint a library+stream token")
	if fmt.Sprint(r.body["scopes"]) != "[library stream]" {
		t.Fatalf("scopes: %s", r.raw)
	}
	token := r.str("token")

	r = exec(t, s, call{method: "GET", path: "/api/session", token: token})
	want(t, r, 200, "whoami over loopback")
	if r.body["role"] != "integration" || r.body["local"] != false || fmt.Sprint(r.body["scopes"]) != "[library stream]" {
		t.Fatalf("whoami: %s", r.raw)
	}
	r = exec(t, s, call{method: "GET", path: "/api/album/302127", token: token})
	want(t, r, 200, "album tracks")
	if !strings.Contains(r.raw, `"3135556"`) {
		t.Fatalf("album tracks: %s", r.raw)
	}
	r = exec(t, s, call{method: "GET", path: "/api/library/playlists", token: token})
	want(t, r, 200, "the account's playlists")
	if !strings.Contains(r.raw, `"908622995"`) {
		t.Fatalf("playlists: %s", r.raw)
	}
	want(t, exec(t, s, call{method: "GET", path: "/api/auth/status", token: token}), 200, "auth status")

	rr := fetch(s, "GET", "/api/stream/3135556?q=mp3_320", "", withToken(token, "Range", "bytes=0-99"))
	if rr.Code != 206 || rr.Body.Len() != 100 || rr.Header().Get("X-OpenDeezer-Format") != "MP3_320" {
		t.Fatalf("ranged stream over loopback: %d, %d bytes, format %q", rr.Code, rr.Body.Len(), rr.Header().Get("X-OpenDeezer-Format"))
	}

	// Nothing of the player, nothing that writes, nothing of the host's.
	for _, rt := range []struct{ method, path, body string }{
		{"GET", "/api/player", ""},
		{"GET", "/api/queue", ""},
		{"GET", "/api/state", ""},
		{"GET", "/api/now-playing", ""}, // the one the stream scope adds
		{"GET", "/api/settings", ""},
		{"POST", "/api/sse-ticket", ""},
		{"POST", "/api/player/play", `{"trackId":"3135556"}`},
		{"POST", "/api/player/pause", ""},
		{"POST", "/api/player/volume", `{"volume":1}`},
		{"PUT", "/api/queue", `{"tracks":[]}`},
		{"POST", "/api/queue/add", `{"trackId":"3135556"}`},
		{"PUT", "/api/library/tracks/3135556", ""},
		{"DELETE", "/api/library/tracks/3135556", ""},
		{"POST", "/api/playlists", `{"title":"x"}`},
		{"PUT", "/api/playlists/1/tracks/3135556", ""},
		{"PATCH", "/api/settings", `{"quality":2}`},
		{"POST", "/api/auth/login", `{"arl":"x"}`},
		{"POST", "/api/auth/logout", ""},
		{"GET", "/api/history", ""},
		{"POST", "/api/downloads/track/3135556", ""},
		{"GET", "/api/remote/tokens", ""},
		{"POST", "/api/remote/tokens", `{"scopes":["control"]}`},
	} {
		r := exec(t, s, call{method: rt.method, path: rt.path, body: rt.body, token: token})
		if rt.path == "/api/now-playing" {
			want(t, r, 200, "now-playing with the stream scope")
			continue
		}
		if r.code != 403 || r.str("error") != "forbidden_scope" {
			t.Errorf("%s %s: %d %s, want 403 forbidden_scope", rt.method, rt.path, r.code, r.raw)
		}
	}

	// The library scope alone fetches no audio and signs no URL.
	_, library := mintToken(t, s, "browse only", ScopeLibrary)
	if rr := fetch(s, "GET", "/api/stream/3135556", "", withToken(library)); rr.Code != 403 {
		t.Fatalf("stream with the library scope alone: %d", rr.Code)
	}
	r = exec(t, s, call{method: "POST", path: "/api/stream-url", body: `{"trackId":"3135556"}`, token: library})
	if r.code != 403 || r.str("error") != "forbidden_scope" {
		t.Fatalf("stream-url with the library scope alone: %d %s", r.code, r.raw)
	}
	r = exec(t, s, call{method: "GET", path: "/api/now-playing", token: library})
	if r.code != 403 || r.str("error") != "forbidden_scope" {
		t.Fatalf("now-playing with the library scope alone: %d %s", r.code, r.raw)
	}

	// Signed out of Deezer: the token is still good, the engine says so.
	eng.loggedOut = true
	r = exec(t, s, call{method: "GET", path: "/api/album/1", token: token})
	if r.code != 401 || r.str("error") != "not logged in" {
		t.Fatalf("album while signed out: %d %s", r.code, r.raw)
	}
	r = exec(t, s, call{method: "GET", path: "/api/auth/status", token: token})
	if r.code != 200 || r.body["loggedIn"] != false {
		t.Fatalf("auth status while signed out: %d %s", r.code, r.raw)
	}
	if rr := fetch(s, "GET", "/api/stream/99", "", withToken(token)); rr.Code != 401 {
		t.Fatalf("stream while signed out: %d", rr.Code)
	}
}

package webhost

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/websession"
)

// ---- fake engine ----

// fakeEngine answers the few read calls the tests need. Methods of
// webapi.Engine it does not define panic through the nil embedded interface,
// which is the point: a test that reaches one let a caller through that should
// have been stopped.
type fakeEngine struct {
	webapi.Engine

	mu       sync.Mutex
	queue    []string
	idx      int // cursor, -1 when nothing was started
	searches int
}

func newFakeEngine() *fakeEngine { return &fakeEngine{Engine: reachedEngine{}, idx: -1} }

func (f *fakeEngine) AuthStatus() webapi.AuthStatus { return webapi.AuthStatus{} }

// Logout succeeds: the host only needs to see the sign-out go through.
func (f *fakeEngine) Logout() error { return nil }
func (f *fakeEngine) Settings() webapi.Settings {
	return webapi.Settings{Quality: 1, DownloadDir: `C:\Users\owner\Music`, AudioDevice: "Speakers (owner's DAC)"}
}
func (f *fakeEngine) PlayerState() webapi.PlayerState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return webapi.PlayerState{State: "stopped", QueueIndex: f.idx, QueueLength: len(f.queue)}
}
func (f *fakeEngine) Queue() (any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return map[string]any{"index": f.idx, "tracks": append([]string{}, f.queue...)}, nil
}
func (f *fakeEngine) Search(q string) (any, error) {
	f.mu.Lock()
	f.searches++
	f.mu.Unlock()
	return map[string]any{
		"tracks": []map[string]any{
			{"id": "101", "name": "Song " + q, "durationMs": 181500, "artistLine": "Artist A", "albumName": "Album",
				"artworkUrl": "https://cdn.example/c.jpg", "artistId": "9", "explicit": true},
		},
	}, nil
}
func (f *fakeEngine) TrackInfo(id string) (Track, error) {
	if id == "404" {
		return Track{}, errors.New("not found")
	}
	return Track{ID: id, Title: "Looked up " + id}, nil
}

// ---- request helpers ----

const (
	lanHost  = "192.168.1.10:7655"
	lanPhone = "192.168.1.50"
)

type call struct {
	method, path, body string
	lan                string // remote IP of a LAN caller; "" means loopback
	client             bool   // send X-OpenDeezer-Client
	token              string
	origin             string
}

type reply struct {
	code   int
	header http.Header
	raw    string
	body   map[string]any
}

func (r reply) str(key string) string { s, _ := r.body[key].(string); return s }

func exec(t *testing.T, h http.Handler, c call) reply {
	t.Helper()
	host, remote := "127.0.0.1:7655", "127.0.0.1:50000"
	if c.lan != "" {
		host, remote = lanHost, c.lan+":40000"
	}
	var body io.Reader
	if c.body != "" {
		body = strings.NewReader(c.body)
	}
	req := httptest.NewRequest(c.method, "http://"+host+c.path, body)
	req.RemoteAddr = remote
	if c.client {
		req.Header.Set(websession.DefaultClientHeader, "1")
	}
	if c.token != "" {
		req.Header.Set(websession.SessionHeader, c.token)
	}
	if c.origin != "" {
		req.Header.Set("Origin", c.origin)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	out := reply{code: rr.Code, header: rr.Header(), raw: rr.Body.String()}
	_ = json.Unmarshal(rr.Body.Bytes(), &out.body)
	return out
}

// local is a call from the desktop UI (implicit host).
func local(method, path, body string) call {
	return call{method: method, path: path, body: body, client: true}
}

// phone is a LAN call carrying a session token ("" for none).
func phone(ip, token, method, path, body string) call {
	return call{method: method, path: path, body: body, lan: ip, token: token}
}

func want(t *testing.T, r reply, code int, what string) {
	t.Helper()
	if r.code != code {
		t.Fatalf("%s: status %d, want %d (body %s)", what, r.code, code, r.raw)
	}
}

func newTestServer(t *testing.T, mut func(*Config)) (*Server, *fakeEngine) {
	t.Helper()
	eng := newFakeEngine()
	cfg := Config{
		Engine:     eng,
		Logf:       t.Logf,
		Port:       7655,
		LANAddr:    "127.0.0.1:0", // a real socket for the listener tests, never the real LAN
		Candidates: func() []string { return []string{"192.168.1.10", "10.0.0.7"} },
		Static: fstest.MapFS{
			"index.html":    {Data: []byte("<!doctype html><title>app</title>")},
			"assets/app.js": {Data: []byte("console.log(1)")},
			"favicon.ico":   {Data: []byte("ico")},
			".env":          {Data: []byte("SECRET=1")},
			"api/leak.json": {Data: []byte(`{"leak":true}`)},
		},
	}
	if mut != nil {
		mut(&cfg)
	}
	s := New(cfg)
	t.Cleanup(s.Close)
	return s, eng
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// ---- joining ----

// keyIn reads the join key out of a remote info body (sync.url), "" when
// there is none. Tests never print it.
func keyIn(r reply) string {
	info, _ := r.body["sync"].(map[string]any)
	link, _ := info["url"].(string)
	_, key, _ := strings.Cut(link, "#k=")
	return key
}

// syncOn switches joining on as the desktop UI, through the route, and returns
// the key of the link. Joining that is on already keeps its key.
func syncOn(t *testing.T, s *Server) string {
	t.Helper()
	r := exec(t, s, local("POST", "/api/remote/sync", `{"enabled":true}`))
	want(t, r, 200, "switch joining on")
	key := keyIn(r)
	if key == "" {
		t.Fatal("no join key in the answer to switching joining on")
	}
	return key
}

// currentKey is the key of the link the desktop UI shows now, "" when joining
// is off.
func currentKey(t *testing.T, s *Server) string {
	t.Helper()
	r := exec(t, s, local("GET", "/api/remote", ""))
	want(t, r, 200, "remote info")
	return keyIn(r)
}

func joinBody(key string) string {
	b, _ := json.Marshal(map[string]string{"key": key})
	return string(b)
}

// joinDevice joins from the LAN address ip with the current link (switching
// joining on first when it is off) and returns the device's session token.
func joinDevice(t *testing.T, s *Server, ip string) string {
	t.Helper()
	key := currentKey(t, s)
	if key == "" {
		key = syncOn(t, s)
	}
	r := exec(t, s, phone(ip, "", "POST", "/api/sync/join", joinBody(key)))
	if r.code != 200 || r.str("token") == "" || r.str("role") != "device" {
		t.Fatalf("join from %s: status %d, role %q, error %q", ip, r.code, r.str("role"), r.str("error"))
	}
	return r.str("token")
}

// sessionIDOf finds the session of the device that joined from ip in the
// desktop UI's device list.
func sessionIDOf(t *testing.T, s *Server, ip string) string {
	t.Helper()
	id := ""
	for _, row := range exec(t, s, local("GET", "/api/remote/sessions", "")).body["sessions"].([]any) {
		if m := row.(map[string]any); m["remoteIp"] == ip {
			if id != "" {
				t.Fatalf("more than one session from %s", ip)
			}
			id, _ = m["id"].(string)
		}
	}
	if id == "" {
		t.Fatalf("no session from %s", ip)
	}
	return id
}

// refusedForDevices checks the answer a device gets outside its allowlist.
func refusedForDevices(t *testing.T, r reply, what string) {
	t.Helper()
	if r.code != 403 || r.str("error") != "forbidden_for_devices" {
		t.Fatalf("%s: %d %q, want 403 forbidden_for_devices", what, r.code, r.str("error"))
	}
}

// ---- the auth layer ----

func TestLoopbackNeedsClientHeader(t *testing.T) {
	s, _ := newTestServer(t, nil)

	r := exec(t, s, call{method: "GET", path: "/api/player"})
	want(t, r, 403, "loopback without the client header")
	if r.str("error") != "client_header_required" {
		t.Fatalf("error = %q", r.str("error"))
	}
	r = exec(t, s, call{method: "POST", path: "/api/remote/sync", body: `{"enabled":true}`})
	want(t, r, 403, "state change without the header")
	if r.str("error") != "client_header_required" || s.Sessions().JoinOpen() || s.lanInfo().Enabled {
		t.Fatalf("a header-less request switched joining on: %s", r.raw)
	}
	want(t, exec(t, s, local("GET", "/api/player", "")), 200, "loopback with the client header")
	want(t, exec(t, s, local("GET", "/api/session", "")), 200, "whoami")

	// A hostile page on another origin, even one on this machine.
	for _, origin := range []string{"http://evil.example", "http://localhost:5173", "http://127.0.0.1:9999"} {
		c := local("GET", "/api/player", "")
		c.origin = origin
		want(t, exec(t, s, c), 403, "origin "+origin)
	}
	// DNS rebinding: a foreign name in Host.
	req := httptest.NewRequest("GET", "http://evil.example/api/player", nil)
	req.RemoteAddr = "127.0.0.1:50000"
	req.Header.Set(websession.DefaultClientHeader, "1")
	rr := httptest.NewRecorder()
	s.ServeHTTP(rr, req)
	if rr.Code != 403 {
		t.Fatalf("foreign Host: %d", rr.Code)
	}
}

func TestLocalOriginsAreConfigured(t *testing.T) {
	s, _ := newTestServer(t, func(c *Config) {
		c.LocalHosts, c.LocalOrigins = SplitAllow([]string{"wails.localhost", " wails://wails ", "http://localhost:5173", ""})
	})
	for _, origin := range []string{"wails://wails", "http://localhost:5173"} {
		c := local("GET", "/api/player", "")
		c.origin = origin
		r := exec(t, s, c)
		want(t, r, 200, "allowed origin "+origin)
		if r.header.Get("Access-Control-Allow-Origin") != origin {
			t.Fatalf("no CORS header for %s", origin)
		}
	}
	// The preflight must let the two custom headers through.
	req := httptest.NewRequest("OPTIONS", "http://127.0.0.1:7655/api/player/next", nil)
	req.RemoteAddr = "127.0.0.1:50000"
	req.Header.Set("Origin", "http://localhost:5173")
	req.Header.Set("Access-Control-Request-Method", "POST")
	rr := httptest.NewRecorder()
	s.ServeHTTP(rr, req)
	allowed := rr.Header().Get("Access-Control-Allow-Headers")
	if rr.Code != 204 || !strings.Contains(allowed, websession.DefaultClientHeader) || !strings.Contains(allowed, websession.SessionHeader) {
		t.Fatalf("preflight: %d %q", rr.Code, allowed)
	}
	// An allowed origin is of no use from the LAN.
	c := phone(lanPhone, "", "GET", "/api/player", "")
	c.origin = "http://localhost:5173"
	if r := exec(t, s, c); r.code != 403 && r.code != 401 {
		t.Fatalf("LAN caller with a local origin: %d", r.code)
	}
}

func TestLANWithoutSessionIsRejected(t *testing.T) {
	s, _ := newTestServer(t, nil)
	for _, c := range []call{
		phone(lanPhone, "", "GET", "/api/player", ""),
		phone(lanPhone, "", "GET", "/api/auth/status", ""),
		phone(lanPhone, "", "POST", "/api/auth/login", `{"arl":"x"}`),
		phone(lanPhone, "", "POST", "/api/auth/logout", ""),
		phone(lanPhone, "", "GET", "/api/auth/profiles", ""),
		phone(lanPhone, "", "POST", "/api/auth/profile", `{"id":"2"}`),
		phone(lanPhone, "", "GET", "/api/settings", ""),
		phone(lanPhone, "", "GET", "/api/events", ""),
		phone(lanPhone, "", "GET", "/api/remote", ""),
		phone(lanPhone, "", "POST", "/api/remote/sync", `{"enabled":true}`),
		phone(lanPhone, "", "POST", "/api/remote/sync/regenerate", ""),
		phone(lanPhone, "", "POST", "/api/remote/lan", `{"enabled":true}`),
		phone(lanPhone, "", "GET", "/api/remote/sessions", ""),
		phone(lanPhone, "", "DELETE", "/api/remote/sessions", ""),
		phone(lanPhone, "", "POST", "/api/sse-ticket", ""),
		phone(lanPhone, "", "GET", "/api/session", ""),
		phone(lanPhone, "", "GET", "/api/nope", ""),
		// The routes of the old pairing and party features are public no more.
		phone(lanPhone, "", "POST", "/api/pair", `{"code":"123456"}`),
		phone(lanPhone, "", "POST", "/api/party/join", `{"code":"ABCDEFGHJK","nick":"Ana"}`),
		phone(lanPhone, "", "GET", "/api/party/events", ""),
		phone(lanPhone, "", "GET", "/api/party/snapshot", ""),
		phone(lanPhone, "", "POST", "/api/remote/pairing", ""),
		phone(lanPhone, "", "POST", "/api/sync/join/", `{"key":"1"}`),     // no trailing-slash leniency
		phone(lanPhone, "", "POST", "/api/sync/%6Aoin", `{"key":"1"}`),    // nor escapes
		phone(lanPhone, "", "GET", "/api/sync/join", ""),                  // nor another method
		phone(lanPhone, "", "GET", "/api/events?ticket=nonsense", ""),     // a bad ticket
		phone(lanPhone, "nonsense", "GET", "/api/player", ""),             // a bad token
		{method: "GET", path: "/api/player", lan: lanPhone, client: true}, // the client header is a loopback thing
	} {
		r := exec(t, s, c)
		if r.code != 401 {
			t.Errorf("%s %s from the LAN without a session: %d, want 401", c.method, c.path, r.code)
		}
		if got := r.str("error"); got != "session_required" && got != "invalid_ticket" && got != "invalid_session" {
			t.Errorf("%s %s from the LAN without a session: error %q", c.method, c.path, got)
		}
	}
	if s.Sessions().JoinOpen() || s.lanInfo().Enabled {
		t.Fatal("an anonymous request switched joining or LAN access on")
	}
	// A loopback socket that names the LAN address is not the desktop UI.
	req := httptest.NewRequest("GET", "http://"+lanHost+"/api/player", nil)
	req.RemoteAddr = "127.0.0.1:50000"
	req.Header.Set(websession.DefaultClientHeader, "1")
	rr := httptest.NewRecorder()
	s.ServeHTTP(rr, req)
	if rr.Code != 401 {
		t.Fatalf("loopback socket with a LAN Host: %d", rr.Code)
	}
	// The shell of the UI is public.
	want(t, exec(t, s, phone(lanPhone, "", "GET", "/", "")), 200, "static shell from the LAN")
}

func TestJoinFlow(t *testing.T) {
	s, _ := newTestServer(t, nil)

	r := exec(t, s, local("GET", "/api/remote", ""))
	want(t, r, 200, "remote info")
	if lan := r.body["lan"].(map[string]any); lan["enabled"] != false || len(lan["candidates"].([]any)) != 2 {
		t.Fatalf("LAN must be off by default and list the candidates: %s", r.raw)
	}
	if p := r.body["sync"].(map[string]any); p["enabled"] != false || p["url"] != "" || p["qr"] != "" || len(p) != 3 {
		t.Fatalf("joining must be off by default: %s", r.raw)
	}
	if _, old := r.body["pairing"]; old || r.body["devices"] != float64(0) {
		t.Fatalf("remote info: %s", r.raw)
	}

	want(t, exec(t, s, local("POST", "/api/remote/lan", `{"enabled":true,"addr":"172.16.0.1"}`)), 400, "addr that is not a candidate")
	want(t, exec(t, s, local("POST", "/api/remote/sync", `{"enabled":true,"addr":"172.16.0.1"}`)), 400, "sync on an addr that is not a candidate")
	want(t, exec(t, s, local("POST", "/api/remote/sync", `{}`)), 400, "sync without enabled")
	want(t, exec(t, s, local("POST", "/api/remote/sync", ``)), 400, "sync without a body")
	if s.Sessions().JoinOpen() || s.lanInfo().Enabled {
		t.Fatal("a refused request switched joining on")
	}

	// Switching joining on turns LAN access on and draws the key of the link.
	r = exec(t, s, local("POST", "/api/remote/sync", `{"enabled":true}`))
	want(t, r, 200, "switch joining on")
	lan := r.body["lan"].(map[string]any)
	if lan["enabled"] != true || !strings.HasPrefix(lan["url"].(string), "http://127.0.0.1:") {
		t.Fatalf("LAN info after switching joining on: %v", lan)
	}
	lanURL := lan["url"].(string)
	p := r.body["sync"].(map[string]any)
	key := keyIn(r)
	link, _ := p["url"].(string)
	if len(key) != 43 || p["enabled"] != true {
		t.Fatalf("sync info: enabled %v, a key of %d characters", p["enabled"], len(key))
	}
	if link != lanURL+JoinPath+"#k="+key || strings.Contains(link, "?") {
		t.Fatal("the link must carry the key in the fragment only")
	}
	if !strings.HasPrefix(p["qr"].(string), "data:image/png;base64,iVBOR") {
		t.Fatalf("qr is not a PNG data URL")
	}
	// GET shows the same link again (and changes nothing).
	if currentKey(t, s) != key {
		t.Fatalf("GET /api/remote changed the key")
	}
	// The LAN listener serves the same handler, auth included.
	resp, err := http.Get(lanURL + "/api/player")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("LAN listener without credentials: %d", resp.StatusCode)
	}

	r = exec(t, s, phone(lanPhone, "", "POST", "/api/sync/join", joinBody(key+"x")))
	if r.code != 401 || r.str("error") != "invalid_key" {
		t.Fatalf("wrong key: %d %q", r.code, r.str("error"))
	}
	want(t, exec(t, s, phone(lanPhone, "", "POST", "/api/sync/join", `{"key":"`+strings.Repeat("9", maxBody)+`"}`)), 413, "oversized body")
	r = exec(t, s, phone(lanPhone, "", "POST", "/api/sync/join", joinBody("  "+key+"\n")))
	want(t, r, 200, "join")
	token := r.str("token")
	if token == "" || r.str("role") != "device" || r.body["expiresAt"] == nil || r.str("label") == "" || len(r.body) != 4 ||
		strings.Contains(r.raw, key) {
		t.Fatalf("join answer: role %q, label %q, %d fields", r.str("role"), r.str("label"), len(r.body))
	}
	// The link is not single use: it lets every phone in until the owner asks
	// for a new one, and it stays on display.
	second := exec(t, s, phone("192.168.1.51", "", "POST", "/api/sync/join", joinBody(key)))
	want(t, second, 200, "a second device with the same link")
	if second.str("token") == token || currentKey(t, s) != key {
		t.Fatal("the second join reused a token or changed the link")
	}
	if n := exec(t, s, local("GET", "/api/remote", "")).body["devices"]; n != float64(2) {
		t.Fatalf("devices = %v", n)
	}

	// A device has the music, not the administration.
	want(t, exec(t, s, phone(lanPhone, token, "GET", "/api/player", "")), 200, "player as a device")
	want(t, exec(t, s, phone(lanPhone, token, "GET", "/api/settings", "")), 200, "settings as a device")
	r = exec(t, s, phone(lanPhone, token, "GET", "/api/session", ""))
	if r.code != 200 || r.body["role"] != "device" || r.body["local"] != false || r.str("label") == "" || len(r.body) != 3 {
		t.Fatalf("whoami: %s", r.raw)
	}
	refusedForDevices(t, exec(t, s, phone(lanPhone, token, "GET", "/api/remote/sessions", "")), "the device list as a device")
	refusedForDevices(t, exec(t, s, phone(lanPhone, token, "GET", "/api/remote", "")), "remote info as a device")

	r = exec(t, s, local("GET", "/api/remote/sessions", ""))
	want(t, r, 200, "list sessions")
	list := r.body["sessions"].([]any)
	if len(list) != 2 || strings.Contains(r.raw, token) || strings.Contains(r.raw, second.str("token")) || strings.Contains(r.raw, key) {
		t.Fatalf("the device list has %d rows or holds a secret", len(list))
	}
	sess := list[0].(map[string]any)
	if sess["current"] != false || sess["role"] != "device" || sess["remoteIp"] != lanPhone || sess["label"] == "" {
		t.Fatalf("session row: %v", sess)
	}

	// Removing one device ends that device and nobody else.
	want(t, exec(t, s, local("DELETE", "/api/remote/sessions/"+sess["id"].(string), "")), 200, "revoke")
	r = exec(t, s, phone(lanPhone, token, "GET", "/api/player", ""))
	if r.code != 401 || r.str("error") != "invalid_session" {
		t.Fatalf("revoked token: %d %s", r.code, r.raw)
	}
	want(t, exec(t, s, local("DELETE", "/api/remote/sessions/"+sess["id"].(string), "")), 404, "revoke twice")
	want(t, exec(t, s, phone("192.168.1.51", second.str("token"), "GET", "/api/player", "")), 200, "the other device")
	if currentKey(t, s) != key {
		t.Fatal("removing a device changed the link")
	}

	// Turning LAN access off closes the listener, switches joining off and
	// signs devices out.
	token = joinDevice(t, s, lanPhone)
	want(t, exec(t, s, phone(lanPhone, token, "GET", "/api/player", "")), 200, "second join")
	r = exec(t, s, local("POST", "/api/remote/lan", `{"enabled":false}`))
	want(t, r, 200, "disable LAN")
	if r.body["lan"].(map[string]any)["enabled"] != false || r.body["devices"] != float64(0) ||
		r.body["sync"].(map[string]any)["enabled"] != false || keyIn(r) != "" {
		t.Fatalf("after disabling: %s", r.raw)
	}
	want(t, exec(t, s, phone(lanPhone, token, "GET", "/api/player", "")), 401, "token after LAN was turned off")
	want(t, exec(t, s, phone("192.168.1.51", second.str("token"), "GET", "/api/player", "")), 401, "the other token after LAN was turned off")
	want(t, exec(t, s, phone("192.168.1.52", "", "POST", "/api/sync/join", joinBody(key))), 401, "the link after LAN was turned off")
	waitFor(t, "the LAN listener to close", func() bool {
		resp, err := http.Get(lanURL + "/")
		if err == nil {
			resp.Body.Close()
		}
		return err != nil
	})
}

func TestRequestLimiters(t *testing.T) {
	now := time.Now()
	s, _ := newTestServer(t, func(c *Config) {
		c.DeviceBurst, c.AnonBurst = 4, 3
		c.Sessions.Clock = func() time.Time { return now } // one instant: nothing refills
	})
	token := joinDevice(t, s, lanPhone) // 1 anonymous request from lanPhone
	count := func(c call, n int) (limited int) {
		for i := 0; i < n; i++ {
			r := exec(t, s, c)
			if r.code == 429 {
				limited++
				if r.header.Get("Retry-After") == "" || r.str("error") != "rate_limited" {
					t.Fatalf("429 without Retry-After: %s", r.raw)
				}
			}
		}
		return limited
	}
	if n := count(phone(lanPhone, token, "GET", "/api/player", ""), 8); n != 4 {
		t.Fatalf("device flood: %d of 8 limited, want 4", n)
	}
	// Each device has its own bucket.
	other := joinDevice(t, s, "192.168.1.51")
	want(t, exec(t, s, phone("192.168.1.51", other, "GET", "/api/player", "")), 200, "another device during the flood")
	// Anonymous callers are counted per address, apart from the devices.
	if n := count(phone("192.168.1.99", "", "POST", "/api/sync/join", `{"key":"nope"}`), 8); n != 5 {
		t.Fatalf("anonymous flood: %d of 8 limited, want 5", n)
	}
	// The owner is never limited.
	if n := count(local("GET", "/api/player", ""), 30); n != 0 {
		t.Fatalf("the host was limited %d times", n)
	}
}

// openStream starts a GET on a real server and returns the line reader plus a
// function reporting the status.
func openStream(t *testing.T, ctx context.Context, url, token string) (*http.Response, *bufio.Reader) {
	t.Helper()
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	if token != "" {
		req.Header.Set(websession.SessionHeader, token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp, bufio.NewReader(resp.Body)
}

// nextEvent reads up to the next "event:" line, or returns "" at EOF.
func nextEvent(br *bufio.Reader) (event, data string) {
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return "", ""
		}
		if strings.HasPrefix(line, "event: ") {
			event = strings.TrimSpace(strings.TrimPrefix(line, "event: "))
			d, _ := br.ReadString('\n')
			return event, strings.TrimSpace(strings.TrimPrefix(d, "data: "))
		}
	}
}

func postJSON(t *testing.T, url, token, body string) reply {
	t.Helper()
	req, _ := http.NewRequest("POST", url, strings.NewReader(body))
	if token != "" {
		req.Header.Set(websession.SessionHeader, token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	out := reply{code: resp.StatusCode, raw: string(b), header: resp.Header}
	_ = json.Unmarshal(b, &out.body)
	return out
}

func TestTicketIsSingleUseAndRevokeClosesTheStream(t *testing.T) {
	s, _ := newTestServer(t, nil)
	ts := httptest.NewServer(s)
	defer ts.Close()

	token := joinDevice(t, s, lanPhone)

	r := postJSON(t, ts.URL+"/api/sse-ticket", token, "")
	want(t, r, 200, "mint a ticket")
	ticket := r.str("ticket")
	if ticket == "" || r.body["expiresAt"] == nil {
		t.Fatalf("ticket answer: %s", r.raw)
	}

	// Phones reach the server by its LAN address; a ticket is their only way
	// to authenticate an EventSource. Check that on the handler itself...
	want(t, exec(t, s, phone(lanPhone, "", "GET", "/api/events?ticket=wrong", "")), 401, "wrong ticket")
	// ...and stream over a real connection.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resp, br := openStream(t, ctx, ts.URL+"/api/events?ticket="+ticket, "")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream with a ticket: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if ev, _ := nextEvent(br); ev == "" {
		t.Fatal("no event on the stream")
	}
	// Second use of the same ticket.
	resp2, _ := openStream(t, context.Background(), ts.URL+"/api/events?ticket="+ticket, "")
	if resp2.StatusCode != 401 {
		t.Fatalf("a ticket worked twice: %d", resp2.StatusCode)
	}

	// Revoking the device ends its open stream.
	if n := s.Sessions().RevokeRole(websession.RoleDevice); n != 1 {
		t.Fatalf("revoked %d sessions", n)
	}
	eof := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, br)
		close(eof)
	}()
	select {
	case <-eof:
	case <-time.After(3 * time.Second):
		t.Fatal("the event stream survived its session")
	}
}

// ---- static bundle ----

func TestStaticServingAndSPAFallback(t *testing.T) {
	s, _ := newTestServer(t, nil)
	get := func(path string) reply { return exec(t, s, call{method: "GET", path: path}) }

	r := get("/")
	want(t, r, 200, "index")
	if !strings.Contains(r.raw, "<title>app</title>") || r.header.Get("Cache-Control") != "no-cache" ||
		!strings.HasPrefix(r.header.Get("Content-Type"), "text/html") || r.header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("index: %v %q", r.header, r.raw)
	}
	r = get("/assets/app.js")
	want(t, r, 200, "asset")
	if r.raw != "console.log(1)" || !strings.HasPrefix(r.header.Get("Content-Type"), "text/javascript") ||
		!strings.Contains(r.header.Get("Cache-Control"), "immutable") {
		t.Fatalf("asset: %v %q", r.header, r.raw)
	}
	// Client-side routes get the shell; so does a directory (no listing).
	for _, p := range []string{"/remote", JoinPath, "/library/playlists", "/assets", "/assets/"} {
		r := get(p)
		if r.code != 200 || !strings.Contains(r.raw, "<title>app</title>") || strings.Contains(r.raw, "app.js") {
			t.Errorf("GET %s: %d %q", p, r.code, r.raw)
		}
	}
	// Missing assets are 404s, not HTML.
	for _, p := range []string{"/assets/missing.js", "/nope.css", "/.env", "/assets/.hidden"} {
		if r := get(p); r.code != 404 || strings.Contains(r.raw, "SECRET") {
			t.Errorf("GET %s: %d %q", p, r.code, r.raw)
		}
	}
	// Nothing under /api comes from the bundle, however the path is spelled.
	for _, p := range []string{"/api/leak.json", "/%61pi/leak.json", "/api"} {
		if r := get(p); r.code == 200 || strings.Contains(r.raw, "leak") {
			t.Errorf("GET %s: %d %q", p, r.code, r.raw)
		}
	}
	want(t, exec(t, s, call{method: "POST", path: "/"}), 405, "POST to the bundle")
	if r := exec(t, s, call{method: "HEAD", path: "/"}); r.code != 200 || r.raw != "" {
		t.Fatalf("HEAD: %d %q", r.code, r.raw)
	}

	// Without a bundle the API still works.
	bare, _ := newTestServer(t, func(c *Config) { c.Static = nil })
	want(t, exec(t, bare, call{method: "GET", path: "/"}), 404, "no bundle")
	want(t, exec(t, bare, local("GET", "/api/player", "")), 200, "API without a bundle")
}

func TestStaticTraversalIsRejected(t *testing.T) {
	// A real directory next to a secret, served the way --web-dir is.
	base := t.TempDir()
	web := filepath.Join(base, "web")
	if err := os.MkdirAll(filepath.Join(web, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		filepath.Join(web, "index.html"):       "INDEX",
		filepath.Join(web, "assets", "a.js"):   "JS",
		filepath.Join(base, "secret.txt"):      "TOP-SECRET",
		filepath.Join(base, "secret"):          "TOP-SECRET",
		filepath.Join(web, "assets", "s.html"): "PAGE",
	} {
		if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(web)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	h := StaticHandler(root.FS())

	for _, target := range []string{
		"/../secret.txt",
		"/assets/../../secret.txt",
		"/assets/..%2f..%2fsecret.txt",
		"/assets/..%2F..%2Fsecret.txt",
		"/%2e%2e/secret.txt",
		"/assets/%2e%2e/%2e%2e/secret.txt",
		"/..%5csecret.txt",
		"/assets/..\\..\\secret.txt",
		"/assets//a.js",
		"/./assets/a.js",
		"//secret.txt",
		"/../secret",
		"/assets/%2e%2e/%2e%2e/secret",
		"/assets/a.js%00.html",
	} {
		// Built by hand: httptest.NewRequest would refuse or clean some of these.
		req := httptest.NewRequest("GET", "http://127.0.0.1/", nil)
		raw := "GET " + target + " HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n"
		if parsed, err := http.ReadRequest(bufio.NewReader(strings.NewReader(raw))); err == nil {
			req = parsed
		} else {
			continue // the HTTP parser itself refuses it
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if strings.Contains(rr.Body.String(), "TOP-SECRET") {
			t.Fatalf("GET %s escaped the web directory", target)
		}
		if rr.Code == 200 {
			t.Errorf("GET %s: 200 %q, want a rejection", target, rr.Body.String())
		}
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest("GET", "http://127.0.0.1/assets/a.js", nil))
	if rr.Code != 200 || rr.Body.String() != "JS" {
		t.Fatalf("plain asset from a real directory: %d %q", rr.Code, rr.Body.String())
	}
}

func TestClip(t *testing.T) {
	for in, out := range map[string]string{
		"  a \t b\n": "a b",
		"x‮y​z":      "xyz",
		"\xff\xfeok": "ok",
		"abcdef":     "abcde",
		"ab   cdef":  "ab cd",
		"":           "",
		"\x00\x01":   "",
		"日本語のタイトル":   "日本語のタ",
	} {
		if got := clip(in, 5); got != out {
			t.Errorf("clip(%q) = %q, want %q", in, got, out)
		}
	}
}

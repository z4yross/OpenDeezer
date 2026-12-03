package webhost

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

	"github.com/Cycl0o0/OpenDeezer/v3/internal/party"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/websession"
)

// ---- fake engine ----

// fakeEngine is a queue with a cursor. Methods of webapi.Engine it does not
// define panic through the nil embedded interface, which is the point: a test
// that reaches one let a caller through that should have been stopped.
type fakeEngine struct {
	webapi.Engine

	mu       sync.Mutex
	queue    []string
	idx      int // cursor, -1 when nothing was started
	playing  bool
	nexts    int
	unqueued []string
	flowErr  error
	flowIDs  []string
	failNext error // returned by EnsureNext
	searches int
	started  func(party.Track) // called (outside mu) when Next starts a track
	failed   func(string)      // called (outside mu) when Next lands on a track in bad
	bad      map[string]bool   // tracks that cannot be played
	cur      string            // the track that last started
}

func newFakeEngine() *fakeEngine { return &fakeEngine{idx: -1} }

func (f *fakeEngine) AuthStatus() webapi.AuthStatus { return webapi.AuthStatus{} }
func (f *fakeEngine) Settings() webapi.Settings     { return webapi.Settings{Quality: 1} }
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
			{"id": "102", "name": strings.Repeat("x", 500), "durationMs": 1000, "artistLine": "B", "artworkUrl": "javascript:alert(1)"},
			{"id": "../bad", "name": "skipped"},
		},
		"albums":    []map[string]any{{"id": "a1", "title": "secret album"}},
		"playlists": []map[string]any{{"id": "p1"}},
	}, nil
}
func (f *fakeEngine) TrackInfo(id string) (party.Track, error) {
	if id == "404" {
		return party.Track{}, errors.New("not found")
	}
	return party.Track{ID: id, Title: "Looked up " + id}, nil
}

func (f *fakeEngine) EnsureNext(t party.Track) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failNext != nil {
		return f.failNext
	}
	if f.idx+1 < len(f.queue) && f.queue[f.idx+1] == t.ID {
		return nil
	}
	// Like the engine: the cursor already sits on t and t has not started.
	if f.idx >= 0 && f.idx < len(f.queue) && f.queue[f.idx] == t.ID && f.cur != t.ID {
		return nil
	}
	rest := append([]string{t.ID}, f.queue[f.idx+1:]...)
	f.queue = append(f.queue[:f.idx+1:f.idx+1], rest...)
	return nil
}
func (f *fakeEngine) Unqueue(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unqueued = append(f.unqueued, id)
	for i := f.idx + 1; i < len(f.queue); i++ {
		if f.queue[i] == id {
			f.queue = append(f.queue[:i], f.queue[i+1:]...)
			return
		}
	}
}
func (f *fakeEngine) HasNext() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.idx+1 < len(f.queue)
}
func (f *fakeEngine) Idle() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.playing
}
func (f *fakeEngine) Next() error {
	f.mu.Lock()
	f.nexts++
	if f.idx+1 >= len(f.queue) {
		f.mu.Unlock()
		return nil
	}
	f.idx++
	id, cb := f.queue[f.idx], f.started
	if f.bad[id] { // the cursor moved, the stream could not be had
		fcb := f.failed
		f.mu.Unlock()
		if fcb != nil {
			fcb(id)
		}
		return nil
	}
	f.playing, f.cur = true, id
	f.mu.Unlock()
	if cb != nil {
		cb(party.Track{ID: id, Title: "T" + id})
	}
	return nil
}
func (f *fakeEngine) AppendFlow() ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.flowErr != nil {
		return nil, f.flowErr
	}
	f.queue = append(f.queue, f.flowIDs...)
	return f.flowIDs, nil
}
func (f *fakeEngine) snapshot() (queue []string, idx, nexts int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.queue...), f.idx, f.nexts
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

// startParty creates a party as the local host and returns its join code.
func startParty(t *testing.T, s *Server, body string) string {
	t.Helper()
	r := exec(t, s, local("POST", "/api/party", body))
	want(t, r, 200, "create party")
	join, _ := r.body["join"].(map[string]any)
	code, _ := join["code"].(string)
	if code == "" {
		t.Fatalf("no join code in %s", r.raw)
	}
	return code
}

func joinParty(t *testing.T, s *Server, ip, code, nick string) string {
	t.Helper()
	r := exec(t, s, phone(ip, "", "POST", "/api/party/join", fmt.Sprintf(`{"code":%q,"nick":%q}`, code, nick)))
	want(t, r, 200, "join as "+nick)
	if r.str("token") == "" || r.str("role") != "guest" {
		t.Fatalf("join answer: %s", r.raw)
	}
	return r.str("token")
}

// ---- the auth layer ----

func TestLoopbackNeedsClientHeader(t *testing.T) {
	s, _ := newTestServer(t, nil)

	r := exec(t, s, call{method: "GET", path: "/api/player"})
	want(t, r, 403, "loopback without the client header")
	if r.str("error") != "client_header_required" {
		t.Fatalf("error = %q", r.str("error"))
	}
	want(t, exec(t, s, call{method: "POST", path: "/api/party", body: `{}`}), 403, "state change without the header")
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
		phone(lanPhone, "", "GET", "/api/settings", ""),
		phone(lanPhone, "", "GET", "/api/events", ""),
		phone(lanPhone, "", "GET", "/api/party/events", ""),
		phone(lanPhone, "", "GET", "/api/remote", ""),
		phone(lanPhone, "", "POST", "/api/remote/pairing", ""),
		phone(lanPhone, "", "POST", "/api/remote/lan", `{"enabled":true}`),
		phone(lanPhone, "", "POST", "/api/party", `{}`),
		phone(lanPhone, "", "GET", "/api/party/snapshot", ""),
		phone(lanPhone, "", "POST", "/api/sse-ticket", ""),
		phone(lanPhone, "", "GET", "/api/session", ""),
		phone(lanPhone, "", "GET", "/api/nope", ""),
		phone(lanPhone, "", "POST", "/api/pair/", `{"code":"1"}`),         // no trailing-slash leniency
		phone(lanPhone, "", "POST", "/api/%70air", `{"code":"1"}`),        // nor escapes
		phone(lanPhone, "", "GET", "/api/events?ticket=nonsense", ""),     // a bad ticket
		phone(lanPhone, "nonsense", "GET", "/api/party/snapshot", ""),     // a bad token
		{method: "GET", path: "/api/player", lan: lanPhone, client: true}, // the client header is a loopback thing
	} {
		if r := exec(t, s, c); r.code != 401 {
			t.Errorf("%s %s from the LAN without a session: %d, want 401", c.method, c.path, r.code)
		}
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

func TestPairFlow(t *testing.T) {
	s, _ := newTestServer(t, nil)

	r := exec(t, s, local("GET", "/api/remote", ""))
	want(t, r, 200, "remote info")
	if lan := r.body["lan"].(map[string]any); lan["enabled"] != false || len(lan["candidates"].([]any)) != 2 {
		t.Fatalf("LAN must be off by default and list the candidates: %s", r.raw)
	}
	if p := r.body["pairing"].(map[string]any); p["active"] != false || p["code"] != "" {
		t.Fatalf("pairing must be off by default: %s", r.raw)
	}

	want(t, exec(t, s, local("POST", "/api/remote/lan", `{"enabled":true,"addr":"172.16.0.1"}`)), 400, "addr that is not a candidate")
	r = exec(t, s, local("POST", "/api/remote/lan", `{"enabled":true}`))
	want(t, r, 200, "enable LAN")
	lan := r.body["lan"].(map[string]any)
	if lan["enabled"] != true || !strings.HasPrefix(lan["url"].(string), "http://127.0.0.1:") {
		t.Fatalf("LAN info: %s", r.raw)
	}
	lanURL := lan["url"].(string)
	// The LAN listener serves the same handler, auth included.
	resp, err := http.Get(lanURL + "/api/player")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("LAN listener without credentials: %d", resp.StatusCode)
	}

	r = exec(t, s, local("POST", "/api/remote/pairing", ""))
	want(t, r, 200, "start pairing")
	p := r.body["pairing"].(map[string]any)
	code, _ := p["code"].(string)
	url, _ := p["url"].(string)
	if len(code) != 6 || p["active"] != true {
		t.Fatalf("pairing info: %s", r.raw)
	}
	if url != lanURL+RemotePath+"#code="+code || strings.Contains(url, "?") {
		t.Fatalf("the pairing URL must carry the code in the fragment only: %q", url)
	}
	if !strings.HasPrefix(p["qr"].(string), "data:image/png;base64,iVBOR") {
		t.Fatalf("qr is not a PNG data URL")
	}
	// GET shows the same code again (and changes nothing).
	if again := exec(t, s, local("GET", "/api/remote", "")).body["pairing"].(map[string]any); again["code"] != code {
		t.Fatalf("GET /api/remote changed the code")
	}

	want(t, exec(t, s, phone(lanPhone, "", "POST", "/api/pair", `{"code":"000000x"}`)), 401, "wrong code")
	want(t, exec(t, s, phone(lanPhone, "", "POST", "/api/pair", `{"code":"`+strings.Repeat("9", maxBody)+`"}`)), 413, "oversized body")
	r = exec(t, s, phone(lanPhone, "", "POST", "/api/pair", `{"code":"`+code+`"}`))
	want(t, r, 200, "pair")
	token := r.str("token")
	if token == "" || r.str("role") != "host" {
		t.Fatalf("pair answer: %s", r.raw)
	}
	want(t, exec(t, s, phone("192.168.1.51", "", "POST", "/api/pair", `{"code":"`+code+`"}`)), 401, "the code is single use")
	if p := exec(t, s, local("GET", "/api/remote", "")).body["pairing"].(map[string]any); p["active"] != false || p["code"] != "" {
		t.Fatalf("the used code is still on display")
	}

	// A paired device has the full API.
	want(t, exec(t, s, phone(lanPhone, token, "GET", "/api/player", "")), 200, "player as a paired host")
	want(t, exec(t, s, phone(lanPhone, token, "GET", "/api/settings", "")), 200, "settings as a paired host")
	want(t, exec(t, s, phone(lanPhone, token, "POST", "/api/party", `{"name":"x"}`)), 200, "party as a paired host")
	r = exec(t, s, phone(lanPhone, token, "GET", "/api/session", ""))
	if r.body["role"] != "host" || r.body["local"] != false {
		t.Fatalf("whoami: %s", r.raw)
	}

	r = exec(t, s, phone(lanPhone, token, "GET", "/api/remote/sessions", ""))
	want(t, r, 200, "list sessions")
	list := r.body["sessions"].([]any)
	if len(list) != 1 || strings.Contains(r.raw, token) {
		t.Fatalf("sessions: %s", r.raw)
	}
	sess := list[0].(map[string]any)
	if sess["current"] != true || sess["role"] != "host" || sess["remoteIp"] != lanPhone {
		t.Fatalf("session row: %v", sess)
	}

	want(t, exec(t, s, local("DELETE", "/api/remote/sessions/"+sess["id"].(string), "")), 200, "revoke")
	want(t, exec(t, s, phone(lanPhone, token, "GET", "/api/player", "")), 401, "revoked token")
	want(t, exec(t, s, local("DELETE", "/api/remote/sessions/"+sess["id"].(string), "")), 404, "revoke twice")

	// Turning LAN access off closes the listener and signs devices out.
	r = exec(t, s, local("POST", "/api/remote/pairing", ""))
	code = r.body["pairing"].(map[string]any)["code"].(string)
	token = exec(t, s, phone(lanPhone, "", "POST", "/api/pair", `{"code":"`+code+`"}`)).str("token")
	want(t, exec(t, s, phone(lanPhone, token, "GET", "/api/player", "")), 200, "second pairing")
	r = exec(t, s, local("POST", "/api/remote/lan", `{"enabled":false}`))
	want(t, r, 200, "disable LAN")
	if r.body["lan"].(map[string]any)["enabled"] != false || r.body["devices"] != float64(0) {
		t.Fatalf("after disabling: %s", r.raw)
	}
	want(t, exec(t, s, phone(lanPhone, token, "GET", "/api/player", "")), 401, "token after LAN was turned off")
	waitFor(t, "the LAN listener to close", func() bool {
		resp, err := http.Get(lanURL + "/")
		if err == nil {
			resp.Body.Close()
		}
		return err != nil
	})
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

	code := exec(t, s, local("POST", "/api/remote/pairing", "")).body["pairing"].(map[string]any)["code"].(string)
	token := exec(t, s, phone(lanPhone, "", "POST", "/api/pair", `{"code":"`+code+`"}`)).str("token")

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
	if n := s.Sessions().RevokeRole(websession.RoleHost); n != 1 {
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

// ---- party ----

func TestGuestFlowAndAllowlist(t *testing.T) {
	s, eng := newTestServer(t, func(c *Config) { c.GuestBurst = 500 }) // this test is one long burst
	want(t, exec(t, s, phone(lanPhone, "", "POST", "/api/party/join", `{"code":"ABCDEFGHJK","nick":"Ana"}`)), 401, "join without a party")

	code := startParty(t, s, `{"name":"  Friday‮  night ","rules":{"maxPendingPerGuest":2,"voteSkipMinVotes":2}}`)
	want(t, exec(t, s, local("POST", "/api/party", `{}`)), 409, "second party")

	r := exec(t, s, local("GET", "/api/party", ""))
	info := r.body["party"].(map[string]any)
	if info["name"] != "Friday night" {
		t.Fatalf("party name not cleaned: %q", info["name"])
	}
	rules := info["rules"].(map[string]any)
	if rules["maxPendingPerGuest"] != float64(2) || rules["votes"] != party.DefaultRules().Votes {
		t.Fatalf("rules patch must keep the defaults of absent keys: %v", rules)
	}
	if j := r.body["join"].(map[string]any); j["url"] != "" || j["qr"] != "" {
		t.Fatalf("no join URL while LAN access is off: %v", j)
	}
	want(t, exec(t, s, local("POST", "/api/remote/lan", `{"enabled":true}`)), 200, "enable LAN")
	j := exec(t, s, local("GET", "/api/party", "")).body["join"].(map[string]any)
	if u := j["url"].(string); !strings.HasSuffix(u, JoinPath+"#code="+code) || strings.Contains(u, "?") {
		t.Fatalf("join URL: %q", u)
	}
	if !strings.HasPrefix(j["qr"].(string), "data:image/png;base64,") {
		t.Fatal("no join QR")
	}

	want(t, exec(t, s, phone(lanPhone, "", "POST", "/api/party/join", `{"code":"WRONGWRONG","nick":"Ana"}`)), 401, "wrong join code")
	want(t, exec(t, s, phone(lanPhone, "", "POST", "/api/party/join", `{"code":"`+code+`","nick":"\u0000"}`)), 400, "bad nick")
	ana := joinParty(t, s, lanPhone, code, "Ana")
	bob := joinParty(t, s, "192.168.1.51", code, "Bob")

	// ---- what a guest may do ----
	r = exec(t, s, phone(lanPhone, ana, "GET", "/api/session", ""))
	if r.body["role"] != "guest" || r.body["nick"] != "Ana" {
		t.Fatalf("whoami: %s", r.raw)
	}
	r = exec(t, s, phone(lanPhone, ana, "GET", "/api/party/snapshot", ""))
	want(t, r, 200, "snapshot")
	if len(r.body["guests"].([]any)) != 2 || len(r.body["entries"].([]any)) != 0 {
		t.Fatalf("snapshot: %s", r.raw)
	}

	r = exec(t, s, phone(lanPhone, ana, "GET", "/api/party/search?q=hello", ""))
	want(t, r, 200, "search")
	tracks := r.body["tracks"].([]any)
	if len(tracks) != 2 || len(r.body) != 1 {
		t.Fatalf("a guest search returns tracks and nothing else: %s", r.raw)
	}
	first := tracks[0].(map[string]any)
	if first["id"] != "101" || first["title"] != "Song hello" || first["durationSec"] != float64(181) || first["artistId"] != nil || first["explicit"] != nil {
		t.Fatalf("search hit: %v", first)
	}
	second := tracks[1].(map[string]any)
	if len([]rune(second["title"].(string))) != maxTitleLen || second["coverUrl"] != nil {
		t.Fatalf("metadata must be bounded and the cover URL vetted: %v", second)
	}

	r = exec(t, s, phone(lanPhone, ana, "POST", "/api/party/proposals", `{"trackId":"101","title":"spoofed"}`))
	want(t, r, 200, "propose")
	entryID := r.str("entryId")
	snap := r.body["party"].(map[string]any)
	entry := snap["entries"].([]any)[0].(map[string]any)
	if entry["id"] != entryID || entry["yours"] != true || entry["score"] != float64(1) ||
		entry["track"].(map[string]any)["title"] != "Song hello" {
		t.Fatalf("entry after propose (metadata must come from the server): %v", entry)
	}
	want(t, exec(t, s, phone(lanPhone, ana, "POST", "/api/party/proposals", `{"trackId":"../1"}`)), 400, "bad track id")
	want(t, exec(t, s, phone(lanPhone, ana, "POST", "/api/party/proposals", `{"trackId":"404"}`)), 404, "unknown track")
	want(t, exec(t, s, phone(lanPhone, ana, "POST", "/api/party/proposals", `{"trackId":"555"}`)), 200, "propose by id (engine lookup)")
	r = exec(t, s, phone(lanPhone, ana, "POST", "/api/party/proposals", `{"trackId":"102"}`))
	want(t, r, 409, "third proposal over the limit")
	if r.str("error") != "limit_reached" {
		t.Fatalf("party error body: %s", r.raw)
	}

	// Bob votes: the snapshot changes for everybody.
	r = exec(t, s, phone("192.168.1.51", bob, "POST", "/api/party/entries/"+entryID+"/vote", `{"value":1}`))
	want(t, r, 200, "vote")
	want(t, exec(t, s, phone("192.168.1.51", bob, "POST", "/api/party/entries/"+entryID+"/vote", `{"value":2}`)), 400, "vote out of range")
	r = exec(t, s, phone(lanPhone, ana, "GET", "/api/party/snapshot", ""))
	for _, e := range r.body["entries"].([]any) {
		if e := e.(map[string]any); e["id"] == entryID && (e["score"] != float64(2) || e["upvotes"] != float64(2)) {
			t.Fatalf("score after Bob's vote: %v", e)
		}
	}
	// Bob cannot retract Ana's entry; Ana can retract her second one.
	want(t, exec(t, s, phone("192.168.1.51", bob, "DELETE", "/api/party/proposals/"+entryID, "")), 403, "retract somebody else's entry")
	var other string
	for _, e := range r.body["entries"].([]any) {
		if e := e.(map[string]any); e["id"] != entryID {
			other = e["id"].(string)
		}
	}
	// The coordinator pins the head of the pool as soon as it exists; a pinned
	// entry cannot be retracted, the other one can.
	r = exec(t, s, phone(lanPhone, ana, "DELETE", "/api/party/proposals/"+other, ""))
	if r.code != 200 && r.code != 403 {
		t.Fatalf("retract own entry: %d %s", r.code, r.raw)
	}

	// Vote-skip: two guests pass it (voteSkipMinVotes 2) and the engine skips.
	want(t, exec(t, s, phone(lanPhone, ana, "POST", "/api/party/skip", "")), 403, "skip vote with nothing playing")
	s.TrackStarted(track("900"))
	waitFor(t, "the party to learn what plays", func() bool {
		return exec(t, s, local("GET", "/api/party/snapshot", "")).body["nowPlaying"] != nil
	})
	_, _, before := eng.snapshot()
	want(t, exec(t, s, phone(lanPhone, ana, "POST", "/api/party/skip", "")), 200, "skip vote 1")
	r = exec(t, s, phone("192.168.1.51", bob, "POST", "/api/party/skip", ""))
	want(t, r, 200, "skip vote 2")
	if r.body["passed"] != true {
		t.Fatalf("skip tally: %s", r.raw)
	}
	waitFor(t, "the engine to skip", func() bool { _, _, n := eng.snapshot(); return n > before })

	// Nothing a guest receives names a session.
	ids := map[string]bool{}
	for _, sess := range s.Sessions().Sessions() {
		ids[sess.ID] = true
	}
	all := exec(t, s, phone(lanPhone, ana, "GET", "/api/party/snapshot", "")).raw
	for id := range ids {
		if strings.Contains(all, id) {
			t.Fatalf("a session id leaked into a guest snapshot")
		}
	}
	if strings.Contains(all, "192.168.1.") || strings.Contains(all, code) {
		t.Fatalf("an address or the join code leaked into a guest snapshot: %s", all)
	}

	// ---- what a guest may not do ----
	for _, c := range []call{
		{method: "GET", path: "/api/auth/status"},
		{method: "POST", path: "/api/auth/login", body: `{"arl":"x"}`},
		{method: "POST", path: "/api/auth/logout"},
		{method: "GET", path: "/api/settings"},
		{method: "PATCH", path: "/api/settings", body: `{"quality":0}`},
		{method: "GET", path: "/api/eq"},
		{method: "GET", path: "/api/audio/devices"},
		{method: "GET", path: "/api/library/tracks"},
		{method: "PUT", path: "/api/library/tracks/1"},
		{method: "GET", path: "/api/library/playlists"},
		{method: "GET", path: "/api/library/podcasts"},
		{method: "PUT", path: "/api/library/podcasts/1"},
		{method: "DELETE", path: "/api/library/podcasts/1"},
		{method: "GET", path: "/api/podcast/1"},
		{method: "GET", path: "/api/podcasts/popular"},
		{method: "GET", path: "/api/podcasts/latest"},
		{method: "GET", path: "/api/podcasts/progress"},
		{method: "POST", path: "/api/playlists", body: `{"title":"x"}`},
		{method: "GET", path: "/api/history"},
		{method: "GET", path: "/api/history/stats"},
		{method: "POST", path: "/api/downloads/track/1"},
		{method: "GET", path: "/api/player"},
		{method: "POST", path: "/api/player/play", body: `{"trackId":"1"}`},
		{method: "POST", path: "/api/player/next"},
		{method: "POST", path: "/api/player/pause"},
		{method: "POST", path: "/api/player/volume", body: `{"volume":1}`},
		{method: "GET", path: "/api/queue"},
		{method: "DELETE", path: "/api/queue"},
		{method: "POST", path: "/api/queue/add", body: `{"trackId":"1"}`},
		{method: "GET", path: "/api/events"},
		{method: "GET", path: "/api/state"},
		{method: "GET", path: "/api/search?q=x"},
		{method: "GET", path: "/api/home"},
		{method: "GET", path: "/api/flow"},
		{method: "GET", path: "/api/version"},
		{method: "GET", path: "/api/remote"},
		{method: "POST", path: "/api/remote/lan", body: `{"enabled":false}`},
		{method: "POST", path: "/api/remote/pairing"},
		{method: "GET", path: "/api/remote/sessions"},
		{method: "DELETE", path: "/api/remote/sessions"},
		{method: "GET", path: "/api/party"},
		{method: "POST", path: "/api/party", body: `{}`},
		{method: "DELETE", path: "/api/party"},
		{method: "GET", path: "/api/party/rules"},
		{method: "PATCH", path: "/api/party/rules", body: `{"voteSkip":false}`},
		{method: "POST", path: "/api/party/guests/g2/kick"},
		{method: "POST", path: "/api/party/guests/g2/ban"},
		{method: "DELETE", path: "/api/party/entries/" + entryID},
		{method: "POST", path: "/api/party/entries/" + entryID + "/promote"},
		{method: "POST", path: "/api/party/entries/" + entryID + "/move", body: `{"index":0}`},
		{method: "GET", path: "/api/party/snapshot/"},  // trailing slash
		{method: "GET", path: "/api/party/%73napshot"}, // escaped letter
		{method: "GET", path: "/api/party/./snapshot"}, // dot segment
		{method: "POST", path: "/api/party/snapshot"},  // wrong method
		{method: "GET", path: "/api/party/snapshot/../../player"},
		{method: "GET", path: "/api/nope"},
	} {
		c.lan, c.token = lanPhone, ana
		if r := exec(t, s, c); r.code != 403 {
			t.Errorf("guest %s %s: %d, want 403 (%s)", c.method, c.path, r.code, r.raw)
		}
	}

	// Leaving ends the session and takes the guest out of the party.
	want(t, exec(t, s, phone("192.168.1.51", bob, "DELETE", "/api/session", "")), 200, "leave")
	want(t, exec(t, s, phone("192.168.1.51", bob, "GET", "/api/party/snapshot", "")), 401, "token after leaving")
	if n := len(exec(t, s, local("GET", "/api/party/snapshot", "")).body["guests"].([]any)); n != 1 {
		t.Fatalf("%d guests after one left", n)
	}

	// Ending the party signs the remaining guest out.
	want(t, exec(t, s, local("DELETE", "/api/party", "")), 200, "end party")
	want(t, exec(t, s, phone(lanPhone, ana, "GET", "/api/party/snapshot", "")), 401, "guest token after the party")
	want(t, exec(t, s, local("GET", "/api/party/snapshot", "")), 404, "snapshot without a party")
	if r := exec(t, s, local("GET", "/api/party", "")); r.body["active"] != false {
		t.Fatalf("party info after the end: %s", r.raw)
	}
	want(t, exec(t, s, phone(lanPhone, "", "POST", "/api/party/join", `{"code":"`+code+`","nick":"Ana"}`)), 401, "join code after the party")
}

func TestGuestSearchIsRateLimited(t *testing.T) {
	s, eng := newTestServer(t, nil)
	code := startParty(t, s, "")
	ana := joinParty(t, s, lanPhone, code, "Ana")
	limited := 0
	for i := 0; i < 6; i++ {
		r := exec(t, s, phone(lanPhone, ana, "GET", "/api/party/search?q=a", ""))
		if r.code == 429 {
			limited++
			if r.header.Get("Retry-After") == "" {
				t.Fatal("429 without Retry-After")
			}
		}
	}
	if limited < 2 || eng.searches > 4 {
		t.Fatalf("6 searches in a row: %d limited, %d reached the engine", limited, eng.searches)
	}
	// The host is not limited.
	for i := 0; i < 6; i++ {
		want(t, exec(t, s, local("GET", "/api/party/search?q=a", "")), 200, "host search")
	}
}

func TestRequestLimiters(t *testing.T) {
	s, _ := newTestServer(t, func(c *Config) { c.GuestBurst, c.AnonBurst = 4, 3 })
	code := startParty(t, s, "")
	ana := joinParty(t, s, lanPhone, code, "Ana") // 1 anonymous request from lanPhone
	count := func(c call, n int) (limited int) {
		for i := 0; i < n; i++ {
			if exec(t, s, c).code == 429 {
				limited++
			}
		}
		return limited
	}
	if n := count(phone(lanPhone, ana, "GET", "/api/party/snapshot", ""), 8); n < 3 {
		t.Fatalf("guest flood: only %d of 8 limited", n)
	}
	// Anonymous callers are counted per address, apart from the guests.
	if n := count(phone("192.168.1.99", "", "POST", "/api/pair", `{"code":"000000"}`), 8); n < 4 {
		t.Fatalf("anonymous flood: only %d of 8 limited", n)
	}
	// The owner is never limited.
	if n := count(local("GET", "/api/party/snapshot", ""), 30); n != 0 {
		t.Fatalf("the host was limited %d times", n)
	}
}

func TestHostModeratesTheParty(t *testing.T) {
	s, eng := newTestServer(t, nil)
	eng.failNext = errors.New("engine not ready") // keep the pool unpinned so the order is all the host's
	code := startParty(t, s, `{"rules":{"takeTurns":false,"votes":false}}`)
	ana := joinParty(t, s, lanPhone, code, "Ana")

	var ids []string
	for _, tid := range []string{"1", "2", "3"} {
		r := exec(t, s, phone(lanPhone, ana, "POST", "/api/party/proposals", `{"trackId":"`+tid+`"}`))
		want(t, r, 200, "propose "+tid)
		ids = append(ids, r.str("entryId"))
	}
	order := func() string {
		var out []string
		for _, e := range exec(t, s, local("GET", "/api/party/snapshot", "")).body["entries"].([]any) {
			out = append(out, e.(map[string]any)["track"].(map[string]any)["id"].(string))
		}
		return strings.Join(out, ",")
	}
	want(t, exec(t, s, local("POST", "/api/party/entries/"+ids[2]+"/promote", "")), 200, "promote")
	if got := order(); !strings.HasPrefix(got, "3,") && !strings.HasPrefix(got, "1,3") {
		t.Fatalf("order after promote: %s", got)
	}
	want(t, exec(t, s, local("POST", "/api/party/entries/"+ids[1]+"/move", `{"index":0}`)), 200, "move")
	want(t, exec(t, s, local("POST", "/api/party/entries/"+ids[1]+"/move", `{}`)), 400, "move without an index")
	want(t, exec(t, s, local("DELETE", "/api/party/entries/"+ids[0], "")), 200, "remove")
	want(t, exec(t, s, local("DELETE", "/api/party/entries/"+ids[0], "")), 404, "remove twice")
	if got := order(); strings.Contains(got, "1") || len(strings.Split(got, ",")) != 2 {
		t.Fatalf("order after remove: %s", got)
	}

	r := exec(t, s, local("PATCH", "/api/party/rules", `{"voteSkip":false}`))
	want(t, r, 200, "patch rules")
	if r.body["voteSkip"] != false || r.body["takeTurns"] != false {
		t.Fatalf("rules after patch: %s", r.raw)
	}
	if r := exec(t, s, local("GET", "/api/party/rules", "")); r.body["voteSkip"] != false {
		t.Fatalf("get rules: %s", r.raw)
	}
	want(t, exec(t, s, local("PATCH", "/api/party/rules", `{"maxPendingPerGuest":-1}`)), 400, "rule out of range")
	want(t, exec(t, s, local("PATCH", "/api/party/rules", `[1]`)), 400, "rules that are not an object")
	want(t, exec(t, s, phone(lanPhone, ana, "POST", "/api/party/skip", "")), 403, "skip while the rule is off")
}

func TestKickClosesTheGuestStreamAndBanKeepsThemOut(t *testing.T) {
	s, _ := newTestServer(t, nil)
	ts := httptest.NewServer(s)
	defer ts.Close()
	code := startParty(t, s, "")

	// Over a real connection: join, mint a ticket, open the stream.
	r := postJSON(t, ts.URL+"/api/party/join", "", `{"code":"`+code+`","nick":"Ana"}`)
	want(t, r, 200, "join over HTTP")
	ana := r.str("token")
	want(t, postJSON(t, ts.URL+"/api/party/proposals", ana, `{"trackId":"7"}`), 200, "propose")
	ticket := postJSON(t, ts.URL+"/api/sse-ticket", ana, "").str("ticket")
	resp, br := openStream(t, context.Background(), ts.URL+"/api/party/events?ticket="+ticket, "")
	if resp.StatusCode != 200 {
		t.Fatalf("party stream: %d", resp.StatusCode)
	}
	ev, data := nextEvent(br)
	if ev != "party" || !strings.Contains(data, `"nick":"Ana"`) {
		t.Fatalf("first event: %q %s", ev, data)
	}
	if resp2, _ := openStream(t, context.Background(), ts.URL+"/api/party/events?ticket="+ticket, ""); resp2.StatusCode != 401 {
		t.Fatalf("party ticket worked twice: %d", resp2.StatusCode)
	}

	// The host kicks by public id.
	guests := exec(t, s, local("GET", "/api/party/snapshot", "")).body["guests"].([]any)
	pub := guests[0].(map[string]any)["id"].(string)
	for _, sess := range s.Sessions().Sessions() {
		if sess.ID == pub {
			t.Fatal("the public guest id is the session id")
		}
		want(t, exec(t, s, local("POST", "/api/party/guests/"+sess.ID+"/kick", "")), 404, "kick by session id")
	}
	r = exec(t, s, local("POST", "/api/party/guests/"+pub+"/kick", ""))
	want(t, r, 200, "kick")
	if len(r.body["guests"].([]any)) != 0 || len(r.body["entries"].([]any)) != 0 {
		t.Fatalf("a kicked guest and their proposals must be gone: %s", r.raw)
	}
	closed := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, br)
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("the kicked guest's stream stayed open")
	}
	want(t, postJSON(t, ts.URL+"/api/party/snapshot", ana, ""), 401, "kicked token")
	want(t, exec(t, s, local("POST", "/api/party/guests/"+pub+"/kick", "")), 404, "kick twice")

	// A kicked guest may come back; a banned address may not.
	eve := joinParty(t, s, "192.168.1.66", code, "Eve")
	eve2 := joinParty(t, s, "192.168.1.66", code, "Eve too")
	want(t, exec(t, s, phone("192.168.1.66", eve2, "POST", "/api/party/proposals", `{"trackId":"8"}`)), 200, "propose")
	var evePub string
	for _, g := range exec(t, s, local("GET", "/api/party/snapshot", "")).body["guests"].([]any) {
		if g := g.(map[string]any); g["nick"] == "Eve" {
			evePub = g["id"].(string)
		}
	}
	r = exec(t, s, local("POST", "/api/party/guests/"+evePub+"/ban", ""))
	want(t, r, 200, "ban")
	if len(r.body["guests"].([]any)) != 0 || len(r.body["entries"].([]any)) != 0 {
		t.Fatalf("a ban takes every session of the address and their proposals: %s", r.raw)
	}
	want(t, exec(t, s, phone("192.168.1.66", eve, "GET", "/api/party/snapshot", "")), 401, "banned token")
	want(t, exec(t, s, phone("192.168.1.66", eve2, "GET", "/api/party/snapshot", "")), 401, "second token of the banned address")
	want(t, exec(t, s, phone("192.168.1.66", "", "POST", "/api/party/join", `{"code":"`+code+`","nick":"Eve"}`)), 403, "banned address joins again")
	if b := exec(t, s, local("GET", "/api/party", "")).body["banned"].([]any); len(b) != 1 || b[0].(map[string]any)["address"] != "192.168.1.66" {
		t.Fatalf("ban list: %v", b)
	}
}

// ---- coordinator ----

func track(id string) party.Track { return party.Track{ID: id, Title: "T" + id} }

func TestCoordinatorPinsAndPops(t *testing.T) {
	eng := newFakeEngine()
	eng.queue, eng.idx, eng.playing = []string{"h1", "h2"}, 0, true // the host's own queue, playing h1
	var skips int
	var c *Coordinator
	p := party.New("p", "n", party.DefaultRules(), party.Options{OnSkip: func() { skips++; c.Skip() }})
	c = NewCoordinator(p, eng, nil, t.Logf)
	eng.started = c.TrackStarted
	_ = p.JoinDevice("a", "Ana", "")
	_ = p.JoinDevice("b", "Bob", "")

	c.Sync() // empty pool: nothing to do
	if q, _, n := eng.snapshot(); strings.Join(q, ",") != "h1,h2" || n != 0 {
		t.Fatalf("an empty party touched the queue: %v", q)
	}

	e1, _ := p.Propose("a", track("10"))
	e2, _ := p.Propose("b", track("20"))
	c.Sync()
	if q, _, n := eng.snapshot(); strings.Join(q, ",") != "h1,10,h2" || n != 0 {
		t.Fatalf("the first entry must become the next row without interrupting playback: %v (%d nexts)", q, n)
	}
	if snap := p.Snapshot(party.HostID); !snap.Entries[0].Pinned || snap.Entries[0].ID != e1.ID {
		t.Fatalf("the queued entry is not pinned: %+v", snap.Entries)
	}
	c.Sync() // idempotent
	if q, _, _ := eng.snapshot(); strings.Join(q, ",") != "h1,10,h2" {
		t.Fatalf("a second pass changed the queue: %v", q)
	}

	// The track starts (natural advance): popped, reported, the next one pinned.
	_ = eng.Next()
	c.Sync()
	snap := p.Snapshot(party.HostID)
	if snap.NowPlaying == nil || snap.NowPlaying.EntryID != e1.ID || snap.NowPlaying.Track.ID != "10" || snap.NowPlaying.PlayID == "" {
		t.Fatalf("now playing after the entry started: %+v", snap.NowPlaying)
	}
	if len(snap.Entries) != 1 || snap.Entries[0].ID != e2.ID || !snap.Entries[0].Pinned {
		t.Fatalf("pool after the pop: %+v", snap.Entries)
	}
	if q, _, _ := eng.snapshot(); strings.Join(q, ",") != "h1,10,20,h2" {
		t.Fatalf("queue after the pop: %v", q)
	}
	firstPlay := snap.NowPlaying.PlayID

	// The host removes the queued entry: it leaves the engine queue too.
	_ = p.Remove(e2.ID)
	c.Sync()
	if q, _, _ := eng.snapshot(); strings.Join(q, ",") != "h1,10,h2" || len(eng.unqueued) != 1 || eng.unqueued[0] != "20" {
		t.Fatalf("queue after the host removed the pinned entry: %v (unqueued %v)", q, eng.unqueued)
	}

	// With an empty pool the host queue goes on; its tracks are reported too,
	// each with its own PlayID, even the same track twice in a row.
	_ = eng.Next()
	c.Sync()
	np := p.Snapshot(party.HostID).NowPlaying
	if np.Track.ID != "h2" || np.EntryID != "" || np.PlayID == firstPlay {
		t.Fatalf("host track report: %+v", np)
	}
	c.TrackStarted(track("h2"))
	c.Sync()
	if again := p.Snapshot(party.HostID).NowPlaying; again.PlayID == np.PlayID {
		t.Fatal("two plays share a PlayID")
	}

	// A passed skip vote skips.
	e3, _ := p.Propose("a", track("30"))
	c.Sync()
	_, _ = p.VoteSkip("a")
	if st, _ := p.VoteSkip("b"); !st.Passed || skips != 1 {
		t.Fatalf("skip vote: %+v (%d callbacks)", st, skips)
	}
	_, _, before := eng.snapshot()
	c.Sync()
	if _, _, n := eng.snapshot(); n != before+1 {
		t.Fatalf("the skip did not reach the engine")
	}
	c.Sync()
	if np := p.Snapshot(party.HostID).NowPlaying; np.EntryID != e3.ID {
		t.Fatalf("after the skip the party entry must be playing: %+v", np)
	}

	// Stop: the queue is left alone and later events are ignored.
	q0, _, n0 := eng.snapshot()
	_, _ = p.Propose("b", track("40"))
	c.Stop()
	c.Sync()
	if q, _, n := eng.snapshot(); strings.Join(q, ",") != strings.Join(q0, ",") || n != n0 {
		t.Fatalf("a stopped coordinator touched the queue: %v", q)
	}
}

func TestCoordinatorStartsASilentPlayerAndFillsFromFlow(t *testing.T) {
	eng := newFakeEngine() // empty queue, nothing playing
	rules := party.DefaultRules()
	rules.FlowFill = true
	p := party.New("p", "n", rules, party.Options{})
	c := NewCoordinator(p, eng, nil, t.Logf)
	eng.started = c.TrackStarted
	_ = p.JoinDevice("a", "Ana", "")

	// Empty pool + FlowFill: the queue is topped up and playback starts.
	eng.flowIDs = []string{"f1", "f2"}
	c.Sync()
	c.Sync()
	if q, idx, _ := eng.snapshot(); strings.Join(q, ",") != "f1,f2" || idx != 0 {
		t.Fatalf("flow fill: %v at %d", q, idx)
	}
	if np := p.Snapshot(party.HostID).NowPlaying; np == nil || !np.FromFlow || np.Track.ID != "f1" {
		t.Fatalf("flow track report: %+v", np)
	}
	c.Sync() // a row follows the cursor: no second batch
	if q, _, _ := eng.snapshot(); len(q) != 2 {
		t.Fatalf("flow appended twice: %v", q)
	}

	// A proposal goes in front of the Flow tracks.
	e, _ := p.Propose("a", track("10"))
	c.Sync()
	if q, _, _ := eng.snapshot(); strings.Join(q, ",") != "f1,10,f2" {
		t.Fatalf("queue with a proposal: %v", q)
	}
	_ = eng.Next()
	c.Sync()
	if np := p.Snapshot(party.HostID).NowPlaying; np.EntryID != e.ID || np.FromFlow {
		t.Fatalf("entry report: %+v", np)
	}

	// An engine failure is retried later, not in a loop.
	eng2 := newFakeEngine()
	eng2.failNext = errors.New("not signed in")
	now := time.Unix(1000, 0)
	p2 := party.New("p2", "n", party.DefaultRules(), party.Options{})
	c2 := NewCoordinator(p2, eng2, func() time.Time { return now }, t.Logf)
	_ = p2.JoinDevice("a", "Ana", "")
	_, _ = p2.Propose("a", track("1"))
	c2.Sync()
	eng2.mu.Lock()
	eng2.failNext = nil
	eng2.mu.Unlock()
	c2.Sync()
	if q, _, _ := eng2.snapshot(); len(q) != 0 {
		t.Fatalf("retried before the back-off: %v", q)
	}
	now = now.Add(coordRetry)
	c2.Sync()
	if q, idx, n := eng2.snapshot(); strings.Join(q, ",") != "1" || idx != 0 || n != 1 {
		t.Fatalf("after the back-off the entry must be queued and started: %v at %d (%d nexts)", q, idx, n)
	}
}

func TestPartyDrivesTheEngineThroughTheServer(t *testing.T) {
	s, eng := newTestServer(t, nil)
	eng.started = s.TrackStarted
	code := startParty(t, s, "")
	ana := joinParty(t, s, lanPhone, code, "Ana")

	r := exec(t, s, phone(lanPhone, ana, "POST", "/api/party/proposals", `{"trackId":"77"}`))
	want(t, r, 200, "propose")
	entryID := r.str("entryId")
	// Nothing was playing: the coordinator queues the entry and starts it.
	waitFor(t, "the proposal to start playing", func() bool {
		np, _ := exec(t, s, local("GET", "/api/party/snapshot", "")).body["nowPlaying"].(map[string]any)
		return np != nil && np["entryId"] == entryID && np["playId"] != ""
	})
	if q, idx, _ := eng.snapshot(); strings.Join(q, ",") != "77" || idx != 0 {
		t.Fatalf("engine queue: %v at %d", q, idx)
	}

	// After the party the queue is nobody's but the host's again.
	want(t, exec(t, s, local("DELETE", "/api/party", "")), 200, "end")
	s.TrackStarted(track("99"))
	s.Notify()
	time.Sleep(20 * time.Millisecond)
	if q, _, _ := eng.snapshot(); strings.Join(q, ",") != "77" {
		t.Fatalf("queue touched after the party: %v", q)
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
	for _, p := range []string{RemotePath, JoinPath, "/library/playlists", "/assets", "/assets/"} {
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

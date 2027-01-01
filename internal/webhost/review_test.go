package webhost

import (
	"context"
	"encoding/json"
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

	"github.com/Cycl0o0/OpenDeezer/v3/internal/websession"
)

// Regression tests for the security review of the token and stream work.

var asLocal = map[string]string{websession.DefaultClientHeader: "1"}

// A credential cannot take the event streams the desktop UI needs: four per
// token or session, and a share of the total that leaves the rest to it.
func TestEventStreamCaps(t *testing.T) {
	s, _ := newStreamServer(t, nil)
	ts := httptest.NewServer(s)
	defer ts.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	open := func(ctx context.Context, token string) *http.Response {
		resp, _ := openStream(t, ctx, ts.URL+"/api/events", token)
		return resp
	}
	fill := func(who, token string, n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			if resp := open(ctx, token); resp.StatusCode != 200 {
				t.Fatalf("%s, stream %d: %d", who, i+1, resp.StatusCode)
			}
		}
	}
	refused := func(who, token string) {
		t.Helper()
		resp := open(ctx, token)
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 503 || resp.Header.Get("Retry-After") == "" || !strings.Contains(string(body), "too many event streams") {
			t.Fatalf("%s: %d %s", who, resp.StatusCode, body)
		}
	}

	_, a := mintToken(t, s, "a")
	oneCtx, closeOne := context.WithCancel(ctx)
	if resp := open(oneCtx, a); resp.StatusCode != 200 {
		t.Fatalf("first stream: %d", resp.StatusCode)
	}
	fill("token a", a, maxEventStreamsPerCaller-1)
	refused("token a, one too many", a)
	// Somebody else's allowance is their own: another token, a joined device.
	_, b := mintToken(t, s, "b")
	fill("token b", b, maxEventStreamsPerCaller)
	device := joinDevice(t, s, lanPhone)
	fill("a joined device", device, maxEventStreamsPerCaller)
	refused("a joined device, one too many", device)
	// Another device has its own four.
	fill("a second device", joinDevice(t, s, "192.168.1.51"), maxEventStreamsPerCaller)
	// A closed stream gives its slot back.
	closeOne()
	waitFor(t, "the slot of a closed stream", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.eventsBy["t:"+tokenIDOf(t, s, a)] == maxEventStreamsPerCaller-1
	})
	fill("token a after closing one", a, 1)

	// Remote callers together stop short of the engine's cap...
	open3 := 4 * maxEventStreamsPerCaller
	for i := 0; open3 < maxRemoteEventStreams; i++ {
		_, tk := mintToken(t, s, fmt.Sprintf("filler %d", i))
		fill("a filler token", tk, maxEventStreamsPerCaller)
		open3 += maxEventStreamsPerCaller
	}
	_, late := mintToken(t, s, "late")
	refused("a token when remote callers hold their share", late)
	// ...and what is left is the desktop UI's, whatever they do.
	for i := 0; i < maxEventStreams-maxRemoteEventStreams; i++ {
		ticket := exec(t, s, local("POST", "/api/sse-ticket", "")).str("ticket")
		resp, _ := openStream(t, ctx, ts.URL+"/api/events?ticket="+ticket, "")
		if resp.StatusCode != 200 {
			t.Fatalf("desktop UI stream %d with every remote slot taken: %d", i+1, resp.StatusCode)
		}
	}
}

// The token list says which integration is following the player right now
// (an open event stream), so the desktop UI can tell whether Home Assistant
// is there to drive the ambient lights.
func TestTokenListConnected(t *testing.T) {
	s, _ := newStreamServer(t, nil)
	ts := httptest.NewServer(s)
	defer ts.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	id, secret := mintToken(t, s, "Home Assistant")
	mintToken(t, s, "idle")
	connected := func() map[string]bool {
		out := map[string]bool{}
		r := exec(t, s, local("GET", "/api/remote/tokens", ""))
		for _, tk := range r.body["tokens"].([]any) {
			m := tk.(map[string]any)
			on, ok := m["connected"].(bool)
			if !ok {
				t.Fatalf("token without connected: %v", m)
			}
			out[m["id"].(string)] = on
		}
		return out
	}
	for tid, on := range connected() {
		if on {
			t.Fatalf("%s connected before any stream", tid)
		}
	}
	streamCtx, closeStream := context.WithCancel(ctx)
	if resp, _ := openStream(t, streamCtx, ts.URL+"/api/events", secret); resp.StatusCode != 200 {
		t.Fatalf("stream: %d", resp.StatusCode)
	}
	got := connected()
	if !got[id] || len(got) != 2 {
		t.Fatalf("with a stream open: %v", got)
	}
	for tid, on := range got {
		if tid != id && on {
			t.Fatalf("the idle token shows connected: %v", got)
		}
	}
	closeStream()
	waitFor(t, "the closed stream to count", func() bool { return !connected()[id] })
}

func tokenIDOf(t *testing.T, s *Server, token string) string {
	t.Helper()
	return exec(t, s, call{method: "GET", path: "/api/session", token: token}).str("tokenId")
}

// Tracks the engine has not resolved are paid for from a small budget per
// credential, HEAD included, so a stream token cannot make the owner's account
// resolve one track after another.
func TestStreamResolveBudget(t *testing.T) {
	now := time.Now()
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	s, eng := newStreamServer(t, func(c *Config, _ *streamEngine) { c.Sessions.Clock = clock })
	_, token := mintToken(t, s, "speakers", ScopeStream)
	_, other := mintToken(t, s, "other", ScopeStream)

	for i := 0; i < resolveBurst; i++ {
		if rr := fetch(s, "HEAD", fmt.Sprintf("/api/stream/%d", 1000+i), lanPhone, withToken(token)); rr.Code != 200 {
			t.Fatalf("resolve %d: %d", i, rr.Code)
		}
	}
	for _, method := range []string{"HEAD", "GET"} {
		rr := fetch(s, method, "/api/stream/2000", lanPhone, withToken(token))
		if rr.Code != 429 || rr.Header().Get("Retry-After") == "" {
			t.Fatalf("%s past the budget: %d", method, rr.Code)
		}
	}
	if n := len(eng.asked()); n != resolveBurst {
		t.Fatalf("the engine was asked %d times, want %d", n, resolveBurst)
	}
	// What is resolved already costs nothing: a player's probes and ranges.
	for i := 0; i < 20; i++ {
		if rr := fetch(s, "GET", "/api/stream/1000", lanPhone, withToken(token, "Range", "bytes=0-9")); rr.Code != 206 {
			t.Fatalf("a resolved track with the budget spent: %d", rr.Code)
		}
	}
	// A URL the token signed is the token's budget too. Signing asks nobody.
	signed := exec(t, s, phone(lanPhone, token, "POST", "/api/stream-url", `{"trackId":"2001"}`))
	want(t, signed, 200, "sign with the budget spent")
	if rr := fetch(s, "GET", signed.str("path"), "192.168.1.80", nil); rr.Code != 429 {
		t.Fatalf("a signed URL past its token's budget: %d", rr.Code)
	}
	// Other credentials have their own, and the desktop UI has no limit.
	if rr := fetch(s, "HEAD", "/api/stream/2002", lanPhone, withToken(other)); rr.Code != 200 {
		t.Fatalf("another token: %d", rr.Code)
	}
	for i := 0; i < resolveBurst+5; i++ {
		if rr := fetch(s, "HEAD", fmt.Sprintf("/api/stream/%d", 3000+i), "", asLocal); rr.Code != 200 {
			t.Fatalf("the desktop UI, resolve %d: %d", i, rr.Code)
		}
	}
	// The budget refills slowly.
	mu.Lock()
	now = now.Add(time.Duration(float64(time.Second)/resolvePerSecond) + time.Millisecond)
	mu.Unlock()
	if rr := fetch(s, "HEAD", "/api/stream/2000", lanPhone, withToken(token)); rr.Code != 200 {
		t.Fatalf("after the refill: %d", rr.Code)
	}
	if rr := fetch(s, "HEAD", "/api/stream/2003", lanPhone, withToken(token)); rr.Code != 429 {
		t.Fatalf("the refill was more than one: %d", rr.Code)
	}

	// An engine that will not queue another resolve is a 503 with Retry-After.
	eng.busy = true
	rr := fetch(s, "GET", "/api/stream/4000", "", asLocal)
	if rr.Code != 503 || rr.Header().Get("Retry-After") == "" || !strings.Contains(rr.Body.String(), "too_many_streams") {
		t.Fatalf("a busy engine: %d %s", rr.Code, rr.Body.String())
	}
}

// LAN access only comes back on the address it was kept on.
func TestKeepLANOnlyRestoresOnTheRememberedAddress(t *testing.T) {
	old := lanRestoreDelays
	lanRestoreDelays = []time.Duration{10 * time.Millisecond, 10 * time.Millisecond}
	t.Cleanup(func() { lanRestoreDelays = old })
	dir := t.TempDir()
	statePath := filepath.Join(dir, stateFileName)
	var listens atomic.Int32
	on := func(cands ...string) func(*Config, *streamEngine) {
		return func(c *Config, _ *streamEngine) {
			c.StateDir = dir
			c.LANAddr = "0.0.0.0:0" // no pinned address: the candidates decide
			c.Candidates = func() []string { return cands }
			c.Listen = func(string, string) (net.Listener, error) {
				listens.Add(1)
				return net.Listen("tcp", "127.0.0.1:0")
			}
		}
	}
	lanOf := func(s *Server) map[string]any {
		return exec(t, s, local("GET", "/api/remote", "")).body["lan"].(map[string]any)
	}
	remembered := func() string {
		raw, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatal(err)
		}
		var st remoteState
		if err := json.Unmarshal(raw, &st); err != nil {
			t.Fatal(err)
		}
		return st.LANAddr
	}

	// Home. Keep without naming an address remembers the one in use, never "".
	s1, _ := newStreamServer(t, on("192.168.1.10", "10.0.0.7"))
	if lan := lanOf(s1); lan["host"] != "" || lan["port"] != float64(0) || lan["keepAddr"] != "" {
		t.Fatalf("LAN off: %v", lan)
	}
	r := exec(t, s1, local("POST", "/api/remote/lan", `{"enabled":true,"keep":true}`))
	want(t, r, 200, "enable and keep")
	lan := r.body["lan"].(map[string]any)
	port, _ := lan["port"].(float64)
	if lan["host"] != "192.168.1.10" || port <= 0 || lan["url"] != fmt.Sprintf("http://192.168.1.10:%d", int(port)) ||
		lan["keepAddr"] != "192.168.1.10" || lan["restore"] != nil {
		t.Fatalf("after keep: %s", r.raw)
	}
	if got := remembered(); got != "192.168.1.10" {
		t.Fatalf("remembered address %q", got)
	}
	// Moving the listener moves what is remembered.
	r = exec(t, s1, local("POST", "/api/remote/lan", `{"enabled":true,"addr":"10.0.0.7"}`))
	if lan := r.body["lan"].(map[string]any); lan["host"] != "10.0.0.7" || lan["keepAddr"] != "10.0.0.7" || lan["keep"] != true {
		t.Fatalf("after moving: %s", r.raw)
	}
	// Switching joining on where LAN access is leaves both where they are.
	r = exec(t, s1, local("POST", "/api/remote/sync", `{"enabled":true,"addr":"10.0.0.7"}`))
	want(t, r, 200, "switch joining on")
	if lan := r.body["lan"].(map[string]any); lan["host"] != "10.0.0.7" || lan["keepAddr"] != "10.0.0.7" || lan["keep"] != true ||
		!strings.HasPrefix(fmt.Sprint(r.body["sync"].(map[string]any)["url"]), "http://10.0.0.7:") {
		t.Fatalf("after switching joining on: %v", r.body["lan"])
	}
	// A joined device can neither move the listener nor touch the setting.
	device := joinDevice(t, s1, lanPhone)
	for _, body := range []string{`{"enabled":true,"addr":"192.168.1.10"}`, `{"enabled":true,"keep":false}`, `{"enabled":false}`} {
		refusedForDevices(t, exec(t, s1, phone(lanPhone, device, "POST", "/api/remote/lan", body)), "a device sending "+body)
	}
	if lan := lanOf(s1); lan["enabled"] != true || lan["host"] != "10.0.0.7" || lan["keepAddr"] != "10.0.0.7" || lan["keep"] != true {
		t.Fatalf("after a device tried to move it: %v", lan)
	}
	if got := remembered(); got != "10.0.0.7" {
		t.Fatalf("remembered address after a device tried to move it %q", got)
	}
	// Switching joining on at another address moves the listener, and what is
	// remembered with it.
	r = exec(t, s1, local("POST", "/api/remote/sync", `{"enabled":true,"addr":"192.168.1.10"}`))
	if lan := r.body["lan"].(map[string]any); r.code != 200 || lan["host"] != "192.168.1.10" || lan["keepAddr"] != "192.168.1.10" {
		t.Fatalf("after joining moved the listener: %d %v", r.code, r.body["lan"])
	}
	want(t, exec(t, s1, local("POST", "/api/remote/lan", `{"enabled":true,"addr":"10.0.0.7"}`)), 200, "move away")
	want(t, exec(t, s1, local("POST", "/api/remote/lan", `{"enabled":true,"addr":"192.168.1.10"}`)), 200, "move back")
	if got := remembered(); got != "192.168.1.10" {
		t.Fatalf("remembered address after moving back %q", got)
	}
	s1.Close()

	// A cafe: the machine has an address, but not that one. Nothing listens,
	// and the UI is told why.
	before := listens.Load()
	s2, _ := newStreamServer(t, on("172.20.10.3"))
	if lan := lanOf(s2); lan["enabled"] != false || lan["keep"] != true ||
		(lan["restore"] != RestorePending && lan["restore"] != RestoreAddressMissing) {
		t.Fatalf("on another network, at startup: %v", lan)
	}
	waitFor(t, "the restore to give up", func() bool { return s2.lanInfo().Restore == RestoreAddressMissing })
	if lan := lanOf(s2); lan["enabled"] != false || !strings.Contains(fmt.Sprint(lan["error"]), "192.168.1.10") || lan["keepAddr"] != "192.168.1.10" {
		t.Fatalf("on another network: %v", lan)
	}
	if listens.Load() != before {
		t.Fatal("a listener was opened on a network that does not have the remembered address")
	}
	s2.Close()

	// Home again, with another adapter listed first: the remembered address
	// is the one used, not the default.
	s3, _ := newStreamServer(t, on("10.0.0.7", "192.168.1.10"))
	if lan := lanOf(s3); lan["enabled"] != true || lan["host"] != "192.168.1.10" || lan["restore"] != nil || lan["error"] != nil {
		t.Fatalf("back home: %v", lan)
	}
	s3.Close()

	// A setting stored without an address (an older state file) restores
	// nothing: there is no "default" network.
	raw, _ := os.ReadFile(statePath)
	var st map[string]any
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	st["lanAddr"] = ""
	raw, _ = json.Marshal(st)
	if err := os.WriteFile(statePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	before = listens.Load()
	s4, _ := newStreamServer(t, on("192.168.1.10"))
	if lan := lanOf(s4); lan["enabled"] != false || lan["keep"] != true || lan["restore"] != RestoreAddressUnknown || lan["error"] == nil {
		t.Fatalf("no remembered address: %v", lan)
	}
	time.Sleep(50 * time.Millisecond) // no retry is pending either
	if listens.Load() != before {
		t.Fatal("a listener was opened without a remembered address")
	}
	// Turning it on again settles it.
	r = exec(t, s4, local("POST", "/api/remote/lan", `{"enabled":true,"keep":true}`))
	if lan := r.body["lan"].(map[string]any); lan["enabled"] != true || lan["restore"] != nil || lan["error"] != nil || lan["keepAddr"] != "192.168.1.10" {
		t.Fatalf("after turning it on again: %s", r.raw)
	}
}

// A signed URL lasts as long as whoever signed it, and "sign everything out"
// and turning LAN access off end every one of them.
func TestSignedURLsEndWithWhoSignedThem(t *testing.T) {
	gate := make(chan struct{})
	s, eng := newStreamServer(t, func(_ *Config, e *streamEngine) { e.gate = gate })
	ts := httptest.NewServer(s)
	defer ts.Close()
	const speaker = "192.168.1.80"
	sign := func(c call) string {
		t.Helper()
		r := exec(t, s, c)
		want(t, r, 200, "sign")
		return r.str("path")
	}
	status := func(path string) int { return fetch(s, "HEAD", path, speaker, nil).Code }

	phoneA := joinDevice(t, s, lanPhone)
	phoneB := joinDevice(t, s, "192.168.1.51")
	idA, idB := sessionIDOf(t, s, lanPhone), sessionIDOf(t, s, "192.168.1.51")
	_, token := mintToken(t, s, "speakers", ScopeStream)

	urlA := sign(phone(lanPhone, phoneA, "POST", "/api/stream-url", `{"trackId":"1"}`))
	urlB := sign(phone("192.168.1.51", phoneB, "POST", "/api/stream-url", `{"trackId":"1"}`))
	urlToken := sign(phone(lanPhone, token, "POST", "/api/stream-url", `{"trackId":"1"}`))
	urlLocal := sign(local("POST", "/api/stream-url", `{"trackId":"1"}`))
	if !strings.Contains(urlA, "s="+idA) || !strings.Contains(urlB, "s="+idB) || strings.Contains(urlA, "t=") ||
		strings.Contains(urlToken, "s=") || strings.Contains(urlLocal, "s=") || strings.Contains(urlLocal, "t=") {
		t.Fatalf("who the URLs are bound to:\n%s\n%s\n%s\n%s", urlA, urlB, urlToken, urlLocal)
	}
	for _, u := range []string{urlA, urlB, urlToken, urlLocal} {
		if code := status(u); code != 200 {
			t.Fatalf("fresh URL %s: %d", u, code)
		}
	}
	// The binding is signed: it cannot be moved to a session that still lives
	// or dropped.
	for _, u := range []string{strings.Replace(urlA, "s="+idA, "s="+idB, 1), strings.Replace(urlA, "s="+idA+"&", "", 1)} {
		if code := status(u); code != 401 {
			t.Fatalf("a rebound URL %s: %d", u, code)
		}
	}
	// A URL a device signed is that track's audio and nothing else: it is not
	// the device's session.
	for _, rt := range [][2]string{{"GET", "/api/player"}, {"GET", "/api/session"}, {"GET", "/api/stream/2"}, {"POST", "/api/stream-url"}} {
		q := strings.Index(urlA, "?")
		if q < 0 {
			t.Fatalf("the signed URL has no query: %q", urlA)
		}
		target := rt[1] + urlA[q:]
		if rr := fetch(s, rt[0], target, speaker, nil); rr.Code != 401 {
			t.Fatalf("%s %s with the query of a device's signed URL: %d", rt[0], rt[1], rr.Code)
		}
	}

	// Revoking a device ends its URLs, a transfer in progress included, and
	// nobody else's.
	g := startGet(ts, urlA, "")
	waitFor(t, "the transfer to start", func() bool { return eng.active.Load() == 1 })
	want(t, exec(t, s, local("DELETE", "/api/remote/sessions/"+idA, "")), 200, "revoke phone A")
	g.wait(t)
	if len(g.body) >= len(eng.data) {
		t.Fatal("the transfer outlived the device that signed its URL")
	}
	if rr := fetch(s, "HEAD", urlA, speaker, nil); rr.Code != 401 || !strings.Contains(rr.Header().Get("Content-Type"), "json") {
		t.Fatalf("URL of a revoked device: %d", rr.Code)
	}
	for _, u := range []string{urlB, urlToken, urlLocal} {
		if code := status(u); code != 200 {
			t.Fatalf("somebody else's URL after revoking phone A: %d", code)
		}
	}

	// Signing every device out replaces the key: every URL is dead, new ones
	// work.
	want(t, exec(t, s, local("DELETE", "/api/remote/sessions", "")), 200, "revoke all")
	for _, u := range []string{urlB, urlToken, urlLocal} {
		if code := status(u); code != 401 {
			t.Fatalf("a URL after signing everything out: %d", code)
		}
	}
	urlToken = sign(phone(lanPhone, token, "POST", "/api/stream-url", `{"trackId":"1"}`))
	urlLocal = sign(local("POST", "/api/stream-url", `{"trackId":"1"}`))
	if status(urlToken) != 200 || status(urlLocal) != 200 {
		t.Fatal("URLs signed with the new key do not work")
	}
	// So does turning LAN access off.
	want(t, exec(t, s, local("POST", "/api/remote/lan", `{"enabled":true}`)), 200, "LAN on")
	want(t, exec(t, s, local("POST", "/api/remote/lan", `{"enabled":false}`)), 200, "LAN off")
	if status(urlToken) != 401 || status(urlLocal) != 401 {
		t.Fatal("URLs survived turning LAN access off")
	}
	close(gate)
}

// What an integration sees of the settings, and how much it may send.
func TestIntegrationSettingsAndBodyBound(t *testing.T) {
	s, _ := newStreamServer(t, nil)
	_, token := mintToken(t, s, "HA")

	r := exec(t, s, phone(lanPhone, token, "GET", "/api/settings", ""))
	want(t, r, 200, "settings as a token")
	if _, ok := r.body["downloadDir"]; ok || r.body["quality"] != float64(1) || len(r.body) != 9 {
		t.Fatalf("settings as a token: %s", r.raw)
	}
	if _, ok := r.body["audioDevice"]; ok {
		t.Fatalf("settings as a token: %s", r.raw)
	}
	// So does a joined device: the path and the audio device describe the
	// owner's machine. HEAD is no way around it.
	device := joinDevice(t, s, lanPhone)
	r = exec(t, s, phone(lanPhone, device, "GET", "/api/settings", ""))
	want(t, r, 200, "settings as a device")
	_, dir := r.body["downloadDir"]
	_, dev := r.body["audioDevice"]
	if dir || dev || r.body["quality"] != float64(1) || len(r.body) != 9 ||
		strings.Contains(r.raw, "owner") || strings.Contains(r.raw, "Users") {
		t.Fatalf("settings as a device: %s", r.raw)
	}
	if r := exec(t, s, phone(lanPhone, device, "HEAD", "/api/settings", "")); strings.Contains(r.raw, "owner") {
		t.Fatalf("HEAD settings as a device: %s", r.raw)
	}
	// Only the desktop UI gets all of it.
	r = exec(t, s, local("GET", "/api/settings", ""))
	if r.code != 200 || r.str("downloadDir") == "" || r.str("audioDevice") == "" || len(r.body) != 11 {
		t.Fatalf("settings as the owner: %d %s", r.code, r.raw)
	}

	// Bodies: 1 MiB for a token and for a device, by Content-Length and by
	// what is read.
	big := `{"tracks":"` + strings.Repeat("x", tokenMaxBody) + `"}`
	for who, credential := range map[string]string{"a token": token, "a device": device} {
		r = exec(t, s, phone(lanPhone, credential, "PUT", "/api/queue", big))
		if r.code != 413 || r.str("error") != "body_too_large" {
			t.Fatalf("a body over the bound from %s: %d %s", who, r.code, r.raw)
		}
		req := httptest.NewRequest("PUT", "http://"+lanHost+"/api/queue", io.NopCloser(strings.NewReader(big)))
		req.ContentLength = -1 // chunked: only reading it tells
		req.RemoteAddr = lanPhone + ":40000"
		req.Header.Set(websession.SessionHeader, credential)
		rr := httptest.NewRecorder()
		s.ServeHTTP(rr, req)
		if rr.Code != 400 || !strings.Contains(rr.Body.String(), "too large") {
			t.Fatalf("a chunked body over the bound from %s: %d %s", who, rr.Code, rr.Body.String())
		}
	}
}

func TestStreamURLNeedsDeezerAndNamesTheFormat(t *testing.T) {
	s, eng := newStreamServer(t, nil)
	_, token := mintToken(t, s, "speakers", ScopeStream)
	sign := func(body string) reply { return exec(t, s, phone(lanPhone, token, "POST", "/api/stream-url", body)) }

	// Not resolved yet: the format is the one asked for (the quality setting,
	// 1, when q is absent), and nobody was called to find out.
	for body, wantFormat := range map[string][2]string{
		`{"trackId":"7"}`:                {"MP3_320", "audio/mpeg"},
		`{"trackId":"7","q":0}`:          {"MP3_128", "audio/mpeg"},
		`{"trackId":"7","q":"mp3_320"}`:  {"MP3_320", "audio/mpeg"},
		`{"trackId":"7","q":"flac"}`:     {"FLAC", "audio/flac"},
		`{"trackId":"7","q":2,"x":true}`: {"FLAC", "audio/flac"},
	} {
		r := sign(body)
		if r.code != 200 || r.str("format") != wantFormat[0] || r.str("mime") != wantFormat[1] || r.str("formatSource") != "requested" {
			t.Fatalf("sign %s: %d %s", body, r.code, r.raw)
		}
	}
	if n := len(eng.asked()); n != 0 {
		t.Fatalf("signing asked the engine %d times", n)
	}
	// Once the engine resolved it, the format is what it really got: this
	// fake delivers MP3 320 when MP3 128 is asked for.
	if rr := fetch(s, "HEAD", "/api/stream/7?q=0", lanPhone, withToken(token)); rr.Code != 200 {
		t.Fatalf("HEAD: %d", rr.Code)
	}
	r := sign(`{"trackId":"7","q":0}`)
	if r.str("format") != "MP3_320" || r.str("mime") != "audio/mpeg" || r.str("formatSource") != "resolved" {
		t.Fatalf("sign a resolved track: %s", r.raw)
	}

	// Signed out of Deezer: no URL, for anybody.
	eng.loggedOut = true
	for _, c := range []call{
		phone(lanPhone, token, "POST", "/api/stream-url", `{"trackId":"7"}`),
		local("POST", "/api/stream-url", `{"trackId":"7"}`),
	} {
		r := exec(t, s, c)
		if r.code != 401 || r.str("error") != "not logged in" || r.str("url") != "" {
			t.Fatalf("sign while signed out: %d %s", r.code, r.raw)
		}
	}
	// A malformed request is still told so first.
	want(t, sign(`{"trackId":"../x"}`), 400, "a bad id while signed out")
}

func TestTrackAndHeaders(t *testing.T) {
	now := time.Now()
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	s, eng := newStreamServer(t, func(c *Config, e *streamEngine) {
		c.Sessions.Clock = clock
		track := func(artist string, ms int) map[string]any {
			return map[string]any{"id": "1", "name": "n", "artistLine": artist, "albumName": "Discovery",
				"artworkUrl": "https://cdn.example/album.jpg", "durationMs": ms}
		}
		e.lists = map[string]any{
			"album/302127":  map[string]any{"tracks": []any{track("Daft Punk, Romanthony", 320000), track("Daft Punk", 224000), track("Daft Punk", 212000)}},
			"playlist/908":  map[string]any{"tracks": []any{track("A", 1000), track("B", 2000)}},
			"playlist/1234": map[string]any{"tracks": []any{track("A", 1000)}},
			"library": map[string]any{"playlists": []any{
				map[string]any{"id": "908", "name": "Road trip", "owner": "Ana", "trackCount": 2, "artworkUrl": "https://cdn.example/pl.jpg"},
			}},
		}
	})
	_, control := mintToken(t, s, "control")
	_, stream := mintToken(t, s, "stream", ScopeStream)

	// A track, for both scopes and the owner. Found in what a search returned,
	// or looked up once and remembered.
	for _, c := range []call{
		phone(lanPhone, control, "GET", "/api/track/3135556", ""),
		phone(lanPhone, stream, "GET", "/api/track/3135556", ""),
		local("GET", "/api/track/3135556", ""),
	} {
		r := exec(t, s, c)
		if r.code != 200 || r.str("id") != "3135556" || r.str("title") != "Looked up 3135556" || len(r.body) != 6 {
			t.Fatalf("track: %d %s", r.code, r.raw)
		}
		for _, k := range []string{"artist", "album", "coverUrl", "durationMs"} {
			if _, ok := r.body[k]; !ok {
				t.Fatalf("track without %s: %s", k, r.raw)
			}
		}
	}
	// A joined device reads the same metadata.
	device := joinDevice(t, s, "192.168.1.60")
	for _, path := range []string{"/api/track/3135556", "/api/album/302127/header", "/api/playlist/908/header"} {
		want(t, exec(t, s, phone("192.168.1.60", device, "GET", path, "")), 200, path+" as a device")
	}
	s.mu.Lock()
	delete(s.meta, "album\x00302127") // the checks below count the engine's calls from scratch
	delete(s.meta, "playlist\x00908")
	s.mu.Unlock()
	r := exec(t, s, phone(lanPhone, control, "GET", "/api/track/404", ""))
	if r.code != 404 || r.str("error") != "no_such_track" {
		t.Fatalf("unknown track: %d %s", r.code, r.raw)
	}
	want(t, exec(t, s, phone(lanPhone, control, "GET", "/api/track/a.b", "")), 400, "a bad track id")

	// Album header: title and cover from the tracks, the artist most of them
	// are by, count and total duration.
	r = exec(t, s, phone(lanPhone, control, "GET", "/api/album/302127/header", ""))
	want(t, r, 200, "album header")
	if r.str("id") != "302127" || r.str("kind") != "album" || r.str("title") != "Discovery" || r.str("artist") != "Daft Punk" ||
		r.str("coverUrl") != "https://cdn.example/album.jpg" || r.body["trackCount"] != float64(3) ||
		r.body["durationMs"] != float64(756000) || len(r.body) != 7 {
		t.Fatalf("album header: %s", r.raw)
	}
	// Kept briefly: the second request asks nobody.
	calls := len(eng.asked())
	want(t, exec(t, s, phone(lanPhone, control, "GET", "/api/album/302127/header", "")), 200, "album header again")
	if len(eng.asked()) != calls {
		t.Fatal("a cached header went back to the engine")
	}
	mu.Lock()
	now = now.Add(metaTTL + time.Second)
	mu.Unlock()
	want(t, exec(t, s, phone(lanPhone, control, "GET", "/api/album/302127/header", "")), 200, "album header after the TTL")
	if len(eng.asked()) != calls+1 {
		t.Fatal("a header outlived its TTL")
	}

	// Playlist header: name, owner and picture from the library when the
	// playlist is in it; otherwise only what the tracks say.
	r = exec(t, s, phone(lanPhone, control, "GET", "/api/playlist/908/header", ""))
	if r.code != 200 || r.str("kind") != "playlist" || r.str("title") != "Road trip" || r.str("artist") != "Ana" ||
		r.str("coverUrl") != "https://cdn.example/pl.jpg" || r.body["trackCount"] != float64(2) || r.body["durationMs"] != float64(3000) {
		t.Fatalf("playlist header: %d %s", r.code, r.raw)
	}
	r = exec(t, s, phone(lanPhone, control, "GET", "/api/playlist/1234/header", ""))
	if r.code != 200 || r.str("title") != "" || r.str("artist") != "" || r.str("coverUrl") != "https://cdn.example/album.jpg" || r.body["trackCount"] != float64(1) {
		t.Fatalf("header of a playlist outside the library: %d %s", r.code, r.raw)
	}
	r = exec(t, s, phone(lanPhone, control, "GET", "/api/album/5/header", ""))
	if r.code != 404 || r.str("error") != "no_such_album" {
		t.Fatalf("an album without tracks: %d %s", r.code, r.raw)
	}
	// Headers are browsing: scope control, not stream.
	want(t, exec(t, s, phone(lanPhone, stream, "GET", "/api/album/302127/header", "")), 403, "album header with the stream scope")

	// Lookups nobody holds come out of the resolve budget.
	limited := 0
	for i := 0; i < resolveBurst+3; i++ {
		if r := exec(t, s, phone(lanPhone, stream, "GET", fmt.Sprintf("/api/track/%d", 70000+i), "")); r.code == 429 {
			limited++
		}
	}
	if limited != 3 { // 3135556 was held already when the stream token asked
		t.Fatalf("%d uncached lookups were limited, want 3", limited)
	}
	want(t, exec(t, s, phone(lanPhone, stream, "GET", "/api/track/3135556", "")), 200, "a cached track with the budget spent")

	// Signed out of Deezer.
	eng.loggedOut = true
	for _, path := range []string{"/api/track/999999", "/api/album/6/header", "/api/playlist/6/header"} {
		r := exec(t, s, local("GET", path, ""))
		if r.code != 401 || r.str("error") != "not logged in" {
			t.Fatalf("%s while signed out: %d %s", path, r.code, r.raw)
		}
	}
}

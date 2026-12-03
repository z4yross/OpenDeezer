package webhost

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/websession"
)

// fetch sends a request with arbitrary headers straight to the handler. ip ""
// is a loopback socket.
func fetch(s *Server, method, target, ip string, headers map[string]string) *httptest.ResponseRecorder {
	host, remote := "127.0.0.1:7655", "127.0.0.1:50000"
	if ip != "" {
		host, remote = lanHost, ip+":40000"
	}
	req := httptest.NewRequest(method, "http://"+host+target, nil)
	req.RemoteAddr = remote
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	s.ServeHTTP(rr, req)
	return rr
}

func withToken(token string, more ...string) map[string]string {
	h := map[string]string{websession.SessionHeader: token}
	for i := 0; i+1 < len(more); i += 2 {
		h[more[i]] = more[i+1]
	}
	return h
}

func TestStreamServesTheFile(t *testing.T) {
	s, eng := newStreamServer(t, nil)
	_, token := mintToken(t, s, "speakers", ScopeStream)

	rr := fetch(s, "GET", "/api/stream/3135556", lanPhone, withToken(token))
	if rr.Code != 200 || !bytes.Equal(rr.Body.Bytes(), eng.data) {
		t.Fatalf("GET: %d, %d bytes", rr.Code, rr.Body.Len())
	}
	h := rr.Header()
	if h.Get("Content-Type") != "audio/mpeg" || h.Get("Content-Length") != "10000" || h.Get("Accept-Ranges") != "bytes" ||
		h.Get("X-OpenDeezer-Format") != "MP3_320" || h.Get("Cache-Control") != "no-store" || h.Get("Content-Range") != "" ||
		h.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("headers: %v", h)
	}

	rr = fetch(s, "HEAD", "/api/stream/3135556?q=flac", lanPhone, withToken(token))
	if rr.Code != 200 || rr.Body.Len() != 0 || rr.Header().Get("Content-Length") != "10000" ||
		rr.Header().Get("Content-Type") != "audio/flac" || rr.Header().Get("X-OpenDeezer-Format") != "FLAC" {
		t.Fatalf("HEAD: %d %v (%d bytes)", rr.Code, rr.Header(), rr.Body.Len())
	}

	// Quality: the player's setting unless the request says otherwise.
	for _, q := range []string{"0", "1", "2", "MP3_128", "mp3_320", "FLAC"} {
		if rr := fetch(s, "HEAD", "/api/stream/1?q="+q, lanPhone, withToken(token)); rr.Code != 200 {
			t.Fatalf("q=%s: %d", q, rr.Code)
		}
	}
	if got := fmt.Sprint(eng.asked()); got != "[1 2 0 1 2 0 1 2]" {
		t.Fatalf("qualities asked of the engine: %s", got)
	}
	for _, target := range []string{"/api/stream/1?q=3", "/api/stream/1?q=ogg", "/api/stream/a.b", "/api/stream/" + strings.Repeat("1", 65)} {
		if rr := fetch(s, "GET", target, lanPhone, withToken(token)); rr.Code != 400 {
			t.Fatalf("%s: %d", target, rr.Code)
		}
	}

	// Who may: the desktop UI, a joined device (play on this phone), a stream
	// token. Nobody else.
	if rr := fetch(s, "GET", "/api/stream/1", "", map[string]string{websession.DefaultClientHeader: "1"}); rr.Code != 200 {
		t.Fatalf("desktop UI: %d", rr.Code)
	}
	if rr := fetch(s, "GET", "/api/stream/1", lanPhone, withToken(joinDevice(t, s, lanPhone))); rr.Code != 200 || !bytes.Equal(rr.Body.Bytes(), eng.data) {
		t.Fatalf("joined device: %d", rr.Code)
	}
	_, control := mintToken(t, s, "control only", ScopeControl)
	gone := joinDevice(t, s, "192.168.1.61")
	want(t, exec(t, s, phone("192.168.1.61", gone, "DELETE", "/api/session", "")), 200, "a device leaves")
	for who, c := range map[string]struct {
		headers map[string]string
		code    int
	}{
		"a control token":           {withToken(control), 403},
		"a device that left":        {withToken(gone), 401},
		"nobody":                    {nil, 401},
		"loopback without a header": {nil, 403},
	} {
		ip := "192.168.1.60"
		if who == "loopback without a header" {
			ip = ""
		}
		for _, m := range []string{"GET", "HEAD"} {
			if rr := fetch(s, m, "/api/stream/1", ip, c.headers); rr.Code != c.code || rr.Body.Len() > 200 {
				t.Fatalf("%s as %s: %d (%d bytes)", m, who, rr.Code, rr.Body.Len())
			}
		}
		if rr := fetch(s, "GET", "/api/stream-url", ip, c.headers); rr.Code == 200 {
			t.Fatalf("stream-url as %s: %d", who, rr.Code)
		}
	}
	if eng.active.Load() != 0 {
		t.Fatal("a transfer is still running")
	}
}

func TestStreamRanges(t *testing.T) {
	s, eng := newStreamServer(t, nil)
	_, token := mintToken(t, s, "speakers", ScopeStream)
	data := eng.data // 10000 bytes

	cases := []struct {
		header       string
		code         int
		start, end   int // inclusive, for 206
		contentRange string
	}{
		{"bytes=0-", 206, 0, 9999, "bytes 0-9999/10000"},
		{"bytes=0-0", 206, 0, 0, "bytes 0-0/10000"},
		{"bytes=100-199", 206, 100, 199, "bytes 100-199/10000"},
		{"bytes=2047-2049", 206, 2047, 2049, "bytes 2047-2049/10000"},
		{"bytes=9000-", 206, 9000, 9999, "bytes 9000-9999/10000"},
		{"bytes=9999-", 206, 9999, 9999, "bytes 9999-9999/10000"},
		{"bytes=9000-20000", 206, 9000, 9999, "bytes 9000-9999/10000"}, // end past the file is clamped
		{" bytes=5-6 ", 206, 5, 6, "bytes 5-6/10000"},
		// suffix ranges
		{"bytes=-500", 206, 9500, 9999, "bytes 9500-9999/10000"},
		{"bytes=-1", 206, 9999, 9999, "bytes 9999-9999/10000"},
		{"bytes=-20000", 206, 0, 9999, "bytes 0-9999/10000"}, // longer than the file: all of it
		// unsatisfiable
		{"bytes=10000-", 416, 0, 0, "bytes */10000"},
		{"bytes=10000-10005", 416, 0, 0, "bytes */10000"},
		{"bytes=99999999-", 416, 0, 0, "bytes */10000"},
		{"bytes=-0", 416, 0, 0, "bytes */10000"},
		// malformed or unsupported: the header is ignored, the whole file is sent
		{"bytes=200-100", 200, 0, 9999, ""},
		{"bytes=abc-", 200, 0, 9999, ""},
		{"bytes=-", 200, 0, 9999, ""},
		{"bytes=1", 200, 0, 9999, ""},
		{"bytes=-5-", 200, 0, 9999, ""},
		{"bytes=0-99,200-299", 200, 0, 9999, ""},
		{"bytes=99999999999999999999-", 200, 0, 9999, ""},
		{"items=0-5", 200, 0, 9999, ""},
		{"", 200, 0, 9999, ""},
	}
	for _, c := range cases {
		for _, method := range []string{"GET", "HEAD"} {
			rr := fetch(s, method, "/api/stream/1", lanPhone, withToken(token, "Range", c.header))
			what := fmt.Sprintf("%s Range %q", method, c.header)
			if rr.Code != c.code || rr.Header().Get("Content-Range") != c.contentRange {
				t.Fatalf("%s: %d, Content-Range %q; want %d, %q", what, rr.Code, rr.Header().Get("Content-Range"), c.code, c.contentRange)
			}
			if c.code == 416 {
				continue
			}
			wantBody := data[c.start : c.end+1]
			if got := rr.Header().Get("Content-Length"); got != strconv.Itoa(len(wantBody)) {
				t.Fatalf("%s: Content-Length %s, want %d", what, got, len(wantBody))
			}
			if method == "GET" && !bytes.Equal(rr.Body.Bytes(), wantBody) {
				t.Fatalf("%s: %d bytes, want %d, or other bytes", what, rr.Body.Len(), len(wantBody))
			}
			if method == "HEAD" && rr.Body.Len() != 0 {
				t.Fatalf("%s: a body", what)
			}
		}
	}
	// Without a validator to compare, If-Range means the whole file.
	rr := fetch(s, "GET", "/api/stream/1", lanPhone, withToken(token, "Range", "bytes=5-9", "If-Range", `"etag"`))
	if rr.Code != 200 || rr.Body.Len() != len(data) {
		t.Fatalf("If-Range: %d, %d bytes", rr.Code, rr.Body.Len())
	}
	// A range that ends before the file does stops the source.
	if eng.active.Load() != 0 {
		t.Fatal("a transfer is still running after its range was served")
	}
}

func TestStreamWithoutAKnownSize(t *testing.T) {
	s, eng := newStreamServer(t, func(_ *Config, e *streamEngine) { e.noSize = true })
	_, token := mintToken(t, s, "speakers", ScopeStream)
	rr := fetch(s, "GET", "/api/stream/1", lanPhone, withToken(token, "Range", "bytes=100-199"))
	if rr.Code != 200 || !bytes.Equal(rr.Body.Bytes(), eng.data) || rr.Header().Get("Accept-Ranges") != "none" ||
		rr.Header().Get("Content-Length") != "" || rr.Header().Get("Content-Range") != "" {
		t.Fatalf("no size: %d %v (%d bytes)", rr.Code, rr.Header(), rr.Body.Len())
	}
}

func TestStreamEngineFailures(t *testing.T) {
	var logged strings.Builder
	var mu sync.Mutex
	s, eng := newStreamServer(t, func(c *Config, _ *streamEngine) {
		c.Logf = func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			fmt.Fprintf(&logged, format+"\n", args...)
		}
	})
	_, token := mintToken(t, s, "speakers", ScopeStream)

	// The engine could not resolve the track: a fixed error, the detail (which
	// can hold a Deezer URL) goes to the log, redacted.
	rr := fetch(s, "GET", "/api/stream/404", lanPhone, withToken(token))
	if rr.Code != 502 || !strings.Contains(rr.Body.String(), `"stream_unavailable"`) || strings.Contains(rr.Body.String(), "SECRET") {
		t.Fatalf("engine failure: %d %s", rr.Code, rr.Body.String())
	}
	mu.Lock()
	if !strings.Contains(logged.String(), "stream 404") || strings.Contains(logged.String(), "SECRET") {
		t.Fatalf("log: %q", logged.String())
	}
	mu.Unlock()

	// No Deezer session: the engine's own 401, which is not a token error.
	eng.loggedOut = true
	rr = fetch(s, "GET", "/api/stream/1", lanPhone, withToken(token))
	if rr.Code != 401 || !strings.Contains(rr.Body.String(), `"not logged in"`) {
		t.Fatalf("logged out: %d %s", rr.Code, rr.Body.String())
	}
	if rr := fetch(s, "HEAD", "/api/stream/1", lanPhone, withToken(token)); rr.Code != 401 {
		t.Fatalf("HEAD logged out: %d", rr.Code)
	}
}

// liveGet starts a GET on a real server in the background.
type liveGet struct {
	cancel context.CancelFunc
	done   chan struct{}
	code   int
	body   []byte
	err    error
}

func startGet(ts *httptest.Server, target, token string) *liveGet {
	ctx, cancel := context.WithCancel(context.Background())
	g := &liveGet{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(g.done)
		req, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+target, nil)
		if token != "" {
			req.Header.Set(websession.SessionHeader, token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			g.err = err
			return
		}
		defer resp.Body.Close()
		g.code = resp.StatusCode
		g.body, g.err = io.ReadAll(resp.Body)
	}()
	return g
}

func (g *liveGet) wait(t *testing.T) {
	t.Helper()
	select {
	case <-g.done:
	case <-time.After(5 * time.Second):
		t.Fatal("a request did not end")
	}
}

func TestStreamConcurrencyCaps(t *testing.T) {
	gate := make(chan struct{})
	s, eng := newStreamServer(t, func(c *Config, e *streamEngine) {
		c.MaxStreams, c.MaxStreamsPerToken = 3, 2
		e.gate = gate
	})
	ts := httptest.NewServer(s)
	defer ts.Close()
	_, a := mintToken(t, s, "a", ScopeStream)
	_, b := mintToken(t, s, "b", ScopeStream)

	busy := func(token string) {
		t.Helper()
		g := startGet(ts, "/api/stream/1", token)
		g.wait(t)
		if g.code != 503 || !strings.Contains(string(g.body), "too_many_streams") {
			t.Fatalf("over the cap: %d %s (%v)", g.code, g.body, g.err)
		}
	}
	a1 := startGet(ts, "/api/stream/1", a)
	a2 := startGet(ts, "/api/stream/2", a)
	waitFor(t, "two streams of token a", func() bool { return eng.active.Load() == 2 })
	busy(a) // the per-token cap

	// A URL signed by a counts against a too.
	r := exec(t, s, phone(lanPhone, a, "POST", "/api/stream-url", `{"trackId":"7"}`))
	want(t, r, 200, "sign")
	g := startGet(ts, r.str("path"), "")
	g.wait(t)
	if g.code != 503 {
		t.Fatalf("signed URL of a token at its cap: %d", g.code)
	}

	b1 := startGet(ts, "/api/stream/1", b)
	waitFor(t, "a stream of token b", func() bool { return eng.active.Load() == 3 })
	busy(b) // the global cap, although b has only one stream

	// The answer says when to come back, and HEAD needs no slot.
	req, _ := http.NewRequest("GET", ts.URL+"/api/stream/1", nil)
	req.Header.Set(websession.SessionHeader, b)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 503 || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("over the cap: %d, Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	if rr := fetch(s, "HEAD", "/api/stream/1", lanPhone, withToken(b)); rr.Code != 200 {
		t.Fatalf("HEAD while every slot is taken: %d", rr.Code)
	}

	// Streams that end free their slots.
	close(gate)
	for _, g := range []*liveGet{a1, a2, b1} {
		g.wait(t)
		if g.code != 200 || !bytes.Equal(g.body, eng.data) {
			t.Fatalf("stream: %d, %d bytes (%v)", g.code, len(g.body), g.err)
		}
	}
	waitFor(t, "the slots to be free", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.audio == 0 && len(s.audioBy) == 0
	})
	g = startGet(ts, "/api/stream/1", a)
	g.wait(t)
	if g.code != 200 {
		t.Fatalf("after the slots were freed: %d", g.code)
	}
}

func TestStreamEndsWithClientCredentialAndServer(t *testing.T) {
	gate := make(chan struct{})
	defer close(gate)
	s, eng := newStreamServer(t, func(_ *Config, e *streamEngine) { e.gate = gate })
	ts := httptest.NewServer(s)
	defer ts.Close()
	id, token := mintToken(t, s, "speakers", ScopeStream)
	idle := func(what string, cancelled int32) {
		t.Helper()
		waitFor(t, what, func() bool { return eng.active.Load() == 0 && eng.cancelled.Load() == cancelled })
		waitFor(t, "the slot to be free", func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.audio == 0
		})
	}

	// The client goes away.
	g := startGet(ts, "/api/stream/1", token)
	waitFor(t, "the transfer to start", func() bool { return eng.active.Load() == 1 })
	g.cancel()
	idle("the transfer to stop with its client", 1)

	// The token is revoked: its stream and the one of a URL it signed.
	signed := exec(t, s, phone(lanPhone, token, "POST", "/api/stream-url", `{"trackId":"1"}`)).str("path")
	g1 := startGet(ts, "/api/stream/1", token)
	g2 := startGet(ts, signed, "")
	waitFor(t, "two transfers", func() bool { return eng.active.Load() == 2 })
	want(t, exec(t, s, local("DELETE", "/api/remote/tokens/"+id, "")), 200, "revoke")
	idle("the transfers to stop with their token", 3)
	for _, g := range []*liveGet{g1, g2} {
		g.wait(t)
		if g.err == nil && len(g.body) == len(eng.data) {
			t.Fatal("a stream of a revoked token ran to its end")
		}
	}
	if g := startGet(ts, signed, ""); true {
		g.wait(t)
		if g.code != 401 {
			t.Fatalf("signed URL of a revoked token: %d", g.code)
		}
	}

	// A joined device that is signed out, and the server closing.
	device := joinDevice(t, s, lanPhone)
	g3 := startGet(ts, "/api/stream/1", device)
	waitFor(t, "the device transfer", func() bool { return eng.active.Load() == 1 })
	s.Sessions().RevokeRole(websession.RoleDevice)
	idle("the transfer to stop with its session", 4)
	g3.wait(t)
	if g3.err == nil && len(g3.body) == len(eng.data) {
		t.Fatal("a stream of a signed-out device ran to its end")
	}

	req, _ := http.NewRequest("GET", ts.URL+"/api/stream/1", nil)
	req.Header.Set(websession.DefaultClientHeader, "1")
	go func() {
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}()
	waitFor(t, "the desktop transfer", func() bool { return eng.active.Load() == 1 })
	s.Close()
	idle("the transfer to stop with the server", 5)
}

func TestSignedStreamURLs(t *testing.T) {
	now := time.Now()
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	s, eng := newStreamServer(t, func(c *Config, _ *streamEngine) { c.Sessions.Clock = clock })
	id, token := mintToken(t, s, "speakers", ScopeStream)
	_, control := mintToken(t, s, "control", ScopeControl)
	const speaker = "192.168.1.80"

	// Who may sign: stream scope and hosts.
	want(t, exec(t, s, phone(lanPhone, control, "POST", "/api/stream-url", `{"trackId":"1"}`)), 403, "sign with a control token")
	want(t, exec(t, s, phone(lanPhone, "", "POST", "/api/stream-url", `{"trackId":"1"}`)), 401, "sign as nobody")
	for _, body := range []string{`{}`, `{"trackId":"../x"}`, `{"trackId":"1","q":"ogg"}`, `{"trackId":"1","q":7}`, `{"trackId":"1","q":[1]}`} {
		want(t, exec(t, s, phone(lanPhone, token, "POST", "/api/stream-url", body)), 400, "sign "+body)
	}

	r := exec(t, s, phone(lanPhone, token, "POST", "/api/stream-url", `{"trackId":"3135556","q":"flac"}`))
	want(t, r, 200, "sign")
	path := r.str("path")
	u, err := url.Parse(r.str("url"))
	if err != nil || u.Host != lanHost || u.Scheme != "http" || u.RequestURI() != path || r.str("trackId") != "3135556" {
		t.Fatalf("stream-url answer: %s", r.raw)
	}
	q := u.Query()
	exp, _ := strconv.ParseInt(q.Get("exp"), 10, 64)
	expiresAt, err := time.Parse(time.RFC3339, r.str("expiresAt"))
	if err != nil || expiresAt.Unix() != exp || q.Get("q") != "2" || q.Get("t") != id || len(q.Get("sig")) != 43 ||
		expiresAt.Sub(now).Round(time.Minute) != defaultStreamURLTTL || strings.Contains(r.raw, token) {
		t.Fatalf("stream-url answer: %s", r.raw)
	}

	// The URL alone plays the track: no header, any address, GET and HEAD,
	// ranges included, at the signed quality.
	rr := fetch(s, "GET", path, speaker, nil)
	if rr.Code != 200 || !bytes.Equal(rr.Body.Bytes(), eng.data) || rr.Header().Get("Content-Type") != "audio/flac" {
		t.Fatalf("signed GET: %d %v", rr.Code, rr.Header())
	}
	if rr := fetch(s, "HEAD", path, speaker, nil); rr.Code != 200 || rr.Header().Get("Content-Length") != "10000" {
		t.Fatalf("signed HEAD: %d", rr.Code)
	}
	if rr := fetch(s, "GET", path, "", map[string]string{"Range": "bytes=-100"}); rr.Code != 206 || rr.Body.Len() != 100 {
		t.Fatalf("signed range over loopback: %d", rr.Code)
	}
	// A media element on another site, which sends no Origin. Without a
	// signature the same request is refused before anything else.
	media := map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Dest": "audio"}
	if rr := fetch(s, "GET", path, speaker, media); rr.Code != 200 {
		t.Fatalf("cross-site media element: %d %s", rr.Code, rr.Body.String())
	}
	if rr := fetch(s, "GET", "/api/stream/3135556", speaker, media); rr.Code != 401 {
		t.Fatalf("cross-site without a signature: %d", rr.Code)
	}
	media[websession.DefaultClientHeader] = "1"
	if rr := fetch(s, "GET", "/api/player", "", media); rr.Code != 403 {
		t.Fatalf("cross-site request on another route: %d", rr.Code)
	}

	// Anything changed breaks it.
	tamper := func(key, value string) string {
		v := u.Query()
		if value == "" {
			v.Del(key)
		} else {
			v.Set(key, value)
		}
		return "/api/stream/3135556?" + v.Encode()
	}
	bad := map[string]string{
		"another track":    strings.Replace(path, "/3135556?", "/3135557?", 1),
		"another quality":  tamper("q", "1"),
		"no quality":       tamper("q", ""),
		"a later expiry":   tamper("exp", strconv.FormatInt(exp+3600, 10)),
		"a garbage expiry": tamper("exp", "soon"),
		"another token":    tamper("t", "0000000000000000"),
		"no token":         tamper("t", ""),
		"another sig":      tamper("sig", strings.Repeat("A", 43)),
		"a truncated sig":  tamper("sig", q.Get("sig")[:42]),
	}
	n := 0
	for what, target := range bad {
		ip := fmt.Sprintf("192.168.2.%d", n) // one address each: this is not the lockout test
		n++
		rr := fetch(s, "GET", target, ip, nil)
		if rr.Code != 401 || !strings.Contains(rr.Body.String(), "invalid_signature") {
			t.Fatalf("%s: %d %s", what, rr.Code, rr.Body.String())
		}
	}
	// It is good for that route only, and for nothing that changes state.
	for _, rt := range [][2]string{{"POST", path}, {"DELETE", path}, {"GET", strings.Replace(path, "/api/stream/3135556", "/api/player", 1)},
		{"POST", strings.Replace(path, "/api/stream/3135556", "/api/stream-url", 1)}} {
		if rr := fetch(s, rt[0], rt[1], speaker, nil); rr.Code != 401 {
			t.Fatalf("%s %s: %d", rt[0], rt[1], rr.Code)
		}
	}

	// A host signs too (no token in the URL); the URL is on the Host it asked
	// on while LAN access is off, and on the LAN address when it is on.
	r = exec(t, s, local("POST", "/api/stream-url", `{"trackId":"5","q":0}`))
	want(t, r, 200, "sign as the desktop UI")
	hostPath := r.str("path")
	if !strings.HasPrefix(r.str("url"), "http://127.0.0.1:7655/api/stream/5?") || strings.Contains(hostPath, "t=") {
		t.Fatalf("host-signed URL: %s", r.raw)
	}
	if rr := fetch(s, "GET", hostPath, speaker, nil); rr.Code != 200 || rr.Header().Get("X-OpenDeezer-Format") != "MP3_320" {
		t.Fatalf("host-signed GET: %d", rr.Code)
	}
	want(t, exec(t, s, local("POST", "/api/remote/lan", `{"enabled":true}`)), 200, "enable LAN")
	lanURL := s.lanInfo().URL
	r = exec(t, s, local("POST", "/api/stream-url", `{"trackId":"5"}`))
	if !strings.HasPrefix(r.str("url"), lanURL+"/api/stream/5?") || strings.Contains(r.str("path"), "q=") {
		t.Fatalf("URL with LAN access on: %s (LAN %s)", r.raw, lanURL)
	}
	resp, err := http.Get(r.str("url")) // over the LAN listener itself
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.Equal(body, eng.data) {
		t.Fatalf("signed URL over the LAN listener: %d, %d bytes", resp.StatusCode, len(body))
	}

	// Expiry.
	mu.Lock()
	now = now.Add(defaultStreamURLTTL - 2*time.Second)
	mu.Unlock()
	if rr := fetch(s, "GET", path, speaker, nil); rr.Code != 200 {
		t.Fatalf("just before the expiry: %d", rr.Code)
	}
	mu.Lock()
	now = now.Add(3 * time.Second)
	mu.Unlock()
	for _, target := range []string{path, hostPath} {
		if rr := fetch(s, "GET", target, speaker, nil); rr.Code != 401 || !strings.Contains(rr.Body.String(), "invalid_signature") {
			t.Fatalf("expired URL: %d %s", rr.Code, rr.Body.String())
		}
	}

	// A new server has a new key: old URLs are dead.
	fresh := exec(t, s, phone(lanPhone, token, "POST", "/api/stream-url", `{"trackId":"1"}`)).str("path")
	if rr := fetch(s, "GET", fresh, speaker, nil); rr.Code != 200 {
		t.Fatalf("fresh URL: %d", rr.Code)
	}
	other, _ := newStreamServer(t, func(c *Config, _ *streamEngine) { c.Sessions.Clock = clock })
	if rr := fetch(other, "GET", fresh, speaker, nil); rr.Code != 401 {
		t.Fatalf("URL signed by another server: %d", rr.Code)
	}
}

func TestNowPlaying(t *testing.T) {
	s, eng := newStreamServer(t, nil)
	_, token := mintToken(t, s, "speakers", ScopeStream)

	r := exec(t, s, phone(lanPhone, token, "GET", "/api/now-playing", ""))
	want(t, r, 200, "nothing playing")
	if r.body["track"] != nil || r.body["state"] != "stopped" {
		t.Fatalf("idle: %s", r.raw)
	}
	eng.smu.Lock()
	eng.nowTrack = map[string]any{"id": "3135556", "name": "Harder, Better", "artistLine": "Daft Punk", "albumName": "Discovery",
		"artworkUrl": "https://cdn.example/cover.jpg", "durationMs": 224000, "explicit": false}
	eng.smu.Unlock()
	r = exec(t, s, phone(lanPhone, token, "GET", "/api/now-playing", ""))
	want(t, r, 200, "now playing")
	const wantBody = `{"state":"playing","positionMs":1500,"durationMs":181500,"track":{"id":"3135556","title":"Harder, Better",` +
		`"artist":"Daft Punk","album":"Discovery","coverUrl":"https://cdn.example/cover.jpg","durationMs":224000}}`
	if r.raw != wantBody {
		t.Fatalf("now playing:\n got %s\nwant %s", r.raw, wantBody)
	}
	want(t, exec(t, s, phone(lanPhone, "", "GET", "/api/now-playing", "")), 401, "nobody")
}

// The LAN listener's deadlines must not cut an audio stream that takes longer
// than they allow.
func TestLANDeadlinesSpareAudioStreams(t *testing.T) {
	oldRead, oldWrite := lanReadTimeout, lanWriteTimeout
	lanReadTimeout, lanWriteTimeout = 60*time.Millisecond, 60*time.Millisecond
	gate := make(chan struct{})
	s, eng := newStreamServer(t, func(_ *Config, e *streamEngine) { e.gate = gate })
	t.Cleanup(func() {
		s.Close()
		lanReadTimeout, lanWriteTimeout = oldRead, oldWrite
	})
	_, token := mintToken(t, s, "speakers", ScopeStream)
	want(t, exec(t, s, local("POST", "/api/remote/lan", `{"enabled":true}`)), 200, "enable LAN")

	g := &liveGet{done: make(chan struct{})}
	go func() {
		defer close(g.done)
		req, _ := http.NewRequest("GET", s.lanInfo().URL+"/api/stream/1", nil)
		req.Header.Set(websession.SessionHeader, token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			g.err = err
			return
		}
		defer resp.Body.Close()
		g.code = resp.StatusCode
		g.body, g.err = io.ReadAll(resp.Body)
	}()
	waitFor(t, "the transfer to start", func() bool { return eng.active.Load() == 1 })
	time.Sleep(250 * time.Millisecond) // well past both deadlines
	close(gate)
	g.wait(t)
	if g.err != nil || g.code != 200 || !bytes.Equal(g.body, eng.data) {
		t.Fatalf("stream over the LAN listener: %d, %d bytes, %v", g.code, len(g.body), g.err)
	}
}

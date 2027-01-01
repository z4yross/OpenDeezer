package webhost

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Regression tests for the security review of this package.

// ---- finding 1: event streams ----

// A page (or anything else on this machine) that cannot send the client header
// cannot open an event stream, however often it tries.
func TestHeaderlessStreamsAreRefused(t *testing.T) {
	s, _ := newTestServer(t, nil)
	for i := 0; i < 70; i++ {
		r := exec(t, s, call{method: "GET", path: "/api/events"})
		if r.code != 403 || r.str("error") != "client_header_required" {
			t.Fatalf("header-less GET /api/events: %d %s", r.code, r.raw)
		}
	}
	s.mu.Lock()
	open := s.events
	s.mu.Unlock()
	if open != 0 {
		t.Fatalf("%d event streams are counted after 70 refusals", open)
	}
}

func TestLocalStreamNeedsATicket(t *testing.T) {
	s, _ := newTestServer(t, nil)
	ts := httptest.NewServer(s)
	defer ts.Close()

	mint := func() string {
		r := exec(t, s, local("POST", "/api/sse-ticket", ""))
		want(t, r, 200, "local ticket")
		if !strings.HasPrefix(r.str("ticket"), localTicketPrefix) || r.body["expiresAt"] == nil || r.body["needed"] != nil {
			t.Fatalf("local ticket answer: %s", r.raw)
		}
		return r.str("ticket")
	}
	// Minting needs the client header like any other call.
	want(t, exec(t, s, call{method: "POST", path: "/api/sse-ticket"}), 403, "ticket without the client header")

	for _, path := range []string{"/api/events"} {
		ticket := mint()
		ctx, cancel := context.WithCancel(context.Background())
		resp, br := openStream(t, ctx, ts.URL+path+"?ticket="+ticket, "")
		if resp.StatusCode != 200 {
			t.Fatalf("%s with a local ticket: %d", path, resp.StatusCode)
		}
		if ev, _ := nextEvent(br); ev == "" {
			t.Fatalf("%s: no event", path)
		}
		cancel()
		if resp2, _ := openStream(t, context.Background(), ts.URL+path+"?ticket="+ticket, ""); resp2.StatusCode != 401 {
			t.Fatalf("%s: a local ticket worked twice: %d", path, resp2.StatusCode)
		}
	}
	// A local ticket is worth nothing off loopback, on another route, or after
	// it expired; and an attempt burns nothing it should not.
	ticket := mint()
	want(t, exec(t, s, phone(lanPhone, "", "GET", "/api/events?ticket="+ticket, "")), 401, "local ticket from the LAN")
	want(t, exec(t, s, call{method: "GET", path: "/api/player?ticket=" + mint()}), 403, "local ticket on a route that is not a stream")
	want(t, exec(t, s, call{method: "GET", path: "/api/events?ticket=l.0000"}), 401, "made-up local ticket")
	c := call{method: "GET", path: "/api/events?ticket=" + mint(), origin: "http://evil.example"}
	want(t, exec(t, s, c), 403, "local ticket from a foreign origin")

	old := mint()
	s.mu.Lock()
	s.ltickets[old] = time.Now().Add(-time.Second)
	s.mu.Unlock()
	want(t, exec(t, s, call{method: "GET", path: "/api/events?ticket=" + old}), 401, "expired local ticket")
	for i := 0; i < 3*maxLocalTickets; i++ {
		mint()
	}
	s.mu.Lock()
	n := len(s.ltickets)
	s.mu.Unlock()
	if n > maxLocalTickets {
		t.Fatalf("%d pending local tickets", n)
	}
}

// ---- finding 3: names the file system resolves differently ----

func TestStaticReservedNames(t *testing.T) {
	for name, reserved := range map[string]bool{
		"":                    false,
		"index.html":          false,
		"assets/app.3f2a.js":  false,
		"apiary/x.js":         false,
		"api":                 true,
		"API/leak.json":       true,
		"Api":                 true,
		"api./leak.json":      true,
		"api /leak.json":      true,
		".env":                true,
		"assets/.hidden":      true,
		"SECRET~1":            true,
		"HIDDEN~1/config.txt": true,
		"assets/APP~1.JS":     true,
		"index.html:stream":   true,
		"c:/windows":          true,
		"index.html.":         true,
		"index.html ":         true,
		"assets./app.js":      true,
	} {
		if got := reservedPath(name); got != reserved {
			t.Errorf("reservedPath(%q) = %v, want %v", name, got, reserved)
		}
	}
	s, _ := newTestServer(t, nil)
	for _, p := range []string{"/SECRET~1", "/HIDDEN~1/config.txt", "/API/leak.json", "/Api/leak.json", "/api./leak.json", "/index.html.", "/index.html%20", "/index.html:x"} {
		if r := exec(t, s, call{method: "GET", path: p}); r.code != 404 || strings.Contains(r.raw, "leak") || strings.Contains(r.raw, "title") {
			t.Errorf("GET %s: %d %q", p, r.code, r.raw)
		}
	}
}

// On a real directory: whatever short names this volume generates, the dot
// file and the hidden directory stay unreachable.
func TestStaticShortNamesOnDisk(t *testing.T) {
	web := t.TempDir()
	if err := os.MkdirAll(filepath.Join(web, ".hidden-directory"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"index.html":                   "INDEX",
		".secret-file-name":            "TOP-SECRET",
		".hidden-directory/config.txt": "TOP-SECRET",
	} {
		if err := os.WriteFile(filepath.Join(web, filepath.FromSlash(name)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(web)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	h := StaticHandler(root.FS())
	paths := []string{"/.secret-file-name", "/.hidden-directory/config.txt", "/.HIDDEN-DIRECTORY/config.txt"}
	for _, stem := range []string{"SECRET", "SECRE", "SE", "HIDDEN", "HIDDE", "HI", "_SECRE", "_HIDDE"} {
		for i := 1; i <= 4; i++ {
			paths = append(paths, fmt.Sprintf("/%s~%d", stem, i), fmt.Sprintf("/%s~%d/config.txt", stem, i), fmt.Sprintf("/%s~%d/CONFIG.TXT", stem, i))
		}
	}
	for _, p := range paths {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest("GET", "http://127.0.0.1"+p, nil))
		if rr.Code == 200 || strings.Contains(rr.Body.String(), "TOP-SECRET") {
			t.Fatalf("GET %s: %d %q", p, rr.Code, rr.Body.String())
		}
	}
}

// ---- finding 4: headers ----

func TestSecurityHeaders(t *testing.T) {
	s, _ := newTestServer(t, nil)
	for _, c := range []call{
		{method: "GET", path: "/"},
		{method: "GET", path: "/assets/app.js"},
		{method: "GET", path: "/join"},
		{method: "GET", path: "/missing.js"},
		{method: "POST", path: "/"},
	} {
		h := exec(t, s, c).header
		if h.Get("X-Frame-Options") != "DENY" || !strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
			t.Errorf("%s %s may be framed: %v", c.method, c.path, h)
		}
	}
	for _, c := range []call{
		{method: "GET", path: "/"},
		{method: "GET", path: "/missing.js"},
		local("GET", "/api/player", ""),
		local("GET", "/api/remote", ""),
		{method: "GET", path: "/api/player"},                        // 403 from the middleware
		phone(lanPhone, "", "GET", "/api/player", ""),               // 401
		phone(lanPhone, "", "POST", "/api/sync/join", `{"key":""}`), // public
		phone(lanPhone, "", "POST", "/api/pair", `{"code":""}`),     // public once, 401 now
		local("GET", "/api/nope", ""),                               // 404 from the engine API
	} {
		h := exec(t, s, c).header
		if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s %s: headers %v", c.method, c.path, h)
		}
	}
}

// ---- finding 5: the LAN listener ----

func TestLANListenerLimits(t *testing.T) {
	oldRead, oldConns := lanReadTimeout, lanMaxConns
	lanReadTimeout, lanMaxConns = 300*time.Millisecond, 2
	t.Cleanup(func() { lanReadTimeout, lanMaxConns = oldRead, oldConns })

	s, _ := newTestServer(t, nil)
	r := exec(t, s, local("POST", "/api/remote/lan", `{"enabled":true}`))
	want(t, r, 200, "enable LAN")
	addr := r.body["lan"].(map[string]any)["addr"].(string)

	// A body that never arrives does not hold the request open.
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	fmt.Fprintf(conn, "POST /api/sync/join HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: 4000\r\n\r\n{\"key\":", addr)
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	answer, _ := io.ReadAll(conn)
	_ = conn.Close()
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("a stalled body held the request for %v", d)
	}
	if strings.Contains(string(answer), `"token"`) {
		t.Fatalf("answer to a stalled body: %q", answer)
	}

	// Connections are capped: with two held open a third is not served until
	// one goes away.
	var held []net.Conn
	for i := 0; i < 2; i++ {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, c)
	}
	time.Sleep(50 * time.Millisecond) // let the server accept both
	get := func(timeout time.Duration) error {
		client := &http.Client{Timeout: timeout, Transport: &http.Transport{DisableKeepAlives: true}}
		resp, err := client.Get("http://" + addr + "/")
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	if err := get(300 * time.Millisecond); err == nil {
		t.Fatal("a third connection was served over the cap")
	}
	_ = held[0].Close()
	_ = held[1].Close()
	waitFor(t, "a connection slot to free up", func() bool { return get(time.Second) == nil })
}

// The LAN handler refuses requests once its listener is stopped, and serves
// them until then.
func TestLANHandlerRefusesOnceStopped(t *testing.T) {
	s, _ := newTestServer(t, nil)
	stop := make(chan struct{})
	h := s.lanHandler(stop)
	serve := func() *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest("GET", "http://192.168.1.20:7655/api/session", nil))
		return rr
	}
	if rr := serve(); rr.Code == http.StatusServiceUnavailable {
		t.Fatalf("a running listener refused a request: %d", rr.Code)
	}
	close(stop)
	rr := serve()
	if rr.Code != http.StatusServiceUnavailable || rr.Header().Get("Connection") != "close" {
		t.Fatalf("a stopped listener answered %d, Connection %q; want 503 and close", rr.Code, rr.Header().Get("Connection"))
	}
}

// A connection the listener accepted before it was stopped gets a moment to
// finish what it was answering, and no more than that: a request that arrives
// on it afterwards is not served.
func TestStoppedLANListenerServesNothingNew(t *testing.T) {
	for name, stop := range map[string]func(*Server){"Close": (*Server).Close, "DisableLAN": (*Server).DisableLAN} {
		t.Run(name, func(t *testing.T) {
			s, _ := newTestServer(t, nil)
			r := exec(t, s, local("POST", "/api/remote/lan", `{"enabled":true}`))
			want(t, r, 200, "enable LAN")
			addr := r.body["lan"].(map[string]any)["addr"].(string)

			conn, err := net.Dial("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			// A connection that has asked for nothing yet is not idle: the
			// server keeps it through the moment it gives requests to end.
			time.Sleep(50 * time.Millisecond) // let the server accept it

			stop(s)
			// Either the connection is gone already or the request is refused.
			if _, err := fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: %s\r\n\r\n", addr); err != nil {
				return
			}
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				return
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("a request after the listener was stopped was answered %d", resp.StatusCode)
			}
		})
	}
}

// ---- finding 6 ----

func TestClosedServerOpensNothing(t *testing.T) {
	s, _ := newTestServer(t, nil)
	s.Close()
	want(t, exec(t, s, local("POST", "/api/remote/lan", `{"enabled":true}`)), 503, "enable LAN after Close")
	want(t, exec(t, s, local("POST", "/api/remote/sync", `{"enabled":true}`)), 503, "switch joining on after Close")
	if err := s.EnableLAN(""); err == nil {
		t.Fatal("EnableLAN after Close")
	}
	if info := s.lanInfo(); info.Enabled || s.Sessions().JoinOpen() || currentKey(t, s) != "" {
		t.Fatalf("a closed server has a listener or a join key: %+v", info)
	}
}

// Close switches joining off and signs every device out.
func TestCloseEndsJoiningAndSessions(t *testing.T) {
	s, _ := newTestServer(t, nil)
	key := syncOn(t, s)
	token := joinDevice(t, s, lanPhone)
	s.Close()
	want(t, exec(t, s, phone(lanPhone, token, "GET", "/api/player", "")), 401, "a device token after Close")
	want(t, exec(t, s, phone("192.168.1.51", "", "POST", "/api/sync/join", joinBody(key))), 401, "the link after Close")
	if s.Sessions().JoinOpen() || len(s.Sessions().Sessions()) != 0 || s.lanInfo().Enabled {
		t.Fatal("a closed server still has a key, a session or a listener")
	}
}

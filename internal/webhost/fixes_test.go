package webhost

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/party"
)

// Regression tests for the security review of this package.

func (s *Server) currentParty() *party.Party {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.party
}

// ---- finding 1: event streams ----

// A page (or anything else on this machine) that cannot send the client header
// cannot open an event stream any more, so it cannot use streams to push the
// coordinator's subscription out.
func TestHeaderlessStreamsAreRefusedAndCannotStopTheCoordinator(t *testing.T) {
	s, eng := newTestServer(t, nil)
	eng.started = s.TrackStarted
	code := startParty(t, s, "")
	ana := joinParty(t, s, lanPhone, code, "Ana")

	for i := 0; i < 70; i++ {
		for _, path := range []string{"/api/party/events", "/api/events"} {
			r := exec(t, s, call{method: "GET", path: path})
			if r.code != 403 || r.str("error") != "client_header_required" {
				t.Fatalf("header-less GET %s: %d %s", path, r.code, r.raw)
			}
		}
	}
	// Even with the host's subscriptions really overflowing (the cap is 64),
	// the coordinator keeps its own.
	p := s.currentParty()
	for i := 0; i < 70; i++ {
		_, cancel := p.Subscribe(party.HostID)
		defer cancel()
	}
	want(t, exec(t, s, phone(lanPhone, ana, "POST", "/api/party/proposals", `{"trackId":"77"}`)), 200, "propose")
	waitFor(t, "the proposal to reach the engine", func() bool {
		q, idx, _ := eng.snapshot()
		return strings.Join(q, ",") == "77" && idx == 0
	})
}

// A subscription closed on a live party does not end the coordinator.
func TestCoordinatorResubscribes(t *testing.T) {
	eng := newFakeEngine()
	p := party.New("p", "n", party.DefaultRules(), party.Options{})
	c := NewCoordinator(p, eng, nil, t.Logf)
	eng.started = c.TrackStarted
	_ = p.JoinDevice("a", "Ana", "")
	done := make(chan struct{})
	go func() { c.Run(); close(done) }()
	// Push the coordinator's subscription out by opening more of its own id
	// than a viewer may hold.
	for i := 0; i < 8; i++ {
		_, cancel := p.Subscribe(coordSubID)
		defer cancel()
	}
	time.Sleep(20 * time.Millisecond)
	_, _ = p.Propose("a", track("5"))
	waitFor(t, "the coordinator to act after losing its subscription", func() bool {
		q, _, _ := eng.snapshot()
		return strings.Join(q, ",") == "5"
	})
	p.End()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return when the party ended")
	}
}

func TestLocalStreamNeedsATicket(t *testing.T) {
	s, _ := newTestServer(t, nil)
	ts := httptest.NewServer(s)
	defer ts.Close()
	startParty(t, s, "")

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

	for _, path := range []string{"/api/events", "/api/party/events"} {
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

// A stream pushed out by the per-viewer cap is closed without "end", which
// means "do not come back"; a kicked guest still gets it.
func TestEvictedStreamIsNotToldTheEnd(t *testing.T) {
	s, _ := newTestServer(t, nil)
	ts := httptest.NewServer(s)
	defer ts.Close()
	code := startParty(t, s, "")
	read := func(nick string) (rest func() string, sid string) {
		r := postJSON(t, ts.URL+"/api/party/join", "", fmt.Sprintf(`{"code":%q,"nick":%q}`, code, nick))
		want(t, r, 200, "join")
		token := r.str("token")
		ticket := postJSON(t, ts.URL+"/api/sse-ticket", token, "").str("ticket")
		resp, br := openStream(t, context.Background(), ts.URL+"/api/party/events?ticket="+ticket, "")
		if resp.StatusCode != 200 {
			t.Fatalf("stream: %d", resp.StatusCode)
		}
		if ev, _ := nextEvent(br); ev != "party" {
			t.Fatalf("first event %q", ev)
		}
		for _, sess := range s.Sessions().Sessions() {
			if sess.Nick == nick {
				sid = sess.ID
			}
		}
		return func() string {
			out := make(chan string, 1)
			go func() { b, _ := io.ReadAll(br); out <- string(b) }()
			select {
			case v := <-out:
				return v
			case <-time.After(3 * time.Second):
				t.Fatal("the stream stayed open")
				return ""
			}
		}, sid
	}

	rest, sid := read("Ana")
	p := s.currentParty()
	for i := 0; i < 6; i++ { // more than a guest may hold: the oldest is closed
		_, cancel := p.Subscribe(sid)
		defer cancel()
	}
	if tail := rest(); strings.Contains(tail, "event: end") {
		t.Fatalf("an evicted stream was told the party ended: %q", tail)
	}

	rest, sid = read("Bob")
	pub, _ := p.PublicID(sid)
	want(t, exec(t, s, local("POST", "/api/party/guests/"+pub+"/kick", "")), 200, "kick")
	if tail := rest(); !strings.Contains(tail, "event: end") {
		t.Fatalf("a kicked guest must get the end event: %q", tail)
	}
}

// ---- finding 2: entries that cannot be played ----

func TestCoordinatorDropsAnEntryThatCannotBePlayed(t *testing.T) {
	eng := newFakeEngine()
	eng.queue, eng.idx, eng.playing, eng.cur = []string{"h1", "h2"}, 0, true, "h1"
	eng.bad = map[string]bool{"10": true}
	p := party.New("p", "n", party.DefaultRules(), party.Options{})
	c := NewCoordinator(p, eng, nil, t.Logf)
	eng.started, eng.failed = c.TrackStarted, c.TrackFailed
	var dropped []party.Entry
	c.OnFail = func(e party.Entry) { dropped = append(dropped, e) }
	_ = p.JoinDevice("a", "Ana", "")
	_ = p.JoinDevice("b", "Bob", "")
	e1, _ := p.Propose("a", track("10"))
	e2, _ := p.Propose("b", track("20"))
	c.Sync()

	// The engine advances onto the entry: the cursor moves, the stream fails.
	_ = eng.Next()
	// (b) A pass in that window must not insert a second copy.
	if q, _, _ := eng.snapshot(); strings.Join(q, ",") != "h1,10,h2" {
		t.Fatalf("queue before the failure is processed: %v", q)
	}
	c.Sync()
	if len(dropped) != 1 || dropped[0].ID != e1.ID {
		t.Fatalf("OnFail: %+v", dropped)
	}
	snap := p.Snapshot(party.HostID)
	if len(snap.Entries) != 1 || snap.Entries[0].ID != e2.ID || !snap.Entries[0].Pinned {
		t.Fatalf("the dead entry must be gone and the next one pinned: %+v", snap.Entries)
	}
	// ...and playback moved on to it without anybody pressing anything.
	c.Sync()
	if np := p.Snapshot(party.HostID).NowPlaying; np == nil || np.EntryID != e2.ID {
		t.Fatalf("the next entry must be playing: %+v", np)
	}
	if q, idx, _ := eng.snapshot(); strings.Join(q, ",") != "h1,10,20,h2" || q[idx] != "20" {
		t.Fatalf("queue after the failure: %v at %d", q, idx)
	}

	// With an empty pool the host's queue goes on after a failed entry.
	eng.mu.Lock()
	eng.bad["30"] = true
	eng.mu.Unlock()
	_, _ = p.Propose("a", track("30"))
	c.Sync()
	_ = eng.Next()
	c.Sync()
	c.Sync()
	if q, idx, _ := eng.snapshot(); q[idx] != "h2" {
		t.Fatalf("after a failed entry with an empty pool the host queue must play: %v at %d", q, idx)
	}
}

// (b) on its own: the cursor is on the pinned track, which has not started.
func TestCoordinatorDoesNotDuplicateDuringAnAdvance(t *testing.T) {
	eng := newFakeEngine()
	eng.queue, eng.idx, eng.playing, eng.cur = []string{"h1"}, 0, true, "h1"
	p := party.New("p", "n", party.DefaultRules(), party.Options{})
	c := NewCoordinator(p, eng, nil, t.Logf)
	_ = p.JoinDevice("a", "Ana", "")
	_, _ = p.Propose("a", track("10"))
	c.Sync()
	eng.mu.Lock()
	eng.idx = 1 // advance: cursor first, the start is reported later
	eng.mu.Unlock()
	c.Sync()
	c.Sync()
	if q, _, _ := eng.snapshot(); strings.Join(q, ",") != "h1,10" {
		t.Fatalf("a pass during the advance duplicated the entry: %v", q)
	}
	eng.mu.Lock()
	eng.cur = "10"
	eng.mu.Unlock()
	c.TrackStarted(track("10"))
	c.Sync()
	if q, _, _ := eng.snapshot(); strings.Join(q, ",") != "h1,10" {
		t.Fatalf("queue after the start: %v", q)
	}
}

// When everything fails the cause is the engine: the pool is kept.
func TestCoordinatorKeepsThePoolWhenNothingPlays(t *testing.T) {
	eng := newFakeEngine()
	eng.bad = map[string]bool{}
	rules := party.DefaultRules()
	rules.MaxPendingPerGuest, rules.FlowFill = 0, false
	p := party.New("p", "n", rules, party.Options{})
	c := NewCoordinator(p, eng, nil, t.Logf)
	eng.started, eng.failed = c.TrackStarted, c.TrackFailed
	_ = p.JoinDevice("a", "Ana", "")
	for i := 1; i <= 8; i++ {
		id := fmt.Sprint(i)
		eng.bad[id] = true
		_, _ = p.Propose("a", track(id))
	}
	for i := 0; i < 40; i++ {
		c.Sync()
	}
	if n := len(p.Snapshot(party.HostID).Entries); n != 8-coordMaxFails {
		t.Fatalf("%d entries left, want %d: a dead engine must not drain the pool", n, 8-coordMaxFails)
	}
}

func TestFailedEntryShowsInTheSnapshot(t *testing.T) {
	s, eng := newTestServer(t, nil)
	eng.started, eng.failed = s.TrackStarted, s.TrackFailed
	eng.bad = map[string]bool{"77": true}
	code := startParty(t, s, "")
	ana := joinParty(t, s, lanPhone, code, "Ana")
	r := exec(t, s, phone(lanPhone, ana, "POST", "/api/party/proposals", `{"trackId":"77"}`))
	want(t, r, 200, "propose")
	entryID := r.str("entryId")
	var body map[string]any
	waitFor(t, "the dead entry to be dropped", func() bool {
		body = exec(t, s, phone(lanPhone, ana, "GET", "/api/party/snapshot", "")).body
		return len(body["failed"].([]any)) == 1
	})
	f := body["failed"].([]any)[0].(map[string]any)
	if f["entryId"] != entryID || f["track"].(map[string]any)["id"] != "77" || f["proposerNick"] != "Ana" || len(body["entries"].([]any)) != 0 {
		t.Fatalf("snapshot after the failure: %v", body)
	}
	// A new party starts with a clean list.
	want(t, exec(t, s, local("DELETE", "/api/party", "")), 200, "end")
	if r := exec(t, s, local("POST", "/api/party", "")); len(r.body["party"].(map[string]any)["failed"].([]any)) != 0 {
		t.Fatalf("failed list carried over: %s", r.raw)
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
	defer root.Close()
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
		{method: "GET", path: "/api/player"},                    // 403 from the middleware
		phone(lanPhone, "", "GET", "/api/player", ""),           // 401
		phone(lanPhone, "", "POST", "/api/pair", `{"code":""}`), // public
		local("GET", "/api/nope", ""),                           // 404 from the engine API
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
	fmt.Fprintf(conn, "POST /api/pair HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: 4000\r\n\r\n{\"code\":", addr)
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	answer, _ := io.ReadAll(conn)
	conn.Close()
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
	held[0].Close()
	held[1].Close()
	waitFor(t, "a connection slot to free up", func() bool { return get(time.Second) == nil })
}

// ---- finding 6 ----

func TestClosedServerOpensNothing(t *testing.T) {
	s, _ := newTestServer(t, nil)
	s.Close()
	want(t, exec(t, s, local("POST", "/api/remote/lan", `{"enabled":true}`)), 503, "enable LAN after Close")
	want(t, exec(t, s, local("POST", "/api/party", "")), 503, "create a party after Close")
	if err := s.EnableLAN(""); err == nil {
		t.Fatal("EnableLAN after Close")
	}
	if info := s.lanInfo(); info.Enabled || s.currentParty() != nil {
		t.Fatalf("a closed server has a listener or a party: %+v", info)
	}
}

func TestTrackIDsAreCatalogueIDs(t *testing.T) {
	for id, ok := range map[string]bool{
		"1": true, "3135556": true, "12345678901234567890": true,
		"": false, "0": false, "007": false, "-12": false, "12a": false, "abc": false, "1_2": false,
		"1.5": false, "1 ": false, "+1": false, "١٢٣": false, "123456789012345678901": false,
	} {
		if validTrackID(id) != ok {
			t.Errorf("validTrackID(%q) = %v", id, !ok)
		}
	}
	s, _ := newTestServer(t, nil)
	code := startParty(t, s, "")
	ana := joinParty(t, s, lanPhone, code, "Ana")
	for _, id := range []string{"-12", "12a", "abc", "0"} {
		want(t, exec(t, s, phone(lanPhone, ana, "POST", "/api/party/proposals", `{"trackId":"`+id+`"}`)), 400, "propose "+id)
	}
}

func TestSkipNeedsTwoGuestsAndHasACooldown(t *testing.T) {
	now := time.Unix(2_000_000, 0)
	var clockMu sync.Mutex
	clock := func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return now }
	advance := func(d time.Duration) { clockMu.Lock(); now = now.Add(d); clockMu.Unlock() }
	s, eng := newTestServer(t, func(c *Config) { c.Sessions.Clock = clock })
	playing := func(id string) {
		s.TrackStarted(track(id))
		waitFor(t, "now playing "+id, func() bool {
			np, _ := exec(t, s, local("GET", "/api/party/snapshot", "")).body["nowPlaying"].(map[string]any)
			return np != nil && np["track"].(map[string]any)["id"] == id
		})
	}
	skip := func(ip, token string) reply { return exec(t, s, phone(ip, token, "POST", "/api/party/skip", "")) }

	code := startParty(t, s, `{"rules":{"flowFill":false}}`)
	ana := joinParty(t, s, lanPhone, code, "Ana")
	playing("1")

	// Alone, a guest cannot skip.
	r := skip(lanPhone, ana)
	if r.code != 403 || r.str("reason") != "not_enough_guests" {
		t.Fatalf("lone guest skip: %d %s", r.code, r.raw)
	}
	if _, _, n := eng.snapshot(); n != 0 {
		t.Fatal("a lone guest skipped the track")
	}

	// With two guests it passes, and then skips are refused for a while.
	bob := joinParty(t, s, "192.168.1.51", code, "Bob")
	want(t, skip(lanPhone, ana), 200, "skip vote 1")
	if r := skip("192.168.1.51", bob); r.code != 200 || r.body["passed"] != true {
		t.Fatalf("skip vote 2: %d %s", r.code, r.raw)
	}
	waitFor(t, "the skip", func() bool { _, _, n := eng.snapshot(); return n == 1 })
	playing("2")
	r = skip(lanPhone, ana)
	if r.code != 429 || r.str("error") != "skip_cooldown" || r.header.Get("Retry-After") != "30" {
		t.Fatalf("skip during the cooldown: %d %s (Retry-After %q)", r.code, r.raw, r.header.Get("Retry-After"))
	}
	advance(31 * time.Second)
	want(t, skip(lanPhone, ana), 200, "skip after the cooldown")

	// The host may decide that one vote is enough.
	want(t, exec(t, s, phone("192.168.1.51", bob, "DELETE", "/api/session", "")), 200, "Bob leaves")
	// Ana's standing vote tips the tally when Bob leaves (the party counts
	// present guests). That is a lone skip as well: nothing happens.
	time.Sleep(30 * time.Millisecond)
	if _, _, n := eng.snapshot(); n != 1 {
		t.Fatalf("a guest leaving let the last one skip (%d skips)", n)
	}
	playing("3")
	want(t, skip(lanPhone, ana), 403, "lone guest again")
	want(t, exec(t, s, local("PATCH", "/api/party/rules", `{"votes":true}`)), 200, "an unrelated rule changes nothing")
	want(t, skip(lanPhone, ana), 403, "still not allowed")
	want(t, exec(t, s, local("PATCH", "/api/party/rules", `{"voteSkipMinVotes":1}`)), 200, "host allows a lone skip")
	if r := skip(lanPhone, ana); r.code != 200 || r.body["passed"] != true {
		t.Fatalf("lone skip after the host allowed it: %d %s", r.code, r.raw)
	}
	advance(31 * time.Second)
	playing("4")
	want(t, exec(t, s, local("PATCH", "/api/party/rules", `{"voteSkipMinVotes":2}`)), 200, "host takes it back")
	want(t, skip(lanPhone, ana), 403, "lone guest after the rule went back")
}

// Presence follows the open streams of a guest, also when they open and close
// at the same time (run with -race).
func TestPresenceFollowsStreams(t *testing.T) {
	s, _ := newTestServer(t, nil)
	ts := httptest.NewServer(s)
	defer ts.Close()
	code := startParty(t, s, "")
	r := postJSON(t, ts.URL+"/api/party/join", "", `{"code":"`+code+`","nick":"Ana"}`)
	token := r.str("token")
	present := func() bool {
		g := exec(t, s, local("GET", "/api/party/snapshot", "")).body["guests"].([]any)[0].(map[string]any)
		return g["present"] == true
	}
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+"/api/party/events", nil)
			req.Header.Set("X-OpenDeezer-Session", token)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return
			}
			buf := make([]byte, 64)
			_, _ = resp.Body.Read(buf)
			resp.Body.Close()
		}()
	}
	wg.Wait()
	waitFor(t, "the guest to be away once every stream is closed", func() bool { return !present() })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ticket := postJSON(t, ts.URL+"/api/sse-ticket", token, "").str("ticket")
	if resp, _ := openStream(t, ctx, ts.URL+"/api/party/events?ticket="+ticket, ""); resp.StatusCode != 200 {
		t.Fatalf("stream: %d", resp.StatusCode)
	}
	waitFor(t, "the guest to be present with a stream open", present)
}

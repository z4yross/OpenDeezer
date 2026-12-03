package websession

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 1, 2, 20, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newManager(t *testing.T, mutate func(*Config)) (*Manager, *fakeClock) {
	t.Helper()
	clk := newClock()
	cfg := Config{Clock: clk.Now}
	if mutate != nil {
		mutate(&cfg)
	}
	return New(cfg), clk
}

func TestTokenValidationAndRevocation(t *testing.T) {
	m, clk := newManager(t, nil)
	tok1, s1 := mustJoin(t, m, "192.168.1.20")
	clk.Advance(time.Minute)
	tok2, s2 := mustJoin(t, m, "192.168.1.21")
	if tok1 == tok2 || s1.ID == s2.ID {
		t.Fatal("tokens and ids must be unique")
	}

	cases := []struct {
		name  string
		token string
		want  bool
	}{
		{"valid", tok1, true},
		{"empty", "", false},
		{"session id is not a token", s1.ID, false},
		{"truncated", tok1[:len(tok1)-1], false},
		{"garbage", strings.Repeat("A", 43), false},
		{"oversized", strings.Repeat("A", 500), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, ok := m.Authenticate(tc.token); ok != tc.want {
				t.Fatalf("Authenticate = %v, want %v", ok, tc.want)
			}
		})
	}

	// The store keeps a hash, not the token.
	m.mu.Lock()
	for _, s := range m.sessions {
		if string(s.hash[:]) == tok1 || string(s.hash[:]) == tok2 {
			t.Error("token stored in clear")
		}
	}
	m.mu.Unlock()

	// LastSeen moves.
	clk.Advance(10 * time.Minute)
	got, _ := m.Authenticate(tok1)
	if !got.LastSeen.Equal(clk.Now()) {
		t.Fatalf("LastSeen = %v, want %v", got.LastSeen, clk.Now())
	}

	// List is ordered by creation.
	list := m.Sessions()
	if len(list) != 2 || list[0].ID != s1.ID || list[1].ID != s2.ID {
		t.Fatalf("Sessions = %+v", list)
	}

	// Revoke one.
	if !m.Revoke(s1.ID) {
		t.Fatal("Revoke should report true")
	}
	if m.Revoke(s1.ID) {
		t.Fatal("second Revoke should report false")
	}
	if _, ok := m.Authenticate(tok1); ok {
		t.Fatal("revoked token still valid")
	}
	if _, ok := m.Authenticate(tok2); !ok {
		t.Fatal("other session must survive")
	}

	// Expiry at DeviceSessionTTL.
	clk.Advance(7 * 24 * time.Hour)
	if _, ok := m.Authenticate(tok2); ok {
		t.Fatal("expired token still valid")
	}
	if n := len(m.Sessions()); n != 0 {
		t.Fatalf("%d sessions left after expiry", n)
	}
}

func TestTickets(t *testing.T) {
	m, clk := newManager(t, nil)
	_, s := mustJoin(t, m, "192.168.1.20")

	if _, _, err := m.MintTicket("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("MintTicket for unknown session: %v", err)
	}

	tk, exp, err := m.MintTicket(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := clk.Now().Add(30 * time.Second); !exp.Equal(want) {
		t.Fatalf("ticket expiry = %v, want %v", exp, want)
	}
	if got, ok := m.RedeemTicket(tk); !ok || got.ID != s.ID {
		t.Fatal("ticket should redeem to its session")
	}
	if _, ok := m.RedeemTicket(tk); ok {
		t.Fatal("ticket must be single use")
	}

	// Expired.
	tk, _, _ = m.MintTicket(s.ID)
	clk.Advance(30 * time.Second)
	if _, ok := m.RedeemTicket(tk); ok {
		t.Fatal("expired ticket redeemed")
	}

	// Dead session.
	tk, _, _ = m.MintTicket(s.ID)
	m.Revoke(s.ID)
	if _, ok := m.RedeemTicket(tk); ok {
		t.Fatal("ticket of a revoked session redeemed")
	}

	// A ticket is not a session token and vice versa.
	tok, s2 := mustJoin(t, m, "192.168.1.21")
	tk, _, _ = m.MintTicket(s2.ID)
	if _, ok := m.Authenticate(tk); ok {
		t.Fatal("ticket accepted as session token")
	}
	if _, ok := m.RedeemTicket(tok); ok {
		t.Fatal("session token accepted as ticket")
	}

	// Pending tickets per session are capped.
	var all []string
	for i := 0; i < maxTicketsPerID+3; i++ {
		clk.Advance(time.Millisecond)
		v, _, _ := m.MintTicket(s2.ID)
		all = append(all, v)
	}
	m.mu.Lock()
	n := len(m.tickets)
	m.mu.Unlock()
	if n > maxTicketsPerID {
		t.Fatalf("%d pending tickets, cap is %d", n, maxTicketsPerID)
	}
	if _, ok := m.RedeemTicket(all[len(all)-1]); !ok {
		t.Fatal("newest ticket must survive the cap")
	}
}

func TestLimiter(t *testing.T) {
	clk := newClock()
	l := NewLimiter(1, 2, clk.Now) // 1/s, burst 2

	steps := []struct {
		advance time.Duration
		key     string
		want    bool
	}{
		{0, "a", true},
		{0, "a", true},
		{0, "a", false}, // burst spent
		{0, "b", true},  // independent key
		{500 * time.Millisecond, "a", false},
		{500 * time.Millisecond, "a", true}, // one token back after 1 s
		{0, "a", false},
		{10 * time.Second, "a", true}, // refill is capped at the burst
		{0, "a", true},
		{0, "a", false},
	}
	for i, st := range steps {
		clk.Advance(st.advance)
		if got := l.Allow(st.key); got != st.want {
			t.Fatalf("step %d: Allow(%q) = %v, want %v", i, st.key, got, st.want)
		}
	}

	if d := l.RetryAfter("a"); d != time.Second {
		t.Fatalf("RetryAfter = %v, want 1s", d)
	}
	if d := l.RetryAfter("unknown"); d != 0 {
		t.Fatalf("RetryAfter(unknown) = %v", d)
	}
	l.Forget("a")
	if !l.Allow("a") {
		t.Fatal("Forget should reset the bucket")
	}
	if !l.AllowN("c", 2) || l.AllowN("c", 1) {
		t.Fatal("AllowN should consume atomically")
	}
	if l.AllowN("d", 3) {
		t.Fatal("AllowN above the burst can never pass")
	}
}

func TestLimiterBoundedKeys(t *testing.T) {
	clk := newClock()
	l := NewLimiter(1, 1, clk.Now)
	l.maxKeys = 3
	for _, k := range []string{"a", "b", "c"} {
		if !l.Allow(k) {
			t.Fatalf("Allow(%s) should pass", k)
		}
	}
	// A full table never refuses a new key: the least recently used bucket
	// makes room (see TestLimiterFullTableEvicts).
	if !l.Allow("d") {
		t.Fatal("table full of active buckets: a new key must still get in")
	}
	clk.Advance(time.Second) // everything refilled, so it can be pruned
	if !l.Allow("e") {
		t.Fatal("idle buckets should be pruned to make room")
	}
	if l.Len() != 1 {
		t.Fatalf("Len = %d, want 1 after pruning the refilled buckets", l.Len())
	}
}

func TestLimiterConcurrent(t *testing.T) {
	l := NewLimiter(0, 100, newClock().Now)
	var wg sync.WaitGroup
	var mu sync.Mutex
	allowed := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if l.Allow("k") {
					mu.Lock()
					allowed++
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	if allowed != 100 {
		t.Fatalf("allowed = %d, want exactly the burst (100)", allowed)
	}
}

// ---- middleware ----

type reqSpec struct {
	method  string
	target  string // path and query
	host    string
	remote  string
	headers map[string]string
}

func (rs reqSpec) build() *http.Request {
	method := rs.method
	if method == "" {
		method = http.MethodGet
	}
	r := httptest.NewRequest(method, "http://placeholder"+rs.target, nil)
	r.Host = rs.host
	r.RemoteAddr = rs.remote
	for k, v := range rs.headers {
		r.Header.Set(k, v)
	}
	return r
}

func (f *mwFixture) do(rs reqSpec) *httptest.ResponseRecorder {
	f.last, f.lastURL = Identity{}, ""
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, rs.build())
	return rec
}

func TestMiddlewareRequireRoleAnonymous(t *testing.T) {
	// A public route that is nevertheless wrapped in RequireRole answers 401.
	m, _ := newManager(t, nil)
	h := m.Middleware(Options{Public: NewMatcher("/open")})(RequireRole(RoleHost, RoleDevice)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, reqSpec{target: "/open", host: "192.168.1.5:7777", remote: "192.168.1.20:5000"}.build())
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	// Without the middleware there is no identity at all.
	rec = httptest.NewRecorder()
	RequireRole(RoleHost)(http.NotFoundHandler()).ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestMiddlewareSSETicket(t *testing.T) {
	f := newFixture(t)
	const lan = "192.168.1.5:7777"
	const phone = "192.168.1.30:50000"
	get := func(target string) *httptest.ResponseRecorder {
		return f.do(reqSpec{target: target, host: lan, remote: phone})
	}

	tk, _, err := f.m.MintTicket(f.dev.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Not accepted outside SSE routes.
	if rec := get("/api/v1/player?ticket=" + tk); rec.Code != http.StatusUnauthorized {
		t.Fatalf("ticket on a non-SSE route: status %d", rec.Code)
	}
	// Not accepted for POST.
	if rec := f.do(reqSpec{method: "POST", target: "/api/v1/events?ticket=" + tk, host: lan, remote: phone}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("ticket on POST: status %d", rec.Code)
	}

	// First use works, resolves the device and hides the ticket downstream.
	rec := get("/api/v1/events?ticket=" + tk + "&since=4")
	if rec.Code != 200 {
		t.Fatalf("first use: status %d", rec.Code)
	}
	if f.last.Role != RoleDevice || f.last.SessionID != f.dev.ID {
		t.Fatalf("identity = %+v", f.last)
	}
	if strings.Contains(f.lastURL, tk) || !strings.Contains(f.lastURL, "since=4") {
		t.Fatalf("downstream URL = %q", f.lastURL)
	}

	// Second use is refused.
	if rec := get("/api/v1/events?ticket=" + tk); rec.Code != http.StatusUnauthorized {
		t.Fatalf("ticket reuse: status %d", rec.Code)
	}

	// Expired ticket.
	tk, _, _ = f.m.MintTicket(f.dev.ID)
	f.clk.Advance(31 * time.Second)
	if rec := get("/api/v1/events?ticket=" + tk); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expired ticket: status %d", rec.Code)
	}

	// The long-lived token is never accepted in the URL, even on SSE routes.
	if rec := get("/api/v1/events?ticket=" + f.devTok); rec.Code != http.StatusUnauthorized {
		t.Fatalf("session token as ticket: status %d", rec.Code)
	}

	// No ticket, no session.
	if rec := get("/api/v1/events"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no credentials: status %d", rec.Code)
	}

	// Loopback needs no ticket.
	if rec := f.do(reqSpec{target: "/api/v1/events", host: "127.0.0.1:7777", remote: "127.0.0.1:40000"}); rec.Code != 200 || !f.last.Local {
		t.Fatalf("loopback SSE: status %d identity %+v", rec.Code, f.last)
	}

	// A revoked device's pending ticket dies with the session.
	tk, _, _ = f.m.MintTicket(f.dev.ID)
	f.m.Revoke(f.dev.ID)
	if rec := get("/api/v1/events?ticket=" + tk); rec.Code != http.StatusUnauthorized {
		t.Fatalf("ticket of a revoked device: status %d", rec.Code)
	}
}

func TestMiddlewareLocalOriginsAndCORS(t *testing.T) {
	m, _ := newManager(t, nil)
	var got Identity
	h := m.Middleware(Options{LocalHosts: []string{"wails.localhost"}, LocalOrigins: []string{"wails://wails", "http://localhost:5173"}})(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got, _ = FromContext(r.Context()) }))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, reqSpec{method: "POST", target: "/api/v1/x", host: "127.0.0.1:7777", remote: "127.0.0.1:4000", headers: map[string]string{"Origin": "wails://wails", DefaultClientHeader: "1"}}.build())
	if rec.Code != 200 || !got.Local || got.Role != RoleHost {
		t.Fatalf("status %d identity %+v", rec.Code, got)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "wails://wails" {
		t.Fatal("local cross-origin caller should get CORS headers")
	}

	// Preflight from a local origin.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, reqSpec{method: "OPTIONS", target: "/api/v1/x", host: "127.0.0.1:7777", remote: "127.0.0.1:4000", headers: map[string]string{"Origin": "http://localhost:5173", "Access-Control-Request-Method": "POST"}}.build())
	if allowed := rec.Header().Get("Access-Control-Allow-Headers"); rec.Code != http.StatusNoContent || !strings.Contains(allowed, SessionHeader) || !strings.Contains(allowed, DefaultClientHeader) {
		t.Fatalf("preflight: status %d headers %v", rec.Code, rec.Header())
	}

	// The same origin over the LAN gets nothing.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, reqSpec{method: "OPTIONS", target: "/api/v1/x", host: "192.168.1.5:7777", remote: "192.168.1.9:4000", headers: map[string]string{"Origin": "wails://wails", "Access-Control-Request-Method": "POST"}}.build())
	if rec.Code != http.StatusForbidden || rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("LAN preflight: status %d", rec.Code)
	}
}

func TestRateLimitMiddleware(t *testing.T) {
	clk := newClock()
	l := NewLimiter(1, 1, clk.Now)
	h := RateLimit(l, nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	call := func(id Identity) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/api/v1/search", nil)
		h.ServeHTTP(rec, r.WithContext(WithIdentity(r.Context(), id)))
		return rec
	}
	a := Identity{Role: RoleDevice, SessionID: "a", RemoteIP: "192.168.1.30"}
	b := Identity{Role: RoleDevice, SessionID: "b", RemoteIP: "192.168.1.30"}
	if rec := call(a); rec.Code != 200 {
		t.Fatalf("first call: %d", rec.Code)
	}
	rec := call(a)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("second call: %d Retry-After=%q", rec.Code, rec.Header().Get("Retry-After"))
	}
	if rec := call(b); rec.Code != 200 {
		t.Fatalf("another session behind the same IP must have its own bucket: %d", rec.Code)
	}
	clk.Advance(time.Second)
	if rec := call(a); rec.Code != 200 {
		t.Fatalf("after refill: %d", rec.Code)
	}
}

func TestMatcher(t *testing.T) {
	m := NewMatcher("GET /api/v1/party/{id}", "POST /api/v1/party/{id}/votes/{entry}", "/api/v1/pair", "GET /assets/*", "GET /")
	cases := []struct {
		method, path string
		want         bool
	}{
		{"GET", "/api/v1/party/abc", true},
		{"HEAD", "/api/v1/party/abc", true},
		{"GET", "/api/v1/party/abc/", false}, // a trailing slash is another route
		{"POST", "/api/v1/party/abc", false},
		{"GET", "/api/v1/party", false},
		{"GET", "/api/v1/party/abc/extra", false},
		{"POST", "/api/v1/party/abc/votes/e1", true},
		{"POST", "/api/v1/pair", true},
		{"PUT", "/api/v1/pair", true},
		{"GET", "/assets", true},
		{"GET", "/assets/a/b.js", true},
		{"GET", "/assets/../api/v1/party/abc", false},
		{"GET", "/assets//x", false},
		{"GET", "/assets/./x", false},
		{"GET", "/", true},
		{"GET", "/index.html", false},
		{"GET", "", false},
		{"GET", "api/v1/pair", false},
	}
	for _, tc := range cases {
		if got := m.Match(tc.method, tc.path); got != tc.want {
			t.Errorf("Match(%s %q) = %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
	var nilMatcher *Matcher
	if nilMatcher.Match("GET", "/") {
		t.Error("nil Matcher must match nothing")
	}
}

func TestRemoteIP(t *testing.T) {
	cases := []struct{ in, want string }{
		{"192.168.1.20:5000", "192.168.1.20"},
		{"[::1]:5000", "::1"},
		{"[::ffff:127.0.0.1]:5000", "127.0.0.1"},
		{"[fe80::1%eth0]:5000", "fe80::1"},
		{"10.0.0.1", "10.0.0.1"},
		{"", ""},
		{"not-an-address", ""},
	}
	for _, tc := range cases {
		if got := RemoteIP(tc.in); got != tc.want {
			t.Errorf("RemoteIP(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if !IsLoopbackIP("127.0.0.1") || !IsLoopbackIP("::1") || IsLoopbackIP("192.168.1.1") || IsLoopbackIP("") {
		t.Error("IsLoopbackIP misclassifies")
	}
}

// ---- joining ----

// testKey and otherKey have the shape of the keys the web layer generates
// (43 base64url characters). They are test fixtures, not secrets.
const (
	testKey  = "dGVzdC1maXh0dXJlLWpvaW4ta2V5LW51bWJlci1vbmUx"
	otherKey = "dGVzdC1maXh0dXJlLWpvaW4ta2V5LW51bWJlci10d28y"
)

// openDoor sets testKey as the join key.
func openDoor(t *testing.T, m *Manager) {
	t.Helper()
	if err := m.SetJoinKey(testKey); err != nil {
		t.Fatalf("SetJoinKey: %v", err)
	}
}

// mustJoin joins from ip with testKey, opening the door first if nobody has.
func mustJoin(t *testing.T, m *Manager, ip string) (string, Session) {
	t.Helper()
	if !m.JoinOpen() {
		openDoor(t, m)
	}
	tok, s, err := m.Join(testKey, ip)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	return tok, s
}

func TestJoinKey(t *testing.T) {
	m, clk := newManager(t, nil)

	// Nobody gets in before a key is set.
	if m.JoinOpen() {
		t.Fatal("a new Manager must be closed")
	}
	for i, k := range []string{"", testKey} {
		if _, _, err := m.Join(k, fmt.Sprintf("192.168.1.%d", 10+i)); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("closed door, key %d: err = %v, want ErrInvalidKey", i, err)
		}
	}

	openDoor(t, m)
	if !m.JoinOpen() {
		t.Fatal("JoinOpen should report the key")
	}
	tok, s, err := m.Join(testKey, "192.168.1.20")
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	if s.Role != RoleDevice || s.ID == "" || s.RemoteIP != "192.168.1.20" {
		t.Fatalf("unexpected session %+v", s)
	}
	if want := clk.Now().Add(7 * 24 * time.Hour); !s.ExpiresAt.Equal(want) {
		t.Fatalf("session expiry = %v, want %v", s.ExpiresAt, want)
	}
	if !s.CreatedAt.Equal(clk.Now()) || !s.LastSeen.Equal(clk.Now()) {
		t.Fatalf("timestamps = %+v", s)
	}
	if len(tok) < 43 {
		t.Fatalf("token too short for 256 bits: %d chars", len(tok))
	}
	if got, ok := m.Authenticate(tok); !ok || got.ID != s.ID {
		t.Fatal("the token Join returned must authenticate")
	}

	// The key is multi-use: every device gets a session of its own.
	tok2, s2, err := m.Join(testKey, "192.168.1.21")
	if err != nil || tok2 == tok || s2.ID == s.ID {
		t.Fatalf("second join: err %v, same token %v, same id %v", err, tok2 == tok, s2.ID == s.ID)
	}

	// Anything but the exact key is refused.
	wrong := map[string]string{
		"empty":           "",
		"another key":     otherKey,
		"truncated":       testKey[:len(testKey)-1],
		"extended":        testKey + "A",
		"padded":          " " + testKey,
		"other case":      strings.ToLower(testKey),
		"oversized":       strings.Repeat("A", 500),
		"a session token": tok,
		"a session id":    s.ID,
	}
	i := 0
	for name, k := range wrong {
		i++
		if _, _, err := m.Join(k, fmt.Sprintf("192.168.1.%d", 100+i)); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("%s: err = %v, want ErrInvalidKey", name, err)
		}
	}
	if n := len(m.Sessions()); n != 2 {
		t.Fatalf("%d sessions after the refused joins, want 2", n)
	}

	// A new key invalidates the old one and keeps the sessions.
	if err := m.SetJoinKey(otherKey); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.Join(testKey, "192.168.1.22"); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("old key after a new one: %v", err)
	}
	if _, _, err := m.Join(otherKey, "192.168.1.22"); err != nil {
		t.Fatalf("new key: %v", err)
	}
	for _, tk := range []string{tok, tok2} {
		if _, ok := m.Authenticate(tk); !ok {
			t.Fatal("a new key must not end existing sessions")
		}
	}

	// "" closes the door: no key gets in, the previous ones included.
	if err := m.SetJoinKey(""); err != nil {
		t.Fatalf(`SetJoinKey(""): %v`, err)
	}
	if m.JoinOpen() {
		t.Fatal("door should be closed")
	}
	for i, k := range []string{otherKey, testKey, ""} {
		if _, _, err := m.Join(k, fmt.Sprintf("192.168.1.%d", 30+i)); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("closed door, key %d: err = %v, want ErrInvalidKey", i, err)
		}
	}
	if _, ok := m.Authenticate(tok); !ok {
		t.Fatal("closing the door must not end existing sessions")
	}
	if n := len(m.Sessions()); n != 3 {
		t.Fatalf("%d sessions, want 3", n)
	}

	// Opening again works.
	openDoor(t, m)
	if _, _, err := m.Join(testKey, "192.168.1.23"); err != nil {
		t.Fatalf("after reopening: %v", err)
	}
}

func TestSetJoinKeyRefusesWeakKeys(t *testing.T) {
	cases := []struct {
		name string
		key  string
		ok   bool
	}{
		{"one character", "k", false},
		{"six digits", "123456", false},
		{"just below 128 bits", strings.Repeat("k", MinJoinKeyLen-1), false},
		{"128 bits", strings.Repeat("k", MinJoinKeyLen), true},
		{"256 bits", testKey, true},
		{"longest", strings.Repeat("k", maxTokenLen), true},
		{"oversized", strings.Repeat("k", maxTokenLen+1), false},
	}
	for _, tc := range cases {
		for _, wasOpen := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/open before=%v", tc.name, wasOpen), func(t *testing.T) {
				m, _ := newManager(t, nil)
				if wasOpen {
					if err := m.SetJoinKey(otherKey); err != nil {
						t.Fatal(err)
					}
				}
				err := m.SetJoinKey(tc.key)
				if (err == nil) != tc.ok {
					t.Fatalf("SetJoinKey failed = %v, want ok=%v", err != nil, tc.ok)
				}
				if m.JoinOpen() != tc.ok {
					t.Fatalf("JoinOpen = %v, want %v", m.JoinOpen(), tc.ok)
				}
				_, _, jerr := m.Join(tc.key, "192.168.1.20")
				if tc.ok && jerr != nil {
					t.Fatalf("Join with the accepted key: %v", jerr)
				}
				if !tc.ok && !errors.Is(jerr, ErrInvalidKey) {
					t.Fatalf("Join with the refused key: %v, want ErrInvalidKey", jerr)
				}
				// A refused key does not leave the previous one working.
				if _, _, err := m.Join(otherKey, "192.168.1.21"); !errors.Is(err, ErrInvalidKey) {
					t.Fatalf("previous key: %v, want ErrInvalidKey", err)
				}
			})
		}
	}
}

func TestJoinLockout(t *testing.T) {
	const bad = "10.0.0.5"
	fail := func(t *testing.T, m *Manager, ip string, n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			if _, _, err := m.Join(otherKey, ip); !errors.Is(err, ErrInvalidKey) {
				t.Fatalf("wrong key %d from %s: err = %v, want ErrInvalidKey", i, ip, err)
			}
		}
	}

	t.Run("per address", func(t *testing.T) {
		m, clk := newManager(t, nil)
		openDoor(t, m)
		// One short of the budget: still welcome, and getting in clears the
		// count.
		fail(t, m, bad, 9)
		if _, _, err := m.Join(testKey, bad); err != nil {
			t.Fatalf("below the budget: %v", err)
		}
		fail(t, m, bad, 9)
		if _, _, err := m.Join(testKey, bad); err != nil {
			t.Fatalf("a successful join should have cleared the count: %v", err)
		}
		// The tenth wrong key locks the address: even the right key is
		// refused, with a retry hint.
		fail(t, m, bad, 10)
		_, _, err := m.Join(testKey, bad)
		var rl *RateLimitError
		if !errors.As(err, &rl) || !errors.Is(err, ErrRateLimited) {
			t.Fatalf("err = %v, want RateLimitError", err)
		}
		if rl.RetryAfter != 5*time.Minute {
			t.Fatalf("RetryAfter = %v", rl.RetryAfter)
		}
		if _, _, err := m.Join(otherKey, bad); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("wrong key while locked: %v", err)
		}
		// Another address is not affected.
		if _, _, err := m.Join(testKey, "10.0.0.6"); err != nil {
			t.Fatalf("other IP: %v", err)
		}
		// The lockout ends.
		clk.Advance(5*time.Minute - time.Second)
		if _, _, err := m.Join(testKey, bad); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("still locked expected, got %v", err)
		}
		clk.Advance(time.Second)
		if _, _, err := m.Join(testKey, bad); err != nil {
			t.Fatalf("after the lockout: %v", err)
		}
	})

	t.Run("failures outside the window do not add up", func(t *testing.T) {
		m, clk := newManager(t, nil)
		openDoor(t, m)
		fail(t, m, bad, 9)
		clk.Advance(5 * time.Minute)
		fail(t, m, bad, 9)
		if _, _, err := m.Join(testKey, bad); err != nil {
			t.Fatalf("should not be locked: %v", err)
		}
	})

	t.Run("configured budget and duration", func(t *testing.T) {
		m, clk := newManager(t, func(c *Config) { c.JoinMaxFailuresPerIP = 2; c.Lockout = time.Minute })
		openDoor(t, m)
		fail(t, m, bad, 2)
		var rl *RateLimitError
		if _, _, err := m.Join(testKey, bad); !errors.As(err, &rl) || rl.RetryAfter != time.Minute {
			t.Fatalf("err = %v (%+v), want a one minute lockout", err, rl)
		}
		clk.Advance(time.Minute)
		if _, _, err := m.Join(testKey, bad); err != nil {
			t.Fatalf("after the lockout: %v", err)
		}
	})

	t.Run("guesses at a closed door count, a new key clears lockouts", func(t *testing.T) {
		m, _ := newManager(t, nil)
		fail(t, m, bad, 10)
		if _, _, err := m.Join(testKey, bad); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("locked expected, got %v", err)
		}
		openDoor(t, m)
		if _, _, err := m.Join(testKey, bad); err != nil {
			t.Fatalf("a lockout earned against the old key outlived it: %v", err)
		}
	})
}

func TestRevokeAllAndByRole(t *testing.T) {
	var ended []Session
	m, _ := newManager(t, func(c *Config) { c.OnSessionEnd = func(s Session) { ended = append(ended, s) } })
	d1, _ := mustJoin(t, m, "192.168.1.30")
	d2, _ := mustJoin(t, m, "192.168.1.31")

	// No session is a host or an integration.
	if n := m.RevokeRole(RoleHost) + m.RevokeRole(RoleIntegration); n != 0 {
		t.Fatalf("RevokeRole(host)+RevokeRole(integration) = %d, want 0", n)
	}
	for _, tok := range []string{d1, d2} {
		if _, ok := m.Authenticate(tok); !ok {
			t.Fatal("device token must survive RevokeRole(host)")
		}
	}
	if n := m.RevokeRole(RoleDevice); n != 2 {
		t.Fatalf("RevokeRole = %d, want 2", n)
	}
	for _, tok := range []string{d1, d2} {
		if _, ok := m.Authenticate(tok); ok {
			t.Fatal("device token survived RevokeRole")
		}
	}
	d3, _ := mustJoin(t, m, "192.168.1.32")
	if n := m.RevokeAll(); n != 1 {
		t.Fatalf("RevokeAll = %d, want 1", n)
	}
	if _, ok := m.Authenticate(d3); ok {
		t.Fatal("device token survived RevokeAll")
	}
	if len(ended) != 3 {
		t.Fatalf("OnSessionEnd called %d times, want 3", len(ended))
	}
	// Revoking does not close the door.
	if !m.JoinOpen() {
		t.Fatal("revoking sessions must not touch the join key")
	}
}

func TestSessionCaps(t *testing.T) {
	m, _ := newManager(t, func(c *Config) { c.MaxDevices = 2 })
	mustJoin(t, m, "192.168.1.20")
	_, s2 := mustJoin(t, m, "192.168.1.21")
	// Refused for lack of room, time and again: neither a wrong key (no
	// lockout) nor a join (no throttle).
	for i := 0; i < 20; i++ {
		if _, _, err := m.Join(testKey, "192.168.1.22"); !errors.Is(err, ErrTooManySessions) {
			t.Fatalf("attempt %d: err = %v, want ErrTooManySessions", i, err)
		}
	}
	if n := len(m.Sessions()); n != 2 {
		t.Fatalf("%d sessions, cap 2", n)
	}
	m.Revoke(s2.ID)
	if _, _, err := m.Join(testKey, "192.168.1.22"); err != nil {
		t.Fatalf("after freeing a slot: %v", err)
	}

	t.Run("default", func(t *testing.T) {
		m, _ := newManager(t, nil)
		openDoor(t, m)
		for i := 0; i < 32; i++ {
			if _, _, err := m.Join(testKey, fmt.Sprintf("192.168.3.%d", i+1)); err != nil {
				t.Fatalf("join %d: %v", i, err)
			}
		}
		if _, _, err := m.Join(testKey, "192.168.3.200"); !errors.Is(err, ErrTooManySessions) {
			t.Fatalf("33rd device: err = %v, want ErrTooManySessions", err)
		}
	})
}

func TestDeviceSessionTTL(t *testing.T) {
	cases := []struct {
		name string
		cfg  time.Duration // 0 selects the default
		ttl  time.Duration
	}{
		{"default 7 days", 0, 7 * 24 * time.Hour},
		{"configured", time.Hour, time.Hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var ended []string
			m, clk := newManager(t, func(c *Config) {
				c.DeviceSessionTTL = tc.cfg
				c.OnSessionEnd = func(s Session) { ended = append(ended, s.ID) }
			})
			tok, s := mustJoin(t, m, "192.168.1.30")
			if want := clk.Now().Add(tc.ttl); !s.ExpiresAt.Equal(want) {
				t.Fatalf("ExpiresAt = %v, want %v", s.ExpiresAt, want)
			}
			clk.Advance(tc.ttl - time.Second)
			got, ok := m.Authenticate(tok)
			if !ok {
				t.Fatal("session ended before its TTL")
			}
			// Being used does not extend the session.
			if !got.ExpiresAt.Equal(s.ExpiresAt) {
				t.Fatalf("ExpiresAt moved to %v", got.ExpiresAt)
			}
			tk, _, err := m.MintTicket(s.ID)
			if err != nil {
				t.Fatal(err)
			}
			clk.Advance(time.Second)
			if _, ok := m.Authenticate(tok); ok {
				t.Fatal("session must not outlive DeviceSessionTTL")
			}
			if _, ok := m.RedeemTicket(tk); ok {
				t.Fatal("ticket of an expired session redeemed")
			}
			if _, ok := m.Get(s.ID); ok || len(m.Sessions()) != 0 {
				t.Fatal("expired session still listed")
			}
			if len(ended) != 1 || ended[0] != s.ID {
				t.Fatalf("OnSessionEnd calls = %v, want the expired session once", ended)
			}
		})
	}
}

func TestNoSecretInErrorsOrSessionJSON(t *testing.T) {
	m, _ := newManager(t, func(c *Config) {
		c.JoinMaxFailuresPerIP = 2
		c.MaxDevices = 1
		c.JoinBurstPerIP = 1
	})
	short := testKey[:MinJoinKeyLen-1]
	named := map[string]error{}
	named["short key"] = m.SetJoinKey(short)
	_, _, named["closed door"] = m.Join(testKey, "10.0.0.1")
	openDoor(t, m)
	_, _, named["wrong key"] = m.Join(otherKey, "10.0.0.2")
	_, _, named["wrong key again"] = m.Join(otherKey, "10.0.0.2")
	_, _, named["locked out"] = m.Join(testKey, "10.0.0.2")
	tok, s, err := m.Join(testKey, "10.0.0.3")
	if err != nil {
		t.Fatal(err)
	}
	_, _, named["full"] = m.Join(testKey, "10.0.0.4")
	_, _, named["bad ticket session"] = m.MintTicket("nope")

	secrets := map[string]string{"join key": testKey, "wrong key": otherKey, "short key": short, "token": tok}
	leaks := func(text string) string {
		for name, v := range secrets {
			if strings.Contains(text, v) {
				return name
			}
		}
		return ""
	}
	wantKind := map[string]error{
		"closed door": ErrInvalidKey, "wrong key": ErrInvalidKey, "wrong key again": ErrInvalidKey,
		"locked out": ErrRateLimited, "full": ErrTooManySessions, "bad ticket session": ErrNotFound,
	}
	for name, err := range named {
		if err == nil {
			t.Fatalf("%s: expected an error", name)
		}
		if want := wantKind[name]; want != nil && !errors.Is(err, want) {
			t.Fatalf("%s: err is not the expected kind", name)
		}
		if what := leaks(err.Error() + fmt.Sprintf(" %v %+v %#v", err, err, err)); what != "" {
			t.Fatalf("%s: error text contains the %s", name, what)
		}
	}

	// The throttle error, with the token of a second session in play.
	m.Revoke(s.ID)
	if _, _, err := m.Join(testKey, "10.0.0.3"); !errors.Is(err, ErrRateLimited) {
		t.Fatal("setup: the address should be throttled")
	} else if what := leaks(fmt.Sprintf("%v %+v %#v", err, err, err)); what != "" {
		t.Fatalf("throttle error text contains the %s", what)
	}
	tok, s, err = m.Join(testKey, "10.0.0.5")
	if err != nil {
		t.Fatal(err)
	}
	secrets["token"] = tok
	tk, _, err := m.MintTicket(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	secrets["ticket"] = tk

	// Every public description of the session: the one Join returned, the
	// lookups and the list.
	auth, _ := m.Authenticate(tok)
	got, _ := m.Get(s.ID)
	for name, v := range map[string]any{"Join": s, "Authenticate": auth, "Get": got, "Sessions": m.Sessions()} {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if what := leaks(string(raw) + fmt.Sprintf(" %v %+v %#v", v, v, v)); what != "" {
			t.Fatalf("%s: the session description contains the %s", name, what)
		}
	}
	// The JSON shape is exactly the documented one, so a new field (a token,
	// say) has to be added here on purpose.
	raw, _ := json.Marshal(s)
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	want := []string{"createdAt", "expiresAt", "id", "lastSeen", "remoteIp", "role"}
	if len(fields) != len(want) {
		t.Fatalf("Session JSON has %d fields, want %v", len(fields), want)
	}
	for _, k := range want {
		if _, ok := fields[k]; !ok {
			t.Fatalf("Session JSON lacks %q", k)
		}
	}
	if fields["role"] != string(RoleDevice) {
		t.Fatalf("role = %v", fields["role"])
	}

	// The Manager keeps hashes only.
	m.mu.Lock()
	defer m.mu.Unlock()
	if what := leaks(fmt.Sprintf("%s %s", m.joinHash[:], fmt.Sprint(m.byHash, m.tickets))); what != "" {
		t.Fatalf("the Manager stores the %s in clear", what)
	}
}

func TestManagerConcurrent(t *testing.T) {
	m, _ := newManager(t, nil)
	openDoor(t, m)
	var wg sync.WaitGroup
	var mu sync.Mutex
	tokens := map[string]bool{}
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ip := "192.168.2." + string(rune('1'+i%9))
			tok, s, err := m.Join(testKey, ip)
			if err != nil {
				t.Errorf("Join: %v", err)
				return
			}
			mu.Lock()
			dup := tokens[tok]
			tokens[tok] = true
			mu.Unlock()
			if dup {
				t.Error("duplicate token")
			}
			m.Authenticate(tok)
			if tk, _, err := m.MintTicket(s.ID); err == nil {
				m.RedeemTicket(tk)
			}
			m.Sessions()
			m.JoinOpen()
			if i%4 == 0 {
				m.Revoke(s.ID)
			}
		}(i)
	}
	wg.Wait()
	ids := map[string]bool{}
	for _, s := range m.Sessions() {
		if ids[s.ID] || s.Role != RoleDevice {
			t.Fatalf("duplicate id or wrong role: %+v", s)
		}
		ids[s.ID] = true
	}
	// 16 joins, at most two per address (no eviction), four revoked.
	if len(ids) != 12 {
		t.Fatalf("%d sessions left, want 12", len(ids))
	}
}

// ---- middleware fixture ----

type mwFixture struct {
	m       *Manager
	clk     *fakeClock
	handler http.Handler
	devTok  string
	dev     Session
	last    Identity
	lastURL string
}

func newFixture(t *testing.T) *mwFixture {
	t.Helper()
	f := &mwFixture{}
	f.m, f.clk = newManager(t, nil)
	f.devTok, f.dev = mustJoin(t, f.m, "192.168.1.30")
	opts := Options{
		Public: NewMatcher("POST /api/v1/join", "GET /", "GET /assets/*"),
		SSE:    NewMatcher("GET /api/v1/events"),
		// The dev server is trusted explicitly; static files and the
		// EventSource route cannot carry the client header.
		LocalOrigins:       []string{"http://localhost:5173"},
		ImplicitHostExempt: NewMatcher("GET /", "GET /assets/*", "GET /api/v1/events"),
	}
	deviceRoutes := NewMatcher("GET /api/v1/events", "GET /api/v1/player", "POST /api/v1/queue/{id}/move", "POST /api/v1/sse-ticket")
	mux := http.NewServeMux()
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.last, _ = FromContext(r.Context())
		f.lastURL = r.URL.String()
		w.WriteHeader(http.StatusOK)
	})
	mux.Handle("/api/v1/sessions", RequireRole(RoleHost)(ok))
	mux.Handle("/", ok)
	f.handler = f.m.Middleware(opts)(DeviceAllowlist(deviceRoutes)(mux))
	return f
}

func TestMiddlewareDecisions(t *testing.T) {
	f := newFixture(t)
	const lan = "192.168.1.5:7777"
	const phone = "192.168.1.30:50000"
	const self = "127.0.0.1:7777"
	const sock = "127.0.0.1:40000"
	devHdr := map[string]string{SessionHeader: f.devTok}
	client := map[string]string{DefaultClientHeader: "1"}
	with := func(base map[string]string, kv ...string) map[string]string {
		out := map[string]string{}
		for k, v := range base {
			out[k] = v
		}
		for i := 0; i+1 < len(kv); i += 2 {
			out[kv[i]] = kv[i+1]
		}
		return out
	}

	cases := []struct {
		name      string
		req       reqSpec
		status    int
		role      Role
		local     bool
		sessionID string
		code      string // error code of a refusal, "" to skip the check
	}{
		// Loopback: the desktop app is the implicit host.
		{"loopback 127.0.0.1 implicit host", reqSpec{target: "/api/v1/sessions", host: self, remote: sock, headers: client}, 200, RoleHost, true, "", ""},
		{"loopback localhost implicit host", reqSpec{target: "/api/v1/sessions", host: "localhost:7777", remote: "[::1]:40000", headers: client}, 200, RoleHost, true, "", ""},
		{"loopback POST same origin", reqSpec{method: "POST", target: "/api/v1/player/play", host: self, remote: sock, headers: with(client, "Origin", "http://127.0.0.1:7777")}, 200, RoleHost, true, "", ""},
		{"loopback POST from dev server origin", reqSpec{method: "POST", target: "/api/v1/player/play", host: self, remote: sock, headers: with(client, "Origin", "http://localhost:5173")}, 200, RoleHost, true, "", ""},
		{"loopback POST from foreign origin", reqSpec{method: "POST", target: "/api/v1/player/play", host: self, remote: sock, headers: map[string]string{"Origin": "https://evil.example"}}, 403, "", false, "", "forbidden_origin"},
		{"loopback POST from null origin", reqSpec{method: "POST", target: "/api/v1/player/play", host: self, remote: sock, headers: map[string]string{"Origin": "null"}}, 403, "", false, "", "forbidden_origin"},
		{"loopback cross-site GET without origin", reqSpec{target: "/api/v1/sessions", host: self, remote: sock, headers: map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "no-cors"}}, 403, "", false, "", "cross_site"},
		{"loopback cross-site form POST without origin", reqSpec{method: "POST", target: "/api/v1/player/play", host: self, remote: sock, headers: map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate"}}, 403, "", false, "", "cross_site"},
		{"loopback with DNS rebinding host", reqSpec{target: "/api/v1/sessions", host: "evil.example:7777", remote: sock}, 403, "", false, "", "forbidden_host"},
		{"loopback socket with LAN host needs a session", reqSpec{target: "/api/v1/sessions", host: lan, remote: sock}, 401, "", false, "", "session_required"},
		// A device token decides who the caller is, wherever it comes from.
		{"loopback with a device token is a device", reqSpec{target: "/api/v1/player", host: self, remote: sock, headers: with(devHdr, DefaultClientHeader, "1")}, 200, RoleDevice, false, f.dev.ID, ""},
		{"loopback with a device token is not the host", reqSpec{target: "/api/v1/sessions", host: self, remote: sock, headers: with(devHdr, DefaultClientHeader, "1")}, 403, "", false, "", "forbidden_for_devices"},
		{"loopback with an invalid token is not rescued by the client header", reqSpec{target: "/api/v1/sessions", host: self, remote: sock, headers: with(client, SessionHeader, "nope")}, 401, "", false, "", "invalid_session"},

		// Host header guard.
		{"DNS name host rejected even with session", reqSpec{target: "/api/v1/player", host: "my-pc.lan:7777", remote: phone, headers: devHdr}, 403, "", false, "", "forbidden_host"},
		{"DNS name host rejected on public route", reqSpec{method: "POST", target: "/api/v1/join", host: "evil.example", remote: phone}, 403, "", false, "", "forbidden_host"},
		{"numeric non-IP host rejected", reqSpec{target: "/api/v1/player", host: "2130706433:7777", remote: phone, headers: devHdr}, 403, "", false, "", "forbidden_host"},
		{"empty host rejected", reqSpec{target: "/api/v1/player", host: "", remote: phone, headers: devHdr}, 403, "", false, "", "forbidden_host"},
		{"localhost host from a remote socket is not local", reqSpec{target: "/api/v1/sessions", host: "localhost:7777", remote: phone, headers: client}, 401, "", false, "", "session_required"},

		// IP-literal Host.
		{"IP host without session", reqSpec{target: "/api/v1/player", host: lan, remote: phone}, 401, "", false, "", "session_required"},
		{"IP host with session header", reqSpec{target: "/api/v1/player", host: lan, remote: phone, headers: devHdr}, 200, RoleDevice, false, f.dev.ID, ""},
		{"IP host with bearer token", reqSpec{target: "/api/v1/player", host: lan, remote: phone, headers: map[string]string{"Authorization": "Bearer " + f.devTok}}, 200, RoleDevice, false, f.dev.ID, ""},
		{"IPv6 literal host with session", reqSpec{target: "/api/v1/player", host: "[fd00::5]:7777", remote: "[fd00::20]:50000", headers: devHdr}, 200, RoleDevice, false, f.dev.ID, ""},
		{"IP host with invalid token", reqSpec{target: "/api/v1/player", host: lan, remote: phone, headers: map[string]string{SessionHeader: "nope"}}, 401, "", false, "", "invalid_session"},
		{"the join key is not a session token", reqSpec{target: "/api/v1/player", host: lan, remote: phone, headers: map[string]string{SessionHeader: testKey}}, 401, "", false, "", "invalid_session"},
		{"invalid token is not rescued by a public route", reqSpec{method: "POST", target: "/api/v1/join", host: lan, remote: phone, headers: map[string]string{SessionHeader: "nope"}}, 401, "", false, "", "invalid_session"},
		{"token in query string is ignored", reqSpec{target: "/api/v1/player?token=" + f.devTok + "&session=" + f.devTok, host: lan, remote: phone}, 401, "", false, "", "session_required"},
		{"forwarded-for cannot fake loopback", reqSpec{target: "/api/v1/sessions", host: self, remote: phone, headers: with(client, "X-Forwarded-For", "127.0.0.1")}, 401, "", false, "", "session_required"},

		// Public exceptions.
		{"join endpoint is public", reqSpec{method: "POST", target: "/api/v1/join", host: lan, remote: phone, headers: map[string]string{"Origin": "http://" + lan}}, 200, "", false, "", ""},
		{"join endpoint is public without origin", reqSpec{method: "POST", target: "/api/v1/join", host: lan, remote: phone}, 200, "", false, "", ""},
		{"join endpoint is public per method", reqSpec{target: "/api/v1/join", host: lan, remote: phone}, 401, "", false, "", "session_required"},
		{"SPA shell is public", reqSpec{target: "/", host: lan, remote: phone, headers: map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate"}}, 200, "", false, "", ""},
		{"assets are public", reqSpec{target: "/assets/app.js", host: lan, remote: phone}, 200, "", false, "", ""},
		{"path traversal out of public prefix", reqSpec{target: "/assets/../api/v1/sessions", host: lan, remote: phone}, 401, "", false, "", "session_required"},
		{"cross-origin POST to join rejected", reqSpec{method: "POST", target: "/api/v1/join", host: lan, remote: phone, headers: map[string]string{"Origin": "https://evil.example"}}, 403, "", false, "", "forbidden_origin"},

		// Origin for state-changing methods.
		{"session POST same origin", reqSpec{method: "POST", target: "/api/v1/queue/q1/move", host: lan, remote: phone, headers: with(devHdr, "Origin", "http://"+lan)}, 200, RoleDevice, false, f.dev.ID, ""},
		{"session POST without origin", reqSpec{method: "POST", target: "/api/v1/queue/q1/move", host: lan, remote: phone, headers: devHdr}, 200, RoleDevice, false, f.dev.ID, ""},
		{"session POST cross origin", reqSpec{method: "POST", target: "/api/v1/queue/q1/move", host: lan, remote: phone, headers: with(devHdr, "Origin", "https://evil.example")}, 403, "", false, "", "forbidden_origin"},
		{"session POST other port is cross origin", reqSpec{method: "POST", target: "/api/v1/queue/q1/move", host: lan, remote: phone, headers: with(devHdr, "Origin", "http://192.168.1.5:9999")}, 403, "", false, "", "forbidden_origin"},
		{"session POST from loopback origin over LAN", reqSpec{method: "POST", target: "/api/v1/queue/q1/move", host: lan, remote: phone, headers: with(devHdr, "Origin", "http://localhost:5173")}, 403, "", false, "", "forbidden_origin"},
		{"session POST cross-site without origin", reqSpec{method: "POST", target: "/api/v1/queue/q1/move", host: lan, remote: phone, headers: with(devHdr, "Sec-Fetch-Site", "cross-site")}, 403, "", false, "", "cross_site"},

		// The device allowlist: default deny.
		{"device on allowlisted route", reqSpec{target: "/api/v1/player", host: lan, remote: phone, headers: devHdr}, 200, RoleDevice, false, f.dev.ID, ""},
		{"device HEAD on allowlisted GET route", reqSpec{method: "HEAD", target: "/api/v1/player", host: lan, remote: phone, headers: devHdr}, 200, RoleDevice, false, f.dev.ID, ""},
		{"device POST on allowlisted route", reqSpec{method: "POST", target: "/api/v1/queue/q1/move", host: lan, remote: phone, headers: devHdr}, 200, RoleDevice, false, f.dev.ID, ""},
		{"device wrong method on allowlisted path", reqSpec{method: "DELETE", target: "/api/v1/player", host: lan, remote: phone, headers: devHdr}, 403, "", false, "", "forbidden_for_devices"},
		{"device on unlisted route", reqSpec{method: "POST", target: "/api/v1/player/play", host: lan, remote: phone, headers: devHdr}, 403, "", false, "", "forbidden_for_devices"},
		{"device below an allowlisted route", reqSpec{target: "/api/v1/player/extra", host: lan, remote: phone, headers: devHdr}, 403, "", false, "", "forbidden_for_devices"},
		{"device on host-only route", reqSpec{target: "/api/v1/sessions", host: lan, remote: phone, headers: devHdr}, 403, "", false, "", "forbidden_for_devices"},
		{"device DELETE on host-only route", reqSpec{method: "DELETE", target: "/api/v1/sessions", host: lan, remote: phone, headers: devHdr}, 403, "", false, "", "forbidden_for_devices"},
		{"device on a public route that is not listed", reqSpec{target: "/assets/app.js", host: lan, remote: phone, headers: devHdr}, 403, "", false, "", "forbidden_for_devices"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := f.do(tc.req)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tc.status, strings.TrimSpace(rec.Body.String()))
			}
			if tc.status != 200 {
				body := rec.Body.String()
				if strings.Contains(body, f.devTok) || strings.Contains(body, testKey) {
					t.Fatal("error body leaks a secret")
				}
				if tc.code != "" && !strings.Contains(body, `"`+tc.code+`"`) {
					t.Fatalf("error body = %s, want code %q", strings.TrimSpace(body), tc.code)
				}
				return
			}
			if f.last.Role != tc.role || f.last.Local != tc.local || f.last.SessionID != tc.sessionID {
				t.Fatalf("identity = %+v, want role=%q local=%v session=%q", f.last, tc.role, tc.local, tc.sessionID)
			}
		})
	}
}

// Joining never makes a device the owner: the host role exists on the
// loopback socket only, and a request that shows a device credential is that
// device whatever else it carries.
func TestDeviceTokenNeverActsAsHost(t *testing.T) {
	m, _ := newManager(t, nil)
	tok, s := mustJoin(t, m, "192.168.1.30")
	if s.Role != RoleDevice {
		t.Fatalf("joined session has role %q", s.Role)
	}
	// Joining over loopback does not help either.
	loTok, lo := mustJoin(t, m, "127.0.0.1")
	if lo.Role != RoleDevice {
		t.Fatalf("session joined over loopback has role %q", lo.Role)
	}
	for _, x := range m.Sessions() {
		if x.Role != RoleDevice {
			t.Fatalf("session with role %q in the store", x.Role)
		}
	}

	var got Identity
	hostReached := false
	mux := http.NewServeMux()
	mux.Handle("/host", RequireRole(RoleHost)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hostReached = true })))
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got, _ = FromContext(r.Context()) }))
	// No DeviceAllowlist here: the role alone has to keep a device out.
	h := m.Middleware(Options{
		Public:             NewMatcher("GET /open"),
		SSE:                NewMatcher("GET /events"),
		ImplicitHostExempt: NewMatcher("GET /exempt", "GET /events"),
	})(mux)
	ticket := func(id string) string {
		t.Helper()
		tk, _, err := m.MintTicket(id)
		if err != nil {
			t.Fatal(err)
		}
		return tk
	}

	const lan = "192.168.1.5:7777"
	const self = "127.0.0.1:7777"
	const sock = "127.0.0.1:40000"
	carriers := []struct {
		name   string
		id     string
		host   string
		remote string
		hdr    map[string]string
	}{
		{"LAN, session header", s.ID, lan, "192.168.1.30:50000", map[string]string{SessionHeader: tok}},
		{"LAN, bearer", s.ID, lan, "192.168.1.30:50000", map[string]string{"Authorization": "Bearer " + tok}},
		{"LAN, session header and client header", s.ID, lan, "192.168.1.30:50000", map[string]string{SessionHeader: tok, DefaultClientHeader: "1"}},
		{"loopback, session header", s.ID, self, sock, map[string]string{SessionHeader: tok}},
		{"loopback, session header and client header", s.ID, self, sock, map[string]string{SessionHeader: tok, DefaultClientHeader: "1"}},
		{"loopback, bearer and client header", s.ID, "localhost:7777", "[::1]:40000", map[string]string{"Authorization": "Bearer " + tok, DefaultClientHeader: "1"}},
		{"loopback, token of a session joined over loopback", lo.ID, self, sock, map[string]string{SessionHeader: loTok, DefaultClientHeader: "1"}},
	}
	for _, c := range carriers {
		for _, target := range []string{"/host", "/whoami", "/exempt", "/open", "/events"} {
			t.Run(c.name+" "+target, func(t *testing.T) {
				got, hostReached = Identity{}, false
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, reqSpec{target: target, host: c.host, remote: c.remote, headers: c.hdr}.build())
				if target == "/host" {
					if rec.Code != http.StatusForbidden || hostReached || !strings.Contains(rec.Body.String(), "forbidden_role") {
						t.Fatalf("host-only route: status %d reached %v body %s", rec.Code, hostReached, rec.Body.String())
					}
					return
				}
				if rec.Code != 200 || got.Role != RoleDevice || got.Local || got.SessionID != c.id {
					t.Fatalf("status %d identity %+v, want the device", rec.Code, got)
				}
			})
		}
	}

	// The same through an SSE ticket, on the route where loopback would
	// otherwise be the implicit host without any header.
	for _, c := range []struct{ name, host, remote string }{
		{"LAN", lan, "192.168.1.30:50000"},
		{"loopback", self, sock},
	} {
		t.Run("ticket "+c.name, func(t *testing.T) {
			got = Identity{}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, reqSpec{target: "/events?ticket=" + ticket(s.ID), host: c.host, remote: c.remote, headers: map[string]string{DefaultClientHeader: "1"}}.build())
			if rec.Code != 200 || got.Role != RoleDevice || got.Local || got.SessionID != s.ID {
				t.Fatalf("status %d identity %+v, want the device", rec.Code, got)
			}
		})
	}

	// A dead device credential on loopback is refused, not downgraded to
	// "no credential" and so to the implicit host.
	m.Revoke(s.ID)
	for _, target := range []string{"/host", "/whoami", "/exempt", "/open"} {
		rec := httptest.NewRecorder()
		hostReached = false
		h.ServeHTTP(rec, reqSpec{target: target, host: self, remote: sock, headers: map[string]string{SessionHeader: tok, DefaultClientHeader: "1"}}.build())
		if rec.Code != http.StatusUnauthorized || hostReached {
			t.Fatalf("revoked token on %s: status %d", target, rec.Code)
		}
	}
	// Sanity: without a device credential the same loopback request is the host.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, reqSpec{target: "/host", host: self, remote: sock, headers: map[string]string{DefaultClientHeader: "1"}}.build())
	if rec.Code != 200 || !hostReached {
		t.Fatalf("implicit host: status %d", rec.Code)
	}
}

func TestDeviceAllowlist(t *testing.T) {
	allowed := NewMatcher("GET /api/v1/player", "POST /api/v1/queue/{id}/move")
	device := Identity{Role: RoleDevice, SessionID: "d1", RemoteIP: "192.168.1.30"}
	host := Identity{Role: RoleHost, Local: true, RemoteIP: "127.0.0.1"}
	integration := Identity{Role: RoleIntegration, TokenID: "t1", RemoteIP: "192.168.1.40"}
	anonymous := Identity{RemoteIP: "192.168.1.50"}
	cases := []struct {
		name    string
		matcher *Matcher
		id      *Identity // nil: no identity in the context
		method  string
		path    string
		status  int
		code    string
	}{
		{"device on a listed route", allowed, &device, "GET", "/api/v1/player", 200, ""},
		{"device on a listed route with a parameter", allowed, &device, "POST", "/api/v1/queue/q1/move", 200, ""},
		{"device, wrong method", allowed, &device, "POST", "/api/v1/player", 403, "forbidden_for_devices"},
		{"device on an unlisted route", allowed, &device, "GET", "/api/v1/account", 403, "forbidden_for_devices"},
		{"device on a route added later", allowed, &device, "GET", "/api/v1/brand-new", 403, "forbidden_for_devices"},
		{"device with an empty allowlist", NewMatcher(), &device, "GET", "/api/v1/player", 403, "forbidden_for_devices"},
		{"device with no allowlist", nil, &device, "GET", "/api/v1/player", 403, "forbidden_for_devices"},
		{"host on an unlisted route", allowed, &host, "GET", "/api/v1/account", 200, ""},
		{"host with no allowlist", nil, &host, "DELETE", "/api/v1/sessions", 200, ""},
		{"integration is not a device", allowed, &integration, "GET", "/api/v1/account", 200, ""},
		{"anonymous caller of a public route", allowed, &anonymous, "POST", "/api/v1/join", 200, ""},
		{"outside the middleware", allowed, nil, "GET", "/api/v1/player", 401, "session_required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reached := false
			h := DeviceAllowlist(tc.matcher)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true }))
			r := httptest.NewRequest(tc.method, tc.path, nil)
			if tc.id != nil {
				r = r.WithContext(WithIdentity(r.Context(), *tc.id))
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			if rec.Code != tc.status || reached != (tc.status == 200) {
				t.Fatalf("status = %d (want %d), reached = %v", rec.Code, tc.status, reached)
			}
			if tc.code != "" && !strings.Contains(rec.Body.String(), `"`+tc.code+`"`) {
				t.Fatalf("body = %s, want code %q", rec.Body.String(), tc.code)
			}
		})
	}
}

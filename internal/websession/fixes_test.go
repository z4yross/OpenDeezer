package websession

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// A full key table used to refuse every new key, the owner included.
func TestLimiterFullTableEvicts(t *testing.T) {
	clk := newClock()
	l := NewLimiter(0, 2, clk.Now) // never refills: nothing can be pruned
	l.maxKeys = 3
	for _, k := range []string{"a", "b", "c"} {
		clk.Advance(time.Second)
		if !l.Allow(k) {
			t.Fatalf("Allow(%s)", k)
		}
	}
	clk.Advance(time.Second)
	l.Allow("a") // a is now the most recently used, b the least
	steps := []struct {
		key  string
		want []string // keys expected afterwards
	}{
		{"d", []string{"a", "c", "d"}},
		{"e", []string{"a", "d", "e"}},
		{"a", []string{"a", "d", "e"}}, // known key: no eviction
	}
	for _, s := range steps {
		clk.Advance(time.Second)
		l.Allow(s.key)
		if s.key != "a" {
			// A new key always starts with a full bucket.
			if !l.Allow(s.key) || l.Allow(s.key) {
				t.Fatalf("key %s should have had exactly its burst", s.key)
			}
		}
		l.mu.Lock()
		got := map[string]bool{}
		for k := range l.buckets {
			got[k] = true
		}
		l.mu.Unlock()
		if len(got) != len(s.want) {
			t.Fatalf("after %s: keys %v, want %v", s.key, got, s.want)
		}
		for _, k := range s.want {
			if !got[k] {
				t.Fatalf("after %s: keys %v, want %v", s.key, got, s.want)
			}
		}
	}
}

func TestFailTrackerFullTableStillCounts(t *testing.T) {
	now := newClock().Now()
	f := newFailTracker(3, 0, time.Minute, time.Minute)
	f.maxKeys = 2
	for i := 0; i < 3; i++ {
		f.fail("locked", now)
	}
	f.fail("idle", now)
	if f.blocked("locked", now) == 0 {
		t.Fatal("setup: key should be locked")
	}
	// The table is full; a third source must still be counted and locked,
	// at the expense of the unlocked entry, not of the locked one.
	for i := 0; i < 3; i++ {
		if f.blocked("new", now) > 0 {
			t.Fatalf("locked after %d failures", i)
		}
		f.fail("new", now)
	}
	if f.blocked("new", now) == 0 {
		t.Fatal("failures of a source beyond the table size were not counted")
	}
	if f.blocked("locked", now) == 0 {
		t.Fatal("a locked source was evicted")
	}
	if len(f.keys) > 2 {
		t.Fatalf("table holds %d keys, cap 2", len(f.keys))
	}
	// No global budget: nobody else is affected.
	if f.blocked("innocent", now) != 0 {
		t.Fatal("global lockout without a global budget")
	}
}

func TestRateLimitNeverLimitsTheOwner(t *testing.T) {
	clk := newClock()
	sessions := NewLimiter(0, 1, clk.Now)
	anonymous := NewLimiter(0, 1, clk.Now)
	anonymous.maxKeys = 4
	h := RateLimit(sessions, anonymous)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	call := func(id Identity) int {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/api/v1/search", nil)
		h.ServeHTTP(rec, r.WithContext(WithIdentity(r.Context(), id)))
		return rec.Code
	}

	device := Identity{Role: RoleDevice, SessionID: "g1", RemoteIP: "192.168.1.30"}
	if call(device) != 200 || call(device) != http.StatusTooManyRequests {
		t.Fatal("setup: the device bucket should be spent")
	}
	// A flood of anonymous addresses, far beyond the anonymous table.
	for i := 0; i < 200; i++ {
		call(Identity{RemoteIP: fmt.Sprintf("10.0.0.%d", i+1)})
	}
	if anonymous.Len() > 4 {
		t.Fatalf("anonymous table grew to %d", anonymous.Len())
	}

	cases := []struct {
		name string
		id   Identity
		want int
	}{
		{"implicit local host", Identity{Role: RoleHost, Local: true, RemoteIP: "127.0.0.1"}, 200},
		{"local caller without a role", Identity{Local: true, RemoteIP: "127.0.0.1"}, 200},
		{"integration credential", Identity{Role: RoleIntegration, TokenID: "t1", RemoteIP: "192.168.1.20"}, 200},
		// The flood neither evicted the spent device bucket nor used up the
		// budget of other sessions.
		{"spent device stays limited", device, http.StatusTooManyRequests},
		{"another device behind a flooding address", Identity{Role: RoleDevice, SessionID: "g2", RemoteIP: "10.0.0.1"}, 200},
		{"new anonymous address still gets in", Identity{RemoteIP: "10.9.9.9"}, 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := call(tc.id); got != tc.want {
				t.Fatalf("status = %d, want %d", got, tc.want)
			}
			if tc.id.Local || tc.id.Role == RoleHost || tc.id.Role == RoleIntegration {
				for i := 0; i < 20; i++ { // far past any burst
					if got := call(tc.id); got != 200 {
						t.Fatalf("owner limited on call %d: %d", i, got)
					}
				}
			}
		})
	}
	if sessions.Len() != 2 {
		t.Fatalf("session table holds %d keys, want only the two devices", sessions.Len())
	}

	// Anonymous IPv6 callers share one bucket per /64.
	a := Identity{RemoteIP: "fd00:1:2:3::1"}
	b := Identity{RemoteIP: "fd00:1:2:3::2"}
	if a.RateKey() != b.RateKey() || a.RateKey() == (Identity{RemoteIP: "fd00:1:2:4::1"}).RateKey() {
		t.Fatalf("RateKey grouping: %q %q", a.RateKey(), b.RateKey())
	}
}

// Loopback used to mean host for any request that got past the Origin check.
func TestImplicitHostNeedsClientHeader(t *testing.T) {
	f := newFixture(t)
	const self = "127.0.0.1:7777"
	const sock = "127.0.0.1:40000"
	client := DefaultClientHeader
	cases := []struct {
		name    string
		req     reqSpec
		status  int
		role    Role
		local   bool
		wantACO string // Access-Control-Allow-Origin
	}{
		// API routes: no header, no host.
		{"plain GET, no browser headers", reqSpec{target: "/api/v1/sessions", host: self, remote: sock}, 403, "", false, ""},
		{"cross-site top-level navigation", reqSpec{target: "/api/v1/sessions", host: self, remote: sock, headers: map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}}, 403, "", false, ""},
		{"same-site subresource GET", reqSpec{target: "/api/v1/sessions", host: self, remote: sock, headers: map[string]string{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "no-cors"}}, 403, "", false, ""},
		{"same-origin POST without the header", reqSpec{method: "POST", target: "/api/v1/player/play", host: self, remote: sock, headers: map[string]string{"Origin": "http://" + self}}, 403, "", false, ""},
		{"with the header", reqSpec{target: "/api/v1/sessions", host: self, remote: sock, headers: map[string]string{client: "1"}}, 200, RoleHost, true, ""},
		{"same-origin POST with the header", reqSpec{method: "POST", target: "/api/v1/player/play", host: self, remote: sock, headers: map[string]string{client: "1", "Origin": "http://" + self}}, 200, RoleHost, true, ""},
		{"empty header value", reqSpec{target: "/api/v1/sessions", host: self, remote: sock, headers: map[string]string{client: ""}}, 403, "", false, ""},
		{"the header does not make a LAN caller the host", reqSpec{target: "/api/v1/sessions", host: "192.168.1.5:7777", remote: "192.168.1.20:50000", headers: map[string]string{client: "1"}}, 401, "", false, ""},

		// Origins: only the API's own and the explicit list.
		{"listed dev origin", reqSpec{method: "POST", target: "/api/v1/player/play", host: self, remote: sock, headers: map[string]string{client: "1", "Origin": "http://localhost:5173"}}, 200, RoleHost, true, "http://localhost:5173"},
		{"unlisted loopback port", reqSpec{method: "POST", target: "/api/v1/player/play", host: self, remote: sock, headers: map[string]string{client: "1", "Origin": "http://localhost:9999"}}, 403, "", false, ""},
		{"unlisted loopback IP origin", reqSpec{target: "/api/v1/sessions", host: self, remote: sock, headers: map[string]string{client: "1", "Origin": "http://127.0.0.1:8080"}}, 403, "", false, ""},
		{"*.localhost origin", reqSpec{target: "/api/v1/sessions", host: self, remote: sock, headers: map[string]string{client: "1", "Origin": "http://evil.localhost:7777"}}, 403, "", false, ""},
		{"same host, https scheme, other port", reqSpec{target: "/api/v1/sessions", host: self, remote: sock, headers: map[string]string{client: "1", "Origin": "https://127.0.0.1:7778"}}, 403, "", false, ""},
		{"preflight from an unlisted loopback origin", reqSpec{method: "OPTIONS", target: "/api/v1/player/play", host: self, remote: sock, headers: map[string]string{"Origin": "http://localhost:9999", "Access-Control-Request-Method": "POST", "Access-Control-Request-Headers": client}}, 403, "", false, ""},
		{"preflight from the listed origin", reqSpec{method: "OPTIONS", target: "/api/v1/player/play", host: self, remote: sock, headers: map[string]string{"Origin": "http://localhost:5173", "Access-Control-Request-Method": "POST", "Access-Control-Request-Headers": client}}, 204, "", false, "http://localhost:5173"},

		// Exempt routes (static files, EventSource) and public routes.
		{"SPA shell", reqSpec{target: "/", host: self, remote: sock, headers: map[string]string{"Sec-Fetch-Site": "none", "Sec-Fetch-Mode": "navigate"}}, 200, RoleHost, true, ""},
		{"asset", reqSpec{target: "/assets/app.js", host: self, remote: sock}, 200, RoleHost, true, ""},
		{"event stream", reqSpec{target: "/api/v1/events", host: self, remote: sock}, 200, RoleHost, true, ""},
		{"event stream from a foreign origin", reqSpec{target: "/api/v1/events", host: self, remote: sock, headers: map[string]string{"Origin": "https://evil.example"}}, 403, "", false, ""},
		{"exemption is per method", reqSpec{method: "POST", target: "/api/v1/events", host: self, remote: sock}, 403, "", false, ""},
		{"public route without the header is anonymous", reqSpec{method: "POST", target: "/api/v1/join", host: self, remote: sock}, 200, "", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := f.do(tc.req)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tc.status, rec.Body.String())
			}
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != tc.wantACO {
				t.Fatalf("Access-Control-Allow-Origin = %q, want %q", got, tc.wantACO)
			}
			if tc.status == 200 && (f.last.Role != tc.role || f.last.Local != tc.local) {
				t.Fatalf("identity = %+v, want role=%q local=%v", f.last, tc.role, tc.local)
			}
		})
	}

	t.Run("configurable header name", func(t *testing.T) {
		m, _ := newManager(t, nil)
		h := m.Middleware(Options{ClientHeader: "X-Mine"})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		for header, want := range map[string]int{"X-Mine": 200, DefaultClientHeader: 403} {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, reqSpec{target: "/api/v1/x", host: self, remote: sock, headers: map[string]string{header: "1"}}.build())
			if rec.Code != want {
				t.Fatalf("%s: status %d, want %d", header, rec.Code, want)
			}
		}
	})
}

// The matcher used to look at the decoded path while the router dispatched on
// the escaped one.
func TestEncodedSlashesAreRejected(t *testing.T) {
	m, _ := newManager(t, nil)
	devTok, _ := mustJoin(t, m, "192.168.1.30")
	reached := ""
	mux := http.NewServeMux()
	for _, pattern := range []string{"GET /api/v1/party/{id}", "GET /api/v1/party/{id}/state", "GET /api/v1/{rest...}", "/"} {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { reached = pattern })
	}
	// Devices may read a party, nothing below it.
	h := m.Middleware(Options{})(DeviceAllowlist(NewMatcher("GET /api/v1/party/{id}", "GET /api/v1/{a}/state"))(mux))

	cases := []struct {
		target string
		status int
		route  string
	}{
		{"/api/v1/party/p1", 200, "GET /api/v1/party/{id}"},
		{"/api/v1/party/a%20b", 200, "GET /api/v1/party/{id}"},
		{"/api/v1/party/p1/state", 403, ""}, // not on the allowlist
		// "party%2Fx" is one segment for the router; decoded it used to
		// look like /api/v1/{a}/state with an extra level, or pass a
		// "{id}" entry while being dispatched elsewhere.
		{"/api/v1/party%2Fx/state", 400, ""},
		{"/api/v1/party%2fx/state", 400, ""},
		{"/api/v1/party/p1%2Fstate", 400, ""},
		{"/api/v1/party/p1%5Cstate", 400, ""},
		{"/api/v1/party/p1%5cstate", 400, ""},
		{"/api/v1/party/p1/", 403, ""}, // trailing slash is not the listed route
		{"/api/v1/p%61rty/p1", 403, ""},
		{"/api/v1/party/%2e%2e", 403, ""},
	}
	for _, tc := range cases {
		t.Run(tc.target, func(t *testing.T) {
			reached = ""
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, reqSpec{target: tc.target, host: "192.168.1.5:7777", remote: "192.168.1.30:50000", headers: map[string]string{SessionHeader: devTok}}.build())
			if rec.Code != tc.status || reached != tc.route {
				t.Fatalf("status = %d (want %d), reached %q (want %q)", rec.Code, tc.status, reached, tc.route)
			}
		})
	}
}

func TestMatcherUsesTheEscapedPath(t *testing.T) {
	m := NewMatcher("GET /api/v1/party/{id}", "GET /api/v1/party/{id}/state", "GET /assets/*", "GET /")
	cases := []struct {
		path string
		want bool
	}{
		{"/api/v1/party/abc", true},
		{"/api/v1/party/a%20b", true},       // an escaped character inside a segment is fine
		{"/api/v1/party/abc/", false},       // trailing slash is another route
		{"/api/v1/party/abc/state/", false}, //
		{"/api/v1/party%2Fabc/state", false},
		{"/api/v1/party/abc%2fstate", false},
		{"/api/v1/party/abc%5Cstate", false},
		{"/api/v1/party/abc\\state", false},
		{"/api/v1/p%61rty/abc", false}, // literals are not decoded
		{"/api/v1/party/%2e%2e", false},
		{"/api/v1/party/%2E", false},
		{"/api/v1/party/%zz", false}, // malformed escape
		{"/assets", true},
		{"/assets/", true}, // covered by the "*" pattern
		{"/assets/a/b.js", true},
		{"/assets/a/", true},
		{"/assets//a", false},
		{"/assets/%2e%2e/api/v1/party/abc", false},
		{"/", true},
		{"//", false},
	}
	for _, tc := range cases {
		if got := m.Match("GET", tc.path); got != tc.want {
			t.Errorf("Match(GET %q) = %v, want %v", tc.path, got, tc.want)
		}
	}
	r := httptest.NewRequest("GET", "http://x/api/v1/party%2Fabc/state", nil)
	if r.URL.Path != "/api/v1/party/abc/state" {
		t.Fatalf("test premise: decoded path = %q", r.URL.Path)
	}
	if m.MatchRequest(r) {
		t.Error("MatchRequest must not use the decoded path")
	}
}

func TestIPGroup(t *testing.T) {
	cases := []struct {
		ip   string
		bits int
		want string
	}{
		{"192.168.1.30", 0, "192.168.1.30"},
		{"192.168.1.30", 64, "192.168.1.30"},
		{"::ffff:192.168.1.30", 64, "192.168.1.30"},
		{"fd00:1:2:3:4:5:6:7", 0, "fd00:1:2:3::/64"},
		{"fd00:1:2:3:4:5:6:7", 64, "fd00:1:2:3::/64"},
		{"fd00:1:2:3:4:5:6:7", 48, "fd00:1:2::/48"},
		{"fd00:1:2:3:4:5:6:7", 128, "fd00:1:2:3:4:5:6:7"},
		{"fd00:1:2:3:4:5:6:7", 999, "fd00:1:2:3::/64"},
		{"fe80::1%eth0", 64, "fe80::/64"},
		{"::1", 64, "::/64"},
		{"", 64, ""},
		{"not-an-ip", 64, "not-an-ip"},
	}
	for _, tc := range cases {
		if got := IPGroup(tc.ip, tc.bits); got != tc.want {
			t.Errorf("IPGroup(%q, %d) = %q, want %q", tc.ip, tc.bits, got, tc.want)
		}
	}
}

// devicesOf counts the live sessions, of one address when ip is set.
func devicesOf(m *Manager, ip string) int {
	n := 0
	for _, s := range m.Sessions() {
		if ip == "" || s.RemoteIP == ip {
			n++
		}
	}
	return n
}

// One device used to be able to join until the list was full.
func TestJoinCapsSessionsPerAddress(t *testing.T) {
	cases := []struct {
		name   string
		perIP  int // 0 selects the default (4)
		joins  int
		expect int
	}{
		{"default cap", 0, 20, 4},
		{"cap of one", 1, 10, 1},
		{"cap of three", 3, 10, 3},
		{"below the cap", 0, 3, 3},
		{"at the cap", 0, 4, 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var ended []string
			m, clk := newManager(t, func(c *Config) {
				c.MaxDevicesPerIP = tc.perIP
				c.OnSessionEnd = func(s Session) { ended = append(ended, s.ID) }
			})
			benTok, _ := mustJoin(t, m, "192.168.1.31")
			var tokens, ids []string
			for i := 0; i < tc.joins; i++ {
				clk.Advance(time.Minute) // stay clear of the join throttle
				tok, s, err := m.Join(testKey, "192.168.1.66")
				if err != nil {
					t.Fatalf("join %d: %v", i, err)
				}
				tokens, ids = append(tokens, tok), append(ids, s.ID)
				if n := devicesOf(m, "192.168.1.66"); n > tc.expect {
					t.Fatalf("after join %d the address holds %d sessions, cap %d", i, n, tc.expect)
				}
				// The eviction was reported before Join returned.
				wantEnded := i + 1 - tc.expect
				if wantEnded < 0 {
					wantEnded = 0
				}
				if len(ended) != wantEnded {
					t.Fatalf("after join %d OnSessionEnd ran %d times, want %d", i, len(ended), wantEnded)
				}
			}
			if n := devicesOf(m, "192.168.1.66"); n != tc.expect {
				t.Fatalf("address holds %d sessions, want %d", n, tc.expect)
			}
			if n := devicesOf(m, ""); n != tc.expect+1 {
				t.Fatalf("%d sessions in all, want %d", n, tc.expect+1)
			}
			// The oldest sessions were ended, in order, and reported; the
			// newest survive.
			evicted := tc.joins - tc.expect
			if len(ended) != evicted || (evicted > 0 && !reflect.DeepEqual(ended, ids[:evicted])) {
				t.Fatalf("OnSessionEnd got %v, want %v", ended, ids[:evicted])
			}
			for i, tok := range tokens {
				if _, ok := m.Authenticate(tok); ok != (i >= evicted) {
					t.Fatalf("token %d: authenticated = %v", i, ok)
				}
			}
			if _, ok := m.Authenticate(benTok); !ok {
				t.Fatal("a session of another address was evicted")
			}
		})
	}

	t.Run("sessions created at the same instant go in creation order", func(t *testing.T) {
		var ended []string
		m, _ := newManager(t, func(c *Config) {
			c.MaxDevicesPerIP = 2
			c.OnSessionEnd = func(s Session) { ended = append(ended, s.ID) }
		})
		var ids []string
		for i := 0; i < 5; i++ { // the burst: no clock movement at all
			_, s := mustJoin(t, m, "192.168.1.66")
			ids = append(ids, s.ID)
		}
		if !reflect.DeepEqual(ended, ids[:3]) {
			t.Fatalf("OnSessionEnd got %v, want %v", ended, ids[:3])
		}
	})

	t.Run("eviction frees a slot when the list is full", func(t *testing.T) {
		m, _ := newManager(t, func(c *Config) { c.MaxDevices = 3; c.MaxDevicesPerIP = 2 })
		mustJoin(t, m, "192.168.1.30")
		mustJoin(t, m, "192.168.1.30")
		mustJoin(t, m, "192.168.1.31")
		if _, _, err := m.Join(testKey, "192.168.1.32"); !errors.Is(err, ErrTooManySessions) {
			t.Fatalf("new address with a full list: %v", err)
		}
		if _, _, err := m.Join(testKey, "192.168.1.31"); !errors.Is(err, ErrTooManySessions) {
			t.Fatalf("address below its cap with a full list: %v", err)
		}
		if _, _, err := m.Join(testKey, "192.168.1.30"); err != nil {
			t.Fatalf("an address at its cap replaces its oldest session: %v", err)
		}
		if n := devicesOf(m, ""); n != 3 {
			t.Fatalf("%d sessions, want 3", n)
		}
	})

	t.Run("the exact address counts, not its IPv6 /64", func(t *testing.T) {
		m, _ := newManager(t, func(c *Config) { c.MaxDevicesPerIP = 1 })
		tokA, _ := mustJoin(t, m, "fd00:1:2:3::10")
		tokB, _ := mustJoin(t, m, "fd00:1:2:3::11")
		for _, tok := range []string{tokA, tokB} {
			if _, ok := m.Authenticate(tok); !ok {
				t.Fatal("two devices of one /64 must not evict each other")
			}
		}
		mustJoin(t, m, "fd00:1:2:3::10")
		if _, ok := m.Authenticate(tokA); ok {
			t.Fatal("the same address should have replaced its own session")
		}
		if _, ok := m.Authenticate(tokB); !ok {
			t.Fatal("the neighbour was evicted")
		}
	})
}

// Successful joins used not to be rate limited at all.
func TestJoinThrottlePerAddress(t *testing.T) {
	cases := []struct {
		name   string
		first  string // address that uses the burst up
		second string // address that tries next
		want   error  // nil: second gets in
	}{
		{"same IPv4", "192.168.1.66", "192.168.1.66", ErrRateLimited},
		{"another IPv4", "192.168.1.66", "192.168.1.67", nil},
		{"same IPv6 /64", "fd00:1:2:3::10", "fd00:1:2:3:ffff::99", ErrRateLimited},
		{"another IPv6 /64", "fd00:1:2:3::10", "fd00:1:2:4::10", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, clk := newManager(t, nil)
			openDoor(t, m)
			// Refused joins do not use the budget up.
			for i := 0; i < 8; i++ {
				if _, _, err := m.Join(otherKey, tc.first); !errors.Is(err, ErrInvalidKey) {
					t.Fatalf("wrong key: %v", err)
				}
			}
			for i := 0; i < 5; i++ {
				if _, _, err := m.Join(testKey, tc.first); err != nil {
					t.Fatalf("join %d within the burst: %v", i, err)
				}
			}
			before := devicesOf(m, "")
			_, _, err := m.Join(testKey, tc.second)
			if tc.want == nil {
				if err != nil {
					t.Fatalf("unrelated address throttled: %v", err)
				}
				return
			}
			var rl *RateLimitError
			if !errors.As(err, &rl) || rl.RetryAfter != 30*time.Second {
				t.Fatalf("err = %v (%+v), want RateLimitError with 30s", err, rl)
			}
			// A throttled join neither adds nor evicts a session.
			if n := devicesOf(m, ""); n != before {
				t.Fatalf("a throttled join changed the list: %d sessions, was %d", n, before)
			}
			clk.Advance(29 * time.Second)
			if _, _, err := m.Join(testKey, tc.second); !errors.Is(err, ErrRateLimited) {
				t.Fatalf("before the interval: %v", err)
			}
			clk.Advance(time.Second)
			if _, _, err := m.Join(testKey, tc.second); err != nil {
				t.Fatalf("after the interval: %v", err)
			}
			if _, _, err := m.Join(testKey, tc.second); !errors.Is(err, ErrRateLimited) {
				t.Fatalf("only one join per interval: %v", err)
			}
		})
	}

	t.Run("configured burst and interval", func(t *testing.T) {
		m, clk := newManager(t, func(c *Config) { c.JoinBurstPerIP = 1; c.JoinInterval = time.Minute })
		mustJoin(t, m, "192.168.1.66")
		var rl *RateLimitError
		if _, _, err := m.Join(testKey, "192.168.1.66"); !errors.As(err, &rl) || rl.RetryAfter != time.Minute {
			t.Fatalf("err = %v (%+v), want RateLimitError with 1m", err, rl)
		}
		clk.Advance(time.Minute)
		mustJoin(t, m, "192.168.1.66")
	})
}

// Wrong keys from anywhere must not lock the door for everyone.
func TestJoinHasNoGlobalLockout(t *testing.T) {
	m, _ := newManager(t, nil)
	openDoor(t, m)
	for i := 0; i < 500; i++ {
		ip := fmt.Sprintf("10.0.%d.%d", i/250, i%250+1) // 500 addresses, one failure each
		if _, _, err := m.Join(otherKey, ip); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	if _, _, err := m.Join(testKey, "192.168.1.30"); err != nil {
		t.Fatalf("an innocent device is locked out: %v", err)
	}
	if !m.JoinOpen() {
		t.Fatal("wrong keys must not close the door")
	}
}

func TestLockoutGroupsIPv6(t *testing.T) {
	cases := []struct {
		name   string
		bits   int // Config.IPv6GroupBits
		victim string
		locked bool
	}{
		{"same /64 is locked", 0, "fd00:1:2:3::beef", true},
		{"another /64 is not", 0, "fd00:1:2:4::beef", false},
		{"IPv4 is not", 0, "192.168.1.30", false},
		{"grouping off: same /64 is not locked", 128, "fd00:1:2:3::beef", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := newManager(t, func(c *Config) { c.IPv6GroupBits = tc.bits })
			openDoor(t, m)
			for i := 0; i < 10; i++ { // ten addresses of one /64, one failure each
				if _, _, err := m.Join(otherKey, fmt.Sprintf("fd00:1:2:3::%x", i+1)); !errors.Is(err, ErrInvalidKey) {
					t.Fatalf("wrong key %d: %v", i, err)
				}
			}
			_, _, err := m.Join(testKey, tc.victim)
			if got := errors.Is(err, ErrRateLimited); got != tc.locked || (!tc.locked && err != nil) {
				t.Fatalf("err = %v, locked want %v", err, tc.locked)
			}
		})
	}
}

// The web layer must learn at once that a session is gone.
func TestWatchClosesWhenTheSessionEnds(t *testing.T) {
	enders := []struct {
		name string
		end  func(t *testing.T, m *Manager, s Session)
	}{
		{"Revoke", func(t *testing.T, m *Manager, s Session) { m.Revoke(s.ID) }},
		{"RevokeAll", func(t *testing.T, m *Manager, s Session) { m.RevokeAll() }},
		{"RevokeRole", func(t *testing.T, m *Manager, s Session) { m.RevokeRole(RoleDevice) }},
		{"evicted by Join", func(t *testing.T, m *Manager, s Session) {
			mustJoin(t, m, s.RemoteIP)
			mustJoin(t, m, s.RemoteIP)
		}},
	}
	for _, tc := range enders {
		t.Run(tc.name, func(t *testing.T) {
			var ended []string
			m, _ := newManager(t, func(c *Config) {
				c.MaxDevicesPerIP = 2
				c.OnSessionEnd = func(s Session) { ended = append(ended, s.ID) }
			})
			_, s := mustJoin(t, m, "192.168.1.30")
			mustJoin(t, m, "192.168.1.31")
			done1, cancel1 := m.Watch(s.ID)
			done2, cancel2 := m.Watch(s.ID)
			defer cancel2()
			if closed(done1) || closed(done2) {
				t.Fatal("watch closed while the session is alive")
			}
			cancel1()
			cancel1() // idempotent

			tc.end(t, m, s)
			if !closed(done2) {
				t.Fatal("watch not closed when the call returned")
			}
			if closed(done1) {
				t.Fatal("a cancelled watch must not fire")
			}
			found := false
			for _, id := range ended {
				found = found || id == s.ID
			}
			if !found {
				t.Fatalf("OnSessionEnd not called for the session: %v", ended)
			}
			if _, ok := m.Get(s.ID); ok {
				t.Fatal("session still alive")
			}
			m.mu.Lock()
			left := len(m.watchers[s.ID])
			m.mu.Unlock()
			if left != 0 {
				t.Fatalf("%d watchers left behind", left)
			}
		})
	}

	t.Run("a new or closed join key ends nothing", func(t *testing.T) {
		m, _ := newManager(t, nil)
		_, s := mustJoin(t, m, "192.168.1.30")
		done, cancel := m.Watch(s.ID)
		defer cancel()
		if err := m.SetJoinKey(otherKey); err != nil {
			t.Fatal(err)
		}
		if err := m.SetJoinKey(""); err != nil {
			t.Fatal(err)
		}
		if closed(done) {
			t.Fatal("SetJoinKey must leave existing sessions alone")
		}
	})

	t.Run("dead session", func(t *testing.T) {
		m, _ := newManager(t, nil)
		done, cancel := m.Watch("nope")
		defer cancel()
		if !closed(done) {
			t.Fatal("watching a session that does not exist must return a closed channel")
		}
	})

	t.Run("expiry is noticed by Reap", func(t *testing.T) {
		var ended []string
		m, clk := newManager(t, func(c *Config) { c.OnSessionEnd = func(s Session) { ended = append(ended, s.ID) } })
		_, s := mustJoin(t, m, "192.168.1.30")
		done, cancel := m.Watch(s.ID)
		defer cancel()
		if got := m.Reap(); len(got) != 0 {
			t.Fatalf("Reap ended %d live sessions", len(got))
		}
		clk.Advance(7 * 24 * time.Hour)
		if closed(done) {
			t.Fatal("nothing has called the Manager yet")
		}
		got := m.Reap()
		if len(got) != 1 || got[0].ID != s.ID || !closed(done) || len(ended) != 1 {
			t.Fatalf("Reap = %+v, watch closed = %v, OnSessionEnd calls = %d", got, closed(done), len(ended))
		}
		if len(m.Reap()) != 0 {
			t.Fatal("a session must be reaped once")
		}
	})

	t.Run("cancel releases the watch", func(t *testing.T) {
		m, _ := newManager(t, nil)
		_, s := mustJoin(t, m, "192.168.1.20")
		_, cancel := m.Watch(s.ID)
		cancel()
		m.mu.Lock()
		n := len(m.watchers)
		m.mu.Unlock()
		if n != 0 {
			t.Fatalf("%d watch entries left after cancel", n)
		}
	})
}

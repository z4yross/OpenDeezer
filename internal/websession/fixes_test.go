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

func guestsOf(m *Manager, partyID, ip string) int {
	n := 0
	for _, s := range m.Sessions() {
		if s.Role == RoleGuest && s.PartyID == partyID && (ip == "" || s.RemoteIP == ip) {
			n++
		}
	}
	return n
}

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// One device used to be able to join until the party was full.
func TestJoinCapsSessionsPerAddress(t *testing.T) {
	cases := []struct {
		name   string
		perIP  int // 0 selects the default (2)
		joins  int
		expect int
	}{
		{"default cap", 0, 64, 2},
		{"cap of one", 1, 10, 1},
		{"cap of three", 3, 10, 3},
		{"below the cap", 0, 1, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var ended []string
			m, clk := newManager(t, func(c *Config) {
				c.MaxGuestsPerIP = tc.perIP
				c.OnSessionEnd = func(s Session) { ended = append(ended, s.ID) }
			})
			code, _ := m.OpenParty("p1")
			if _, _, err := m.Join(code, "Ben", "192.168.1.31"); err != nil {
				t.Fatal(err)
			}
			var tokens, ids []string
			for i := 0; i < tc.joins; i++ {
				clk.Advance(time.Minute) // stay clear of the join throttle
				tok, s, err := m.Join(code, "Eve", "192.168.1.66")
				if err != nil {
					t.Fatalf("join %d: %v", i, err)
				}
				tokens, ids = append(tokens, tok), append(ids, s.ID)
				if n := guestsOf(m, "p1", "192.168.1.66"); n > tc.expect {
					t.Fatalf("after join %d the address holds %d sessions, cap %d", i, n, tc.expect)
				}
			}
			if n := guestsOf(m, "p1", "192.168.1.66"); n != tc.expect {
				t.Fatalf("address holds %d sessions, want %d", n, tc.expect)
			}
			if n := guestsOf(m, "p1", ""); n != tc.expect+1 {
				t.Fatalf("party holds %d guests, want %d", n, tc.expect+1)
			}
			// The oldest sessions were ended, in order, and reported; the
			// newest survive.
			evicted := tc.joins - tc.expect
			if !reflect.DeepEqual(ended, append([]string(nil), ids[:evicted]...)) && evicted > 0 {
				t.Fatalf("OnSessionEnd got %v, want %v", ended, ids[:evicted])
			}
			for i, tok := range tokens {
				if _, ok := m.Authenticate(tok); ok != (i >= evicted) {
					t.Fatalf("token %d: authenticated = %v", i, ok)
				}
			}
		})
	}

	t.Run("eviction frees a slot in a full party", func(t *testing.T) {
		m, _ := newManager(t, func(c *Config) { c.MaxGuestsPerParty = 3 })
		code, _ := m.OpenParty("p1")
		m.Join(code, "A", "192.168.1.30")
		m.Join(code, "A2", "192.168.1.30")
		m.Join(code, "B", "192.168.1.31")
		if _, _, err := m.Join(code, "C", "192.168.1.32"); !errors.Is(err, ErrTooManySessions) {
			t.Fatalf("new address in a full party: %v", err)
		}
		if _, _, err := m.Join(code, "A3", "192.168.1.30"); err != nil {
			t.Fatalf("an address at its cap replaces its oldest session: %v", err)
		}
		if n := guestsOf(m, "p1", ""); n != 3 {
			t.Fatalf("party holds %d guests, want 3", n)
		}
	})

	t.Run("the cap is per party", func(t *testing.T) {
		m, _ := newManager(t, nil)
		c1, _ := m.OpenParty("p1")
		c2, _ := m.OpenParty("p2")
		for _, c := range []string{c1, c1, c2, c2} {
			if _, _, err := m.Join(c, "A", "192.168.1.30"); err != nil {
				t.Fatal(err)
			}
		}
		if guestsOf(m, "p1", "192.168.1.30") != 2 || guestsOf(m, "p2", "192.168.1.30") != 2 {
			t.Fatal("sessions in one party must not evict those in another")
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
			code, _ := m.OpenParty("p1")
			// Refused joins do not use the budget up.
			for i := 0; i < 8; i++ {
				if _, _, err := m.Join(code, "\x00", tc.first); !errors.Is(err, ErrInvalidNick) {
					t.Fatalf("bad nick: %v", err)
				}
			}
			for i := 0; i < 5; i++ {
				if _, _, err := m.Join(code, "Eve", tc.first); err != nil {
					t.Fatalf("join %d within the burst: %v", i, err)
				}
			}
			_, _, err := m.Join(code, "Eve", tc.second)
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
			clk.Advance(29 * time.Second)
			if _, _, err := m.Join(code, "Eve", tc.second); !errors.Is(err, ErrRateLimited) {
				t.Fatalf("before the interval: %v", err)
			}
			clk.Advance(time.Second)
			if _, _, err := m.Join(code, "Eve", tc.second); err != nil {
				t.Fatalf("after the interval: %v", err)
			}
			if _, _, err := m.Join(code, "Eve", tc.second); !errors.Is(err, ErrRateLimited) {
				t.Fatalf("only one join per interval: %v", err)
			}
		})
	}
}

// 100 wrong join codes from anywhere used to lock the door for everyone.
func TestJoinHasNoGlobalLockout(t *testing.T) {
	m, _ := newManager(t, nil)
	code, _ := m.OpenParty("p1")
	for i := 0; i < 500; i++ {
		ip := fmt.Sprintf("10.0.%d.%d", i/250, i%250+1) // 500 addresses, one failure each
		if _, _, err := m.Join("AAAAAAAAAA", "Eve", ip); !errors.Is(err, ErrInvalidCode) {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	if _, _, err := m.Join(code, "Ana", "192.168.1.30"); err != nil {
		t.Fatalf("an innocent guest is locked out: %v", err)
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
		t.Run("join/"+tc.name, func(t *testing.T) {
			m, _ := newManager(t, func(c *Config) { c.IPv6GroupBits = tc.bits })
			code, _ := m.OpenParty("p1")
			for i := 0; i < 10; i++ { // ten addresses of one /64, one failure each
				m.Join("AAAAAAAAAA", "Eve", fmt.Sprintf("fd00:1:2:3::%x", i+1))
			}
			_, _, err := m.Join(code, "Ana", tc.victim)
			if got := errors.Is(err, ErrRateLimited); got != tc.locked || (!tc.locked && err != nil) {
				t.Fatalf("err = %v, locked want %v", err, tc.locked)
			}
		})
		t.Run("pair/"+tc.name, func(t *testing.T) {
			m, _ := newManager(t, func(c *Config) { c.IPv6GroupBits = tc.bits })
			code, _, _ := m.StartPairing()
			for i := 0; i < 5; i++ {
				m.Pair(wrongCode(code), fmt.Sprintf("fd00:1:2:3::%x", i+1))
			}
			_, _, err := m.Pair(code, tc.victim)
			if got := errors.Is(err, ErrRateLimited); got != tc.locked || (!tc.locked && err != nil) {
				t.Fatalf("err = %v, locked want %v", err, tc.locked)
			}
		})
	}
}

// The desktop app must be able to pair whatever the LAN does.
func TestPairLoopbackIsNeverLockedOut(t *testing.T) {
	for _, loop := range []string{"127.0.0.1", "::1"} {
		t.Run("own failures "+loop, func(t *testing.T) {
			m, _ := newManager(t, nil)
			code, _, _ := m.StartPairing()
			for i := 0; i < 50; i++ { // past the per-address and the global budget
				if _, _, err := m.Pair(wrongCode(code), loop); !errors.Is(err, ErrInvalidCode) {
					t.Fatalf("attempt %d: %v", i, err)
				}
			}
			if !m.PairingActive() {
				t.Fatal("loopback failures must not burn the code")
			}
			// They did not use the LAN's budget up either.
			if _, _, err := m.Pair(code, "192.168.1.20"); err != nil {
				t.Fatalf("LAN device after loopback failures: %v", err)
			}
		})
		t.Run("global lockout "+loop, func(t *testing.T) {
			m, _ := newManager(t, func(c *Config) { c.PairMaxFailuresGlobal = 3 })
			code, _, _ := m.StartPairing()
			// Two addresses stay below the global budget: the code survives
			// and only the offenders would be affected.
			m.Pair(wrongCode(code), "10.0.0.1")
			m.Pair(wrongCode(code), "10.0.0.2")
			if _, _, err := m.Pair(wrongCode(code), "10.0.0.3"); !errors.Is(err, ErrInvalidCode) {
				t.Fatal(err)
			}
			// Global lockout: the LAN is refused, the code is burned...
			if _, _, err := m.Pair(code, "10.0.0.9"); !errors.Is(err, ErrRateLimited) {
				t.Fatalf("LAN during the global lockout: %v", err)
			}
			// ...but loopback is not rate limited (the burned code is just
			// invalid) and pairs at once with a fresh code. StartPairing is
			// what clears the lockout, so check loopback before it.
			if _, _, err := m.Pair(code, loop); !errors.Is(err, ErrInvalidCode) {
				t.Fatalf("loopback during the global lockout: %v", err)
			}
			m.mu.Lock()
			m.pairCode, m.pairExpires = "424242", m.cfg.Clock().Add(time.Minute) // a code without clearing the lockout
			m.mu.Unlock()
			if _, _, err := m.Pair("424242", "10.0.0.9"); !errors.Is(err, ErrRateLimited) {
				t.Fatalf("LAN must stay locked: %v", err)
			}
			if _, _, err := m.Pair("424242", loop); err != nil {
				t.Fatalf("loopback must pair during the global lockout: %v", err)
			}
		})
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

	guest := Identity{Role: RoleGuest, SessionID: "g1", RemoteIP: "192.168.1.30"}
	if call(guest) != 200 || call(guest) != http.StatusTooManyRequests {
		t.Fatal("setup: the guest bucket should be spent")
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
		{"paired host session", Identity{Role: RoleHost, SessionID: "h1", RemoteIP: "192.168.1.20"}, 200},
		// The flood neither evicted the spent guest bucket nor used up the
		// budget of other sessions.
		{"spent guest stays limited", guest, http.StatusTooManyRequests},
		{"another guest behind a flooding address", Identity{Role: RoleGuest, SessionID: "g2", RemoteIP: "10.0.0.1"}, 200},
		{"new anonymous address still gets in", Identity{RemoteIP: "10.9.9.9"}, 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := call(tc.id); got != tc.want {
				t.Fatalf("status = %d, want %d", got, tc.want)
			}
			if tc.id.Local || tc.id.Role == RoleHost {
				for i := 0; i < 20; i++ { // far past any burst
					if got := call(tc.id); got != 200 {
						t.Fatalf("owner limited on call %d: %d", i, got)
					}
				}
			}
		})
	}
	if sessions.Len() != 2 {
		t.Fatalf("session table holds %d keys, want only the two guests", sessions.Len())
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
		{"public route without the header is anonymous", reqSpec{method: "POST", target: "/api/v1/pair", host: self, remote: sock}, 200, "", false, ""},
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
	code, _ := m.OpenParty("p1")
	guestTok, _, err := m.Join(code, "Juli", "192.168.1.30")
	if err != nil {
		t.Fatal(err)
	}
	reached := ""
	mux := http.NewServeMux()
	for _, pattern := range []string{"GET /api/v1/party/{id}", "GET /api/v1/party/{id}/state", "GET /api/v1/{rest...}", "/"} {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { reached = pattern })
	}
	// Guests may read a party, nothing below it.
	h := m.Middleware(Options{})(GuestAllowlist(NewMatcher("GET /api/v1/party/{id}", "GET /api/v1/{a}/state"))(mux))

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
			h.ServeHTTP(rec, reqSpec{target: tc.target, host: "192.168.1.5:7777", remote: "192.168.1.30:50000", headers: map[string]string{SessionHeader: guestTok}}.build())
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

// Bans used to be per exact address.
func TestBanGroupsIPv6(t *testing.T) {
	m, _ := newManager(t, nil)
	code, _ := m.OpenParty("p1")
	join := func(nick, ip string) (string, Session) {
		t.Helper()
		tok, s, err := m.Join(code, nick, ip)
		if err != nil {
			t.Fatalf("Join(%s, %s): %v", nick, ip, err)
		}
		return tok, s
	}
	tokA, a := join("Eve", "fd00:1:2:3::10")
	tokA2, _ := join("Eve 2", "fd00:1:2:3:aaaa::11") // same /64, another address
	tokB, _ := join("Ben", "fd00:1:2:4::10")
	_, v4 := join("Ana", "192.168.1.30")

	gone, err := m.Ban(a.ID)
	if err != nil || len(gone) != 2 {
		t.Fatalf("Ban ended %d sessions (err %v), want the two of the /64", len(gone), err)
	}
	for _, tok := range []string{tokA, tokA2} {
		if _, ok := m.Authenticate(tok); ok {
			t.Fatal("session of the banned /64 still valid")
		}
	}
	if _, ok := m.Authenticate(tokB); !ok {
		t.Fatal("another /64 must not be affected")
	}
	if _, err := m.Ban(v4.ID); err != nil {
		t.Fatal(err)
	}
	if got, want := m.Bans("p1"), []string{"192.168.1.30", "fd00:1:2:3::/64"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Bans = %v, want %v", got, want)
	}

	cases := []struct {
		ip     string
		banned bool
	}{
		{"fd00:1:2:3::10", true},
		{"fd00:1:2:3:ffff:ffff:ffff:ffff", true}, // a fresh address of the banned /64
		{"fd00:1:2:4::99", false},
		{"192.168.1.30", true},
		{"192.168.1.31", false}, // IPv4 is exact
	}
	for _, tc := range cases {
		_, _, err := m.Join(code, "Again", tc.ip)
		if got := errors.Is(err, ErrBanned); got != tc.banned || (!tc.banned && err != nil) {
			t.Errorf("Join from %s: err = %v, banned want %v", tc.ip, err, tc.banned)
		}
	}

	// Unban takes the listed prefix or any address in it.
	if m.Unban("p1", "fd00:1:2:5::1") {
		t.Fatal("Unban of an address that is not banned")
	}
	if !m.Unban("p1", "fd00:1:2:3::77") {
		t.Fatal("Unban by an address of the banned /64")
	}
	if _, _, err := m.Join(code, "Back", "fd00:1:2:3::10"); err != nil {
		t.Fatalf("after Unban: %v", err)
	}
	_, s, _ := m.Join(code, "Eve", "fd00:1:2:3::12")
	m.Ban(s.ID)
	if !m.Unban("p1", "fd00:1:2:3::/64") || !m.Unban("p1", "192.168.1.30") || len(m.Bans("p1")) != 0 {
		t.Fatalf("Unban by listed entry; bans left: %v", m.Bans("p1"))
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

// The web layer must learn at once that a session is gone.
func TestWatchClosesWhenTheSessionEnds(t *testing.T) {
	enders := []struct {
		name string
		end  func(m *Manager, s Session, joinCode string)
	}{
		{"Revoke", func(m *Manager, s Session, _ string) { m.Revoke(s.ID) }},
		{"RevokeAll", func(m *Manager, s Session, _ string) { m.RevokeAll() }},
		{"RevokeRole", func(m *Manager, s Session, _ string) { m.RevokeRole(RoleGuest) }},
		{"Kick", func(m *Manager, s Session, _ string) { m.Kick(s.ID) }},
		{"Ban", func(m *Manager, s Session, _ string) { m.Ban(s.ID) }},
		{"CloseParty", func(m *Manager, s Session, _ string) { m.CloseParty(s.PartyID) }},
		{"evicted by Join", func(m *Manager, s Session, code string) {
			m.Join(code, "Again", s.RemoteIP)
			m.Join(code, "Again", s.RemoteIP)
		}},
	}
	for _, tc := range enders {
		t.Run(tc.name, func(t *testing.T) {
			var ended []string
			m, _ := newManager(t, func(c *Config) { c.OnSessionEnd = func(s Session) { ended = append(ended, s.ID) } })
			code, _ := m.OpenParty("p1")
			_, s, _ := m.Join(code, "Ana", "192.168.1.30")
			_, other, _ := m.Join(code, "Ben", "192.168.1.31")
			done1, cancel1 := m.Watch(s.ID)
			done2, cancel2 := m.Watch(s.ID)
			defer cancel2()
			if closed(done1) || closed(done2) {
				t.Fatal("watch closed while the session is alive")
			}
			cancel1()
			cancel1() // idempotent

			tc.end(m, s, code)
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
			_ = other
			m.mu.Lock()
			left := len(m.watchers[s.ID])
			m.mu.Unlock()
			if left != 0 {
				t.Fatalf("%d watchers left behind", left)
			}
		})
	}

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
		code, _ := m.OpenParty("p1")
		_, s, _ := m.Join(code, "Ana", "192.168.1.30")
		done, cancel := m.Watch(s.ID)
		defer cancel()
		if got := m.Reap(); len(got) != 0 {
			t.Fatalf("Reap ended %d live sessions", len(got))
		}
		clk.Advance(24 * time.Hour)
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
		_, s := mustPair(t, m, "192.168.1.20")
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

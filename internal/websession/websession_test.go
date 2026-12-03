package websession

import (
	"errors"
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

func mustPair(t *testing.T, m *Manager, ip string) (string, Session) {
	t.Helper()
	code, _, err := m.StartPairing()
	if err != nil {
		t.Fatal(err)
	}
	tok, s, err := m.Pair(code, ip)
	if err != nil {
		t.Fatalf("Pair: %v", err)
	}
	return tok, s
}

// wrongCode returns a 6-digit code different from code.
func wrongCode(code string) string {
	if code == "000000" {
		return "000001"
	}
	return "000000"
}

func TestPairingCodeFormatExpiryAndSingleUse(t *testing.T) {
	m, clk := newManager(t, nil)
	code, exp, err := m.StartPairing()
	if err != nil {
		t.Fatal(err)
	}
	if len(code) != 6 || strings.Trim(code, "0123456789") != "" {
		t.Fatalf("code %q is not 6 digits", code)
	}
	if want := clk.Now().Add(5 * time.Minute); !exp.Equal(want) {
		t.Fatalf("expiry = %v, want %v", exp, want)
	}
	if !m.PairingActive() {
		t.Fatal("pairing should be active")
	}

	// Expired code is refused.
	clk.Advance(5 * time.Minute)
	if m.PairingActive() {
		t.Fatal("pairing should have expired")
	}
	if _, _, err := m.Pair(code, "192.168.1.20"); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("expired code: err = %v, want ErrInvalidCode", err)
	}

	// Fresh code works once.
	code, _, _ = m.StartPairing()
	clk.Advance(4*time.Minute + 59*time.Second)
	tok, s, err := m.Pair(" "+code+" ", "192.168.1.20")
	if err != nil {
		t.Fatalf("Pair: %v", err)
	}
	if s.Role != RoleHost || s.ID == "" || s.RemoteIP != "192.168.1.20" {
		t.Fatalf("unexpected session %+v", s)
	}
	if want := clk.Now().Add(12 * time.Hour); !s.ExpiresAt.Equal(want) {
		t.Fatalf("host session expiry = %v, want %v", s.ExpiresAt, want)
	}
	if len(tok) < 43 {
		t.Fatalf("token too short for 256 bits: %d chars", len(tok))
	}
	if m.PairingActive() {
		t.Fatal("code must be consumed")
	}
	if _, _, err := m.Pair(code, "192.168.1.21"); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("reused code: err = %v, want ErrInvalidCode", err)
	}

	// StopPairing invalidates.
	code, _, _ = m.StartPairing()
	m.StopPairing()
	if _, _, err := m.Pair(code, "192.168.1.22"); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("stopped code: err = %v", err)
	}
}

func TestPairingLockout(t *testing.T) {
	t.Run("per IP", func(t *testing.T) {
		m, clk := newManager(t, nil)
		code, _, _ := m.StartPairing()
		bad := wrongCode(code)
		for i := 0; i < 5; i++ {
			if _, _, err := m.Pair(bad, "10.0.0.5"); !errors.Is(err, ErrInvalidCode) {
				t.Fatalf("attempt %d: err = %v", i, err)
			}
		}
		// Locked: even the right code is refused, with a retry hint.
		_, _, err := m.Pair(code, "10.0.0.5")
		var rl *RateLimitError
		if !errors.As(err, &rl) || !errors.Is(err, ErrRateLimited) {
			t.Fatalf("err = %v, want RateLimitError", err)
		}
		if rl.RetryAfter != 5*time.Minute {
			t.Fatalf("RetryAfter = %v", rl.RetryAfter)
		}
		// Another address is not affected.
		if _, _, err := m.Pair(code, "10.0.0.6"); err != nil {
			t.Fatalf("other IP: %v", err)
		}
		// The lockout ends.
		code, _, _ = m.StartPairing() // also clears lockouts
		for i := 0; i < 5; i++ {
			m.Pair(wrongCode(code), "10.0.0.5")
		}
		clk.Advance(5*time.Minute - time.Second)
		if _, _, err := m.Pair(code, "10.0.0.5"); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("still locked expected, got %v", err)
		}
		clk.Advance(time.Second)
		// The code has expired by now (5 min TTL), issue another: lockout
		// state is cleared by StartPairing, so use a short-lived check
		// instead: the caller is no longer rate limited.
		if _, _, err := m.Pair(code, "10.0.0.5"); !errors.Is(err, ErrInvalidCode) {
			t.Fatalf("after lockout: err = %v, want ErrInvalidCode (expired code)", err)
		}
	})

	t.Run("failures outside the window do not add up", func(t *testing.T) {
		m, clk := newManager(t, func(c *Config) { c.PairingCodeTTL = time.Hour })
		code, _, _ := m.StartPairing()
		for i := 0; i < 4; i++ {
			m.Pair(wrongCode(code), "10.0.0.5")
		}
		clk.Advance(5 * time.Minute)
		for i := 0; i < 4; i++ {
			m.Pair(wrongCode(code), "10.0.0.5")
		}
		if _, _, err := m.Pair(code, "10.0.0.5"); err != nil {
			t.Fatalf("should not be locked: %v", err)
		}
	})

	t.Run("global lockout burns the code", func(t *testing.T) {
		m, _ := newManager(t, nil)
		code, _, _ := m.StartPairing()
		bad := wrongCode(code)
		// 20 failures spread over many addresses, below the per-IP budget.
		for i := 0; i < 20; i++ {
			ip := "10.0.1." + string(rune('0'+i%10)) + string(rune('0'+i/10))
			if _, _, err := m.Pair(bad, ip); !errors.Is(err, ErrInvalidCode) {
				t.Fatalf("attempt %d: %v", i, err)
			}
		}
		if _, _, err := m.Pair(code, "10.9.9.9"); !errors.Is(err, ErrRateLimited) {
			t.Fatalf("global lockout expected, got %v", err)
		}
		if m.PairingActive() {
			t.Fatal("code should be burned after the global budget is spent")
		}
		// A new code restores pairing.
		code, _, _ = m.StartPairing()
		if _, _, err := m.Pair(code, "10.9.9.9"); err != nil {
			t.Fatalf("after regenerate: %v", err)
		}
	})
}

func TestTokenValidationAndRevocation(t *testing.T) {
	m, clk := newManager(t, nil)
	tok1, s1 := mustPair(t, m, "192.168.1.20")
	clk.Advance(time.Minute)
	tok2, s2 := mustPair(t, m, "192.168.1.21")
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

	// Expiry at 12 h.
	clk.Advance(12 * time.Hour)
	if _, ok := m.Authenticate(tok2); ok {
		t.Fatal("expired token still valid")
	}
	if n := len(m.Sessions()); n != 0 {
		t.Fatalf("%d sessions left after expiry", n)
	}
}

func TestRevokeAllAndByRole(t *testing.T) {
	var ended []Session
	m, _ := newManager(t, func(c *Config) { c.OnSessionEnd = func(s Session) { ended = append(ended, s) } })
	hostTok, _ := mustPair(t, m, "192.168.1.20")
	code, _ := m.OpenParty("p1")
	g1, _, _ := m.Join(code, "Ana", "192.168.1.30")
	g2, _, _ := m.Join(code, "Ben", "192.168.1.31")

	if n := m.RevokeRole(RoleGuest); n != 2 {
		t.Fatalf("RevokeRole = %d, want 2", n)
	}
	for _, tok := range []string{g1, g2} {
		if _, ok := m.Authenticate(tok); ok {
			t.Fatal("guest token survived RevokeRole")
		}
	}
	if _, ok := m.Authenticate(hostTok); !ok {
		t.Fatal("host token must survive RevokeRole(guest)")
	}
	if n := m.RevokeAll(); n != 1 {
		t.Fatalf("RevokeAll = %d, want 1", n)
	}
	if _, ok := m.Authenticate(hostTok); ok {
		t.Fatal("host token survived RevokeAll")
	}
	if len(ended) != 3 {
		t.Fatalf("OnSessionEnd called %d times, want 3", len(ended))
	}
}

func TestSessionCaps(t *testing.T) {
	m, _ := newManager(t, func(c *Config) { c.MaxHostSessions = 2; c.MaxGuestsPerParty = 2 })
	mustPair(t, m, "192.168.1.20")
	_, s2 := mustPair(t, m, "192.168.1.21")
	code, _, _ := m.StartPairing()
	if _, _, err := m.Pair(code, "192.168.1.22"); !errors.Is(err, ErrTooManySessions) {
		t.Fatalf("err = %v, want ErrTooManySessions", err)
	}
	// The code was not consumed by the refused attempt.
	m.Revoke(s2.ID)
	if _, _, err := m.Pair(code, "192.168.1.22"); err != nil {
		t.Fatalf("after freeing a slot: %v", err)
	}

	jc, _ := m.OpenParty("p1")
	m.Join(jc, "A", "192.168.1.30")
	m.Join(jc, "B", "192.168.1.31")
	if _, _, err := m.Join(jc, "C", "192.168.1.32"); !errors.Is(err, ErrTooManySessions) {
		t.Fatalf("err = %v, want ErrTooManySessions", err)
	}
}

func TestPartyJoinAndGuestExpiryAtPartyEnd(t *testing.T) {
	var ended []string
	m, clk := newManager(t, func(c *Config) { c.OnSessionEnd = func(s Session) { ended = append(ended, s.ID) } })
	code, err := m.OpenParty("p1")
	if err != nil {
		t.Fatal(err)
	}
	if len(code) != joinCodeLen {
		t.Fatalf("join code length = %d", len(code))
	}
	if _, err := m.OpenParty("p1"); !errors.Is(err, ErrPartyExists) {
		t.Fatalf("second OpenParty: %v", err)
	}
	if got, ok := m.JoinCode("p1"); !ok || got != code {
		t.Fatal("JoinCode should return the active code")
	}

	// Multi-use, tolerant of typing (case, separators).
	typed := strings.ToLower(code[:5]) + "-" + strings.ToLower(code[5:])
	tok1, s1, err := m.Join(typed, "  Juli  ", "192.168.1.30")
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	if s1.Role != RoleGuest || s1.PartyID != "p1" || s1.Nick != "Juli" {
		t.Fatalf("unexpected guest %+v", s1)
	}
	_, s2, _ := m.Join(code, "juli", "192.168.1.31")
	_, s3, _ := m.Join(code, "JULI", "192.168.1.32")
	if s2.Nick != "juli (2)" || s3.Nick != "JULI (3)" {
		t.Fatalf("nicks = %q, %q", s2.Nick, s3.Nick)
	}

	if _, _, err := m.Join("ZZZZZZZZZZ", "Eve", "192.168.1.40"); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("wrong join code: %v", err)
	}
	if _, _, err := m.Join(code, "\x00bad", "192.168.1.40"); !errors.Is(err, ErrInvalidNick) {
		t.Fatalf("bad nick: %v", err)
	}

	// The party outlives the host TTL for guests only up to GuestSessionTTL.
	clk.Advance(13 * time.Hour)
	if _, ok := m.Authenticate(tok1); !ok {
		t.Fatal("guest should still be valid while the party runs")
	}

	// Rotating the code keeps guests, kills the old code.
	newCode, err := m.RotateJoinCode("p1")
	if err != nil || newCode == code {
		t.Fatalf("RotateJoinCode: %q %v", newCode, err)
	}
	if _, _, err := m.Join(code, "Late", "192.168.1.41"); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("old join code: %v", err)
	}
	if _, ok := m.Authenticate(tok1); !ok {
		t.Fatal("rotation must not end guest sessions")
	}

	// Ending the party ends every guest and the code.
	hostTok, _ := mustPair(t, m, "192.168.1.20")
	closed := m.CloseParty("p1")
	if len(closed) != 3 {
		t.Fatalf("CloseParty ended %d sessions, want 3", len(closed))
	}
	if _, ok := m.Authenticate(tok1); ok {
		t.Fatal("guest token valid after party end")
	}
	if _, _, err := m.Join(newCode, "Late", "192.168.1.41"); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("join after party end: %v", err)
	}
	if _, ok := m.Authenticate(hostTok); !ok {
		t.Fatal("host session must survive the party")
	}
	if len(ended) != 3 {
		t.Fatalf("OnSessionEnd calls = %d, want 3", len(ended))
	}
}

func TestGuestSessionTTLCap(t *testing.T) {
	m, clk := newManager(t, nil)
	code, _ := m.OpenParty("p1")
	tok, _, _ := m.Join(code, "Ana", "192.168.1.30")
	clk.Advance(24 * time.Hour)
	if _, ok := m.Authenticate(tok); ok {
		t.Fatal("guest session must not outlive GuestSessionTTL")
	}
}

func TestJoinLockout(t *testing.T) {
	m, _ := newManager(t, nil)
	code, _ := m.OpenParty("p1")
	for i := 0; i < 10; i++ {
		if _, _, err := m.Join("AAAAAAAAAA", "Eve", "192.168.1.66"); !errors.Is(err, ErrInvalidCode) {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	if _, _, err := m.Join(code, "Eve", "192.168.1.66"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v, want ErrRateLimited", err)
	}
	if _, _, err := m.Join(code, "Ana", "192.168.1.30"); err != nil {
		t.Fatalf("other guests must still get in: %v", err)
	}
}

func TestKickAndBan(t *testing.T) {
	m, _ := newManager(t, nil)
	code, _ := m.OpenParty("p1")
	_, host := mustPair(t, m, "192.168.1.20")

	tokA, a, _ := m.Join(code, "Ana", "192.168.1.30")
	tokA2, _, _ := m.Join(code, "Ana tablet", "192.168.1.30")
	tokB, b, _ := m.Join(code, "Ben", "192.168.1.31")

	// Kick: session gone, may come back.
	if _, err := m.Kick(b.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Authenticate(tokB); ok {
		t.Fatal("kicked guest still authenticated")
	}
	if _, _, err := m.Join(code, "Ben", "192.168.1.31"); err != nil {
		t.Fatalf("kicked guest should be able to rejoin: %v", err)
	}
	if _, err := m.Kick(host.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Kick must not touch host sessions: %v", err)
	}
	if _, err := m.Ban(host.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Ban must not touch host sessions: %v", err)
	}

	// Ban: every session from that address ends and the address stays out.
	gone, err := m.Ban(a.ID)
	if err != nil || len(gone) != 2 {
		t.Fatalf("Ban = %d sessions, err %v; want 2", len(gone), err)
	}
	for _, tok := range []string{tokA, tokA2} {
		if _, ok := m.Authenticate(tok); ok {
			t.Fatal("banned session still authenticated")
		}
	}
	if _, _, err := m.Join(code, "Ana again", "192.168.1.30"); !errors.Is(err, ErrBanned) {
		t.Fatalf("banned IP joined: %v", err)
	}
	// The ban survives a code rotation.
	rotated, _ := m.RotateJoinCode("p1")
	if _, _, err := m.Join(rotated, "Ana again", "192.168.1.30"); !errors.Is(err, ErrBanned) {
		t.Fatalf("banned IP joined after rotation: %v", err)
	}
	if got := m.Bans("p1"); len(got) != 1 || got[0] != "192.168.1.30" {
		t.Fatalf("Bans = %v", got)
	}
	// A ban is scoped to its party and ends with it.
	other, _ := m.OpenParty("p2")
	if _, _, err := m.Join(other, "Ana", "192.168.1.30"); err != nil {
		t.Fatalf("ban leaked into another party: %v", err)
	}
	if !m.Unban("p1", "192.168.1.30") {
		t.Fatal("Unban should report true")
	}
	if _, _, err := m.Join(rotated, "Ana", "192.168.1.30"); err != nil {
		t.Fatalf("after Unban: %v", err)
	}

	// Loopback guests are kicked but the address is not banned.
	_, lo, _ := m.Join(rotated, "Local", "127.0.0.1")
	if _, err := m.Ban(lo.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.Join(rotated, "Local", "127.0.0.1"); err != nil {
		t.Fatalf("loopback must never be IP-banned: %v", err)
	}
}

func TestTickets(t *testing.T) {
	m, clk := newManager(t, nil)
	_, s := mustPair(t, m, "192.168.1.20")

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
	tok, s2 := mustPair(t, m, "192.168.1.21")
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

func TestNormalizeNick(t *testing.T) {
	cases := []struct {
		name, in, want string
		ok             bool
	}{
		{"plain", "Juli", "Juli", true},
		{"trim and collapse", "  DJ \t  Paco\n", "DJ Paco", true},
		{"unicode letters", "Zoë 🎉", "Zoë 🎉", true},
		{"max length", strings.Repeat("a", MaxNickLen), strings.Repeat("a", MaxNickLen), true},
		{"empty", "", "", false},
		{"only spaces", "   ", "", false},
		{"too long", strings.Repeat("a", MaxNickLen+1), "", false},
		{"control char", "a\x07b", "", false},
		{"bidi override", "abc‮def", "", false},
		{"zero width", "a​b", "", false},
		{"invalid utf8", "a\xffb", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizeNick(tc.in)
			if (err == nil) != tc.ok || got != tc.want {
				t.Fatalf("NormalizeNick(%q) = %q, %v", tc.in, got, err)
			}
			if err != nil && !errors.Is(err, ErrInvalidNick) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestDedupeNickKeepsMaxLength(t *testing.T) {
	long := strings.Repeat("x", MaxNickLen)
	taken := map[string]bool{long: true}
	got := dedupeNick(long, func(s string) bool { return taken[s] })
	if got == long || len([]rune(got)) > MaxNickLen || !strings.HasSuffix(got, " (2)") {
		t.Fatalf("dedupeNick = %q", got)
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

func TestManagerConcurrent(t *testing.T) {
	m, _ := newManager(t, nil)
	code, _ := m.OpenParty("p1")
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ip := "192.168.2." + string(rune('1'+i%9))
			tok, s, err := m.Join(code, "Guest", ip)
			if err != nil {
				t.Errorf("Join: %v", err)
				return
			}
			m.Authenticate(tok)
			if tk, _, err := m.MintTicket(s.ID); err == nil {
				m.RedeemTicket(tk)
			}
			m.Sessions()
			if i%4 == 0 {
				m.Revoke(s.ID)
			}
		}(i)
	}
	wg.Wait()
	nicks := map[string]bool{}
	for _, s := range m.Sessions() {
		if nicks[s.Nick] {
			t.Fatalf("duplicate nick %q", s.Nick)
		}
		nicks[s.Nick] = true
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

type mwFixture struct {
	m        *Manager
	clk      *fakeClock
	handler  http.Handler
	hostTok  string
	host     Session
	guestTok string
	guest    Session
	last     Identity
	lastURL  string
}

func newFixture(t *testing.T) *mwFixture {
	t.Helper()
	f := &mwFixture{}
	f.m, f.clk = newManager(t, nil)
	f.hostTok, f.host = mustPair(t, f.m, "192.168.1.20")
	code, _ := f.m.OpenParty("p1")
	var err error
	f.guestTok, f.guest, err = f.m.Join(code, "Juli", "192.168.1.30")
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{
		Public: NewMatcher("POST /api/v1/pair", "POST /api/v1/party/join", "GET /", "GET /assets/*"),
		SSE:    NewMatcher("GET /api/v1/events"),
		// The dev server is trusted explicitly; static files and the
		// EventSource route cannot carry the client header.
		LocalOrigins:       []string{"http://localhost:5173"},
		ImplicitHostExempt: NewMatcher("GET /", "GET /assets/*", "GET /api/v1/events"),
	}
	guestRoutes := NewMatcher("GET /api/v1/events", "GET /api/v1/party/{id}", "POST /api/v1/party/{id}/proposals", "POST /api/v1/sse-ticket")
	mux := http.NewServeMux()
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.last, _ = FromContext(r.Context())
		f.lastURL = r.URL.String()
		w.WriteHeader(http.StatusOK)
	})
	mux.Handle("/api/v1/sessions", RequireRole(RoleHost)(ok))
	mux.Handle("/", ok)
	f.handler = f.m.Middleware(opts)(GuestAllowlist(guestRoutes)(mux))
	return f
}

func (f *mwFixture) do(rs reqSpec) *httptest.ResponseRecorder {
	f.last, f.lastURL = Identity{}, ""
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, rs.build())
	return rec
}

func TestMiddlewareDecisions(t *testing.T) {
	f := newFixture(t)
	const lan = "192.168.1.5:7777"
	const phone = "192.168.1.20:50000"
	hostHdr := map[string]string{SessionHeader: f.hostTok}
	guestHdr := map[string]string{SessionHeader: f.guestTok}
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
	}{
		// Loopback: the desktop app is the implicit host.
		{"loopback 127.0.0.1 implicit host", reqSpec{target: "/api/v1/sessions", host: "127.0.0.1:7777", remote: "127.0.0.1:40000", headers: client}, 200, RoleHost, true, ""},
		{"loopback localhost implicit host", reqSpec{target: "/api/v1/sessions", host: "localhost:7777", remote: "[::1]:40000", headers: client}, 200, RoleHost, true, ""},
		{"loopback POST same origin", reqSpec{method: "POST", target: "/api/v1/player/play", host: "127.0.0.1:7777", remote: "127.0.0.1:40000", headers: with(client, "Origin", "http://127.0.0.1:7777")}, 200, RoleHost, true, ""},
		{"loopback POST from dev server origin", reqSpec{method: "POST", target: "/api/v1/player/play", host: "127.0.0.1:7777", remote: "127.0.0.1:40000", headers: with(client, "Origin", "http://localhost:5173")}, 200, RoleHost, true, ""},
		{"loopback POST from foreign origin", reqSpec{method: "POST", target: "/api/v1/player/play", host: "127.0.0.1:7777", remote: "127.0.0.1:40000", headers: map[string]string{"Origin": "https://evil.example"}}, 403, "", false, ""},
		{"loopback POST from null origin", reqSpec{method: "POST", target: "/api/v1/player/play", host: "127.0.0.1:7777", remote: "127.0.0.1:40000", headers: map[string]string{"Origin": "null"}}, 403, "", false, ""},
		{"loopback cross-site GET without origin", reqSpec{target: "/api/v1/sessions", host: "127.0.0.1:7777", remote: "127.0.0.1:40000", headers: map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "no-cors"}}, 403, "", false, ""},
		{"loopback cross-site form POST without origin", reqSpec{method: "POST", target: "/api/v1/player/play", host: "127.0.0.1:7777", remote: "127.0.0.1:40000", headers: map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate"}}, 403, "", false, ""},
		{"loopback with DNS rebinding host", reqSpec{target: "/api/v1/sessions", host: "evil.example:7777", remote: "127.0.0.1:40000"}, 403, "", false, ""},
		{"loopback socket with LAN host needs a session", reqSpec{target: "/api/v1/sessions", host: lan, remote: "127.0.0.1:40000"}, 401, "", false, ""},
		{"loopback with guest token is a guest", reqSpec{target: "/api/v1/sessions", host: "127.0.0.1:7777", remote: "127.0.0.1:40000", headers: guestHdr}, 403, "", false, ""},

		// Host header guard.
		{"DNS name host rejected even with session", reqSpec{target: "/api/v1/sessions", host: "my-pc.lan:7777", remote: phone, headers: hostHdr}, 403, "", false, ""},
		{"DNS name host rejected on public route", reqSpec{method: "POST", target: "/api/v1/pair", host: "evil.example", remote: phone}, 403, "", false, ""},
		{"numeric non-IP host rejected", reqSpec{target: "/api/v1/sessions", host: "2130706433:7777", remote: phone, headers: hostHdr}, 403, "", false, ""},
		{"empty host rejected", reqSpec{target: "/api/v1/sessions", host: "", remote: phone, headers: hostHdr}, 403, "", false, ""},
		{"localhost host from a remote socket is not local", reqSpec{target: "/api/v1/sessions", host: "localhost:7777", remote: phone}, 401, "", false, ""},

		// IP-literal Host.
		{"IP host without session", reqSpec{target: "/api/v1/sessions", host: lan, remote: phone}, 401, "", false, ""},
		{"IP host with session header", reqSpec{target: "/api/v1/sessions", host: lan, remote: phone, headers: hostHdr}, 200, RoleHost, false, f.host.ID},
		{"IP host with bearer token", reqSpec{target: "/api/v1/sessions", host: lan, remote: phone, headers: map[string]string{"Authorization": "Bearer " + f.hostTok}}, 200, RoleHost, false, f.host.ID},
		{"IPv6 literal host with session", reqSpec{target: "/api/v1/sessions", host: "[fd00::5]:7777", remote: "[fd00::20]:50000", headers: hostHdr}, 200, RoleHost, false, f.host.ID},
		{"IP host with invalid token", reqSpec{target: "/api/v1/sessions", host: lan, remote: phone, headers: map[string]string{SessionHeader: "nope"}}, 401, "", false, ""},
		{"invalid token is not rescued by a public route", reqSpec{method: "POST", target: "/api/v1/pair", host: lan, remote: phone, headers: map[string]string{SessionHeader: "nope"}}, 401, "", false, ""},
		{"token in query string is ignored", reqSpec{target: "/api/v1/sessions?token=" + f.hostTok + "&session=" + f.hostTok, host: lan, remote: phone}, 401, "", false, ""},
		{"forwarded-for cannot fake loopback", reqSpec{target: "/api/v1/sessions", host: "127.0.0.1:7777", remote: phone, headers: map[string]string{"X-Forwarded-For": "127.0.0.1"}}, 401, "", false, ""},

		// Public exceptions.
		{"pair endpoint is public", reqSpec{method: "POST", target: "/api/v1/pair", host: lan, remote: phone, headers: map[string]string{"Origin": "http://" + lan}}, 200, "", false, ""},
		{"join endpoint is public", reqSpec{method: "POST", target: "/api/v1/party/join", host: lan, remote: phone}, 200, "", false, ""},
		{"SPA shell is public", reqSpec{target: "/", host: lan, remote: phone, headers: map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate"}}, 200, "", false, ""},
		{"assets are public", reqSpec{target: "/assets/app.js", host: lan, remote: phone}, 200, "", false, ""},
		{"path traversal out of public prefix", reqSpec{target: "/assets/../api/v1/sessions", host: lan, remote: phone}, 401, "", false, ""},
		{"cross-origin POST to pair rejected", reqSpec{method: "POST", target: "/api/v1/pair", host: lan, remote: phone, headers: map[string]string{"Origin": "https://evil.example"}}, 403, "", false, ""},

		// Origin for state-changing methods.
		{"session POST same origin", reqSpec{method: "POST", target: "/api/v1/player/play", host: lan, remote: phone, headers: with(hostHdr, "Origin", "http://"+lan)}, 200, RoleHost, false, f.host.ID},
		{"session POST without origin", reqSpec{method: "POST", target: "/api/v1/player/play", host: lan, remote: phone, headers: hostHdr}, 200, RoleHost, false, f.host.ID},
		{"session POST cross origin", reqSpec{method: "POST", target: "/api/v1/player/play", host: lan, remote: phone, headers: with(hostHdr, "Origin", "https://evil.example")}, 403, "", false, ""},
		{"session POST other port is cross origin", reqSpec{method: "POST", target: "/api/v1/player/play", host: lan, remote: phone, headers: with(hostHdr, "Origin", "http://192.168.1.5:9999")}, 403, "", false, ""},
		{"session POST from loopback origin over LAN", reqSpec{method: "POST", target: "/api/v1/player/play", host: lan, remote: phone, headers: with(hostHdr, "Origin", "http://localhost:5173")}, 403, "", false, ""},
		{"session DELETE cross-site without origin", reqSpec{method: "DELETE", target: "/api/v1/sessions", host: lan, remote: phone, headers: with(hostHdr, "Sec-Fetch-Site", "cross-site")}, 403, "", false, ""},

		// Roles and the guest allowlist.
		{"guest on allowlisted route", reqSpec{target: "/api/v1/party/p1", host: lan, remote: "192.168.1.30:50000", headers: guestHdr}, 200, RoleGuest, false, f.guest.ID},
		{"guest POST on allowlisted route", reqSpec{method: "POST", target: "/api/v1/party/p1/proposals", host: lan, remote: "192.168.1.30:50000", headers: guestHdr}, 200, RoleGuest, false, f.guest.ID},
		{"guest wrong method on allowlisted path", reqSpec{method: "DELETE", target: "/api/v1/party/p1", host: lan, remote: "192.168.1.30:50000", headers: guestHdr}, 403, "", false, ""},
		{"guest on unlisted route", reqSpec{method: "POST", target: "/api/v1/player/play", host: lan, remote: "192.168.1.30:50000", headers: guestHdr}, 403, "", false, ""},
		{"guest on host-only route", reqSpec{target: "/api/v1/sessions", host: lan, remote: "192.168.1.30:50000", headers: guestHdr}, 403, "", false, ""},
		{"guest on public route keeps identity", reqSpec{target: "/assets/app.js", host: lan, remote: "192.168.1.30:50000", headers: guestHdr}, 403, "", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := f.do(tc.req)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tc.status, strings.TrimSpace(rec.Body.String()))
			}
			if tc.status != 200 {
				body := rec.Body.String()
				if strings.Contains(body, f.hostTok) || strings.Contains(body, f.guestTok) {
					t.Fatal("error body leaks a token")
				}
				return
			}
			if f.last.Role != tc.role || f.last.Local != tc.local || f.last.SessionID != tc.sessionID {
				t.Fatalf("identity = %+v, want role=%q local=%v session=%q", f.last, tc.role, tc.local, tc.sessionID)
			}
			if tc.role == RoleGuest && (f.last.Nick != "Juli" || f.last.PartyID != "p1") {
				t.Fatalf("guest identity incomplete: %+v", f.last)
			}
		})
	}
}

func TestMiddlewareRequireRoleAnonymous(t *testing.T) {
	// A public route that is nevertheless wrapped in RequireRole answers 401.
	m, _ := newManager(t, nil)
	h := m.Middleware(Options{Public: NewMatcher("/open")})(RequireRole(RoleHost, RoleGuest)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})))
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

	tk, _, err := f.m.MintTicket(f.guest.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Not accepted outside SSE routes.
	if rec := get("/api/v1/party/p1?ticket=" + tk); rec.Code != http.StatusUnauthorized {
		t.Fatalf("ticket on a non-SSE route: status %d", rec.Code)
	}
	// Not accepted for POST.
	if rec := f.do(reqSpec{method: "POST", target: "/api/v1/events?ticket=" + tk, host: lan, remote: phone}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("ticket on POST: status %d", rec.Code)
	}

	// First use works, resolves the guest and hides the ticket downstream.
	rec := get("/api/v1/events?ticket=" + tk + "&since=4")
	if rec.Code != 200 {
		t.Fatalf("first use: status %d", rec.Code)
	}
	if f.last.Role != RoleGuest || f.last.SessionID != f.guest.ID {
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
	tk, _, _ = f.m.MintTicket(f.guest.ID)
	f.clk.Advance(31 * time.Second)
	if rec := get("/api/v1/events?ticket=" + tk); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expired ticket: status %d", rec.Code)
	}

	// The long-lived token is never accepted in the URL, even on SSE routes.
	if rec := get("/api/v1/events?ticket=" + f.guestTok); rec.Code != http.StatusUnauthorized {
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

	// A kicked guest's pending ticket dies with the session.
	tk, _, _ = f.m.MintTicket(f.guest.ID)
	f.m.Kick(f.guest.ID)
	if rec := get("/api/v1/events?ticket=" + tk); rec.Code != http.StatusUnauthorized {
		t.Fatalf("ticket of kicked guest: status %d", rec.Code)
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
	a := Identity{Role: RoleGuest, SessionID: "a", RemoteIP: "192.168.1.30"}
	b := Identity{Role: RoleGuest, SessionID: "b", RemoteIP: "192.168.1.30"}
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

// Package websession authenticates LAN clients of the local web API: the
// host's own phone (remote control) and party guests.
//
// It provides an in-memory session store, host pairing with a short
// single-use code, party joining with a multi-use join code, single-use
// tickets for EventSource connections, a net/http middleware that resolves
// the caller and enforces the Host/Origin rules, and a reusable token-bucket
// rate limiter.
//
// Security properties:
//
//   - Session tokens carry 256 bits from crypto/rand. Only their SHA-256 is
//     kept; a token is returned exactly once, by Pair or Join.
//   - Secrets (pairing code, join code, tokens, tickets) are compared in
//     constant time and are never logged: the package does no logging at all
//     and no error value contains a secret.
//   - Secrets travel in headers or request bodies only. The one credential
//     accepted in a URL is the SSE ticket, which is single-use and
//     short-lived.
//   - Guessing a code is rate limited per source address, with a lockout.
//     IPv6 addresses are grouped by /64 (Config.IPv6GroupBits) for lockouts,
//     join throttling, bans and anonymous rate limiting, since one host owns
//     a whole /64. Pairing additionally has a global budget: when it is
//     exhausted the pairing code is burned and pairing is locked for every
//     non-loopback caller. Joining has no global lockout (a join code has
//     31^10 values; a global budget would only let one device lock the
//     party's door).
//
// Residual risk, by design: a device on the LAN can keep the owner from
// pairing a new device by burning each pairing code with
// Config.PairMaxFailuresGlobal wrong guesses. It gains nothing else: the
// owner sees pairing fail, existing sessions and the desktop app (loopback,
// never locked out) keep working, and StartPairing lifts the lockout.
//
// # Integration contract
//
//   - The web layer learns that a session ended through Config.OnSessionEnd
//     and through Watch. Both fire synchronously, before the call that ended
//     the session returns, for Revoke*, Kick, Ban, CloseParty and for a
//     session evicted by Join (Config.MaxGuestsPerIP). Expiry is noticed on
//     the next Manager call; call Reap from a ticker (or from the SSE
//     heartbeat) to bound the delay.
//   - On every ended guest session the web layer must remove the guest from
//     the party (party.Leave or party.Kick, which close its party
//     subscriptions) and cancel its open SSE streams; Watch gives each
//     stream a channel to select on.
//   - Session ids identify a guest inside the process. Do not send another
//     guest's session id to a guest; the party package maps them to public
//     ids.
//
// The package has no dependency outside the standard library.
package websession

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"
)

// Role is what a caller is allowed to act as.
type Role string

const (
	// RoleHost is the owner of the player: the desktop app itself or a
	// paired device.
	RoleHost Role = "host"
	// RoleGuest is a party guest. Guests are denied by default and may only
	// reach routes on the guest allowlist.
	RoleGuest Role = "guest"
	// RoleIntegration is a caller holding a credential the session store does
	// not know (Options.Authenticate): a long-lived integration token or a
	// signed URL. It is neither host nor guest, so every RequireRole gate that
	// does not name it stays closed; the web layer decides what its scopes
	// reach.
	RoleIntegration Role = "integration"
)

// Errors returned by Manager. None of them carries a secret.
var (
	// ErrInvalidCode means the pairing or join code is wrong, expired,
	// already used, or that no such code is active. The cases are
	// deliberately not distinguished.
	ErrInvalidCode = errors.New("websession: invalid code")
	// ErrRateLimited means the caller is locked out. Errors of this kind are
	// *RateLimitError values carrying the remaining wait.
	ErrRateLimited = errors.New("websession: too many attempts")
	// ErrTooManySessions means the session cap for the role is reached.
	ErrTooManySessions = errors.New("websession: too many sessions")
	// ErrNotFound means the session or party does not exist (any more).
	ErrNotFound = errors.New("websession: not found")
	// ErrBanned means the caller's address was banned from the party.
	ErrBanned = errors.New("websession: banned")
	// ErrInvalidNick means the nickname failed validation.
	ErrInvalidNick = errors.New("websession: invalid nickname")
	// ErrPartyExists means OpenParty was called twice for one party id.
	ErrPartyExists = errors.New("websession: party already open")
)

// RateLimitError is the concrete error for a lockout. It matches
// ErrRateLimited with errors.Is.
type RateLimitError struct {
	// RetryAfter is how long the caller has to wait.
	RetryAfter time.Duration
}

func (e *RateLimitError) Error() string        { return ErrRateLimited.Error() }
func (e *RateLimitError) Is(target error) bool { return target == ErrRateLimited }

// Session is the public description of a session. It never contains the
// token.
type Session struct {
	ID        string    `json:"id"`
	Role      Role      `json:"role"`
	Nick      string    `json:"nick,omitempty"`
	PartyID   string    `json:"partyId,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	ExpiresAt time.Time `json:"expiresAt"`
	LastSeen  time.Time `json:"lastSeen"`
	// RemoteIP is the address the session was created from.
	RemoteIP string `json:"remoteIp"`
}

// Config tunes a Manager. Zero values select the documented defaults.
type Config struct {
	// Clock returns the current time. Default time.Now.
	Clock func() time.Time
	// HostSessionTTL is the lifetime of a paired host session. Default 12h.
	HostSessionTTL time.Duration
	// GuestSessionTTL caps the lifetime of a guest session; it also ends
	// when its party is closed. Default 24h.
	GuestSessionTTL time.Duration
	// PairingCodeTTL is the lifetime of a pairing code. Default 5m.
	PairingCodeTTL time.Duration
	// TicketTTL is the lifetime of an SSE ticket. Default 30s.
	TicketTTL time.Duration
	// MaxHostSessions caps concurrent host sessions. Default 16.
	MaxHostSessions int
	// MaxGuestsPerParty caps concurrent guest sessions per party. Default 64.
	MaxGuestsPerParty int
	// MaxGuestsPerIP caps the live guest sessions one address may hold in
	// one party. A further Join from that address ends its oldest session
	// in that party instead of adding one, so a single device cannot fill
	// the party or multiply its votes. Default 2. The exact address is
	// compared (not the /64 group: a whole LAN shares one IPv6 /64).
	MaxGuestsPerIP int
	// JoinBurstPerIP and JoinInterval throttle successful joins per source
	// address (IPv6 by group): an address may join JoinBurstPerIP times in
	// a row and then once per JoinInterval. A throttled Join fails with a
	// RateLimitError. Defaults 5 and 30s.
	JoinBurstPerIP int
	JoinInterval   time.Duration
	// IPv6GroupBits is the prefix length IPv6 addresses are grouped by for
	// lockouts, join throttling and bans. Default 64; 128 treats every
	// address on its own. IPv4 addresses are never grouped.
	IPv6GroupBits int
	// PairMaxFailuresPerIP is the number of wrong pairing codes one address
	// (IPv6: one group) may send per window before it is locked out.
	// Default 5. Loopback callers are never locked out and their failures
	// are not counted: the desktop app must always be able to pair.
	PairMaxFailuresPerIP int
	// PairMaxFailuresGlobal is the number of wrong pairing codes, from any
	// non-loopback address, per window before pairing is locked for every
	// non-loopback caller and the current code is burned. Default 20. See
	// the package comment for the denial of service this leaves open.
	PairMaxFailuresGlobal int
	// JoinMaxFailuresPerIP is the number of wrong join codes one address
	// (IPv6: one group) may send per window before it is locked out.
	// Default 10. There is no global join budget.
	JoinMaxFailuresPerIP int
	// AttemptWindow is the window failures are counted in. Default 5m.
	AttemptWindow time.Duration
	// Lockout is how long a lockout lasts. Default 5m.
	Lockout time.Duration
	// OnSessionEnd, when set, is called once for every session that ends
	// for any reason (revoked, kicked, banned, party closed, evicted by a
	// newer Join from the same address, expired). It runs on the goroutine
	// that ended the session, after the Manager lock is released and before
	// the Manager method returns, so it may call back into the Manager.
	// Expiry is noticed lazily, on the next Manager call or Reap.
	OnSessionEnd func(Session)
}

func (c *Config) applyDefaults() {
	if c.Clock == nil {
		c.Clock = time.Now
	}
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	defInt := func(n *int, v int) {
		if *n <= 0 {
			*n = v
		}
	}
	def(&c.HostSessionTTL, 12*time.Hour)
	def(&c.GuestSessionTTL, 24*time.Hour)
	def(&c.PairingCodeTTL, 5*time.Minute)
	def(&c.TicketTTL, 30*time.Second)
	def(&c.AttemptWindow, 5*time.Minute)
	def(&c.Lockout, 5*time.Minute)
	defInt(&c.MaxHostSessions, 16)
	defInt(&c.MaxGuestsPerParty, 64)
	defInt(&c.PairMaxFailuresPerIP, 5)
	defInt(&c.PairMaxFailuresGlobal, 20)
	defInt(&c.JoinMaxFailuresPerIP, 10)
	defInt(&c.MaxGuestsPerIP, 2)
	defInt(&c.JoinBurstPerIP, 5)
	def(&c.JoinInterval, 30*time.Second)
	if c.IPv6GroupBits <= 0 || c.IPv6GroupBits > 128 {
		c.IPv6GroupBits = defaultIPv6GroupBits
	}
}

const (
	tokenBytes      = 32 // 256 bits
	maxTokenLen     = 128
	joinCodeLen     = 10
	joinAlphabet    = "ABCDEFGHJKMNPQRSTUVWXYZ23456789" // no I, L, O, 0, 1
	maxTicketsPerID = 8
	// defaultIPv6GroupBits is the default of Config.IPv6GroupBits.
	defaultIPv6GroupBits = 64
)

type session struct {
	Session
	hash [sha256.Size]byte
	seq  uint64 // creation order, breaks CreatedAt ties
}

type partyState struct {
	joinCode string
	// bannedIPs is keyed by address group (see IPGroup).
	bannedIPs map[string]bool
}

type ticket struct {
	sessionID string
	expires   time.Time
}

// Manager is the session store plus the pairing, join and ticket logic. It
// is safe for concurrent use. All state lives in memory: restarting the
// process signs every device out.
type Manager struct {
	cfg Config

	mu          sync.Mutex
	sessions    map[string]*session
	byHash      map[[sha256.Size]byte]*session
	pairCode    string
	pairExpires time.Time
	pairFails   *failTracker
	joinFails   *failTracker
	joinRate    *Limiter // successful joins per address group
	parties     map[string]*partyState
	tickets     map[[sha256.Size]byte]ticket
	watchers    map[string]map[uint64]chan struct{}
	watchSeq    uint64
	sessionSeq  uint64
}

// New returns an empty Manager.
func New(cfg Config) *Manager {
	cfg.applyDefaults()
	return &Manager{
		cfg:       cfg,
		sessions:  map[string]*session{},
		byHash:    map[[sha256.Size]byte]*session{},
		pairFails: newFailTracker(cfg.PairMaxFailuresPerIP, cfg.PairMaxFailuresGlobal, cfg.AttemptWindow, cfg.Lockout),
		joinFails: newFailTracker(cfg.JoinMaxFailuresPerIP, 0, cfg.AttemptWindow, cfg.Lockout),
		joinRate:  NewLimiter(1/cfg.JoinInterval.Seconds(), cfg.JoinBurstPerIP, cfg.Clock),
		parties:   map[string]*partyState{},
		tickets:   map[[sha256.Size]byte]ticket{},
		watchers:  map[string]map[uint64]chan struct{}{},
	}
}

// group returns the key an address is accounted under for lockouts, join
// throttling and bans.
func (m *Manager) group(ip string) string { return IPGroup(ip, m.cfg.IPv6GroupBits) }

// ---- sessions ----

// Authenticate resolves a session token. On success it refreshes the
// session's LastSeen and returns its description.
func (m *Manager) Authenticate(token string) (Session, bool) {
	if token == "" || len(token) > maxTokenLen {
		return Session{}, false
	}
	hash := sha256.Sum256([]byte(token))
	m.mu.Lock()
	now := m.cfg.Clock()
	ended := m.reapLocked(now)
	s := m.byHash[hash]
	var out Session
	ok := s != nil && subtle.ConstantTimeCompare(hash[:], s.hash[:]) == 1
	if ok {
		s.LastSeen = now
		out = s.Session
	}
	m.mu.Unlock()
	m.notify(ended)
	return out, ok
}

// Get returns the live session with the given id.
func (m *Manager) Get(id string) (Session, bool) {
	m.mu.Lock()
	ended := m.reapLocked(m.cfg.Clock())
	s, ok := m.sessions[id]
	var out Session
	if ok {
		out = s.Session
	}
	m.mu.Unlock()
	m.notify(ended)
	return out, ok
}

// Sessions lists the live sessions, oldest first.
func (m *Manager) Sessions() []Session {
	m.mu.Lock()
	ended := m.reapLocked(m.cfg.Clock())
	out := make([]Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		out = append(out, s.Session)
	}
	m.mu.Unlock()
	m.notify(ended)
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Reap ends the sessions that have expired and returns them, after calling
// OnSessionEnd for each. Every other Manager method does the same on the
// way; Reap exists so the web layer can bound how late an expiry is noticed
// when nothing else calls the Manager.
func (m *Manager) Reap() []Session {
	m.mu.Lock()
	ended := m.reapLocked(m.cfg.Clock())
	m.mu.Unlock()
	m.notify(ended)
	return ended
}

// Watch returns a channel that is closed when the session ends for any
// reason, so a long-lived handler (an SSE stream) can stop at once:
//
//	done, cancel := m.Watch(id.SessionID)
//	defer cancel()
//	select { case <-done: return; case snap := <-snapshots: ... }
//
// The channel is closed before the Manager method that ended the session
// returns (Revoke*, Kick, Ban, CloseParty, a Join that evicts the session);
// an expiry closes it on the next Manager call or Reap. When the session is
// not alive the channel is already closed. cancel releases the watch and is
// idempotent; call it when the handler returns.
func (m *Manager) Watch(sessionID string) (done <-chan struct{}, cancel func()) {
	ch := make(chan struct{})
	m.mu.Lock()
	ended := m.reapLocked(m.cfg.Clock())
	if _, ok := m.sessions[sessionID]; !ok {
		m.mu.Unlock()
		m.notify(ended)
		close(ch)
		return ch, func() {}
	}
	m.watchSeq++
	key := m.watchSeq
	if m.watchers[sessionID] == nil {
		m.watchers[sessionID] = map[uint64]chan struct{}{}
	}
	m.watchers[sessionID][key] = ch
	m.mu.Unlock()
	m.notify(ended)
	return ch, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if set := m.watchers[sessionID]; set != nil {
			delete(set, key)
			if len(set) == 0 {
				delete(m.watchers, sessionID)
			}
		}
	}
}

// Revoke ends one session. It reports whether the session existed.
func (m *Manager) Revoke(id string) bool {
	return len(m.revokeWhere(func(s *session) bool { return s.ID == id })) > 0
}

// RevokeAll ends every session and returns how many were ended.
func (m *Manager) RevokeAll() int {
	return len(m.revokeWhere(func(*session) bool { return true }))
}

// RevokeRole ends every session with the given role and returns how many
// were ended.
func (m *Manager) RevokeRole(role Role) int {
	return len(m.revokeWhere(func(s *session) bool { return s.Role == role }))
}

func (m *Manager) revokeWhere(match func(*session) bool) []Session {
	m.mu.Lock()
	ended := m.reapLocked(m.cfg.Clock())
	var revoked []Session
	for _, s := range m.sessions {
		if match(s) {
			m.dropLocked(s)
			revoked = append(revoked, s.Session)
		}
	}
	m.mu.Unlock()
	m.notify(ended)
	m.notify(revoked)
	return revoked
}

// ---- host pairing ----

// StartPairing issues a fresh 6-digit pairing code, replacing any previous
// one, and clears pairing lockouts. The code is valid for PairingCodeTTL and
// for a single successful Pair. Show it to the user; never log it.
func (m *Manager) StartPairing() (code string, expires time.Time, err error) {
	code, err = randomDigits(6)
	if err != nil {
		return "", time.Time{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pairCode = code
	m.pairExpires = m.cfg.Clock().Add(m.cfg.PairingCodeTTL)
	m.pairFails.reset()
	return code, m.pairExpires, nil
}

// StopPairing invalidates the current pairing code, if any.
func (m *Manager) StopPairing() {
	m.mu.Lock()
	m.pairCode = ""
	m.mu.Unlock()
}

// PairingActive reports whether a pairing code is currently valid.
func (m *Manager) PairingActive() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pairCode != "" && m.cfg.Clock().Before(m.pairExpires)
}

// Pair exchanges the pairing code for a host session. remoteIP is the
// caller's address as seen on the socket (see RemoteIP). The returned token
// is the only copy: hand it to the client and forget it.
func (m *Manager) Pair(code, remoteIP string) (token string, s Session, err error) {
	code = strings.TrimSpace(code)
	m.mu.Lock()
	now := m.cfg.Clock()
	ended := m.reapLocked(now)
	defer func() {
		m.mu.Unlock()
		m.notify(ended)
	}()
	// Loopback is the owner's own machine: it is never locked out, not even
	// by the global budget, and its failures are not counted.
	loopback := IsLoopbackIP(remoteIP)
	key := m.group(remoteIP)
	if wait := m.pairFails.blocked(key, now); wait > 0 && !loopback {
		return "", Session{}, &RateLimitError{RetryAfter: wait}
	}
	active := m.pairCode != "" && now.Before(m.pairExpires)
	// Compare even when inactive so both cases take the same path.
	match := subtle.ConstantTimeCompare([]byte(code), []byte(m.pairCode)) == 1
	if !active || !match {
		if !loopback && m.pairFails.fail(key, now) {
			m.pairCode = "" // burned: the host has to issue a new one
		}
		return "", Session{}, ErrInvalidCode
	}
	if m.countLocked(func(x *session) bool { return x.Role == RoleHost }) >= m.cfg.MaxHostSessions {
		return "", Session{}, ErrTooManySessions
	}
	token, s, err = m.createLocked(Session{Role: RoleHost, RemoteIP: remoteIP, ExpiresAt: now.Add(m.cfg.HostSessionTTL)}, now)
	if err != nil {
		return "", Session{}, err
	}
	m.pairCode = "" // single use
	m.pairFails.succeed(key)
	return token, s, nil
}

// ---- party join ----

// OpenParty registers a party and returns its multi-use join code. The code
// stays valid until CloseParty or RotateJoinCode.
func (m *Manager) OpenParty(partyID string) (joinCode string, err error) {
	if partyID == "" {
		return "", ErrNotFound
	}
	code, err := randomJoinCode()
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.parties[partyID]; ok {
		return "", ErrPartyExists
	}
	m.parties[partyID] = &partyState{joinCode: code, bannedIPs: map[string]bool{}}
	return code, nil
}

// JoinCode returns the current join code of an open party, for the host to
// display again.
func (m *Manager) JoinCode(partyID string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.parties[partyID]
	if !ok {
		return "", false
	}
	return p.joinCode, true
}

// RotateJoinCode replaces the join code of an open party. Existing guests
// keep their sessions.
func (m *Manager) RotateJoinCode(partyID string) (string, error) {
	code, err := randomJoinCode()
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.parties[partyID]
	if !ok {
		return "", ErrNotFound
	}
	p.joinCode = code
	return code, nil
}

// CloseParty ends a party: its join code and bans are dropped and every
// guest session of the party is ended. It returns the ended sessions.
func (m *Manager) CloseParty(partyID string) []Session {
	m.mu.Lock()
	delete(m.parties, partyID)
	m.mu.Unlock()
	return m.revokeWhere(func(s *session) bool { return s.Role == RoleGuest && s.PartyID == partyID })
}

// Join exchanges a party join code and a nickname for a guest session. The
// nickname is validated with NormalizeNick and made unique within the party
// ("Juli", "Juli (2)", ...); the final nickname is in the returned Session.
//
// Limits, all per source address: wrong codes lock the address out
// (JoinMaxFailuresPerIP); successful joins are throttled (JoinBurstPerIP,
// JoinInterval); and an address holds at most MaxGuestsPerIP sessions in a
// party, a further join ending its oldest one there (reported through
// OnSessionEnd and Watch before Join returns).
func (m *Manager) Join(joinCode, nick, remoteIP string) (token string, s Session, err error) {
	joinCode = normalizeJoinCode(joinCode)
	m.mu.Lock()
	now := m.cfg.Clock()
	ended := m.reapLocked(now)
	defer func() {
		m.mu.Unlock()
		m.notify(ended)
	}()
	key := m.group(remoteIP)
	if wait := m.joinFails.blocked(key, now); wait > 0 {
		return "", Session{}, &RateLimitError{RetryAfter: wait}
	}
	partyID, party := "", (*partyState)(nil)
	for id, p := range m.parties { // no early exit: compare against every party
		if subtle.ConstantTimeCompare([]byte(joinCode), []byte(p.joinCode)) == 1 {
			partyID, party = id, p
		}
	}
	if party == nil {
		m.joinFails.fail(key, now)
		return "", Session{}, ErrInvalidCode
	}
	if party.bannedIPs[key] {
		return "", Session{}, ErrBanned
	}
	nick, err = NormalizeNick(nick)
	if err != nil {
		return "", Session{}, err
	}
	inParty := func(x *session) bool { return x.Role == RoleGuest && x.PartyID == partyID }
	// Sessions this address already holds in the party, oldest first; the
	// ones beyond the per-address cap make room for the new one.
	var own []*session
	for _, x := range m.sessions {
		if inParty(x) && x.RemoteIP == remoteIP {
			own = append(own, x)
		}
	}
	sort.Slice(own, func(i, j int) bool {
		if !own[i].CreatedAt.Equal(own[j].CreatedAt) {
			return own[i].CreatedAt.Before(own[j].CreatedAt)
		}
		return own[i].seq < own[j].seq
	})
	evict := len(own) - (m.cfg.MaxGuestsPerIP - 1)
	if evict < 0 {
		evict = 0
	}
	if m.countLocked(inParty)-evict >= m.cfg.MaxGuestsPerParty {
		return "", Session{}, ErrTooManySessions
	}
	if !m.joinRate.Allow(key) {
		return "", Session{}, &RateLimitError{RetryAfter: m.joinRate.RetryAfter(key)}
	}
	for _, x := range own[:evict] {
		m.dropLocked(x)
		ended = append(ended, x.Session)
	}
	nick = dedupeNick(nick, func(candidate string) bool {
		for _, x := range m.sessions {
			if inParty(x) && strings.EqualFold(x.Nick, candidate) {
				return true
			}
		}
		return false
	})
	token, s, err = m.createLocked(Session{Role: RoleGuest, Nick: nick, PartyID: partyID, RemoteIP: remoteIP, ExpiresAt: now.Add(m.cfg.GuestSessionTTL)}, now)
	if err != nil {
		return "", Session{}, err
	}
	m.joinFails.succeed(key)
	return token, s, nil
}

// Kick ends one guest session. The guest may join again with the join code;
// use Ban to keep them out. Host sessions are not affected (ErrNotFound).
func (m *Manager) Kick(sessionID string) (Session, error) {
	revoked := m.revokeWhere(func(s *session) bool { return s.ID == sessionID && s.Role == RoleGuest })
	if len(revoked) == 0 {
		return Session{}, ErrNotFound
	}
	return revoked[0], nil
}

// Ban ends a guest session and bans its address from the party for the
// party's lifetime. An IPv6 address is banned with its whole group (/64 by
// default, Config.IPv6GroupBits), since a host can pick any address in it;
// on a LAN that is reached over IPv6 this is every IPv6 guest. Every other
// guest session of that party from the banned address or group is ended
// too; all ended sessions are returned. Loopback addresses are never banned
// (that would lock out the host machine), the session is only kicked.
func (m *Manager) Ban(sessionID string) ([]Session, error) {
	m.mu.Lock()
	s, ok := m.sessions[sessionID]
	if !ok || s.Role != RoleGuest {
		m.mu.Unlock()
		return nil, ErrNotFound
	}
	partyID, ip := s.PartyID, s.RemoteIP
	byIP := ip != "" && !IsLoopbackIP(ip)
	key := m.group(ip)
	if p := m.parties[partyID]; p != nil && byIP {
		p.bannedIPs[key] = true
	}
	m.mu.Unlock()
	return m.revokeWhere(func(x *session) bool {
		if x.ID == sessionID {
			return true
		}
		return byIP && x.Role == RoleGuest && x.PartyID == partyID && m.group(x.RemoteIP) == key
	}), nil
}

// Bans lists what is banned from a party, sorted: IPv4 addresses and IPv6
// prefixes in CIDR form ("fd00:1:2:3::/64").
func (m *Manager) Bans(partyID string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.parties[partyID]
	if p == nil {
		return nil
	}
	out := make([]string, 0, len(p.bannedIPs))
	for ip := range p.bannedIPs {
		out = append(out, ip)
	}
	sort.Strings(out)
	return out
}

// Unban lifts a ban. ip is an entry of Bans or any address covered by one.
// It reports whether there was a ban.
func (m *Manager) Unban(partyID, ip string) bool {
	if pfx, err := netip.ParsePrefix(ip); err == nil {
		ip = pfx.Addr().String()
	}
	key := m.group(ip)
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.parties[partyID]
	if p == nil || !p.bannedIPs[key] {
		return false
	}
	delete(p.bannedIPs, key)
	return true
}

// ---- SSE tickets ----

// MintTicket issues a single-use ticket bound to a session, valid for
// TicketTTL. EventSource cannot send headers, so a client first calls an
// authenticated endpoint that mints a ticket and then opens the stream with
// the ticket as a query parameter. A session holds at most a handful of
// pending tickets; the oldest is dropped beyond that.
func (m *Manager) MintTicket(sessionID string) (ticketValue string, expires time.Time, err error) {
	value, err := randomToken()
	if err != nil {
		return "", time.Time{}, err
	}
	m.mu.Lock()
	now := m.cfg.Clock()
	ended := m.reapLocked(now)
	defer func() {
		m.mu.Unlock()
		m.notify(ended)
	}()
	if _, ok := m.sessions[sessionID]; !ok {
		return "", time.Time{}, ErrNotFound
	}
	pending := 0
	var oldestKey [sha256.Size]byte
	var oldest time.Time
	for k, t := range m.tickets {
		if !now.Before(t.expires) {
			delete(m.tickets, k)
			continue
		}
		if t.sessionID == sessionID {
			pending++
			if oldest.IsZero() || t.expires.Before(oldest) {
				oldest, oldestKey = t.expires, k
			}
		}
	}
	if pending >= maxTicketsPerID {
		delete(m.tickets, oldestKey)
	}
	expires = now.Add(m.cfg.TicketTTL)
	m.tickets[sha256.Sum256([]byte(value))] = ticket{sessionID: sessionID, expires: expires}
	return value, expires, nil
}

// RedeemTicket consumes a ticket and returns the session it was minted for.
// A ticket works once, before it expires, and only while its session is
// still alive.
func (m *Manager) RedeemTicket(ticketValue string) (Session, bool) {
	if ticketValue == "" || len(ticketValue) > maxTokenLen {
		return Session{}, false
	}
	hash := sha256.Sum256([]byte(ticketValue))
	m.mu.Lock()
	now := m.cfg.Clock()
	ended := m.reapLocked(now)
	t, ok := m.tickets[hash]
	delete(m.tickets, hash)
	var out Session
	if ok {
		s := m.sessions[t.sessionID]
		ok = s != nil && now.Before(t.expires)
		if ok {
			s.LastSeen = now
			out = s.Session
		}
	}
	m.mu.Unlock()
	m.notify(ended)
	return out, ok
}

// ---- internals ----

func (m *Manager) createLocked(s Session, now time.Time) (string, Session, error) {
	token, err := randomToken()
	if err != nil {
		return "", Session{}, err
	}
	var idBytes [8]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return "", Session{}, fmt.Errorf("websession: random source: %w", err)
	}
	s.ID = hex.EncodeToString(idBytes[:])
	s.CreatedAt, s.LastSeen = now, now
	m.sessionSeq++
	rec := &session{Session: s, hash: sha256.Sum256([]byte(token)), seq: m.sessionSeq}
	m.sessions[s.ID] = rec
	m.byHash[rec.hash] = rec
	return token, s, nil
}

func (m *Manager) dropLocked(s *session) {
	delete(m.sessions, s.ID)
	delete(m.byHash, s.hash)
	for k, t := range m.tickets {
		if t.sessionID == s.ID {
			delete(m.tickets, k)
		}
	}
	for _, ch := range m.watchers[s.ID] {
		close(ch)
	}
	delete(m.watchers, s.ID)
}

func (m *Manager) countLocked(match func(*session) bool) int {
	n := 0
	for _, s := range m.sessions {
		if match(s) {
			n++
		}
	}
	return n
}

// reapLocked drops expired sessions and returns them.
func (m *Manager) reapLocked(now time.Time) []Session {
	var ended []Session
	for _, s := range m.sessions {
		if !now.Before(s.ExpiresAt) {
			m.dropLocked(s)
			ended = append(ended, s.Session)
		}
	}
	return ended
}

func (m *Manager) notify(ended []Session) {
	if m.cfg.OnSessionEnd == nil {
		return
	}
	for _, s := range ended {
		m.cfg.OnSessionEnd(s)
	}
}

func randomToken() (string, error) {
	var b [tokenBytes]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("websession: random source: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// randomBelow returns a uniform integer in [0, n) by rejection sampling.
func randomBelow(n uint32) (uint32, error) {
	limit := (^uint32(0) / n) * n
	var b [4]byte
	for {
		if _, err := rand.Read(b[:]); err != nil {
			return 0, fmt.Errorf("websession: random source: %w", err)
		}
		if v := binary.BigEndian.Uint32(b[:]); v < limit {
			return v % n, nil
		}
	}
}

func randomDigits(n int) (string, error) {
	out := make([]byte, n)
	for i := range out {
		d, err := randomBelow(10)
		if err != nil {
			return "", err
		}
		out[i] = byte('0' + d)
	}
	return string(out), nil
}

func randomJoinCode() (string, error) {
	out := make([]byte, joinCodeLen)
	for i := range out {
		d, err := randomBelow(uint32(len(joinAlphabet)))
		if err != nil {
			return "", err
		}
		out[i] = joinAlphabet[d]
	}
	return string(out), nil
}

// normalizeJoinCode upper-cases a typed join code and drops separators.
func normalizeJoinCode(code string) string {
	code = strings.ToUpper(code)
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' || r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, code)
}

// RemoteIP extracts the IP from an http.Request.RemoteAddr value ("ip:port")
// in canonical form: no port, no zone, IPv4-mapped IPv6 unwrapped. It returns
// "" when the value is not an address. Forwarding headers are never
// consulted: the API is served directly, not behind a proxy.
func RemoteIP(remoteAddr string) string {
	if ap, err := netip.ParseAddrPort(remoteAddr); err == nil {
		return ap.Addr().Unmap().WithZone("").String()
	}
	if a, err := netip.ParseAddr(strings.Trim(remoteAddr, "[]")); err == nil {
		return a.Unmap().WithZone("").String()
	}
	return ""
}

// IPGroup returns the key an address is grouped under when counting per
// source: an IPv4 address is its own group, an IPv6 address is grouped with
// its /v6bits prefix and returned in CIDR form ("fd00:1:2:3::/64"), because
// a single host can use any address of its prefix. v6bits outside 1..127
// selects 64, except 128 which keeps IPv6 addresses apart. A value that is
// not an address is returned unchanged.
func IPGroup(ip string, v6bits int) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	a = a.Unmap().WithZone("")
	if a.Is4() || v6bits == 128 {
		return a.String()
	}
	if v6bits <= 0 || v6bits > 128 {
		v6bits = defaultIPv6GroupBits
	}
	pfx, err := a.Prefix(v6bits)
	if err != nil {
		return a.String()
	}
	return pfx.String()
}

// IsLoopbackIP reports whether ip is a loopback address literal.
func IsLoopbackIP(ip string) bool {
	a, err := netip.ParseAddr(ip)
	return err == nil && a.Unmap().IsLoopback()
}

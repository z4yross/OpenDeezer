// Package websession authenticates LAN clients of the local web API: the
// devices that joined through the owner's link (a phone used as a remote, or
// many of them).
//
// It provides a session store (in memory; Export and Restore let the web layer
// carry device sessions across a restart, as hashes), joining with the long random key
// the owner's link carries, single-use tickets for EventSource connections, a
// net/http middleware that resolves the caller and enforces the Host/Origin
// rules, and a reusable token-bucket rate limiter.
//
// Security properties:
//
//   - Session tokens carry 256 bits from crypto/rand. Only their SHA-256 is
//     kept; a token is returned exactly once, by Join.
//   - The join key is chosen by the web layer (256 random bits). The Manager
//     keeps its SHA-256 only and compares hashes in constant time.
//   - Secrets (join key, tokens, tickets) are never logged: the package does
//     no logging at all and no error value contains a secret.
//   - Secrets travel in headers or request bodies only. The one credential
//     accepted in a URL is the SSE ticket, which is single-use and
//     short-lived.
//   - Wrong keys are counted per source address, with a lockout. IPv6
//     addresses are grouped by /64 (Config.IPv6GroupBits) for lockouts, join
//     throttling and anonymous rate limiting, since one host owns a whole
//     /64. There is no global lockout: the key cannot be guessed, and a
//     global budget would only let one device lock the door for everybody.
//
// # Integration contract
//
//   - The web layer learns that a session ended through Config.OnSessionEnd
//     and through Watch. Both fire synchronously, before the call that ended
//     the session returns, for Revoke* and for a session evicted by Join
//     (Config.MaxDevicesPerIP). Expiry is noticed on the next Manager call;
//     call Reap from a ticker (or from the SSE heartbeat) to bound the delay.
//
// The package has no dependency outside the standard library.
package websession

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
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
	// RoleHost is the owner of the player: the desktop app itself, on a
	// loopback socket. No session ever has this role.
	RoleHost Role = "host"
	// RoleDevice is a device that joined with the owner's link. Devices are
	// denied by default and may only reach routes on the device allowlist:
	// the music, never the account.
	RoleDevice Role = "device"
	// RoleIntegration is a caller holding a credential the session store does
	// not know (Options.Authenticate): a long-lived integration token or a
	// signed URL. It is neither host nor device, so every RequireRole gate that
	// does not name it stays closed; the web layer decides what its scopes
	// reach.
	RoleIntegration Role = "integration"
)

// Errors returned by Manager. None of them carries a secret.
var (
	// ErrInvalidKey means the join key is wrong or that joining is switched
	// off. The cases are deliberately not distinguished.
	ErrInvalidKey = errors.New("websession: invalid key")
	// ErrRateLimited means the caller is locked out. Errors of this kind are
	// *RateLimitError values carrying the remaining wait.
	ErrRateLimited = errors.New("websession: too many attempts")
	// ErrTooManySessions means the session cap is reached.
	ErrTooManySessions = errors.New("websession: too many sessions")
	// ErrNotFound means the session does not exist (any more).
	ErrNotFound = errors.New("websession: not found")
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
	// DeviceSessionTTL is the lifetime of a device session. Default 7 days.
	// Sessions live in memory: a restart ends them earlier unless the web
	// layer saves them (Export) and brings them back (Restore).
	DeviceSessionTTL time.Duration
	// TicketTTL is the lifetime of an SSE ticket. Default 30s.
	TicketTTL time.Duration
	// MaxDevices caps concurrent device sessions. Default 32.
	MaxDevices int
	// MaxDevicesPerIP caps the live sessions one address may hold. A further
	// Join from that address ends its oldest session instead of adding one,
	// so a phone that scans the link again and again does not fill the list.
	// Default 4. The exact address is compared (not the /64 group: a whole
	// LAN shares one IPv6 /64).
	MaxDevicesPerIP int
	// JoinBurstPerIP and JoinInterval throttle successful joins per source
	// address (IPv6 by group): an address may join JoinBurstPerIP times in
	// a row and then once per JoinInterval. A throttled Join fails with a
	// RateLimitError. Defaults 5 and 30s.
	JoinBurstPerIP int
	JoinInterval   time.Duration
	// IPv6GroupBits is the prefix length IPv6 addresses are grouped by for
	// lockouts and join throttling. Default 64; 128 treats every address on
	// its own. IPv4 addresses are never grouped.
	IPv6GroupBits int
	// JoinMaxFailuresPerIP is the number of wrong join keys one address
	// (IPv6: one group) may send per window before it is locked out.
	// Default 10.
	JoinMaxFailuresPerIP int
	// AttemptWindow is the window failures are counted in. Default 5m.
	AttemptWindow time.Duration
	// Lockout is how long a lockout lasts. Default 5m.
	Lockout time.Duration
	// OnSessionEnd, when set, is called once for every session that ends
	// for any reason (revoked, evicted by a newer Join from the same
	// address, expired). It runs on the goroutine that ended the session,
	// after the Manager lock is released and before the Manager method
	// returns, so it may call back into the Manager. Expiry is noticed
	// lazily, on the next Manager call or Reap.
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
	def(&c.DeviceSessionTTL, 7*24*time.Hour)
	def(&c.TicketTTL, 30*time.Second)
	def(&c.AttemptWindow, 5*time.Minute)
	def(&c.Lockout, 5*time.Minute)
	defInt(&c.MaxDevices, 32)
	defInt(&c.MaxDevicesPerIP, 4)
	defInt(&c.JoinMaxFailuresPerIP, 10)
	defInt(&c.JoinBurstPerIP, 5)
	def(&c.JoinInterval, 30*time.Second)
	if c.IPv6GroupBits <= 0 || c.IPv6GroupBits > 128 {
		c.IPv6GroupBits = defaultIPv6GroupBits
	}
}

const (
	tokenBytes      = 32 // 256 bits
	maxTokenLen     = 128
	maxTicketsPerID = 8
	// MinJoinKeyLen is the shortest join key SetJoinKey accepts: 22 base64url
	// characters hold 128 bits.
	MinJoinKeyLen = 22
	// defaultIPv6GroupBits is the default of Config.IPv6GroupBits.
	defaultIPv6GroupBits = 64
)

type session struct {
	Session
	hash [sha256.Size]byte
	seq  uint64 // creation order, breaks CreatedAt ties
}

type ticket struct {
	sessionID string
	expires   time.Time
}

// Manager is the session store plus the join and ticket logic. It is safe
// for concurrent use. All state lives in memory: restarting the process signs
// every device out, unless the web layer carries the sessions over with Export
// and Restore.
type Manager struct {
	cfg Config

	mu         sync.Mutex
	sessions   map[string]*session
	byHash     map[[sha256.Size]byte]*session
	joinOpen   bool
	joinHash   [sha256.Size]byte // SHA-256 of the join key while joinOpen
	joinFails  *failTracker
	joinRate   *Limiter // successful joins per address group
	tickets    map[[sha256.Size]byte]ticket
	watchers   map[string]map[uint64]chan struct{}
	watchSeq   uint64
	sessionSeq uint64
}

// New returns an empty Manager. Nobody can join until SetJoinKey.
func New(cfg Config) *Manager {
	cfg.applyDefaults()
	return &Manager{
		cfg:       cfg,
		sessions:  map[string]*session{},
		byHash:    map[[sha256.Size]byte]*session{},
		joinFails: newFailTracker(cfg.JoinMaxFailuresPerIP, 0, cfg.AttemptWindow, cfg.Lockout),
		joinRate:  NewLimiter(1/cfg.JoinInterval.Seconds(), cfg.JoinBurstPerIP, cfg.Clock),
		tickets:   map[[sha256.Size]byte]ticket{},
		watchers:  map[string]map[uint64]chan struct{}{},
	}
}

// group returns the key an address is accounted under for lockouts and join
// throttling.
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

// Sessions lists the live sessions, oldest first. Sessions created in the same
// instant are listed in creation order, the order Join evicts them in.
func (m *Manager) Sessions() []Session {
	m.mu.Lock()
	ended := m.reapLocked(m.cfg.Clock())
	live := make([]*session, 0, len(m.sessions))
	for _, s := range m.sessions {
		live = append(live, s)
	}
	sort.Slice(live, func(i, j int) bool {
		if !live[i].CreatedAt.Equal(live[j].CreatedAt) {
			return live[i].CreatedAt.Before(live[j].CreatedAt)
		}
		return live[i].seq < live[j].seq
	})
	out := make([]Session, len(live))
	for i, s := range live {
		out[i] = s.Session
	}
	m.mu.Unlock()
	m.notify(ended)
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
// returns (Revoke*, a Join that evicts the session);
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

// ---- carrying sessions across a restart ----

// StoredSession is a device session in the form the web layer may write to
// disk: its description and the SHA-256 of its token. The token itself is not
// kept anywhere and cannot be derived from this.
type StoredSession struct {
	Session
	// Hash is the hex SHA-256 of the session token.
	Hash string `json:"hash"`
}

// Export returns the live device sessions, oldest first, for the web layer to
// save. It ends no session and calls no callback, so it may be called from
// OnSessionEnd.
func (m *Manager) Export() []StoredSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.cfg.Clock()
	live := make([]*session, 0, len(m.sessions))
	for _, s := range m.sessions {
		if s.Role == RoleDevice && now.Before(s.ExpiresAt) {
			live = append(live, s)
		}
	}
	sort.Slice(live, func(i, j int) bool {
		if !live[i].CreatedAt.Equal(live[j].CreatedAt) {
			return live[i].CreatedAt.Before(live[j].CreatedAt)
		}
		return live[i].seq < live[j].seq
	})
	out := make([]StoredSession, len(live))
	for i, s := range live {
		out[i] = StoredSession{Session: s.Session, Hash: hex.EncodeToString(s.hash[:])}
	}
	return out
}

// Restore brings back device sessions saved with Export and returns the ones
// it took. A session keeps its id, its token (through the hash) and its expiry:
// it lives for what was left of its lifetime, never longer than
// DeviceSessionTTL from now. Entries that have expired, are not device
// sessions, are malformed, repeat an id or a hash, or exceed MaxDevices are
// dropped; the list comes from a file, so nothing in it is trusted.
func (m *Manager) Restore(list []StoredSession) []Session {
	list = append([]StoredSession(nil), list...)
	sort.SliceStable(list, func(i, j int) bool { return list[i].CreatedAt.Before(list[j].CreatedAt) })
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.cfg.Clock()
	latest := now.Add(m.cfg.DeviceSessionTTL)
	var kept []Session
	for _, st := range list {
		raw, err := hex.DecodeString(st.Hash)
		if err != nil || len(raw) != sha256.Size || st.Role != RoleDevice ||
			st.ID == "" || len(st.ID) > maxTokenLen || !now.Before(st.ExpiresAt) {
			continue
		}
		var hash [sha256.Size]byte
		copy(hash[:], raw)
		if m.sessions[st.ID] != nil || m.byHash[hash] != nil || len(m.sessions) >= m.cfg.MaxDevices {
			continue
		}
		s := st.Session
		if s.ExpiresAt.After(latest) {
			s.ExpiresAt = latest
		}
		if _, err := netip.ParseAddr(s.RemoteIP); err != nil {
			s.RemoteIP = ""
		}
		m.sessionSeq++
		rec := &session{Session: s, hash: hash, seq: m.sessionSeq}
		m.sessions[s.ID] = rec
		m.byHash[hash] = rec
		kept = append(kept, s)
	}
	return kept
}

// ---- joining ----

// SetJoinKey sets the key Join accepts, replacing any previous one; "" closes
// the door. The key is the caller's to generate (crypto/rand, at least 128
// bits) and to show to the owner; only its SHA-256 is kept here. A key shorter
// than MinJoinKeyLen is refused and leaves joining closed. Existing sessions
// are not touched: the web layer decides whether a new key also signs
// devices out.
func (m *Manager) SetJoinKey(key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.joinOpen = false
	m.joinHash = [sha256.Size]byte{}
	if key == "" {
		return nil
	}
	if len(key) < MinJoinKeyLen || len(key) > maxTokenLen {
		return errors.New("websession: join key must hold at least 128 bits")
	}
	m.joinOpen, m.joinHash = true, sha256.Sum256([]byte(key))
	m.joinFails.reset() // lockouts earned against the old key say nothing about this one
	return nil
}

// JoinOpen reports whether a join key is set.
func (m *Manager) JoinOpen() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.joinOpen
}

// Join exchanges the join key for a device session. remoteIP is the caller's
// address as seen on the socket (see RemoteIP). The returned token is the only
// copy: hand it to the client and forget it.
//
// Limits, all per source address: wrong keys lock the address out
// (JoinMaxFailuresPerIP); successful joins are throttled (JoinBurstPerIP,
// JoinInterval); and an address holds at most MaxDevicesPerIP sessions, a
// further join ending its oldest one (reported through OnSessionEnd and Watch
// before Join returns). A locked-out address is refused before its key is
// looked at.
func (m *Manager) Join(key, remoteIP string) (token string, s Session, err error) {
	// Hashing first makes the comparison independent of the key's length.
	sum := sha256.Sum256([]byte(key))
	m.mu.Lock()
	now := m.cfg.Clock()
	ended := m.reapLocked(now)
	defer func() {
		m.mu.Unlock()
		m.notify(ended)
	}()
	group := m.group(remoteIP)
	if wait := m.joinFails.blocked(group, now); wait > 0 {
		return "", Session{}, &RateLimitError{RetryAfter: wait}
	}
	// Compare even when closed so both cases take the same path.
	match := subtle.ConstantTimeCompare(sum[:], m.joinHash[:]) == 1
	if !m.joinOpen || !match || len(key) > maxTokenLen {
		m.joinFails.fail(group, now)
		return "", Session{}, ErrInvalidKey
	}
	// Sessions this address already holds, oldest first; the ones beyond the
	// per-address cap make room for the new one.
	var own []*session
	for _, x := range m.sessions {
		if x.RemoteIP == remoteIP {
			own = append(own, x)
		}
	}
	sort.Slice(own, func(i, j int) bool {
		if !own[i].CreatedAt.Equal(own[j].CreatedAt) {
			return own[i].CreatedAt.Before(own[j].CreatedAt)
		}
		return own[i].seq < own[j].seq
	})
	evict := len(own) - (m.cfg.MaxDevicesPerIP - 1)
	if evict < 0 {
		evict = 0
	}
	if len(m.sessions)-evict >= m.cfg.MaxDevices {
		return "", Session{}, ErrTooManySessions
	}
	if !m.joinRate.Allow(group) {
		return "", Session{}, &RateLimitError{RetryAfter: m.joinRate.RetryAfter(group)}
	}
	for _, x := range own[:evict] {
		m.dropLocked(x)
		ended = append(ended, x.Session)
	}
	token, s, err = m.createLocked(Session{Role: RoleDevice, RemoteIP: remoteIP, ExpiresAt: now.Add(m.cfg.DeviceSessionTTL)}, now)
	if err != nil {
		return "", Session{}, err
	}
	m.joinFails.succeed(group)
	return token, s, nil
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

package webhost

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/websession"
)

// Integration tokens: long-lived credentials for a program that talks to the
// player on the owner's behalf (a Home Assistant integration). Unlike a device
// session a token survives a restart and never expires; it ends when the owner
// revokes it. To keep that from being a second host, a token has scopes and
// reaches nothing its scopes do not list (see tokenRoutes).
//
// What is stored (Config.StateDir/web-remote.json, written atomically, 0600):
// the SHA-256 of each token, its label and scopes, the "keep LAN access on"
// setting and a random instance id. The token itself is shown once, when it is
// minted. The key that signs stream URLs is never stored: it is drawn at
// startup, so a restart invalidates every signed URL.

const (
	// TokenPrefix starts every integration token, so it is told apart from a
	// session token before any lookup.
	TokenPrefix = "odt_"
	// tokenTicketPrefix starts the event stream tickets minted for a token.
	tokenTicketPrefix = "odtk_"

	// ScopeControl reads the player state and controls playback and the queue,
	// searches and reads the library. ScopeStream fetches audio.
	// ScopeLibrary only reads: it searches the catalogue and reads the
	// account's playlists and liked tracks. It sees nothing of the player and
	// changes nothing. With ScopeStream it is what another player (a DJ app)
	// needs to use this one as its source of music.
	ScopeControl = "control"
	ScopeStream  = "stream"
	ScopeLibrary = "library"
	// scopeSignedURL is the grant of a signed stream URL: one track's audio.
	// It is never stored in a token.
	scopeSignedURL = "signed-url"

	stateFileName   = "web-remote.json"
	maxTokens       = 16
	maxTokenLen     = 128
	tokenTicketTTL  = 30 * time.Second
	maxTokenTickets = 8 // pending per token

	// Wrong tokens (and tickets) and bad signatures are counted per address
	// (IPv6 by /64), in two separate tables: tokenMaxFailures within
	// tokenFailWindow lock the address out of further guesses of that kind for
	// tokenLockout. A lockout only refuses credentials that do not check out:
	// a valid token or a valid signed URL is always accepted, so a stranger
	// sharing the integration's address cannot lock the integration out.
	// Loopback is never locked out.
	tokenMaxFailures = 10
	tokenFailWindow  = 5 * time.Minute
	tokenLockout     = 5 * time.Minute
	maxFailKeys      = 1024

	lastSeenFlush = 5 * time.Minute

	// tokenMaxBody bounds the request bodies of integration callers.
	tokenMaxBody = 1 << 20
)

// TokenInfo describes an integration token. It never carries the secret.
type TokenInfo struct {
	ID        string     `json:"id"`
	Label     string     `json:"label"`
	Scopes    []string   `json:"scopes"`
	CreatedAt time.Time  `json:"createdAt"`
	LastSeen  *time.Time `json:"lastSeen"` // null until the token is first used
}

type storedToken struct {
	TokenInfo
	Hash string `json:"hash"` // hex SHA-256 of the token
}

// remoteState is the content of web-remote.json.
type remoteState struct {
	Version    int           `json:"version"`
	InstanceID string        `json:"instanceId"`
	KeepLAN    bool          `json:"keepLan"`
	LANAddr    string        `json:"lanAddr"`
	Tokens     []storedToken `json:"tokens"`
}

type tokenTicket struct {
	tokenID string
	expires time.Time
}

type failEntry struct {
	n           int
	windowStart time.Time
	lockedUntil time.Time
}

type tokenStore struct {
	path string // "" keeps everything in memory (tests)
	now  func() time.Time
	logf func(format string, args ...any)
	key  []byte // signs stream URLs; per process

	mu        sync.Mutex
	st        remoteState
	tickets   map[[sha256.Size]byte]tokenTicket
	watchers  map[string]map[uint64]chan struct{}
	watchSeq  uint64
	fails     map[string]*failEntry // wrong tokens and tickets
	sigFails  map[string]*failEntry // bad stream URL signatures
	dirty     bool                  // LastSeen changed since the last write
	lastFlush time.Time
}

func newTokenStore(dir string, now func() time.Time, logf func(string, ...any)) *tokenStore {
	ts := &tokenStore{
		now: now, logf: logf,
		key:      make([]byte, 32),
		tickets:  map[[sha256.Size]byte]tokenTicket{},
		watchers: map[string]map[uint64]chan struct{}{},
		fails:    map[string]*failEntry{},
		sigFails: map[string]*failEntry{},
	}
	if _, err := rand.Read(ts.key); err != nil {
		panic("webhost: no random source: " + err.Error())
	}
	if dir != "" {
		ts.path = filepath.Join(dir, stateFileName)
		if b, err := os.ReadFile(ts.path); err == nil {
			if err := json.Unmarshal(b, &ts.st); err != nil {
				logf("web: %s is unreadable, starting without tokens: %v", stateFileName, err)
				ts.st = remoteState{}
			}
		} else if !os.IsNotExist(err) {
			logf("web: reading %s: %v", stateFileName, err)
		}
	}
	// Drop anything a hand-edited file could smuggle in.
	kept := ts.st.Tokens[:0]
	for _, t := range ts.st.Tokens {
		if raw, err := hex.DecodeString(t.Hash); err != nil || len(raw) != sha256.Size || t.ID == "" {
			continue
		}
		if sc, err := cleanScopes(t.Scopes); err == nil && len(kept) < maxTokens {
			t.Scopes = sc
			kept = append(kept, t)
		}
	}
	ts.st.Tokens = kept
	ts.st.Version = 1
	ts.lastFlush = now()
	if ts.st.InstanceID == "" {
		// Not written yet: the file appears with the first thing worth
		// keeping (a token, the keep-LAN setting), and nobody can read the id
		// before a token exists.
		ts.st.InstanceID = randomHex(16)
	}
	return ts
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("webhost: no random source: " + err.Error())
	}
	return hex.EncodeToString(b)
}

// cleanScopes validates a scope list and returns it sorted, without
// duplicates. A list has to name at least one scope: nothing is granted by
// default.
func cleanScopes(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, badRequest("scopes required")
	}
	set := map[string]bool{}
	for _, s := range in {
		switch s {
		case ScopeControl, ScopeStream, ScopeLibrary:
			set[s] = true
		default:
			return nil, badRequest("unknown scope")
		}
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out, nil
}

// saveLocked writes the state file atomically: a temp file in the same
// directory (created 0600), synced, renamed over the old one. Callers hold mu
// (or are the constructor).
func (ts *tokenStore) saveLocked() error {
	if ts.path == "" {
		return nil
	}
	b, err := json.MarshalIndent(ts.st, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(ts.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, stateFileName+".tmp*") // created 0600
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(append(b, '\n'))
	if werr == nil {
		werr = tmp.Sync()
	}
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(name, ts.path)
	}
	if werr != nil {
		_ = os.Remove(name)
		return werr
	}
	ts.dirty, ts.lastFlush = false, ts.now()
	return nil
}

// flush persists LastSeen times when they are stale on disk (force: now).
func (ts *tokenStore) flush(force bool) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if !ts.dirty || (!force && ts.now().Sub(ts.lastFlush) < lastSeenFlush) {
		return
	}
	if err := ts.saveLocked(); err != nil {
		ts.logf("web: writing %s: %v", stateFileName, err)
	}
}

func (ts *tokenStore) instanceID() string {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.st.InstanceID
}

func (ts *tokenStore) list() []TokenInfo {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	out := make([]TokenInfo, 0, len(ts.st.Tokens))
	for _, t := range ts.st.Tokens {
		out = append(out, copyInfo(t.TokenInfo))
	}
	return out
}

func copyInfo(t TokenInfo) TokenInfo {
	t.Scopes = append([]string{}, t.Scopes...)
	if t.LastSeen != nil {
		seen := *t.LastSeen
		t.LastSeen = &seen
	}
	return t
}

func (ts *tokenStore) get(id string) (TokenInfo, bool) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if t := ts.findLocked(id); t != nil {
		return copyInfo(t.TokenInfo), true
	}
	return TokenInfo{}, false
}

func (ts *tokenStore) findLocked(id string) *storedToken {
	for i := range ts.st.Tokens {
		if ts.st.Tokens[i].ID == id {
			return &ts.st.Tokens[i]
		}
	}
	return nil
}

// mint creates a token and returns it with its secret, the only copy. The
// token only exists once it is on disk.
func (ts *tokenStore) mint(label string, scopes []string) (TokenInfo, string, error) {
	scopes, err := cleanScopes(scopes)
	if err != nil {
		return TokenInfo{}, "", err
	}
	if label = clip(label, maxDeviceLabel); label == "" {
		label = "Integration"
	}
	var raw [32]byte // 256 bits
	if _, err := rand.Read(raw[:]); err != nil {
		return TokenInfo{}, "", err
	}
	secret := TokenPrefix + base64.RawURLEncoding.EncodeToString(raw[:])
	sum := sha256.Sum256([]byte(secret))
	rec := storedToken{
		TokenInfo: TokenInfo{ID: randomHex(8), Label: label, Scopes: scopes, CreatedAt: ts.now().UTC()},
		Hash:      hex.EncodeToString(sum[:]),
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if len(ts.st.Tokens) >= maxTokens {
		return TokenInfo{}, "", conflict("too_many_tokens")
	}
	ts.st.Tokens = append(ts.st.Tokens, rec)
	if err := ts.saveLocked(); err != nil {
		ts.st.Tokens = ts.st.Tokens[:len(ts.st.Tokens)-1]
		return TokenInfo{}, "", err
	}
	return copyInfo(rec.TokenInfo), secret, nil
}

// revoke deletes a token: its tickets go, and everything watching it (open
// streams) is told before revoke returns. It reports whether the token
// existed.
func (ts *tokenStore) revoke(id string) (bool, error) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	idx := -1
	for i := range ts.st.Tokens {
		if ts.st.Tokens[i].ID == id {
			idx = i
		}
	}
	if idx < 0 {
		return false, nil
	}
	ts.st.Tokens = append(ts.st.Tokens[:idx:idx], ts.st.Tokens[idx+1:]...)
	for k, t := range ts.tickets {
		if t.tokenID == id {
			delete(ts.tickets, k)
		}
	}
	for _, ch := range ts.watchers[id] {
		close(ch)
	}
	delete(ts.watchers, id)
	// Gone from memory whatever happens next; a failed write is reported so
	// the owner knows the token would be back after a restart.
	return true, ts.saveLocked()
}

// watch returns a channel closed when the token is revoked (already closed
// when it does not exist). cancel releases the watch.
func (ts *tokenStore) watch(id string) (<-chan struct{}, func()) {
	ch := make(chan struct{})
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.findLocked(id) == nil {
		close(ch)
		return ch, func() {}
	}
	ts.watchSeq++
	key := ts.watchSeq
	if ts.watchers[id] == nil {
		ts.watchers[id] = map[uint64]chan struct{}{}
	}
	ts.watchers[id][key] = ch
	return ch, func() {
		ts.mu.Lock()
		defer ts.mu.Unlock()
		if set := ts.watchers[id]; set != nil {
			delete(set, key)
			if len(set) == 0 {
				delete(ts.watchers, id)
			}
		}
	}
}

// ---- failures per address ----

// missLocked handles a credential that did not check out, counted in table:
// the address is refused with a wait while it is locked out, and the miss is
// counted (and reported as miss) otherwise. It is only ever called after the
// credential was checked, so a lockout never refuses a valid one.
func (ts *tokenStore) missLocked(table map[string]*failEntry, ip string, now time.Time, miss error) error {
	if websession.IsLoopbackIP(ip) {
		return miss
	}
	if f := table[websession.IPGroup(ip, 0)]; f != nil && now.Before(f.lockedUntil) {
		return &websession.RateLimitError{RetryAfter: f.lockedUntil.Sub(now)}
	}
	failLocked(table, ip, now)
	return miss
}

func failLocked(fails map[string]*failEntry, ip string, now time.Time) {
	key := websession.IPGroup(ip, 0)
	f := fails[key]
	if f == nil {
		if len(fails) >= maxFailKeys {
			for k, old := range fails { // stale entries first, then anyone not locked
				if !now.Before(old.lockedUntil) && now.Sub(old.windowStart) >= tokenFailWindow {
					delete(fails, k)
				}
			}
			for k, old := range fails {
				if len(fails) < maxFailKeys {
					break
				}
				if !now.Before(old.lockedUntil) {
					delete(fails, k)
				}
			}
			if len(fails) >= maxFailKeys {
				return // every slot is a live lockout; nothing to add
			}
		}
		f = &failEntry{}
		fails[key] = f
	}
	if f.n == 0 || now.Sub(f.windowStart) >= tokenFailWindow {
		f.n, f.windowStart = 0, now
	}
	if f.n++; f.n >= tokenMaxFailures {
		f.n, f.lockedUntil = 0, now.Add(tokenLockout)
	}
}

var (
	errInvalidToken     = &websession.AuthError{Status: http.StatusUnauthorized, Code: "invalid_token"}
	errInvalidTicket    = &websession.AuthError{Status: http.StatusUnauthorized, Code: "invalid_ticket"}
	errInvalidSignature = &websession.AuthError{Status: http.StatusUnauthorized, Code: "invalid_signature"}
)

// authenticate resolves a token sent by the address ip.
func (ts *tokenStore) authenticate(token, ip string) (TokenInfo, error) {
	sum := sha256.Sum256([]byte(token))
	ts.mu.Lock()
	defer ts.mu.Unlock()
	now := ts.now()
	var found *storedToken
	if len(token) <= maxTokenLen {
		want := hex.EncodeToString(sum[:])
		for i := range ts.st.Tokens { // no early exit: every hash is compared
			if subtle.ConstantTimeCompare([]byte(want), []byte(ts.st.Tokens[i].Hash)) == 1 {
				found = &ts.st.Tokens[i]
			}
		}
	}
	if found == nil {
		return TokenInfo{}, ts.missLocked(ts.fails, ip, now, errInvalidToken)
	}
	seen := now.UTC()
	found.LastSeen, ts.dirty = &seen, true
	return copyInfo(found.TokenInfo), nil
}

// ---- event stream tickets ----

func (ts *tokenStore) mintTicket(tokenID string) (string, time.Time, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", time.Time{}, err
	}
	value := tokenTicketPrefix + base64.RawURLEncoding.EncodeToString(raw[:])
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.findLocked(tokenID) == nil {
		return "", time.Time{}, websession.ErrNotFound
	}
	now := ts.now()
	pending := 0
	var oldestKey [sha256.Size]byte
	var oldest time.Time
	for k, t := range ts.tickets {
		if !now.Before(t.expires) {
			delete(ts.tickets, k)
			continue
		}
		if t.tokenID == tokenID {
			pending++
			if oldest.IsZero() || t.expires.Before(oldest) {
				oldest, oldestKey = t.expires, k
			}
		}
	}
	if pending >= maxTokenTickets {
		delete(ts.tickets, oldestKey)
	}
	until := now.Add(tokenTicketTTL)
	ts.tickets[sha256.Sum256([]byte(value))] = tokenTicket{tokenID: tokenID, expires: until}
	return value, until, nil
}

// redeemTicket consumes a ticket: it works once, before it expires, while its
// token exists.
func (ts *tokenStore) redeemTicket(value, ip string) (TokenInfo, error) {
	sum := sha256.Sum256([]byte(value))
	ts.mu.Lock()
	defer ts.mu.Unlock()
	now := ts.now()
	t, ok := ts.tickets[sum] // map lookup of the hash of a 256-bit random value
	delete(ts.tickets, sum)
	var rec *storedToken
	if ok && now.Before(t.expires) {
		rec = ts.findLocked(t.tokenID)
	}
	if rec == nil {
		return TokenInfo{}, ts.missLocked(ts.fails, ip, now, errInvalidTicket)
	}
	seen := now.UTC()
	rec.LastSeen, ts.dirty = &seen, true
	return copyInfo(rec.TokenInfo), nil
}

// ---- signed stream URLs ----

// signature is the HMAC-SHA256 of everything a signed stream URL grants: the
// track, the quality, the expiry and who asked for it (the token, or the
// device session; both empty for the desktop UI). The host name is not part of
// it: the URL may be rewritten to another origin that reaches this server.
func (ts *tokenStore) signature(trackID, quality string, exp int64, tokenID, sessionID string) string {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.signatureLocked(trackID, quality, exp, tokenID, sessionID)
}

func (ts *tokenStore) signatureLocked(trackID, quality string, exp int64, tokenID, sessionID string) string {
	mac := hmac.New(sha256.New, ts.key)
	mac.Write([]byte("opendeezer-stream-v2\n" + trackID + "\n" + quality + "\n" + strconv.FormatInt(exp, 10) +
		"\n" + tokenID + "\n" + sessionID))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// rotateKey draws a new signing key: every stream URL signed so far is dead,
// whoever signed it. Called when the owner signs every device out and when LAN
// access is turned off.
func (ts *tokenStore) rotateKey() {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic("webhost: no random source: " + err.Error())
	}
	ts.mu.Lock()
	ts.key = key
	ts.mu.Unlock()
}

// verifySigned checks a signed stream URL: signature, expiry, and that the
// token it was minted with (if any) still exists and may stream. The session a
// URL is bound to is checked by the caller, which knows the sessions.
func (ts *tokenStore) verifySigned(trackID, quality, expStr, tokenID, sessionID, sig, ip string) error {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	now := ts.now()
	exp, err := strconv.ParseInt(expStr, 10, 64)
	ok := err == nil && len(sig) <= maxTokenLen && len(tokenID) <= 64 && len(sessionID) <= 64 &&
		hmac.Equal([]byte(sig), []byte(ts.signatureLocked(trackID, quality, exp, tokenID, sessionID)))
	if !ok {
		return ts.missLocked(ts.sigFails, ip, now, errInvalidSignature)
	}
	// A correctly signed URL that is out of date or whose token is gone is not
	// a guess: it is refused without counting against the address.
	if !now.Before(time.Unix(exp, 0)) {
		return errInvalidSignature
	}
	if tokenID != "" {
		rec := ts.findLocked(tokenID)
		if rec == nil || !hasScope(rec.Scopes, ScopeStream) {
			return errInvalidSignature
		}
	}
	return nil
}

func hasScope(scopes []string, want string) bool {
	for _, s := range scopes {
		if s == want {
			return true
		}
	}
	return false
}

// ---- keep LAN access on ----

func (ts *tokenStore) keepLAN() (keep bool, addr string) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.st.KeepLAN, ts.st.LANAddr
}

func (ts *tokenStore) setKeepLAN(keep bool, addr string) error {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if !keep {
		addr = ""
	}
	if ts.st.KeepLAN == keep && ts.st.LANAddr == addr {
		return nil
	}
	prevKeep, prevAddr := ts.st.KeepLAN, ts.st.LANAddr
	ts.st.KeepLAN, ts.st.LANAddr = keep, addr
	if err := ts.saveLocked(); err != nil {
		ts.st.KeepLAN, ts.st.LANAddr = prevKeep, prevAddr
		return err
	}
	return nil
}

// ---- the HTTP side ----

// Routes an integration credential may reach, by scope. Anything that is not
// listed is 403 for a token, whatever a host could do there: new routes are
// closed to tokens until they are added here.
var (
	controlRoutes = websession.NewMatcher(
		// who am I, event stream
		"GET /api/session",
		"POST /api/sse-ticket",
		"GET /api/events",
		// read state
		"GET /api/state",
		"GET /api/player",
		"GET /api/queue",
		"GET /api/now-playing",
		"GET /api/auth/status",
		"GET /api/settings",
		"GET /api/version",
		// the ambient lights switch: the integration that drives the lights
		// mirrors it both ways (it changes nothing but the colours published)
		"GET /api/ambient",
		"PATCH /api/ambient",
		// player and queue control
		"POST /api/player/play",
		"POST /api/player/pause",
		"POST /api/player/resume",
		"POST /api/player/toggle",
		"POST /api/player/stop",
		"POST /api/player/next",
		"POST /api/player/prev",
		"POST /api/player/seek",
		"POST /api/player/volume",
		"POST /api/player/shuffle",
		"POST /api/player/repeat",
		"POST /api/player/sleep",
		"DELETE /api/player/sleep",
		"PUT /api/queue",
		"DELETE /api/queue",
		"POST /api/queue/add",
		"POST /api/queue/remove",
		"POST /api/queue/move",
		"POST /api/queue/jump",
		"POST /api/queue/more",
		// The "not for me" list (/api/blocklist) is the host's alone, every
		// method: it is not listed here (see docs/web-api.md).
		// So are the versions preferences (/api/versions) and the version
		// detection report (GET /api/tracks/{id}/versions).
		// search and browse
		"GET /api/search",
		"GET /api/search/podcasts",
		"GET /api/home",
		"GET /api/flow",
		"GET /api/charts",
		"GET /api/album/{id}",
		"GET /api/playlist/{id}",
		"GET /api/artist/{id}",
		"GET /api/artist/{id}/top",
		"GET /api/mix/track/{id}",
		"GET /api/mix/artist/{id}",
		"GET /api/podcast/{id}",
		"GET /api/podcast/{id}/episodes",
		"GET /api/lyrics/{id}",
		"GET /api/track/{id}",
		"GET /api/album/{id}/header",
		"GET /api/playlist/{id}/header",
		"GET /api/tracks/{id}/album-facts",
		// library, read only
		"GET /api/library/tracks",
		"GET /api/library/track-ids",
		"GET /api/library/playlists",
		"GET /api/library/podcasts",
		// podcasts, read only (following a show stays with the host)
		"GET /api/podcasts/popular",
		"GET /api/podcasts/latest",
		"GET /api/podcasts/progress",
		"GET /api/podcasts/marks",
		"GET /api/podcasts/next-up",
	)
	streamScopeRoutes = websession.NewMatcher(
		"GET /api/session",
		"GET /api/now-playing",
		"GET /api/stream/{id}",
		"POST /api/stream-url",
		"GET /api/track/{id}",
	)
	// libraryRoutes is read only, and about the music alone: nothing here
	// shows or moves the player, the queue or the settings, and nothing
	// writes. Every route is also one ScopeControl reaches.
	libraryRoutes = websession.NewMatcher(
		"GET /api/session",
		"GET /api/auth/status",
		"GET /api/version",
		// search and browse
		"GET /api/search",
		"GET /api/charts",
		"GET /api/album/{id}",
		"GET /api/playlist/{id}",
		"GET /api/artist/{id}",
		"GET /api/artist/{id}/top",
		"GET /api/track/{id}",
		"GET /api/album/{id}/header",
		"GET /api/playlist/{id}/header",
		// the account's liked tracks and playlists
		"GET /api/library/tracks",
		"GET /api/library/playlists",
	)
	// streamRoutes is the audio endpoint (GET and HEAD): the one route a
	// signed URL opens, and one whose responses outlive the LAN deadlines.
	streamRoutes = websession.NewMatcher("GET /api/stream/{id}")
)

const streamPathPrefix = "/api/stream/"

// authenticate is websession's Options.Authenticate: it claims integration
// tokens, the event stream tickets minted for them and signed stream URLs.
// Everything else is left to the session rules.
func (s *Server) authenticate(r *http.Request, remoteIP string) (websession.Identity, bool, error) {
	header := websession.RequestToken(r)
	if strings.HasPrefix(header, TokenPrefix) {
		info, err := s.tokens.authenticate(header, remoteIP)
		return tokenIdentity(info), true, err
	}
	if header != "" {
		return websession.Identity{}, false, nil // a session token
	}
	if r.Method == http.MethodGet && sseRoutes.MatchRequest(r) {
		if tk := r.URL.Query().Get(websession.DefaultTicketParam); strings.HasPrefix(tk, tokenTicketPrefix) {
			info, err := s.tokens.redeemTicket(tk, remoteIP)
			return tokenIdentity(info), true, err
		}
	}
	// A signed URL is for callers that can send nothing else. The desktop UI
	// (client header) is the host anyway.
	if streamRoutes.MatchRequest(r) && r.Header.Get(websession.DefaultClientHeader) == "" {
		if q := r.URL.Query(); q.Get("sig") != "" {
			track := strings.TrimPrefix(r.URL.EscapedPath(), streamPathPrefix)
			session := q.Get("s")
			err := s.tokens.verifySigned(track, q.Get("q"), q.Get("exp"), q.Get("t"), session, q.Get("sig"), remoteIP)
			if err == nil && session != "" {
				// Signed by a joined device: good for as long as that device
				// is. The session id also makes the stream end with it and
				// count against its allowance.
				if sess, ok := s.sessions.Get(session); !ok || sess.Role != websession.RoleDevice {
					err = errInvalidSignature
				}
			}
			return websession.Identity{
				Role: websession.RoleIntegration, TokenID: q.Get("t"), SessionID: session,
				Scopes: []string{scopeSignedURL}, Resource: track,
			}, true, err
		}
	}
	return websession.Identity{}, false, nil
}

func tokenIdentity(t TokenInfo) websession.Identity {
	return websession.Identity{Role: websession.RoleIntegration, TokenID: t.ID, Scopes: t.Scopes}
}

// tokenAllowed reports whether an integration credential may make the request.
func tokenAllowed(id websession.Identity, r *http.Request) bool {
	for _, scope := range id.Scopes {
		switch scope {
		case ScopeControl:
			if controlRoutes.MatchRequest(r) {
				return true
			}
		case ScopeStream:
			if streamScopeRoutes.MatchRequest(r) {
				return true
			}
		case ScopeLibrary:
			if libraryRoutes.MatchRequest(r) {
				return true
			}
		case scopeSignedURL:
			if streamRoutes.MatchRequest(r) && id.Resource != "" && r.URL.EscapedPath() == streamPathPrefix+id.Resource {
				return true
			}
		}
	}
	return false
}

// scopeGate keeps integration credentials inside their scopes (default deny)
// and limits their request rate. The host, devices and anonymous callers pass
// through to the gates that already apply to them.
func (s *Server) scopeGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _ := websession.FromContext(r.Context())
		if id.Role == websession.RoleDevice {
			// A device is kept to its routes by the allowlist in front of this
			// gate; its bodies get the bound of a token.
			if r.ContentLength > tokenMaxBody {
				writeError(w, http.StatusRequestEntityTooLarge, "body_too_large")
				return
			}
			if r.Body != nil {
				r.Body = http.MaxBytesReader(w, r.Body, tokenMaxBody)
			}
			next.ServeHTTP(w, r)
			return
		}
		if id.Role != websession.RoleIntegration {
			next.ServeHTTP(w, r)
			return
		}
		if !tokenAllowed(id, r) {
			writeError(w, http.StatusForbidden, "forbidden_scope")
			return
		}
		if key := id.RateKey(); !s.tokenLimit.Allow(key) {
			s.writeErr(w, r, &websession.RateLimitError{RetryAfter: s.tokenLimit.RetryAfter(key)})
			return
		}
		// The engine API reads bodies of up to 8 MiB for the owner; a token
		// gets a fraction of that (still a queue of a thousand tracks).
		if r.ContentLength > tokenMaxBody {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large")
			return
		}
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, tokenMaxBody)
		}
		next.ServeHTTP(w, r)
	})
}

// localOnly refuses everybody but the desktop UI itself. The host role is the
// desktop UI already; this is a second lock on the routes that mint
// credentials or make the LAN exposure permanent.
func localOnly(id websession.Identity) error {
	if !id.Local {
		return &apiErr{status: http.StatusForbidden, code: "local_only"}
	}
	return nil
}

func (s *Server) handleTokenList(_ *http.Request, id websession.Identity) (any, error) {
	if err := localOnly(id); err != nil {
		return nil, err
	}
	type listed struct {
		TokenInfo
		// Connected: the token holds an event stream open right now (the
		// integration is running and following the player).
		Connected bool `json:"connected"`
	}
	infos := s.tokens.list()
	out := make([]listed, 0, len(infos))
	s.mu.Lock()
	for _, t := range infos {
		out = append(out, listed{TokenInfo: t, Connected: s.eventsBy[streamKey(websession.Identity{TokenID: t.ID})] > 0})
	}
	s.mu.Unlock()
	return map[string]any{"tokens": out}, nil
}

func (s *Server) handleTokenMint(r *http.Request, id websession.Identity) (any, error) {
	if err := localOnly(id); err != nil {
		return nil, err
	}
	var req struct {
		Label  string   `json:"label"`
		Scopes []string `json:"scopes"`
	}
	// Strict: a field this route does not know (a mistyped "scope") is an
	// error, not a body without scopes.
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxBody))
	if err != nil {
		return nil, &apiErr{status: http.StatusRequestEntityTooLarge, code: "body_too_large"}
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.More() {
		return nil, badRequest("malformed JSON body")
	}
	info, secret, err := s.tokens.mint(req.Label, req.Scopes)
	if err != nil {
		return nil, err
	}
	return struct {
		TokenInfo
		Token string `json:"token"`
	}{info, secret}, nil
}

func (s *Server) handleTokenRevoke(r *http.Request, id websession.Identity) (any, error) {
	if err := localOnly(id); err != nil {
		return nil, err
	}
	found, err := s.tokens.revoke(r.PathValue("id"))
	if !found {
		return nil, notFound("no_such_token")
	}
	s.tokenLimit.Forget("t:" + r.PathValue("id"))
	if err != nil {
		return nil, errors.New("token revoked for this run, but the token file could not be written: " + err.Error())
	}
	return nil, nil
}

// watchCaller returns a channel closed when the caller's credential ends: its
// session (also the one a signed URL is bound to), or the token behind it. It
// is nil (never ready) for the desktop UI and for a URL the desktop UI signed.
func (s *Server) watchCaller(id websession.Identity) (<-chan struct{}, func()) {
	switch {
	case id.SessionID != "":
		return s.sessions.Watch(id.SessionID)
	case id.TokenID != "":
		return s.tokens.watch(id.TokenID)
	}
	return nil, func() {}
}

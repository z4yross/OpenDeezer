// Package webhost is the HTTP front of the web UI build. It puts one
// authentication layer (websession.Middleware) in front of everything under
// /api and adds, next to the engine API of internal/webapi:
//
//   - remote control from a phone: an optional LAN listener, host pairing,
//     session listing and revocation, tickets for EventSource;
//   - party mode: host routes to run a party, a public join route and a short
//     allowlist of guest routes (snapshot, event stream, search, propose,
//     retract, vote, vote-skip);
//   - the party coordinator, which makes the party's next entry the engine
//     queue's next track;
//   - the static web bundle with single-page fallback.
//
// Who may call what:
//
//	loopback socket + local Host + X-OpenDeezer-Client   implicit host
//	valid session token of a paired device                host
//	valid session token of a party guest                  guest (allowlist only)
//	integration token ("odt_...")                         its scopes only (tokens.go)
//	signed stream URL                                     that track's audio (stream.go)
//	no session                                            POST /api/pair,
//	                                                      POST /api/party/join,
//	                                                      static files
//
// Sessions and parties are not persisted: a restart signs every device out and
// ends the party. Integration tokens and the "keep LAN access on" setting are
// (Config.StateDir).
package webhost

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/party"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/websession"
)

const (
	// maxBody bounds the request bodies of the routes of this package (the
	// largest is a rules patch). The engine API keeps its own, larger bound;
	// only hosts reach it.
	maxBody = 16 << 10

	// RemotePath and JoinPath are the client-side routes the QR codes open.
	// The code travels in the fragment ("#code=..."), which browsers never
	// send to a server, log in a proxy or leak in a Referer.
	RemotePath = "/remote"
	JoinPath   = "/join"

	// endGrace is how long ending a party waits for its streams to say so.
	endGrace      = 500 * time.Millisecond
	reapEvery     = 30 * time.Second
	sseKeepalive  = 20 * time.Second
	sseWriteLimit = 10 * time.Second

	maxPartyName = 60
)

// Engine is everything the server needs from the playback engine.
type Engine interface {
	webapi.Engine
	Playback
	Streamer
	// TrackInfo returns the display metadata of a track, for a proposal whose
	// track the server has not seen in a guest search.
	TrackInfo(id string) (party.Track, error)
}

// Config configures a Server.
type Config struct {
	Engine Engine
	// Logf receives diagnostics, already free of secrets. Default log.Printf.
	Logf func(format string, args ...any)
	// LocalHosts are extra Host names treated like localhost on loopback
	// connections ("wails.localhost" is covered by "*.localhost" already).
	LocalHosts []string
	// LocalOrigins are the exact origins, other than the server's own, that
	// may call the API from a browser on this machine: the desktop shell
	// ("wails://wails") and, in development, the dev server.
	LocalOrigins []string
	// Static is the web bundle; nil serves the API only.
	Static fs.FS
	// Port is the loopback listener's port; the LAN listener uses the same
	// one unless LANAddr names another.
	Port int
	// LANAddr fixes the address ("192.168.1.20" or "192.168.1.20:8080") the
	// LAN listener binds. Empty picks the default candidate.
	LANAddr string
	// Sessions tunes the session manager. OnSessionEnd is set by the server.
	Sessions websession.Config
	// GuestBurst and AnonBurst are the bucket sizes of the two request
	// limiters (per guest session, refilled at 5/s; per anonymous address,
	// refilled at 1/s). Defaults 20 and 10.
	GuestBurst, AnonBurst int
	// SkipCooldown is how long skip votes are refused after one passed.
	// Default 30s; negative disables it.
	SkipCooldown time.Duration
	// WebLogin is the window that shows Deezer's sign-in page (see
	// weblogin.go). Nil, the default, means there is none: the web login
	// routes answer 404. WebLoginTimeout is how long a window may stay open;
	// default 10 minutes.
	WebLogin        WebLogin
	WebLoginTimeout time.Duration
	// StateDir is where the integration tokens (hashed) and the "keep LAN
	// access on" setting are kept, in web-remote.json. Empty keeps them in
	// memory only: nothing survives a restart.
	StateDir string
	// MaxStreams caps the audio streams served at once and MaxStreamsPerToken
	// those of one credential (a token with the URLs it signed, a session, the
	// desktop UI). Defaults 8 and 4.
	MaxStreams, MaxStreamsPerToken int
	// StreamURLTTL is the lifetime of a signed stream URL. Default 6h.
	StreamURLTTL time.Duration
	// StreamStall is how long a stream waits for a client that stopped
	// reading before it is dropped. Default 60s.
	StreamStall time.Duration
	// Listen and Candidates are seams for tests. Defaults: net.Listen and
	// CandidateIPv4s.
	Listen     func(network, addr string) (net.Listener, error)
	Candidates func() []string
}

// SplitAllow sorts --allow-origin entries into Config.LocalHosts (bare
// hostnames) and Config.LocalOrigins (entries with a scheme).
func SplitAllow(entries []string) (hosts, origins []string) {
	for _, e := range entries {
		e = strings.TrimSpace(e)
		switch {
		case e == "":
		case strings.Contains(e, "://"):
			origins = append(origins, e)
		default:
			hosts = append(hosts, e)
		}
	}
	return hosts, origins
}

// Server is the root http.Handler of the web UI build.
type Server struct {
	cfg      Config
	eng      Engine
	logf     func(format string, args ...any)
	sessions *websession.Manager
	api      *webapi.Handler
	apiRoot  http.Handler // middleware chain in front of the /api mux
	static   http.Handler
	lan      lanState
	weblogin webLoginState

	searchLimit *websession.Limiter // guest searches and metadata lookups
	tokens      *tokenStore
	tokenLimit  *websession.Limiter // requests per integration token
	// resolveLimit is the budget of uncached Deezer lookups (stream resolves,
	// metadata) per remote credential.
	resolveLimit *websession.Limiter

	createMu  sync.Mutex // serialises party creation
	mu        sync.Mutex // guards the fields below; never held across a call into sessions
	party     *party.Party
	coord     *Coordinator
	pairCode  string
	pairUntil time.Time
	tracks    trackCache
	present   map[string]int // open party streams per guest session
	failed    []FailedEntry  // entries of this party that could not be played
	soloSkip  bool           // the host set voteSkipMinVotes to 1 on purpose
	skipUntil time.Time      // no skip votes before this (cooldown)
	ltickets  map[string]time.Time
	ends      map[string]endNote // why a session ended, for its event streams
	labels    map[string]string  // device label per paired session
	banNicks  map[string]string  // nickname per ban id of this party
	streams   int                // open party event streams
	audio     int                // open audio streams
	audioBy   map[string]int     // open audio streams per credential
	events    int                // open engine event streams of remote callers
	eventsBy  map[string]int     // the same per credential
	meta      map[string]metaEntry

	closeOnce sync.Once
	closed    chan struct{}
}

// Route tables. Every pattern is matched against the escaped path, exactly:
// there is no trailing-slash leniency here or in the mux.
var (
	// publicRoutes need no session. Both are rate limited twice: by the
	// anonymous limiter and by the code-guessing lockouts of websession.
	publicRoutes = websession.NewMatcher(
		"POST /api/pair",
		"POST /api/party/join",
	)
	// sseRoutes accept a single-use ticket in the query string, because
	// EventSource cannot send headers.
	sseRoutes = websession.NewMatcher(
		"GET /api/events",
		"GET /api/party/events",
	)
	// guestRoutes is everything a guest may call. Anything else is 403.
	guestRoutes = websession.NewMatcher(
		"GET /api/session",
		"DELETE /api/session",
		"POST /api/sse-ticket",
		"GET /api/party/snapshot",
		"GET /api/party/events",
		"GET /api/party/search",
		"POST /api/party/proposals",
		"DELETE /api/party/proposals/{id}",
		"POST /api/party/entries/{id}/vote",
		"POST /api/party/skip",
	)
)

// New builds the server. Call Close when done.
func New(cfg Config) *Server {
	s := &Server{
		cfg: cfg, eng: cfg.Engine, logf: cfg.Logf,
		present: map[string]int{},
		closed:  make(chan struct{}),
	}
	if s.logf == nil {
		s.logf = log.Printf
	}
	if s.cfg.Listen == nil {
		s.cfg.Listen = net.Listen
	}
	if s.cfg.GuestBurst <= 0 {
		s.cfg.GuestBurst = 20
	}
	if s.cfg.AnonBurst <= 0 {
		s.cfg.AnonBurst = 10
	}
	if s.cfg.SkipCooldown == 0 {
		s.cfg.SkipCooldown = 30 * time.Second
	}
	if s.cfg.Candidates == nil {
		s.cfg.Candidates = CandidateIPv4s
	}
	if s.cfg.MaxStreams <= 0 {
		s.cfg.MaxStreams = defaultMaxStreams
	}
	if s.cfg.MaxStreamsPerToken <= 0 {
		s.cfg.MaxStreamsPerToken = defaultMaxStreamsPerToken
	}
	if s.cfg.StreamURLTTL <= 0 {
		s.cfg.StreamURLTTL = defaultStreamURLTTL
	}
	if s.cfg.StreamStall <= 0 {
		s.cfg.StreamStall = defaultStreamStall
	}
	sc := cfg.Sessions
	sc.OnSessionEnd = s.sessionEnded
	s.tokens = newTokenStore(cfg.StateDir, s.now, s.logf)
	// An integration polls and reacts to events; 20 requests a second is far
	// above that and far below what would hurt the engine or Deezer.
	s.tokenLimit = websession.NewLimiter(20, 60, sc.Clock)
	s.resolveLimit = websession.NewLimiter(resolvePerSecond, resolveBurst, sc.Clock)
	s.sessions = websession.New(sc)
	s.api = webapi.New(cfg.Engine, webapi.Options{NoGuard: true, Logf: s.logf, MaxEventStreams: maxEventStreams})
	s.static = StaticHandler(cfg.Static)
	// Guests: one search a second after a small burst.
	s.searchLimit = websession.NewLimiter(1, 3, sc.Clock)

	mw := s.sessions.Middleware(websession.Options{
		Public:       publicRoutes,
		SSE:          sseRoutes,
		LocalHosts:   cfg.LocalHosts,
		LocalOrigins: cfg.LocalOrigins,
		// Integration tokens, their tickets and signed stream URLs.
		Authenticate: s.authenticate,
		// A media element on another site may play a signed stream URL.
		CrossSiteGET: streamRoutes,
		// No ImplicitHostExempt: an EventSource cannot send the client
		// header, so every stream is opened with a ticket, the desktop UI's
		// too (see localTickets). Static files never enter this middleware
		// (see ServeHTTP).
	})
	// Two tables, so anonymous addresses cannot evict the buckets of guests.
	limit := websession.RateLimit(
		websession.NewLimiter(5, s.cfg.GuestBurst, sc.Clock), // per guest session
		websession.NewLimiter(1, s.cfg.AnonBurst, sc.Clock),  // per anonymous address
	)
	s.apiRoot = s.localTickets(mw(limit(websession.GuestAllowlist(guestRoutes)(s.scopeGate(s.routes())))))

	go s.reapLoop()
	s.restoreLAN()
	return s
}

// ServeHTTP sends /api to the authenticated API and everything else to the
// static bundle. The split is made on the escaped path, like every matcher:
// "/%61pi/x" is not an API route for the mux either, and the static handler
// refuses to serve anything under a decoded "/api".
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if p := r.URL.EscapedPath(); p == "/api" || strings.HasPrefix(p, "/api/") {
		s.apiRoot.ServeHTTP(w, r)
		return
	}
	s.static.ServeHTTP(w, r)
}

// Sessions exposes the session manager (tests, embedding hosts).
func (s *Server) Sessions() *websession.Manager { return s.sessions }

// Notify tells the server the engine state changed: event stream clients are
// woken and the party coordinator re-checks the queue.
func (s *Server) Notify() {
	s.api.Notify()
	s.mu.Lock()
	c := s.coord
	s.mu.Unlock()
	if c != nil {
		c.Kick()
	}
}

// TrackStarted tells the server the engine started a track.
func (s *Server) TrackStarted(t party.Track) {
	s.mu.Lock()
	c := s.coord
	s.mu.Unlock()
	if c != nil {
		c.TrackStarted(clipTrack(t))
	}
}

// TrackFailed tells the server the engine could not start a track.
func (s *Server) TrackFailed(trackID string) {
	s.mu.Lock()
	c := s.coord
	s.mu.Unlock()
	if c != nil {
		c.TrackFailed(trackID)
	}
}

// Close stops the LAN listener, ends the party and signs everybody out. A
// closed server refuses to open the LAN listener or a party again.
func (s *Server) Close() {
	s.closeOnce.Do(func() {
		defer s.stopWebLogin(webLoginCloseWait)
		// closed is set under the same locks EnableLAN and party creation
		// check it under, so neither can slip in behind the teardown.
		s.lan.mu.Lock()
		close(s.closed)
		s.stopLANLocked()
		s.lan.mu.Unlock()
		s.createMu.Lock()
		s.endParty()
		s.createMu.Unlock()
		s.sessions.RevokeAll()
		s.tokens.flush(true)
	})
}

func (s *Server) isClosed() bool {
	select {
	case <-s.closed:
		return true
	default:
		return false
	}
}

func (s *Server) now() time.Time {
	if s.cfg.Sessions.Clock != nil {
		return s.cfg.Sessions.Clock()
	}
	return time.Now()
}

// ---- tickets for the desktop UI ----

const (
	localTicketPrefix = "l."
	localTicketTTL    = 30 * time.Second
	maxLocalTickets   = 16
)

// mintLocalTicket issues a single-use ticket to the implicit local host, who
// has no session a websession ticket could be bound to.
func (s *Server) mintLocalTicket() (string, time.Time, error) {
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", time.Time{}, err
	}
	ticket := localTicketPrefix + hex.EncodeToString(raw[:])
	now := s.now()
	until := now.Add(localTicketTTL)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ltickets == nil {
		s.ltickets = map[string]time.Time{}
	}
	var oldest string
	for k, exp := range s.ltickets {
		if !now.Before(exp) {
			delete(s.ltickets, k)
		} else if oldest == "" || exp.Before(s.ltickets[oldest]) {
			oldest = k
		}
	}
	if len(s.ltickets) >= maxLocalTickets {
		delete(s.ltickets, oldest)
	}
	s.ltickets[ticket] = until
	return ticket, until, nil
}

func (s *Server) redeemLocalTicket(ticket string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.ltickets[ticket] // map lookup of a 192-bit random value
	delete(s.ltickets, ticket)
	return ok && s.now().Before(exp)
}

// localTickets runs in front of the middleware. An event stream request that
// carries a valid local ticket over a loopback socket is turned into what the
// desktop UI would send if EventSource could set headers: the ticket is
// removed from the URL and the client header added. The middleware then
// applies all its usual rules (local Host, Origin). Any other ticket is left
// for the middleware, which knows the session tickets.
func (s *Server) localTickets(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && sseRoutes.MatchRequest(r) {
			q := r.URL.Query()
			if tk := q.Get(websession.DefaultTicketParam); strings.HasPrefix(tk, localTicketPrefix) {
				if !websession.IsLoopbackIP(websession.RemoteIP(r.RemoteAddr)) || !s.redeemLocalTicket(tk) {
					writeError(w, http.StatusUnauthorized, "invalid_ticket")
					return
				}
				q.Del(websession.DefaultTicketParam)
				r = r.Clone(r.Context())
				r.URL.RawQuery = q.Encode()
				r.RequestURI = ""
				r.Header.Set(websession.DefaultClientHeader, "1")
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) reapLoop() {
	t := time.NewTicker(reapEvery)
	defer t.Stop()
	for {
		select {
		case <-s.closed:
			return
		case <-t.C:
			s.sessions.Reap()
			s.tokens.flush(false)
		}
	}
}

// sessionEnded is websession's OnSessionEnd: a guest whose session ended for
// any reason (left, revoked, expired, evicted by a newer join, party closed)
// leaves the party, which also closes its party subscriptions. Kick and ban
// remove the guest from the party before ending the session, so this is a
// no-op for them.
func (s *Server) sessionEnded(sess websession.Session) {
	s.searchLimit.Forget(sess.ID)
	s.mu.Lock()
	delete(s.labels, sess.ID)
	if sess.Role != websession.RoleGuest {
		s.mu.Unlock()
		return
	}
	p := s.party
	delete(s.present, sess.ID)
	s.mu.Unlock()
	if p != nil && p.ID() == sess.PartyID {
		_ = p.Leave(sess.ID)
	}
}

// ---- why a stream ends ----

// Reasons sent with "event: end" on the party stream.
const (
	EndEnded    = "ended"    // the host ended the party (or the server stopped)
	EndKicked   = "kicked"   // the host removed the guest; joining again is allowed
	EndBanned   = "banned"   // the host banned the guest's address
	EndLeft     = "left"     // the guest signed out (DELETE /api/session), here or in another tab
	EndRevoked  = "revoked"  // the host revoked the session from the device list
	EndReplaced = "replaced" // a newer join from the same address took the session's place
	EndExpired  = "expired"  // the session reached its lifetime
)

type endNote struct {
	reason string
	at     time.Time
}

// noteEnd records why a session is about to end. It must be called before
// the call that ends it, so the session's streams find the reason when they
// are woken.
func (s *Server) noteEnd(sessionID, reason string) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ends == nil {
		s.ends = map[string]endNote{}
	}
	for id, n := range s.ends {
		if now.Sub(n.at) > time.Minute {
			delete(s.ends, id)
		}
	}
	if _, ok := s.ends[sessionID]; !ok {
		s.ends[sessionID] = endNote{reason: reason, at: now}
	}
}

// endReason is what a party stream of the given session reports when it is
// over. expires is the session's expiry as read when the stream opened: an
// end nobody announced is the lifetime running out, or else a newer join
// from the same address.
func (s *Server) endReason(p *party.Party, sessionID string, expires time.Time) string {
	s.mu.Lock()
	n, ok := s.ends[sessionID]
	s.mu.Unlock()
	switch {
	case ok:
		return n.reason
	case p.Ended():
		return EndEnded
	case sessionID != "" && !expires.IsZero() && !s.now().Before(expires):
		return EndExpired
	case sessionID != "":
		return EndReplaced
	}
	return EndEnded
}

func endEvent(reason string) string {
	return `event: end` + "\n" + `data: {"reason":"` + reason + `"}` + "\n\n"
}

// revokeHosts signs out every paired device, telling their streams why. The
// key that signs stream URLs is replaced as well: "sign everything out" also
// ends every URL handed to a speaker, whoever signed it.
func (s *Server) revokeHosts() int {
	s.tokens.rotateKey()
	for _, sess := range s.sessions.Sessions() {
		if sess.Role == websession.RoleHost {
			s.noteEnd(sess.ID, EndRevoked)
		}
	}
	return s.sessions.RevokeRole(websession.RoleHost)
}

// ---- device labels ----

const maxDeviceLabel = 40

// deviceLabel is the name a paired device is listed under: the one it sent,
// or one read off its User-Agent. Either way it is display text chosen by the
// client, cleaned and clipped.
func deviceLabel(name, userAgent string) string {
	if l := clip(name, maxDeviceLabel); l != "" {
		return l
	}
	ua := strings.ToLower(userAgent)
	has := func(sub string) bool { return strings.Contains(ua, sub) }
	device := ""
	switch {
	case has("iphone"):
		device = "iPhone"
	case has("ipad"):
		device = "iPad"
	case has("android"):
		device = "Android"
	case has("windows"):
		device = "Windows"
	case has("mac os") || has("macintosh"):
		device = "Mac"
	case has("cros"):
		device = "ChromeOS"
	case has("linux"):
		device = "Linux"
	}
	browser := ""
	switch {
	case has("edg/") || has("edga/") || has("edgios/"):
		browser = "Edge"
	case has("firefox/") || has("fxios/"):
		browser = "Firefox"
	case has("opr/") || has("opera"):
		browser = "Opera"
	case has("samsungbrowser/"):
		browser = "Samsung Internet"
	case has("chrome/") || has("crios/"):
		browser = "Chrome"
	case has("safari/"):
		browser = "Safari"
	}
	switch {
	case device != "" && browser != "":
		return browser + " on " + device
	case device != "":
		return device
	case browser != "":
		return browser
	}
	return "Unknown device"
}

// ---- routing ----

type apiErr struct {
	status int
	code   string
	reason string
	retry  time.Duration
}

func (e *apiErr) Error() string { return e.code }

func badRequest(code string) error { return &apiErr{status: http.StatusBadRequest, code: code} }
func conflict(code string) error   { return &apiErr{status: http.StatusConflict, code: code} }
func notFound(code string) error   { return &apiErr{status: http.StatusNotFound, code: code} }

type endpoint func(r *http.Request, id websession.Identity) (any, error)

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	host := websession.RequireRole(websession.RoleHost)
	member := websession.RequireRole(websession.RoleHost, websession.RoleGuest)
	// An integration credential gets here only for the routes its scopes list
	// (scopeGate, default deny). The guards below name it on exactly the
	// routes a scope can list; every other guard keeps refusing it.
	scoped := websession.RequireRole(websession.RoleHost, websession.RoleIntegration)
	anyone := websession.RequireRole(websession.RoleHost, websession.RoleGuest, websession.RoleIntegration)
	handle := func(pattern string, guard func(http.Handler) http.Handler, fn endpoint) {
		var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, _ := websession.FromContext(r.Context())
			v, err := fn(r, id)
			if err != nil {
				s.writeErr(w, r, err)
				return
			}
			if v == nil {
				v = map[string]bool{"ok": true}
			}
			writeJSON(w, http.StatusOK, v)
		})
		if guard != nil {
			h = guard(h)
		}
		mux.Handle(pattern, h)
	}

	// ---- public ----
	handle("POST /api/pair", nil, s.handlePair)
	handle("POST /api/party/join", nil, s.handleJoin)

	// ---- any session ----
	handle("GET /api/session", anyone, s.handleSession)
	handle("DELETE /api/session", member, s.handleSignOut)
	handle("POST /api/sse-ticket", anyone, s.handleTicket)

	// ---- integration tokens (the desktop UI only; see tokens.go) ----
	handle("GET /api/remote/tokens", host, s.handleTokenList)
	handle("POST /api/remote/tokens", host, s.handleTokenMint)
	handle("DELETE /api/remote/tokens/{id}", host, s.handleTokenRevoke)

	// ---- audio (host, scope stream, signed URL; see stream.go) ----
	mux.Handle("GET /api/stream/{id}", scoped(http.HandlerFunc(s.handleStream)))
	handle("POST /api/stream-url", scoped, s.handleStreamURL)
	handle("GET /api/now-playing", scoped, s.handleNowPlaying)

	// ---- display metadata (host, scopes control and stream; see metadata.go) ----
	handle("GET /api/track/{id}", scoped, s.handleTrack)
	handle("GET /api/album/{id}/header", scoped, s.handleHeader("album"))
	handle("GET /api/playlist/{id}/header", scoped, s.handleHeader("playlist"))
	// The engine's settings, minus what only the owner's machine is about.
	mux.Handle("GET /api/settings", scoped(http.HandlerFunc(s.handleSettings)))

	// ---- remote control (host) ----
	handle("GET /api/remote", host, func(*http.Request, websession.Identity) (any, error) { return s.remoteInfo(), nil })
	handle("POST /api/remote/lan", host, s.handleLAN)
	handle("POST /api/remote/pairing", host, func(*http.Request, websession.Identity) (any, error) {
		code, until, err := s.sessions.StartPairing()
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		s.pairCode, s.pairUntil = code, until
		s.mu.Unlock()
		return s.remoteInfo(), nil
	})
	handle("DELETE /api/remote/pairing", host, func(*http.Request, websession.Identity) (any, error) {
		s.stopPairing()
		return s.remoteInfo(), nil
	})
	handle("GET /api/remote/sessions", host, s.handleSessions)
	handle("DELETE /api/remote/sessions", host, func(*http.Request, websession.Identity) (any, error) {
		return map[string]int{"revoked": s.revokeHosts()}, nil
	})
	handle("DELETE /api/remote/sessions/{id}", host, func(r *http.Request, _ websession.Identity) (any, error) {
		if _, ok := s.sessions.Get(r.PathValue("id")); ok {
			s.noteEnd(r.PathValue("id"), EndRevoked)
		}
		if !s.sessions.Revoke(r.PathValue("id")) {
			return nil, notFound("no_such_session")
		}
		return nil, nil
	})

	// ---- party (host) ----
	handle("GET /api/party", host, func(*http.Request, websession.Identity) (any, error) { return s.partyInfo(), nil })
	handle("POST /api/party", host, s.handlePartyCreate)
	handle("DELETE /api/party", host, func(*http.Request, websession.Identity) (any, error) {
		if !s.endParty() {
			return nil, notFound("no_party")
		}
		return s.partyInfo(), nil
	})
	handle("GET /api/party/rules", host, func(*http.Request, websession.Identity) (any, error) {
		p, err := s.current()
		if err != nil {
			return nil, err
		}
		return p.Rules(), nil
	})
	handle("PATCH /api/party/rules", host, s.handleRules)
	handle("DELETE /api/party/bans/{id}", host, s.handleUnban)
	handle("POST /api/party/guests/{id}/kick", host, s.handleRemoveGuest(false))
	handle("POST /api/party/guests/{id}/ban", host, s.handleRemoveGuest(true))
	hostEntry := func(fn func(p *party.Party, r *http.Request, entryID string) error) endpoint {
		return func(r *http.Request, _ websession.Identity) (any, error) {
			p, err := s.current()
			if err != nil {
				return nil, err
			}
			if err := fn(p, r, r.PathValue("id")); err != nil {
				return nil, err
			}
			return s.view(p, party.HostID), nil
		}
	}
	handle("DELETE /api/party/entries/{id}", host, hostEntry(func(p *party.Party, _ *http.Request, id string) error {
		return p.Remove(id)
	}))
	handle("POST /api/party/entries/{id}/promote", host, hostEntry(func(p *party.Party, _ *http.Request, id string) error {
		return p.Promote(id)
	}))
	handle("POST /api/party/entries/{id}/move", host, hostEntry(func(p *party.Party, r *http.Request, id string) error {
		var req struct {
			Index *int `json:"index"`
		}
		if err := decode(r, &req); err != nil {
			return err
		}
		if req.Index == nil || *req.Index < 0 {
			return badRequest("index must be >= 0")
		}
		return p.Move(id, *req.Index)
	}))

	// ---- party (guests and host) ----
	handle("GET /api/party/snapshot", member, func(_ *http.Request, id websession.Identity) (any, error) {
		p, actor, err := s.participant(id)
		if err != nil {
			return nil, err
		}
		return s.view(p, actor), nil
	})
	handle("GET /api/party/search", member, s.handleSearch)
	handle("POST /api/party/proposals", member, s.handlePropose)
	handle("DELETE /api/party/proposals/{id}", member, func(r *http.Request, id websession.Identity) (any, error) {
		p, actor, err := s.participant(id)
		if err != nil {
			return nil, err
		}
		if err := p.Retract(actor, r.PathValue("id")); err != nil {
			return nil, err
		}
		return s.view(p, actor), nil
	})
	handle("POST /api/party/entries/{id}/vote", member, func(r *http.Request, id websession.Identity) (any, error) {
		p, actor, err := s.participant(id)
		if err != nil {
			return nil, err
		}
		var req struct {
			Value *int `json:"value"`
		}
		if err := decode(r, &req); err != nil {
			return nil, err
		}
		if req.Value == nil || *req.Value < -1 || *req.Value > 1 {
			return nil, badRequest("value must be -1, 0 or 1")
		}
		if _, err := p.Vote(actor, r.PathValue("id"), *req.Value); err != nil {
			return nil, err
		}
		return s.view(p, actor), nil
	})
	handle("POST /api/party/skip", member, func(_ *http.Request, id websession.Identity) (any, error) {
		p, actor, err := s.participant(id)
		if err != nil {
			return nil, err
		}
		// The party lets a lone guest skip; here that takes the host's
		// explicit voteSkipMinVotes of 1. And one passed skip buys the next
		// track some time.
		now := s.now()
		s.mu.Lock()
		until, solo := s.skipUntil, s.soloSkip
		s.mu.Unlock()
		if now.Before(until) {
			return nil, &apiErr{status: http.StatusTooManyRequests, code: "skip_cooldown", retry: until.Sub(now)}
		}
		if !solo && p.Snapshot(actor).Skip.Present < 2 {
			return nil, &apiErr{status: http.StatusForbidden, code: string(party.KindNotAllowed), reason: "not_enough_guests"}
		}
		return p.VoteSkip(actor)
	})
	mux.Handle("GET /api/party/events", member(http.HandlerFunc(s.handlePartyEvents)))

	// ---- sign-in window of the desktop app (local host; see weblogin.go) ----
	handle("GET /api/auth/web-login", host, func(_ *http.Request, id websession.Identity) (any, error) {
		return s.webLoginStatus(id), nil
	})
	handle("POST /api/auth/web-login", host, s.handleWebLoginStart)
	handle("DELETE /api/auth/web-login", host, s.handleWebLoginCancel)

	// ---- engine API (host) ----
	// Guests are stopped by the allowlist and anonymous callers by the
	// middleware; RequireRole is the third lock on the same door. The event
	// stream additionally ends with the session that opened it.
	mux.Handle("GET /api/events", scoped(s.eventSlots(s.watchSession(s.api))))
	mux.Handle("/api/", scoped(s.api))
	return mux
}

// Engine event streams. The engine API serves maxEventStreams at once. Remote
// callers (paired devices, tokens) share maxRemoteEventStreams of them, at most
// maxEventStreamsPerCaller per session or token, so that no credential can
// take the streams the desktop UI needs: the difference is reserved for it.
const (
	maxEventStreams          = webapi.DefaultMaxEventStreams
	maxRemoteEventStreams    = maxEventStreams - 16
	maxEventStreamsPerCaller = 4
)

// eventSlots enforces the caps above. A refused stream gets the same answer
// the engine API gives when it is full.
func (s *Server) eventSlots(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _ := websession.FromContext(r.Context())
		if id.Local {
			next.ServeHTTP(w, r)
			return
		}
		key := streamKey(id)
		s.mu.Lock()
		if s.events >= maxRemoteEventStreams || s.eventsBy[key] >= maxEventStreamsPerCaller {
			s.mu.Unlock()
			w.Header().Set("Retry-After", "5")
			writeError(w, http.StatusServiceUnavailable, "too many event streams")
			return
		}
		if s.eventsBy == nil {
			s.eventsBy = map[string]int{}
		}
		s.events++
		s.eventsBy[key]++
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			s.events--
			if s.eventsBy[key]--; s.eventsBy[key] <= 0 {
				delete(s.eventsBy, key)
			}
			s.mu.Unlock()
		}()
		next.ServeHTTP(w, r)
	})
}

// watchSession cancels the request when the caller's session ends or its token
// is revoked, so a revoked device or integration loses its open stream at
// once. The implicit local host has nothing to watch.
func (s *Server) watchSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _ := websession.FromContext(r.Context())
		if id.SessionID == "" && id.TokenID == "" {
			next.ServeHTTP(w, r)
			return
		}
		done, cancelWatch := s.watchCaller(id)
		defer cancelWatch()
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		go func() {
			select {
			case <-done:
				cancel()
			case <-ctx.Done():
			}
		}()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// ---- sessions, pairing, tickets ----

func (s *Server) handlePair(r *http.Request, id websession.Identity) (any, error) {
	var req struct {
		Code string `json:"code"`
		Name string `json:"name"`
	}
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	token, sess, err := s.sessions.Pair(strings.TrimSpace(req.Code), id.RemoteIP)
	if err != nil {
		return nil, err
	}
	label := deviceLabel(req.Name, r.UserAgent())
	s.mu.Lock()
	s.pairCode, s.pairUntil = "", time.Time{} // single use
	if s.labels == nil {
		s.labels = map[string]string{}
	}
	s.labels[sess.ID] = label
	s.mu.Unlock()
	// The session may have ended meanwhile (its label would then stay behind).
	if _, ok := s.sessions.Get(sess.ID); !ok {
		s.mu.Lock()
		delete(s.labels, sess.ID)
		s.mu.Unlock()
	}
	return map[string]any{"token": token, "role": sess.Role, "expiresAt": sess.ExpiresAt, "label": label}, nil
}

func (s *Server) stopPairing() {
	s.sessions.StopPairing()
	s.mu.Lock()
	s.pairCode, s.pairUntil = "", time.Time{}
	s.mu.Unlock()
}

func (s *Server) handleSession(_ *http.Request, id websession.Identity) (any, error) {
	out := map[string]any{"role": id.Role, "local": id.Local}
	if id.Role == websession.RoleGuest {
		out["nick"], out["partyId"] = id.Nick, id.PartyID
	}
	if id.Role == websession.RoleIntegration {
		info, ok := s.tokens.get(id.TokenID)
		if !ok {
			return nil, &apiErr{status: http.StatusUnauthorized, code: "invalid_token"}
		}
		out["tokenId"], out["label"], out["scopes"] = info.ID, info.Label, info.Scopes
		// A stable id of this installation, for an integration to key on.
		out["instanceId"] = s.tokens.instanceID()
	}
	return out, nil
}

// handleSignOut ends the caller's own session (a guest leaves the party).
func (s *Server) handleSignOut(_ *http.Request, id websession.Identity) (any, error) {
	if id.SessionID == "" {
		return nil, badRequest("no_session")
	}
	s.noteEnd(id.SessionID, EndLeft)
	s.sessions.Revoke(id.SessionID)
	return nil, nil
}

// handleTicket mints the single-use ticket every event stream is opened with:
// one bound to the caller's session, or a local one for the desktop UI.
func (s *Server) handleTicket(_ *http.Request, id websession.Identity) (any, error) {
	var (
		ticket string
		until  time.Time
		err    error
	)
	if id.TokenID != "" {
		ticket, until, err = s.tokens.mintTicket(id.TokenID)
	} else if id.SessionID == "" {
		ticket, until, err = s.mintLocalTicket()
	} else {
		ticket, until, err = s.sessions.MintTicket(id.SessionID)
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"ticket": ticket, "expiresAt": until}, nil
}

func (s *Server) handleSessions(_ *http.Request, id websession.Identity) (any, error) {
	list := s.sessions.Sessions()
	out := make([]SessionRow, 0, len(list))
	s.mu.Lock()
	for _, sess := range list {
		out = append(out, SessionRow{Session: sess, Label: s.labels[sess.ID], Current: sess.ID == id.SessionID})
	}
	s.mu.Unlock()
	return map[string]any{"sessions": out}, nil
}

// SessionRow is one row of GET /api/remote/sessions. LastSeen (from Session)
// is the time of the session's latest authenticated request.
type SessionRow struct {
	websession.Session
	// Label names a paired device ("Chrome on Android"); empty for guests,
	// who have a nickname.
	Label   string `json:"label"`
	Current bool   `json:"current"`
}

func (s *Server) handleLAN(r *http.Request, id websession.Identity) (any, error) {
	var req struct {
		Enabled *bool  `json:"enabled"`
		Addr    string `json:"addr"`
		// Keep makes LAN access come back on after a restart. Only the
		// desktop UI may set it; turning LAN access off always clears it.
		Keep *bool `json:"keep"`
	}
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if req.Enabled == nil {
		return nil, badRequest("enabled is required")
	}
	if req.Keep != nil {
		if err := localOnly(id); err != nil {
			return nil, err
		}
		if *req.Keep && !*req.Enabled {
			return nil, badRequest("keep needs enabled")
		}
	}
	if !*req.Enabled {
		s.DisableLAN()
		return s.remoteInfo(), nil
	}
	if len(req.Addr) > 64 {
		return nil, badRequest("invalid addr")
	}
	addr := strings.TrimSpace(req.Addr)
	if err := s.EnableLAN(addr); err != nil {
		return nil, err
	}
	// What is remembered is the address LAN access is on now, whether the
	// request named one or not: it is what a restart has to find again. The
	// desktop UI moving the listener while keep is on moves the remembered
	// address with it.
	if id.Local {
		keep, _ := s.tokens.keepLAN()
		if req.Keep != nil {
			keep = *req.Keep
		}
		bound := s.lanInfo().Host
		if keep && bound == "" {
			return nil, conflict("lan_listen_failed")
		}
		if keep || req.Keep != nil {
			if err := s.tokens.setKeepLAN(keep, bound); err != nil {
				return nil, err
			}
		}
	}
	return s.remoteInfo(), nil
}

// RemoteInfo is the body of GET /api/remote.
type RemoteInfo struct {
	LAN     LANInfo     `json:"lan"`
	Pairing PairingInfo `json:"pairing"`
	// Devices is the number of paired host sessions.
	Devices int `json:"devices"`
	// Tokens is the number of integration tokens.
	Tokens int `json:"tokens"`
}

// PairingInfo describes the pairing code on display.
type PairingInfo struct {
	Active    bool       `json:"active"`
	Code      string     `json:"code"`
	ExpiresAt *time.Time `json:"expiresAt"`
	// URL opens the web UI on the pairing screen with the code in the
	// fragment; QR is that URL as a PNG data URL. Both need LAN access.
	URL string `json:"url"`
	QR  string `json:"qr"`
}

func (s *Server) remoteInfo() RemoteInfo {
	info := RemoteInfo{LAN: s.lanInfo(), Tokens: len(s.tokens.list())}
	for _, sess := range s.sessions.Sessions() {
		if sess.Role == websession.RoleHost {
			info.Devices++
		}
	}
	active := s.sessions.PairingActive()
	s.mu.Lock()
	if !active {
		s.pairCode, s.pairUntil = "", time.Time{}
	}
	code, until := s.pairCode, s.pairUntil
	s.mu.Unlock()
	if active && code != "" {
		info.Pairing = PairingInfo{Active: true, Code: code, ExpiresAt: &until}
		if info.LAN.Enabled {
			info.Pairing.URL = info.LAN.URL + RemotePath + "#code=" + code
			info.Pairing.QR = s.qrDataURL(info.Pairing.URL)
		}
	}
	return info
}

// ---- party ----

// PartyActive reports whether a party is running. The engine adapter uses it
// to leave queue refills to the party.
func (s *Server) PartyActive() bool {
	_, err := s.current()
	return err == nil
}

// current returns the active party.
func (s *Server) current() (*party.Party, error) {
	s.mu.Lock()
	p := s.party
	s.mu.Unlock()
	if p == nil || p.Ended() {
		return nil, notFound("no_party")
	}
	return p, nil
}

// participant returns the active party and the id the caller acts as in it:
// party.HostID for a host, the session id for a guest of that party.
func (s *Server) participant(id websession.Identity) (*party.Party, string, error) {
	p, err := s.current()
	if err != nil {
		return nil, "", err
	}
	if id.Role == websession.RoleHost {
		return p, party.HostID, nil
	}
	if id.SessionID == "" || id.PartyID != p.ID() {
		return nil, "", notFound("no_party")
	}
	return p, id.SessionID, nil
}

// PartyInfo is the body of GET /api/party (host).
type PartyInfo struct {
	Active bool       `json:"active"`
	Party  *PartyView `json:"party"`
	Join   *JoinInfo  `json:"join"`
	LAN    LANInfo    `json:"lan"`
	// Banned lists the bans of this party.
	Banned []BanInfo `json:"banned"`
}

// BanInfo is one ban. Only hosts ever see it.
type BanInfo struct {
	// ID names the ban in DELETE /api/party/bans/{id}. It is derived from the
	// party and the address but does not reveal the address, so the address
	// never has to travel in a URL.
	ID string `json:"id"`
	// Address is the banned IPv4 address or IPv6 prefix.
	Address string `json:"address"`
	// Nick is the nickname of the guest the ban was issued against.
	Nick string `json:"nick"`
}

// banID is the public id of a ban: a keyed-by-party hash of the address.
func banID(partyID, address string) string {
	sum := sha256.Sum256([]byte("ban\x00" + partyID + "\x00" + address))
	return "b" + hex.EncodeToString(sum[:8])
}

func (s *Server) bans(p *party.Party) []BanInfo {
	out := []BanInfo{}
	addrs := s.sessions.Bans(p.ID())
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range addrs {
		id := banID(p.ID(), a)
		out = append(out, BanInfo{ID: id, Address: a, Nick: s.banNicks[id]})
	}
	return out
}

// handleUnban lifts a ban named by its public id. The address may join again;
// nobody is let back in by this alone.
func (s *Server) handleUnban(r *http.Request, _ websession.Identity) (any, error) {
	p, err := s.current()
	if err != nil {
		return nil, err
	}
	want := r.PathValue("id")
	for _, a := range s.sessions.Bans(p.ID()) {
		if banID(p.ID(), a) == want {
			s.sessions.Unban(p.ID(), a)
			s.mu.Lock()
			delete(s.banNicks, want)
			s.mu.Unlock()
			return s.partyInfo(), nil
		}
	}
	return nil, notFound("no_such_ban")
}

// JoinInfo is how guests get in.
type JoinInfo struct {
	Code string `json:"code"`
	URL  string `json:"url"`
	QR   string `json:"qr"`
}

// PartyView is a party.Snapshot plus what only the server knows.
type PartyView struct {
	party.Snapshot
	// Failed lists the latest entries that were dropped because their track
	// could not be played, newest last.
	Failed []FailedEntry `json:"failed"`
}

// FailedEntry is an entry dropped by the coordinator.
type FailedEntry struct {
	EntryID      string      `json:"entryId"`
	Track        party.Track `json:"track"`
	ProposerID   string      `json:"proposerId"`
	ProposerNick string      `json:"proposerNick"`
	At           time.Time   `json:"at"`
}

const maxFailedEntries = 20

func (s *Server) view(p *party.Party, forID string) PartyView { return s.wrap(p, p.Snapshot(forID)) }

func (s *Server) wrap(p *party.Party, snap party.Snapshot) PartyView {
	v := PartyView{Snapshot: snap, Failed: []FailedEntry{}}
	s.mu.Lock()
	if s.party == p {
		v.Failed = append(v.Failed, s.failed...)
	}
	s.mu.Unlock()
	return v
}

// entryFailed is the coordinator's OnFail: it runs before the entry is
// removed, so the snapshot that removal publishes already lists it.
func (s *Server) entryFailed(p *party.Party, e party.Entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.party != p {
		return
	}
	s.failed = append(s.failed, FailedEntry{
		EntryID: e.ID, Track: e.Track, ProposerID: e.ProposerID, ProposerNick: e.ProposerNick, At: s.now(),
	})
	if len(s.failed) > maxFailedEntries {
		s.failed = s.failed[len(s.failed)-maxFailedEntries:]
	}
}

func (s *Server) partyInfo() PartyInfo {
	info := PartyInfo{LAN: s.lanInfo(), Banned: []BanInfo{}}
	p, err := s.current()
	if err != nil {
		return info
	}
	snap := s.view(p, party.HostID)
	info.Active, info.Party = true, &snap
	info.Banned = s.bans(p)
	if code, ok := s.sessions.JoinCode(p.ID()); ok {
		info.Join = &JoinInfo{Code: code}
		if info.LAN.Enabled {
			info.Join.URL = info.LAN.URL + JoinPath + "#code=" + code
			info.Join.QR = s.qrDataURL(info.Join.URL)
		}
	}
	return info
}

func (s *Server) handlePartyCreate(r *http.Request, _ websession.Identity) (any, error) {
	var req struct {
		Name  string          `json:"name"`
		Rules json.RawMessage `json:"rules"`
	}
	if err := decodeOptional(r, &req); err != nil {
		return nil, err
	}
	rules := party.DefaultRules()
	solo, _, err := patchRules(&rules, req.Rules)
	if err != nil {
		return nil, err
	}
	name := clip(req.Name, maxPartyName)
	if name == "" {
		name = "Party"
	}
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	id := hex.EncodeToString(raw[:])

	// createMu, not mu, covers the whole creation: the session manager may
	// call sessionEnded (which takes mu) from any of its methods.
	s.createMu.Lock()
	defer s.createMu.Unlock()
	if s.isClosed() {
		return nil, &apiErr{status: http.StatusServiceUnavailable, code: "shutting_down"}
	}
	if _, err := s.current(); err == nil {
		return nil, conflict("party_exists")
	}
	var coord *Coordinator
	p := party.New(id, name, rules, party.Options{
		Clock: s.cfg.Sessions.Clock,
		OnSkip: func() {
			// The tally can also tip when a guest leaves and a lone voter
			// remains. That is a lone skip too: ignore it unless the host
			// allowed those.
			s.mu.Lock()
			solo := s.soloSkip
			s.mu.Unlock()
			if !solo && coord.p.Snapshot(party.HostID).Skip.Present < 2 {
				return
			}
			if s.cfg.SkipCooldown > 0 {
				s.mu.Lock()
				s.skipUntil = s.now().Add(s.cfg.SkipCooldown)
				s.mu.Unlock()
			}
			coord.Skip()
		},
	})
	coord = NewCoordinator(p, s.eng, s.cfg.Sessions.Clock, s.logf)
	coord.OnFail = func(e party.Entry) { s.entryFailed(p, e) }
	if _, err := s.sessions.OpenParty(id); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.party, s.coord = p, coord
	s.present = map[string]int{}
	s.failed, s.soloSkip, s.skipUntil = nil, solo, time.Time{}
	s.banNicks = map[string]string{}
	s.mu.Unlock()
	go coord.Run()
	return s.partyInfo(), nil
}

// endParty ends the active party and reports whether there was one. The
// coordinator stops and leaves the engine queue as it is.
func (s *Server) endParty() bool {
	s.mu.Lock()
	p, coord := s.party, s.coord
	s.party, s.coord = nil, nil
	s.mu.Unlock()
	if p == nil {
		return false
	}
	coord.Stop()
	// End publishes the final snapshot and closes every subscription: each
	// open stream writes it and then {"reason":"ended"}. Give them a moment
	// to do so before the guest sessions go, so no stream is cut short by
	// its session ending first with nothing said.
	p.End()
	deadline := time.Now().Add(endGrace)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		n := s.streams
		s.mu.Unlock()
		if n == 0 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	s.sessions.CloseParty(p.ID()) // a stream still open ends now, with the same reason
	return true
}

func (s *Server) handleRules(r *http.Request, _ websession.Identity) (any, error) {
	p, err := s.current()
	if err != nil {
		return nil, err
	}
	var raw json.RawMessage
	if err := decode(r, &raw); err != nil {
		return nil, err
	}
	rules := p.Rules()
	solo, touched, err := patchRules(&rules, raw)
	if err != nil {
		return nil, err
	}
	if err := p.SetRules(rules); err != nil {
		return nil, err
	}
	if touched {
		s.mu.Lock()
		if s.party == p {
			s.soloSkip = solo
		}
		s.mu.Unlock()
	}
	return p.Rules(), nil
}

// patchRules applies a partial rules object onto rules: absent keys keep
// their value. touched reports that the object names voteSkipMinVotes and solo
// that it sets it to 1, the host's explicit choice to let a lone guest skip.
func patchRules(rules *party.Rules, raw json.RawMessage) (solo, touched bool, err error) {
	if t := strings.TrimSpace(string(raw)); t == "" || t == "null" {
		return false, false, nil
	}
	next := *rules
	var keys map[string]json.RawMessage
	if json.Unmarshal(raw, &keys) != nil || json.Unmarshal(raw, &next) != nil {
		return false, false, badRequest("rules must be an object of rule values")
	}
	_, touched = keys["voteSkipMinVotes"]
	solo = touched && next.VoteSkipMinVotes == 1
	if math.IsNaN(next.VoteSkipThreshold) || next.MaxPendingPerGuest < 0 || next.MaxPendingPerGuest > 1000 ||
		next.NoRepeatWithin < 0 || next.NoRepeatWithin > 10000 || next.VoteSkipMinVotes < 0 || next.VoteSkipMinVotes > 1000 {
		return false, false, badRequest("rule value out of range")
	}
	*rules = next
	return solo, touched, nil
}

// handleRemoveGuest kicks or bans a guest named by its public id. The guest
// leaves the party first (with their proposals), then the session ends, which
// closes their event streams.
func (s *Server) handleRemoveGuest(ban bool) endpoint {
	return func(r *http.Request, _ websession.Identity) (any, error) {
		p, err := s.current()
		if err != nil {
			return nil, err
		}
		sid, ok := p.GuestID(r.PathValue("id"))
		if !ok || sid == party.HostID {
			return nil, notFound("no_such_guest")
		}
		if !ban {
			s.noteEnd(sid, EndKicked)
			_ = p.Kick(sid)
			if _, err := s.sessions.Kick(sid); err != nil && !errors.Is(err, websession.ErrNotFound) {
				return nil, err
			}
			return s.view(p, party.HostID), nil
		}
		// A ban also ends the other sessions of the banned address; take
		// their proposals out too before the sessions go.
		target, known := s.sessions.Get(sid)
		loopback := known && websession.IsLoopbackIP(target.RemoteIP)
		if known && !loopback {
			group := websession.IPGroup(target.RemoteIP, s.cfg.Sessions.IPv6GroupBits)
			for _, other := range s.sessions.Sessions() {
				if other.Role == websession.RoleGuest && other.PartyID == p.ID() &&
					websession.IPGroup(other.RemoteIP, s.cfg.Sessions.IPv6GroupBits) == group {
					s.noteEnd(other.ID, EndBanned)
					_ = p.Kick(other.ID)
				}
			}
		}
		// A loopback address is never banned (websession only kicks it).
		if loopback {
			s.noteEnd(sid, EndKicked)
		} else {
			s.noteEnd(sid, EndBanned)
		}
		_ = p.Kick(sid)
		before := s.sessions.Bans(p.ID())
		ended, err := s.sessions.Ban(sid)
		if err != nil && !errors.Is(err, websession.ErrNotFound) {
			return nil, err
		}
		for _, e := range ended {
			_ = p.Kick(e.ID)
		}
		// Remember whom the new ban was for.
		if known {
			old := map[string]bool{}
			for _, a := range before {
				old[a] = true
			}
			s.mu.Lock()
			for _, a := range s.sessions.Bans(p.ID()) {
				if !old[a] && s.party == p {
					s.banNicks[banID(p.ID(), a)] = target.Nick
				}
			}
			s.mu.Unlock()
		}
		return s.view(p, party.HostID), nil
	}
}

func (s *Server) handleJoin(r *http.Request, id websession.Identity) (any, error) {
	var req struct {
		Code string `json:"code"`
		Nick string `json:"nick"`
	}
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	token, sess, err := s.sessions.Join(strings.TrimSpace(req.Code), req.Nick, id.RemoteIP)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	p := s.party
	s.mu.Unlock()
	if p == nil || p.ID() != sess.PartyID {
		s.sessions.Revoke(sess.ID)
		return nil, &apiErr{status: http.StatusUnauthorized, code: "invalid_code"}
	}
	// The remote address is the device key: a guest who comes back keeps
	// their turn and their proposal allowance.
	if err := p.JoinDevice(sess.ID, sess.Nick, sess.RemoteIP); err != nil {
		s.sessions.Revoke(sess.ID)
		return nil, err
	}
	return map[string]any{
		"token": token, "role": sess.Role, "nick": sess.Nick,
		"partyId": p.ID(), "expiresAt": sess.ExpiresAt,
		"party": s.view(p, sess.ID),
	}, nil
}

func (s *Server) handlePropose(r *http.Request, id websession.Identity) (any, error) {
	p, actor, err := s.participant(id)
	if err != nil {
		return nil, err
	}
	var req struct {
		TrackID string `json:"trackId"`
	}
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if !validTrackID(req.TrackID) {
		return nil, badRequest("invalid trackId")
	}
	// Metadata is never taken from the guest: it comes from a search the
	// server ran, or from the engine.
	t, ok := s.cachedTrack(req.TrackID)
	if !ok {
		if err := s.allowLookup(id); err != nil {
			return nil, err
		}
		t, err = s.eng.TrackInfo(req.TrackID)
		if err != nil || t.ID != req.TrackID {
			if err != nil {
				s.logf("party: track lookup: %s", webapi.Redact(err.Error()))
			}
			return nil, notFound("no_such_track")
		}
		t = clipTrack(t)
		s.cacheTracks(t)
	}
	e, err := p.Propose(actor, t)
	if err != nil {
		return nil, err
	}
	return map[string]any{"entryId": e.ID, "party": s.view(p, actor)}, nil
}

// allowLookup spends one token of the caller's search budget (guests only).
func (s *Server) allowLookup(id websession.Identity) error {
	if id.Role != websession.RoleGuest {
		return nil
	}
	if !s.searchLimit.Allow(id.SessionID) {
		return &apiErr{status: http.StatusTooManyRequests, code: "rate_limited", retry: s.searchLimit.RetryAfter(id.SessionID)}
	}
	return nil
}

// handleSearch is the guests' search: tracks only, display fields only.
func (s *Server) handleSearch(r *http.Request, id websession.Identity) (any, error) {
	if _, _, err := s.participant(id); err != nil {
		return nil, err
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" || len(q) > 200 {
		return nil, badRequest("query parameter q is required (200 bytes at most)")
	}
	if err := s.allowLookup(id); err != nil {
		return nil, err
	}
	res, err := s.eng.Search(q)
	if err != nil {
		// Never a 401 here: to a guest that would read as "your session is
		// gone". The host being signed out is the host's problem.
		if !errors.Is(err, webapi.ErrNotLoggedIn) {
			s.logf("party: search: %s", webapi.Redact(err.Error()))
		}
		return nil, &apiErr{status: http.StatusServiceUnavailable, code: "search_unavailable"}
	}
	tracks := searchTracks(res)
	s.cacheTracks(tracks...)
	return map[string]any{"tracks": tracks}, nil
}

// handlePartyEvents streams the caller's view of the party:
//
//	event: party   a party.Snapshot, on connect and after every change
//	event: end     {"reason": ...}, one of the End* constants: the party ended
//	               or the caller is out of it; do not reconnect
func (s *Server) handlePartyEvents(w http.ResponseWriter, r *http.Request) {
	id, _ := websession.FromContext(r.Context())
	p, actor, err := s.participant(id)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if !webapi.CanFlush(w) {
		writeError(w, http.StatusNotImplemented, "event streaming is not supported by this host; poll GET /api/party/snapshot instead")
		return
	}
	// nil (never ready) when the caller has no session: the implicit local host.
	var done <-chan struct{}
	var expires time.Time
	if id.SessionID != "" {
		if sess, ok := s.sessions.Get(id.SessionID); ok {
			expires = sess.ExpiresAt
		}
		d, cancel := s.sessions.Watch(id.SessionID)
		defer cancel()
		done = d
	}
	s.mu.Lock()
	s.streams++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.streams--
		s.mu.Unlock()
	}()
	snaps, cancel := p.Subscribe(actor)
	defer cancel()
	if id.Role == websession.RoleGuest {
		s.setPresent(p, id.SessionID, +1)
		defer s.setPresent(p, id.SessionID, -1)
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	rc := http.NewResponseController(w)
	write := func(chunk string) error {
		_ = rc.SetWriteDeadline(time.Now().Add(sseWriteLimit))
		_, err := io.WriteString(w, chunk)
		if err == nil {
			err = rc.Flush()
		}
		_ = rc.SetWriteDeadline(time.Time{})
		return err
	}
	keepalive := time.NewTicker(sseKeepalive)
	defer keepalive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-done:
			_ = write(endEvent(s.endReason(p, id.SessionID, expires)))
			return
		case snap, ok := <-snaps:
			if !ok {
				// "end" only when it is over for this caller: the party ended
				// or the guest is no longer in it. A subscription closed for
				// any other reason (the per-viewer cap) just ends the
				// response, and the client opens a new stream.
				_, in := p.PublicID(actor)
				if p.Ended() || !in {
					_ = write(endEvent(s.endReason(p, id.SessionID, expires)))
				}
				return
			}
			b, err := json.Marshal(s.wrap(p, snap))
			if err != nil {
				return
			}
			if err := write("event: party\ndata: " + string(b) + "\n\n"); err != nil {
				return
			}
		case <-keepalive.C:
			s.sessions.Reap()
			if err := write(": keepalive\n\n"); err != nil {
				return
			}
		}
	}
}

// setPresent counts a guest's open party streams: a guest with none is away
// and does not count for the skip vote.
func (s *Server) setPresent(p *party.Party, sessionID string, delta int) {
	// The count and the party's flag change under one lock: two streams of
	// one guest opening and closing at once cannot leave them disagreeing.
	// The party never calls back into the server under its own lock.
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.party != p {
		return
	}
	n := s.present[sessionID] + delta
	if n <= 0 {
		delete(s.present, sessionID)
	} else {
		s.present[sessionID] = n
	}
	if delta > 0 && n == 1 {
		_ = p.SetPresent(sessionID, true)
	} else if delta < 0 && n <= 0 {
		_ = p.SetPresent(sessionID, false)
	}
}

// ---- request and response helpers ----

func decode(r *http.Request, v any) error {
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxBody))
	if err != nil {
		return &apiErr{status: http.StatusRequestEntityTooLarge, code: "body_too_large"}
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return badRequest("a JSON body is required")
	}
	if json.Unmarshal(body, v) != nil {
		return badRequest("malformed JSON body") // never echo the body: it may hold a code
	}
	return nil
}

// decodeOptional is decode for routes whose body may be empty.
func decodeOptional(r *http.Request, v any) error {
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxBody))
	if err != nil {
		return &apiErr{status: http.StatusRequestEntityTooLarge, code: "body_too_large"}
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return nil
	}
	if json.Unmarshal(body, v) != nil {
		return badRequest("malformed JSON body")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		status, b = http.StatusInternalServerError, []byte(`{"error":"could not encode response"}`)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

// writeErr maps an error to a status and an {"error": code} body. Party
// errors carry their kind and reason; websession errors never carry a secret.
func (s *Server) writeErr(w http.ResponseWriter, r *http.Request, err error) {
	var ae *apiErr
	var pe *party.Error
	var rl *websession.RateLimitError
	retryAfter := func(d time.Duration) {
		secs := int(math.Ceil(d.Seconds()))
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
	}
	switch {
	case errors.As(err, &ae):
		if ae.retry > 0 {
			retryAfter(ae.retry)
		}
		body := map[string]string{"error": ae.code}
		if ae.reason != "" {
			body["reason"] = ae.reason
		}
		writeJSON(w, ae.status, body)
	case errors.As(err, &pe):
		status := http.StatusBadRequest
		switch pe.Kind {
		case party.KindLimitReached, party.KindDuplicate:
			status = http.StatusConflict
		case party.KindNotFound:
			status = http.StatusNotFound
		case party.KindNotAllowed:
			status = http.StatusForbidden
		case party.KindEnded:
			status = http.StatusGone
		}
		body := map[string]string{"error": string(pe.Kind)}
		if pe.Reason != "" {
			body["reason"] = pe.Reason
		}
		writeJSON(w, status, body)
	case errors.As(err, &rl):
		retryAfter(rl.RetryAfter)
		writeError(w, http.StatusTooManyRequests, "rate_limited")
	case errors.Is(err, websession.ErrInvalidCode):
		writeError(w, http.StatusUnauthorized, "invalid_code")
	case errors.Is(err, websession.ErrBanned):
		writeError(w, http.StatusForbidden, "banned")
	case errors.Is(err, websession.ErrInvalidNick):
		writeError(w, http.StatusBadRequest, "invalid_nick")
	case errors.Is(err, websession.ErrTooManySessions):
		writeError(w, http.StatusConflict, "too_many_sessions")
	case errors.Is(err, websession.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found")
	default:
		s.logf("web: %s %s: %s", r.Method, r.URL.Path, webapi.Redact(err.Error()))
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

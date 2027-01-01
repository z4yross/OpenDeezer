// Package webhost is the HTTP front of the web UI build. It puts one
// authentication layer (websession.Middleware) in front of everything under
// /api and adds, next to the engine API of internal/webapi:
//
//   - joining from a phone: an optional LAN listener, one link (and QR code)
//     that carries a long random key, session listing and revocation, tickets
//     for EventSource;
//   - integration tokens, the audio stream and signed stream URLs;
//   - the static web bundle with single-page fallback.
//
// Who may call what:
//
//	loopback socket + local Host + X-OpenDeezer-Client   host: everything
//	session token of a device that joined with the link  device: the music, by
//	                                                      allowlist (deviceRoutes)
//	integration token ("odt_...")                         its scopes only (tokens.go)
//	signed stream URL                                     that track's audio (stream.go)
//	no session                                            POST /api/sync/join,
//	                                                      static files
//
// Everything the owner set up survives a restart (Config.StateDir): the join
// link and the joined devices (joinstate.go), integration tokens and the "keep
// LAN access on" setting (tokens.go).
package webhost

import (
	"context"
	"crypto/rand"
	"encoding/base64"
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
	"sync/atomic"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/websession"
)

const (
	// maxBody bounds the request bodies of the routes of this package (the
	// largest is a rules patch). The engine API keeps its own, larger bound;
	// only hosts reach it.
	maxBody = 16 << 10

	// JoinPath is the client-side route the link and its QR code open. The key
	// travels in the fragment ("#k=..."), which browsers never send to a
	// server, log in a proxy or leak in a Referer.
	JoinPath = "/join"

	reapEvery     = 30 * time.Second
	sseKeepalive  = 20 * time.Second
	sseWriteLimit = 10 * time.Second

	// joinKeyBytes is the size of the key in the link: 256 random bits.
	joinKeyBytes = 32
)

// Engine is everything the server needs from the playback engine.
type Engine interface {
	webapi.Engine
	Streamer
	// TrackInfo returns the display metadata of a track.
	TrackInfo(id string) (Track, error)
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
	// DeviceBurst and AnonBurst are the bucket sizes of the two request
	// limiters (per device session, refilled at 20/s; per anonymous address,
	// refilled at 1/s). Defaults 60 and 10.
	DeviceBurst, AnonBurst int
	// WebLogin is the window that shows Deezer's sign-in page (see
	// weblogin.go). Nil, the default, means there is none: the web login
	// routes answer 404. WebLoginTimeout is how long a window may stay open;
	// default 10 minutes.
	WebLogin        WebLogin
	WebLoginTimeout time.Duration
	// StateDir is where the integration tokens (hashed) and the "keep LAN
	// access on" setting are kept, in web-remote.json, and the join link with
	// the joined devices (their session tokens hashed), in web-join.json.
	// Empty keeps them in memory only: nothing survives a restart.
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

	tokens     *tokenStore
	tokenLimit *websession.Limiter // requests per integration token
	// resolveLimit is the budget of uncached Deezer lookups (stream resolves,
	// metadata) per remote credential.
	resolveLimit *websession.Limiter

	mu       sync.Mutex // guards the fields below; never held across a call into sessions
	syncKey  string     // the key in the link; "" while joining is off. Never logged.
	joinAddr string     // address LAN access was last on while joining is on (joinstate.go)
	tracks   trackCache
	ltickets map[string]time.Time
	labels   map[string]string // device label per session
	audio    int               // open audio streams
	audioBy  map[string]int    // open audio streams per credential
	events   int               // open engine event streams of remote callers
	eventsBy map[string]int    // the same per credential
	meta     map[string]metaEntry

	// inviteSync and inviteLAN: an invite turned joining, LAN access on (invite.go).
	inviteSync, inviteLAN bool
	// inviteMu orders invites against the owner's switches (invite.go). Taken
	// before mu, the join store's lock and the LAN lock.
	inviteMu sync.Mutex

	join joinStore // web-join.json
	// joinBulk is above zero while many sessions are ended in one go: the join
	// state is then written once at the end instead of once per session.
	joinBulk atomic.Int32

	closeOnce sync.Once
	closed    chan struct{}
}

// Route tables. Every pattern is matched against the escaped path, exactly:
// there is no trailing-slash leniency here or in the mux.
var (
	// publicRoutes need no session. The one there is is rate limited twice: by
	// the anonymous limiter and by the wrong-key lockout of websession.
	publicRoutes = websession.NewMatcher(
		"POST /api/sync/join",
	)
	// sseRoutes accept a single-use ticket in the query string, because
	// EventSource cannot send headers.
	sseRoutes = websession.NewMatcher(
		"GET /api/events",
	)
	// localOnlyRoutes are served to the computer's own UI only (local_only).
	// GET /api/mixes and PUT /api/mixes/{id}/mode are not here: a joined
	// device has its own, narrower answer to them (mixes.go).
	localOnlyRoutes = []string{
		"POST /api/mixes",
		"PUT /api/mixes/{id}",
		"DELETE /api/mixes/{id}",
		"PATCH /api/mixes/profiles/{id}",
		"GET /api/private",
		"PUT /api/private",
		"GET /api/spotify/import",
		"POST /api/spotify/import",
		"DELETE /api/spotify/import",
		// Podcast episodes as YouTube videos: the search spends the owner's
		// YouTube API key, which PUT /api/podcasts/video writes.
		"GET /api/podcasts/video",
		"PUT /api/podcasts/video",
		"POST /api/podcasts/video/youtube-sign-in",
		"GET /api/podcasts/episodes/{id}/video",
		"PUT /api/podcasts/episodes/{id}/video",
		"DELETE /api/podcasts/episodes/{id}/video",
		"PUT /api/podcasts/episodes/{id}/video-position",
		"DELETE /api/podcasts/episodes/{id}/video-position",
	}
	// implicitHostRoutes: a loopback caller is the implicit host there without
	// the client header (websession.Options.ImplicitHostExempt). Only the
	// redirect of the Spotify sign-in, which a browser navigation brings.
	implicitHostRoutes = websession.NewMatcher(
		"GET /api/spotify/callback",
	)
	// deviceRoutes is everything a device that joined with the link may call:
	// the music, never the account. Anything else is 403, including every
	// route added later until it is listed here.
	deviceRoutes = websession.NewMatcher(
		// who am I, leave, event stream
		"GET /api/session",
		"DELETE /api/session",
		"POST /api/sse-ticket",
		"GET /api/events",
		// read state
		"GET /api/state",
		"GET /api/player",
		"GET /api/queue",
		"GET /api/now-playing",
		"GET /api/auth/status",
		"GET /api/settings", // without downloadDir and audioDevice (handleSettings)
		"GET /api/version",
		// transport, volume, seek, sleep timer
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
		// queue
		"PUT /api/queue",
		"DELETE /api/queue",
		"POST /api/queue/add",
		"POST /api/queue/remove",
		"POST /api/queue/move",
		"POST /api/queue/jump",
		"POST /api/queue/more",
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
		// saved mixes: the list to start one from (names and lane labels
		// only) and the mode of the one that plays; making, editing and
		// deleting them stay with the host (mixes.go)
		"GET /api/mixes",
		"PUT /api/mixes/{id}/mode",
		"GET /api/podcast/{id}",
		"GET /api/podcast/{id}/episodes",
		"GET /api/podcasts/popular",
		"GET /api/podcasts/latest",
		"GET /api/podcasts/progress",
		"GET /api/podcasts/marks", // marking played or unplayed stays with the host
		"GET /api/podcasts/next-up",
		"GET /api/lyrics/{id}",
		"GET /api/track/{id}",
		"GET /api/album/{id}/header",
		"GET /api/playlist/{id}/header",
		"GET /api/tracks/{id}/album-facts",
		// library: read, and the additions that are easy to undo
		"GET /api/library/tracks",
		"GET /api/library/track-ids",
		"GET /api/library/playlists",
		"GET /api/library/podcasts",
		"PUT /api/library/tracks/{id}",    // like
		"DELETE /api/library/tracks/{id}", // unlike
		"PUT /api/library/podcasts/{id}",
		"DELETE /api/library/podcasts/{id}",
		"PUT /api/playlists/{id}/tracks/{trackId}", // add to a playlist; no removal, no playlist create/rename/delete
		// play on this phone
		"GET /api/stream/{id}",
		"POST /api/stream-url",
	)
)

// New builds the server. Call Close when done.
func New(cfg Config) *Server {
	s := &Server{
		cfg: cfg, eng: cfg.Engine, logf: cfg.Logf,
		closed: make(chan struct{}),
	}
	if s.logf == nil {
		s.logf = log.Printf
	}
	if s.cfg.Listen == nil {
		s.cfg.Listen = net.Listen
	}
	if s.cfg.DeviceBurst <= 0 {
		s.cfg.DeviceBurst = 60
	}
	if s.cfg.AnonBurst <= 0 {
		s.cfg.AnonBurst = 10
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
	s.api = webapi.New(cfg.Engine, webapi.Options{
		NoGuard: true, Logf: s.logf, MaxEventStreams: maxEventStreams,
		// The devices of the group are the owner's: the host's, like
		// /api/connect, which devices and integration tokens cannot read.
		ConnectEvents: func(r *http.Request) bool {
			id, _ := websession.FromContext(r.Context())
			return id.Role == websession.RoleHost
		},
		BodyFor: s.guestBody,
	})
	s.static = StaticHandler(cfg.Static)
	mw := s.sessions.Middleware(websession.Options{
		Public:       publicRoutes,
		SSE:          sseRoutes,
		LocalHosts:   cfg.LocalHosts,
		LocalOrigins: cfg.LocalOrigins,
		// Integration tokens, their tickets and signed stream URLs.
		Authenticate: s.authenticate,
		// A media element on another site may play a signed stream URL.
		CrossSiteGET: streamRoutes,
		// The event stream is not exempt: an EventSource cannot send the
		// client header, so every stream is opened with a ticket, the desktop
		// UI's too (see localTickets). Static files never enter this
		// middleware (see ServeHTTP). The one exempt route is Spotify's
		// redirect (implicitHostRoutes).
		ImplicitHostExempt: implicitHostRoutes,
	})
	// Two tables, so anonymous addresses cannot evict the buckets of devices.
	// A device runs the whole UI, so its allowance is the one of an
	// integration token.
	limit := websession.RateLimit(
		websession.NewLimiter(20, s.cfg.DeviceBurst, sc.Clock), // per device session
		websession.NewLimiter(1, s.cfg.AnonBurst, sc.Clock),    // per anonymous address
	)
	s.apiRoot = s.localTickets(mw(limit(websession.DeviceAllowlist(deviceRoutes)(s.scopeGate(s.routes())))))

	s.join = newJoinStore(cfg.StateDir)
	s.loadJoin() // before restoreLAN: a link that is back needs the listener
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
// woken.
func (s *Server) Notify() { s.api.Notify() }

// Close stops the LAN listener, switches joining off and signs everybody out.
// A closed server refuses to open the LAN listener again. What is on disk is
// left as it is: the link and the devices come back with the next server.
func (s *Server) Close() {
	s.closeOnce.Do(func() {
		defer s.stopWebLogin(webLoginCloseWait)
		s.persistJoin() // the devices' latest lastSeen
		// closed is set under the same lock EnableLAN checks it under, so it
		// cannot slip in behind the teardown; and under the one persistJoin
		// writes under, so the teardown below is never written to disk.
		s.join.mu.Lock()
		s.lan.mu.Lock()
		close(s.closed)
		s.stopLANLocked()
		s.lan.mu.Unlock()
		s.join.mu.Unlock()
		s.syncOff()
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

// sessionEnded is websession's OnSessionEnd.
func (s *Server) sessionEnded(sess websession.Session) {
	s.mu.Lock()
	delete(s.labels, sess.ID)
	s.mu.Unlock()
	if sess.Role == websession.RoleDevice && s.joinBulk.Load() == 0 {
		s.persistJoin() // a removed or expired device leaves the disk too
	}
}

// ---- joining ("Sync") ----
//
// One link lets a phone in: <LAN URL>/join#k=<key>. The key is 256 random
// bits, drawn when the owner switches joining on and again when they ask for
// a new link; it is kept here in clear, to draw the QR code again, in
// websession as a SHA-256, and on disk in clear too so that the same link works
// after a restart (joinstate.go says why and what else is stored). It is never
// logged. Whoever has seen the link becomes a device: no code to type, no
// approval.

// syncOn makes sure there is a join key.
func (s *Server) syncOn() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.syncKey != "" {
		return nil
	}
	return s.newKeyLocked()
}

// newKeyLocked draws a key and hands it to the session manager, which keeps
// its hash. Callers hold mu.
func (s *Server) newKeyLocked() error {
	var raw [joinKeyBytes]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return err
	}
	key := base64.RawURLEncoding.EncodeToString(raw[:])
	if err := s.sessions.SetJoinKey(key); err != nil {
		s.syncKey = ""
		return err
	}
	s.syncKey = key
	return nil
}

// syncOff drops the join key and signs every device out, on disk as well.
func (s *Server) syncOff() {
	s.joinBulk.Add(1)
	s.mu.Lock()
	s.syncKey = ""
	_ = s.sessions.SetJoinKey("")
	s.mu.Unlock()
	s.sessions.RevokeRole(websession.RoleDevice)
	s.joinBulk.Add(-1)
	s.persistJoin()
}

// syncRegenerate replaces the link. Every device is signed out with it: the
// owner asks for a new link when the old one got somewhere it should not
// have, and whoever holds a leaked link has most likely used it already, so a
// new link that kept the sessions would not undo anything. One device is
// removed from the device list instead.
func (s *Server) syncRegenerate() error {
	s.mu.Lock()
	if s.syncKey == "" {
		s.mu.Unlock()
		return conflict("sync_off")
	}
	s.joinBulk.Add(1)
	err := s.newKeyLocked()
	s.mu.Unlock()
	s.sessions.RevokeRole(websession.RoleDevice)
	s.joinBulk.Add(-1)
	s.persistJoin() // the new key replaces the stored one; no session is left
	return err
}

// revokeDevices signs out every device. The key that signs stream URLs is
// replaced as well: "sign everything out" also ends every URL handed to a
// speaker, whoever signed it.
func (s *Server) revokeDevices() int {
	s.tokens.rotateKey()
	s.joinBulk.Add(1)
	n := s.sessions.RevokeRole(websession.RoleDevice)
	s.joinBulk.Add(-1)
	s.persistJoin()
	return n
}

// ---- device labels ----

const maxDeviceLabel = 40

// deviceLabel is the name a device is listed under: the one it sent,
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
	// host is the desktop UI itself: no session ever has that role.
	host := websession.RequireRole(websession.RoleHost)
	// A device gets here only for the routes of deviceRoutes and an integration
	// credential only for those its scopes list (both default deny). The guards
	// below name them on exactly the routes those lists can hold; every other
	// guard keeps refusing them.
	scoped := websession.RequireRole(websession.RoleHost, websession.RoleDevice, websession.RoleIntegration)
	session := websession.RequireRole(websession.RoleHost, websession.RoleDevice)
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
	handle("POST /api/sync/join", nil, s.handleJoin)

	// ---- any session ----
	handle("GET /api/session", scoped, s.handleSession)
	handle("DELETE /api/session", session, s.handleSignOut)
	handle("POST /api/sse-ticket", scoped, s.handleTicket)

	// ---- integration tokens (the desktop UI only; see tokens.go) ----
	handle("GET /api/remote/tokens", host, s.handleTokenList)
	handle("POST /api/remote/tokens", host, s.handleTokenMint)
	handle("DELETE /api/remote/tokens/{id}", host, s.handleTokenRevoke)

	// ---- audio (host, device, scope stream, signed URL; see stream.go) ----
	mux.Handle("GET /api/stream/{id}", scoped(http.HandlerFunc(s.handleStream)))
	handle("POST /api/stream-url", scoped, s.handleStreamURL)
	handle("GET /api/now-playing", scoped, s.handleNowPlaying)

	// ---- display metadata (see metadata.go) ----
	handle("GET /api/track/{id}", scoped, s.handleTrack)
	handle("GET /api/album/{id}/header", scoped, s.handleHeader("album"))
	handle("GET /api/playlist/{id}/header", scoped, s.handleHeader("playlist"))
	// The engine's settings, minus what only the owner's machine is about.
	mux.Handle("GET /api/settings", scoped(http.HandlerFunc(s.handleSettings)))

	// ---- LAN access, the link, the devices (the desktop UI only) ----
	handle("GET /api/remote", host, func(*http.Request, websession.Identity) (any, error) { return s.remoteInfo(), nil })
	// The owner's switches: an invite opened from his phone becomes his to close.
	owner := func(fn endpoint) endpoint {
		return func(r *http.Request, id websession.Identity) (any, error) {
			return s.ownerSwitch(func() (any, error) { return fn(r, id) })
		}
	}
	handle("POST /api/remote/lan", host, owner(s.handleLAN))
	handle("POST /api/remote/sync", host, owner(s.handleSync))
	handle("POST /api/remote/sync/regenerate", host, owner(func(*http.Request, websession.Identity) (any, error) {
		if err := s.syncRegenerate(); err != nil {
			return nil, err
		}
		return s.remoteInfo(), nil
	}))
	handle("GET /api/remote/sessions", host, s.handleSessions)
	handle("DELETE /api/remote/sessions", host, func(*http.Request, websession.Identity) (any, error) {
		return map[string]int{"revoked": s.revokeDevices()}, nil
	})
	handle("DELETE /api/remote/sessions/{id}", host, func(r *http.Request, _ websession.Identity) (any, error) {
		if !s.sessions.Revoke(r.PathValue("id")) {
			return nil, notFound("no_such_session")
		}
		return nil, nil
	})

	// ---- sign-in window of the desktop app (local host; see weblogin.go) ----
	handle("GET /api/auth/web-login", host, func(_ *http.Request, id websession.Identity) (any, error) {
		return s.webLoginStatus(id), nil
	})
	handle("POST /api/auth/web-login", host, s.handleWebLoginStart)
	handle("DELETE /api/auth/web-login", host, s.handleWebLoginCancel)

	// ---- Deezer Family profiles (the desktop UI only) ----
	// Who the player listens as is the owner's decision, made at the computer:
	// a device is refused by its allowlist and a token by its scopes, which
	// never list these routes.
	localAPI := host(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _ := websession.FromContext(r.Context())
		if err := localOnly(id); err != nil {
			s.writeErr(w, r, err)
			return
		}
		s.api.ServeHTTP(w, r)
	}))
	mux.Handle("GET /api/auth/profiles", localAPI)
	mux.Handle("POST /api/auth/profile", localAPI)

	// ---- varied Flow, private mode, Spotify import (the desktop UI only) ----
	// The mixes name the owner's Family profiles and taste; private mode is
	// about the owner's own record; the import holds Spotify tokens. Devices
	// and integration tokens are refused here as well as by their lists.
	for _, route := range localOnlyRoutes {
		mux.Handle(route, localAPI)
	}
	// A joined device starts any saved mix and sets how the playing one plays
	// (so, by starting it first, the mode of any of them):
	// it gets the list without the profiles and seeds, and the mode of the
	// mix the queue plays (mixes.go). Integration tokens stay out.
	mux.Handle("GET /api/mixes", session(s.mixesForDevices(localAPI, s.handleDeviceMixes)))
	mux.Handle("PUT /api/mixes/{id}/mode", session(s.mixesForDevices(localAPI, s.handleDeviceMixMode)))
	// Spotify's redirect after the sign-in: a top-level navigation of the
	// owner's browser, which cannot carry the client header, so the route is
	// in implicitHostRoutes. It acts only on the single-use state of a
	// sign-in the desktop UI started, and only for a loopback caller.
	mux.Handle("GET /api/spotify/callback", localAPI)

	// ---- sign out of Deezer (the desktop UI only) ----
	// Signing out also switches joining off: the link and every joined phone
	// go with the account, so whoever uses the computer next starts clean.
	mux.Handle("POST /api/auth/logout", host(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		s.api.ServeHTTP(rec, r)
		if rec.status < 300 {
			_, _ = s.ownerSwitch(func() (any, error) { s.syncOff(); return nil, nil })
		}
	})))

	// ---- engine API ----
	// Devices are stopped by their allowlist, tokens by their scopes and
	// anonymous callers by the middleware; RequireRole is the third lock on the
	// same door. The event stream additionally ends with the session that
	// opened it.
	mux.Handle("GET /api/events", scoped(s.eventSlots(s.watchSession(s.api))))
	mux.Handle("/api/", scoped(s.withoutSentLanes(s.api)))
	return mux
}

// Engine event streams. The engine API serves maxEventStreams at once. Remote
// callers (devices, tokens) share maxRemoteEventStreams of them, at most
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

// ---- sessions, joining, tickets ----

// handleJoin exchanges the key of the link for a device session. Nothing about
// a refusal says whether the key was wrong or joining is off.
func (s *Server) handleJoin(r *http.Request, id websession.Identity) (any, error) {
	var req struct {
		Key  string `json:"key"`
		Name string `json:"name"`
	}
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	token, sess, err := s.sessions.Join(strings.TrimSpace(req.Key), id.RemoteIP)
	if err != nil {
		return nil, err
	}
	label := deviceLabel(req.Name, r.UserAgent())
	s.mu.Lock()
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
	s.persistJoin() // the token's hash, never the token
	return map[string]any{"token": token, "role": sess.Role, "expiresAt": sess.ExpiresAt, "label": label}, nil
}

// handleSync switches joining on or off. On turns LAN access on (that is the
// one thing that does, short of the owner's own LAN switch) and draws a key
// if there is none; off drops the key, signs every device out and closes the
// LAN listener too, unless the owner asked to keep it for integrations.
func (s *Server) handleSync(r *http.Request, _ websession.Identity) (any, error) {
	var req struct {
		Enabled *bool  `json:"enabled"`
		Addr    string `json:"addr"`
	}
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if req.Enabled == nil {
		return nil, badRequest("enabled is required")
	}
	if !*req.Enabled {
		s.syncOff()
		if keep, _ := s.tokens.keepLAN(); !keep {
			s.DisableLAN()
		}
		return s.remoteInfo(), nil
	}
	if len(req.Addr) > 64 {
		return nil, badRequest("invalid addr")
	}
	if err := s.EnableLAN(strings.TrimSpace(req.Addr)); err != nil {
		return nil, err
	}
	if err := s.syncOn(); err != nil {
		return nil, err
	}
	// Moving the listener while "keep" is on moves the remembered address.
	if keep, _ := s.tokens.keepLAN(); keep {
		if bound := s.lanInfo().Host; bound != "" {
			if err := s.tokens.setKeepLAN(true, bound); err != nil {
				return nil, err
			}
		}
	}
	s.persistJoin()
	return s.remoteInfo(), nil
}

func (s *Server) handleSession(_ *http.Request, id websession.Identity) (any, error) {
	out := map[string]any{"role": id.Role, "local": id.Local}
	if id.Role == websession.RoleDevice {
		s.mu.Lock()
		out["label"] = s.labels[id.SessionID]
		s.mu.Unlock()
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

// handleSignOut ends the caller's own session: a device leaves.
func (s *Server) handleSignOut(_ *http.Request, id websession.Identity) (any, error) {
	if id.SessionID == "" {
		return nil, badRequest("no_session")
	}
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
	// Label names the device ("Chrome on Android").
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
	s.persistJoin() // the listener may have moved under a link that is on
	return s.remoteInfo(), nil
}

// RemoteInfo is the body of GET /api/remote.
type RemoteInfo struct {
	LAN  LANInfo  `json:"lan"`
	Sync SyncInfo `json:"sync"`
	// Devices is the number of joined devices.
	Devices int `json:"devices"`
	// Tokens is the number of integration tokens.
	Tokens int `json:"tokens"`
}

// SyncInfo describes the link phones join with. Only the desktop UI ever
// reads it: the URL holds the key.
type SyncInfo struct {
	Enabled bool `json:"enabled"`
	// URL opens the web UI with the key in the fragment; QR is that URL as a
	// PNG data URL. Both are empty while joining is off or LAN access is.
	URL string `json:"url"`
	QR  string `json:"qr"`
}

func (s *Server) remoteInfo() RemoteInfo {
	info := RemoteInfo{LAN: s.lanInfo(), Tokens: len(s.tokens.list())}
	for _, sess := range s.sessions.Sessions() {
		if sess.Role == websession.RoleDevice {
			info.Devices++
		}
	}
	s.mu.Lock()
	key := s.syncKey
	s.mu.Unlock()
	if key != "" {
		info.Sync.Enabled = true
		if info.LAN.Enabled {
			info.Sync.URL = info.LAN.URL + JoinPath + "#k=" + key
			info.Sync.QR = s.qrDataURL(info.Sync.URL)
		}
	}
	return info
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

// writeErr maps an error to a status and an {"error": code} body. websession
// errors never carry a secret.
func (s *Server) writeErr(w http.ResponseWriter, r *http.Request, err error) {
	var ae *apiErr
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
	case errors.As(err, &rl):
		retryAfter(rl.RetryAfter)
		writeError(w, http.StatusTooManyRequests, "rate_limited")
	case errors.Is(err, websession.ErrInvalidKey):
		writeError(w, http.StatusUnauthorized, "invalid_key")
	case errors.Is(err, websession.ErrTooManySessions):
		writeError(w, http.StatusConflict, "too_many_sessions")
	case errors.Is(err, websession.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found")
	default:
		s.logf("web: %s %s: %s", r.Method, r.URL.Path, webapi.Redact(err.Error()))
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

// statusWriter remembers the status code a handler wrote.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

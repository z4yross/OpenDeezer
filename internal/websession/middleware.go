package websession

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strconv"
	"strings"
)

const (
	// SessionHeader carries the session token.
	SessionHeader = "X-OpenDeezer-Session"
	// DefaultTicketParam is the query parameter carrying an SSE ticket.
	DefaultTicketParam = "ticket"
	// DefaultClientHeader is the header a loopback caller has to send to be
	// treated as the implicit host. Any non-empty value will do ("1").
	DefaultClientHeader = "X-OpenDeezer-Client"
)

// Identity is the resolved caller of a request.
type Identity struct {
	// Role is RoleHost, RoleGuest, or "" for an anonymous caller of a
	// public endpoint.
	Role Role
	// SessionID is empty for the implicit local host and for anonymous
	// callers.
	SessionID string
	// Nick is the guest nickname.
	Nick string
	// PartyID is the party a guest session belongs to.
	PartyID string
	// Local is true when the request came over loopback from the desktop
	// app itself (implicit host, no session).
	Local bool
	// RemoteIP is the caller's socket address.
	RemoteIP string
	// TokenID, Scopes and Resource describe a RoleIntegration caller: the id
	// of the token behind the credential ("" when a host minted it), what it
	// was granted, and the one resource a signed URL is bound to. The web
	// layer interprets them; this package only carries them.
	TokenID  string
	Scopes   []string
	Resource string
}

// Authenticated reports whether the caller has a role.
func (id Identity) Authenticated() bool { return id.Role != "" }

// RateKey is a stable key for rate limiting this caller: the session id when
// there is one, the remote address otherwise (IPv6 addresses grouped by /64,
// see IPGroup).
func (id Identity) RateKey() string {
	if id.SessionID != "" {
		return "s:" + id.SessionID
	}
	if id.TokenID != "" {
		return "t:" + id.TokenID
	}
	return "ip:" + IPGroup(id.RemoteIP, 0)
}

type identityKey struct{}

// WithIdentity returns ctx carrying id. The middleware does this itself;
// the function exists for tests and for in-process callers that bypass the
// middleware.
func WithIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, identityKey{}, id)
}

// FromContext returns the identity the middleware resolved for a request.
func FromContext(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(identityKey{}).(Identity)
	return id, ok
}

// Options configures Middleware.
type Options struct {
	// Public lists the routes reachable without a session from the LAN:
	// the pairing and join endpoints (which must be rate limited, Pair and
	// Join do that) and the static SPA shell. Everything else needs a
	// session. Nil means nothing is public.
	Public *Matcher
	// SSE lists the GET routes that accept a single-use ticket in the
	// query string instead of a header. Nil means none.
	SSE *Matcher
	// TicketParam is the ticket query parameter. Default "ticket".
	TicketParam string
	// LocalHosts are extra Host names treated like localhost, for example
	// "wails.localhost". They only count on loopback connections.
	LocalHosts []string
	// LocalOrigins are the exact origins, other than the API's own, that
	// may call the API from a browser on this machine and read the answer:
	// the desktop shell ("wails://wails") and a dev server
	// ("http://localhost:5173"). They only count on loopback connections
	// and are the only origins that get CORS headers. No other origin is
	// trusted, loopback or not: any local web server on another port is a
	// different origin.
	LocalOrigins []string
	// ClientHeader is the request header a loopback caller without a
	// session must send to act as the implicit host. Default
	// DefaultClientHeader. A page cannot add a custom header to a
	// navigation, a form post or a no-cors subresource request, and adding
	// it to a cross-origin fetch forces a CORS preflight, which only
	// LocalOrigins pass.
	ClientHeader string
	// ImplicitHostExempt lists the routes where a loopback caller is the
	// implicit host without ClientHeader, because the browser cannot send
	// one there: static assets and the EventSource routes. They must be GET
	// routes that are free of side effects. Nil means none.
	ImplicitHostExempt *Matcher
	// Authenticate, when set, is asked first about every request that passed
	// the Host and Origin rules. It resolves credentials the session store
	// does not know (integration tokens, their SSE tickets, signed URLs).
	// handled false means "not mine": the built-in rules go on. With handled
	// true the returned identity is the caller (its RemoteIP is filled in
	// here), or err refuses the request: a *RateLimitError is answered 429
	// with Retry-After, an *AuthError with its own code, anything else 401
	// "invalid_token". A ticket it accepted on an SSE route is removed from
	// the URL passed downstream.
	Authenticate func(r *http.Request, remoteIP string) (id Identity, handled bool, err error)
	// CrossSiteGET lists side-effect-free GET routes a browser may fetch as a
	// cross-site subresource without an Origin header (a media element playing
	// a signed URL). Such a request can carry no custom header, so it is never
	// the implicit host and never a session: only a credential in the URL
	// that Authenticate accepts gets it anywhere. Nil means none.
	CrossSiteGET *Matcher
}

// AuthError is an Options.Authenticate refusal with its own error code.
type AuthError struct {
	Status int
	Code   string
}

func (e *AuthError) Error() string { return e.Code }

// Middleware returns the http middleware that resolves the caller, enforces
// the Host and Origin rules and stores the Identity in the request context.
//
// Decisions, in order:
//
//  0. A path with an encoded slash or backslash ("%2F", "%5C", any case) or
//     a raw backslash is answered 400: such a path means different things
//     to the route matchers here and to the router behind them.
//  1. Host: "localhost", "*.localhost", LocalHosts and IP literals are
//     accepted; any other DNS name is rejected (DNS rebinding guard).
//  2. Origin, when present, must be the request's own origin (http or
//     https, host and port exactly the Host header). A loopback connection
//     to a local Host may also come from an exact LocalOrigins entry (dev
//     server, desktop shell); only those get CORS headers and a preflight
//     answer. Without Origin, a request the browser marks as cross-site is
//     rejected unless it is a plain navigation with a safe method.
//  3. A session token (X-OpenDeezer-Session or "Authorization: Bearer"), if
//     sent, must be valid; the caller is that session.
//  4. On SSE routes a ticket query parameter, if sent, must be valid; it is
//     consumed and removed from the URL passed downstream.
//  5. Otherwise a loopback connection to a local Host is the implicit host
//     if it sends ClientHeader or the route is in ImplicitHostExempt.
//  6. Otherwise the route must be Public and the caller is anonymous.
//     A loopback caller that fails both 5 and 6 gets 403
//     "client_header_required", anybody else 401.
//
// So a request whose Host is a LAN IP literal only gets past the middleware
// with a valid session, except on Public routes. The remote address is
// taken from the socket; forwarding headers are ignored.
//
// GET, HEAD and OPTIONS routes must be free of side effects. A cross-site
// page can still make the owner's browser issue a top-level navigation, or
// a plain GET that carries neither Origin nor Sec-Fetch-* in an old
// browser. Rule 5 keeps those from acting as the host on API routes, but
// ImplicitHostExempt and Public routes are still reached, and nothing here
// can stop a GET handler from changing state.
func (m *Manager) Middleware(opts Options) func(http.Handler) http.Handler {
	param := opts.TicketParam
	if param == "" {
		param = DefaultTicketParam
	}
	clientHeader := opts.ClientHeader
	if clientHeader == "" {
		clientHeader = DefaultClientHeader
	}
	localHosts := map[string]bool{}
	for _, h := range opts.LocalHosts {
		if h = hostOnly(h); h != "" {
			localHosts[h] = true
		}
	}
	localOrigins := map[string]bool{}
	for _, o := range opts.LocalOrigins {
		if o = normalizeOrigin(o); o != "" {
			localOrigins[o] = true
		}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Referrer-Policy", "no-referrer")

			escaped := r.URL.EscapedPath()
			if ambiguousPath(escaped) || strings.Contains(r.URL.Path, "\\") {
				deny(w, http.StatusBadRequest, "bad_path")
				return
			}
			host := classifyHost(r.Host, localHosts)
			if host == hostRejected {
				deny(w, http.StatusForbidden, "forbidden_host")
				return
			}
			remote := RemoteIP(r.RemoteAddr)
			local := host == hostLocal && IsLoopbackIP(remote)

			origin := r.Header.Get("Origin")
			crossLocal := false
			switch {
			case origin == "":
				if strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") &&
					(stateChanging(r.Method) || !strings.EqualFold(r.Header.Get("Sec-Fetch-Mode"), "navigate")) &&
					!opts.CrossSiteGET.Match(r.Method, escaped) {
					deny(w, http.StatusForbidden, "cross_site")
					return
				}
			case sameOrigin(origin, r.Host):
			case local && localOrigins[normalizeOrigin(origin)]:
				crossLocal = true
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Add("Vary", "Origin")
			default:
				deny(w, http.StatusForbidden, "forbidden_origin")
				return
			}
			if crossLocal && r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, "+SessionHeader+", "+clientHeader)
				w.Header().Set("Access-Control-Max-Age", "600")
				w.WriteHeader(http.StatusNoContent)
				return
			}

			id := Identity{RemoteIP: remote}
			var (
				ext    Identity
				extOK  bool
				extErr error
			)
			if opts.Authenticate != nil {
				ext, extOK, extErr = opts.Authenticate(r, remote)
			}
			if extOK {
				if extErr != nil {
					var rl *RateLimitError
					var ae *AuthError
					switch {
					case errors.As(extErr, &rl):
						secs := int(math.Ceil(rl.RetryAfter.Seconds()))
						if secs < 1 {
							secs = 1
						}
						w.Header().Set("Retry-After", strconv.Itoa(secs))
						deny(w, http.StatusTooManyRequests, "rate_limited")
					case errors.As(extErr, &ae):
						deny(w, ae.Status, ae.Code)
					default:
						deny(w, http.StatusUnauthorized, "invalid_token")
					}
					return
				}
				id = ext
				id.RemoteIP, id.Local = remote, false
				if ticketOf(r, opts.SSE, param) != "" {
					r = stripQueryParam(r, param)
				}
			} else if token := requestToken(r); token != "" {
				s, ok := m.Authenticate(token)
				if !ok {
					deny(w, http.StatusUnauthorized, "invalid_session")
					return
				}
				id = identityOf(s, remote)
			} else if tk := ticketOf(r, opts.SSE, param); tk != "" {
				s, ok := m.RedeemTicket(tk)
				if !ok {
					deny(w, http.StatusUnauthorized, "invalid_ticket")
					return
				}
				id = identityOf(s, remote)
				r = stripQueryParam(r, param)
			} else if local && (r.Header.Get(clientHeader) != "" || opts.ImplicitHostExempt.Match(r.Method, escaped)) {
				id.Role, id.Local = RoleHost, true
			} else if !opts.Public.Match(r.Method, escaped) {
				if local {
					deny(w, http.StatusForbidden, "client_header_required")
				} else {
					deny(w, http.StatusUnauthorized, "session_required")
				}
				return
			}
			next.ServeHTTP(w, r.WithContext(WithIdentity(r.Context(), id)))
		})
	}
}

// RequireRole only lets callers with one of the given roles through. It
// answers 401 to anonymous callers and 403 to the wrong role. It must run
// inside Middleware.
func RequireRole(roles ...Role) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, ok := FromContext(r.Context())
			if !ok || !id.Authenticated() {
				deny(w, http.StatusUnauthorized, "session_required")
				return
			}
			for _, role := range roles {
				if id.Role == role {
					next.ServeHTTP(w, r)
					return
				}
			}
			deny(w, http.StatusForbidden, "forbidden_role")
		})
	}
}

// GuestAllowlist restricts guests to the routes in allowed: a guest calling
// anything else gets 403 (default deny). Hosts and anonymous callers of
// public routes are not affected. It must run inside Middleware and wrap the
// whole API so that new routes are closed to guests until listed.
func GuestAllowlist(allowed *Matcher) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, ok := FromContext(r.Context())
			if !ok {
				deny(w, http.StatusUnauthorized, "session_required")
				return
			}
			if id.Role == RoleGuest && !allowed.MatchRequest(r) {
				deny(w, http.StatusForbidden, "forbidden_for_guests")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RateLimit throttles requests, keyed by Identity.RateKey. Callers with a
// guest session are counted in sessions, one bucket per session; callers
// without a session are counted in anonymous, one bucket per remote address
// (IPv6 by /64). The two tables are separate so that a flood of anonymous
// addresses cannot evict or exhaust the buckets of signed-in guests. A nil
// Limiter leaves that class unlimited.
//
// The owner is never limited: requests with Identity.Local or RoleHost pass
// untouched, whatever the state of the tables.
//
// Limited requests get 429 with a Retry-After header. It must run inside
// Middleware.
func RateLimit(sessions, anonymous *Limiter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, ok := FromContext(r.Context())
			if !ok {
				id = Identity{RemoteIP: RemoteIP(r.RemoteAddr)}
			}
			l := anonymous
			if id.SessionID != "" {
				l = sessions
			}
			// Integration credentials are limited by the layer that issued
			// them (per token), not here.
			if l == nil || id.Local || id.Role == RoleIntegration || id.Role == RoleHost {
				next.ServeHTTP(w, r)
				return
			}
			key := id.RateKey()
			if !l.Allow(key) {
				secs := int(math.Ceil(l.RetryAfter(key).Seconds()))
				if secs < 1 {
					secs = 1
				}
				w.Header().Set("Retry-After", strconv.Itoa(secs))
				deny(w, http.StatusTooManyRequests, "rate_limited")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// Matcher matches requests against a fixed list of route patterns.
type Matcher struct {
	rules []matchRule
}

type matchRule struct {
	method string // "" matches any method
	segs   []string
	prefix bool
}

// NewMatcher compiles route patterns. A pattern is "[METHOD ]/path" where a
// "{name}" segment matches exactly one non-empty segment and a final "*"
// segment matches any remainder (including none):
//
//	"POST /api/v1/party/{id}/proposals"
//	"GET /assets/*"
//	"/api/v1/pair"            (any method)
//
// GET patterns also match HEAD. Literal segments must be plain (no percent
// escapes). NewMatcher panics on a malformed pattern, which is a programming
// error.
func NewMatcher(patterns ...string) *Matcher {
	m := &Matcher{}
	for _, p := range patterns {
		var rule matchRule
		p = strings.TrimSpace(p)
		if i := strings.IndexByte(p, ' '); i >= 0 {
			rule.method = strings.ToUpper(p[:i])
			p = strings.TrimSpace(p[i+1:])
		}
		if !strings.HasPrefix(p, "/") {
			panic("websession: route pattern must start with '/': " + p)
		}
		rule.segs = splitPath(p)
		for i, s := range rule.segs {
			if s == "*" {
				if i != len(rule.segs)-1 {
					panic("websession: '*' must be the last segment: " + p)
				}
				rule.prefix = true
				rule.segs = rule.segs[:i]
			}
		}
		m.rules = append(m.rules, rule)
	}
	return m
}

// Len reports the number of patterns (0 for a nil Matcher).
func (m *Matcher) Len() int {
	if m == nil {
		return 0
	}
	return len(m.rules)
}

// MatchRequest is Match on the request's method and escaped path.
func (m *Matcher) MatchRequest(r *http.Request) bool {
	return m.Match(r.Method, r.URL.EscapedPath())
}

// Match reports whether a request matches one of the patterns. A nil Matcher
// matches nothing.
//
// escapedPath is the path as it is on the wire, url.URL.EscapedPath, which
// is what http.ServeMux routes on; never pass the decoded url.URL.Path. The
// matcher is at least as strict as the router, so an allowlist cannot be
// widened by path tricks:
//
//   - segments are split on literal slashes only and literal pattern
//     segments are compared without decoding ("/p%61rty" does not match
//     "/party");
//   - a path that is not in canonical form ("..", "." or empty segments,
//     also when percent-encoded) or that has an encoded slash or backslash
//     never matches;
//   - a trailing slash is significant: "/a/b/" does not match "/a/b" or
//     "/a/{x}", only a "*" pattern covering it ("/a/*", "/a/b/*").
func (m *Matcher) Match(method, escapedPath string) bool {
	if m == nil || !strings.HasPrefix(escapedPath, "/") || ambiguousPath(escapedPath) {
		return false
	}
	base := escapedPath
	trailing := len(base) > 1 && strings.HasSuffix(base, "/")
	if trailing {
		base = base[:len(base)-1]
	}
	if path.Clean(base) != base {
		return false
	}
	if method == http.MethodHead {
		method = http.MethodGet
	}
	segs := splitPath(base)
	for _, seg := range segs {
		if !strings.Contains(seg, "%") {
			continue
		}
		if dec, err := url.PathUnescape(seg); err != nil || dec == "." || dec == ".." {
			return false
		}
	}
rules:
	for _, rule := range m.rules {
		if rule.method != "" && rule.method != method {
			continue
		}
		if trailing && !rule.prefix {
			continue
		}
		if len(segs) < len(rule.segs) || (!rule.prefix && len(segs) != len(rule.segs)) {
			continue
		}
		for i, want := range rule.segs {
			if strings.HasPrefix(want, "{") && strings.HasSuffix(want, "}") {
				continue
			}
			if want != segs[i] {
				continue rules
			}
		}
		return true
	}
	return false
}

func splitPath(p string) []string {
	p = strings.Trim(p, "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

// ---- helpers ----

func deny(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}

func identityOf(s Session, remote string) Identity {
	return Identity{Role: s.Role, SessionID: s.ID, Nick: s.Nick, PartyID: s.PartyID, RemoteIP: remote}
}

func stateChanging(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return true
}

// RequestToken returns the credential a request carries in its headers
// (SessionHeader, or "Authorization: Bearer"), "" when there is none.
func RequestToken(r *http.Request) string { return requestToken(r) }

// requestToken reads the session token from the headers. It never looks at
// the URL.
func requestToken(r *http.Request) string {
	if t := strings.TrimSpace(r.Header.Get(SessionHeader)); t != "" {
		return t
	}
	auth := r.Header.Get("Authorization")
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return ""
}

// ambiguousPath reports whether an escaped path contains an encoded slash or
// backslash, or a raw backslash.
func ambiguousPath(escaped string) bool {
	if strings.Contains(escaped, "\\") {
		return true
	}
	for i := 0; i+2 < len(escaped); i++ {
		if escaped[i] != '%' {
			continue
		}
		switch strings.ToLower(escaped[i+1 : i+3]) {
		case "2f", "5c":
			return true
		}
	}
	return false
}

func ticketOf(r *http.Request, sse *Matcher, param string) string {
	if r.Method != http.MethodGet || !sse.MatchRequest(r) {
		return ""
	}
	return r.URL.Query().Get(param)
}

// stripQueryParam returns a shallow copy of r without the given query
// parameter, so the consumed ticket does not reach downstream handlers or
// their logs.
func stripQueryParam(r *http.Request, param string) *http.Request {
	q := r.URL.Query()
	q.Del(param)
	r2 := new(http.Request)
	*r2 = *r
	u := *r.URL
	u.RawQuery = q.Encode()
	r2.URL = &u
	r2.RequestURI = u.RequestURI()
	return r2
}

type hostClass int

const (
	hostRejected hostClass = iota
	hostLocal              // can only mean this machine
	hostIP                 // a non-loopback IP literal
)

func classifyHost(hostport string, localHosts map[string]bool) hostClass {
	h := hostOnly(hostport)
	if h == "" {
		return hostRejected
	}
	if isLoopbackName(h) || localHosts[h] {
		return hostLocal
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return hostIP
	}
	return hostRejected
}

// hostOnly strips the port and IPv6 brackets from a Host value and
// normalizes case and a trailing root dot.
func hostOnly(hostport string) string {
	h := strings.TrimSpace(hostport)
	if strings.HasPrefix(h, "[") {
		if end := strings.IndexByte(h, ']'); end > 0 {
			h = h[1:end]
		}
	} else if i := strings.LastIndexByte(h, ':'); i >= 0 && strings.Count(h, ":") == 1 {
		h = h[:i]
	}
	return strings.ToLower(strings.TrimSuffix(h, "."))
}

// isLoopbackName reports whether host can only ever resolve to this machine.
func isLoopbackName(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	return IsLoopbackIP(host)
}

func normalizeOrigin(origin string) string {
	return strings.ToLower(strings.TrimRight(strings.TrimSpace(origin), "/"))
}

// sameOrigin reports whether origin is an http(s) origin whose host:port is
// exactly the request's Host.
func sameOrigin(origin, host string) bool {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, strings.TrimSpace(host))
}

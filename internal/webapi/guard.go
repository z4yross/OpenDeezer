package webapi

import (
	"net"
	"net/http"
	"net/url"
	"strings"
)

// Guard rejects requests that did not originate from the local UI. It defends
// the unauthenticated loopback API against two browser-borne attacks:
//
//   - DNS rebinding: a hostile page whose hostname re-resolves to 127.0.0.1 is
//     same-origin with the API as far as the browser is concerned, but it still
//     sends its own name in the Host header. Only loopback names (and the
//     configured allowlist) are accepted as Host.
//   - Cross-site requests: any other website can fire requests at
//     http://127.0.0.1:port. Browsers attach an Origin header (and
//     Sec-Fetch-Site) to those; only loopback origins and the allowlist pass.
//
// Non-browser clients (curl, tests) send neither Origin nor Sec-Fetch-Site and
// are allowed as long as the Host header is acceptable.
type Guard struct {
	hosts   map[string]bool // extra allowed hostnames (lowercase, no port)
	origins map[string]bool // extra allowed exact origins (lowercase, "scheme://host[:port]")
}

// NewGuard builds a guard. Each allow entry is either
//
//   - a bare hostname ("wails.localhost"): accepted as Host and as the host of
//     any http(s) Origin, on any port; or
//   - a full origin ("wails://wails", "https://app.example:8443"): accepted as
//     that exact Origin only (scheme, host and port all match). It does NOT
//     widen the Host check: a host that must also be accepted as Host needs
//     its own bare-hostname entry.
//
// Loopback names (localhost, *.localhost, 127.0.0.0/8, ::1) are always allowed.
// Full-origin entries that do not parse as scheme://host[:port] are ignored.
func NewGuard(allow []string) *Guard {
	g := &Guard{hosts: map[string]bool{}, origins: map[string]bool{}}
	for _, entry := range allow {
		entry = strings.ToLower(strings.TrimSpace(entry))
		if entry == "" {
			continue
		}
		if strings.Contains(entry, "://") {
			if o, ok := normalizeOrigin(entry); ok {
				g.origins[o] = true
			}
			continue
		}
		g.hosts[hostOnly(entry)] = true
	}
	return g
}

// normalizeOrigin canonicalizes an origin to "scheme://host[:port]": lowercase,
// no trailing slash, and no explicit default port for http/https. ok is false
// for anything that is not a plain origin (opaque "null", a path, a query,
// userinfo, or a missing scheme/host).
func normalizeOrigin(origin string) (string, bool) {
	o := strings.ToLower(strings.TrimRight(strings.TrimSpace(origin), "/"))
	u, err := url.Parse(o)
	if err != nil || u.Scheme == "" || u.Hostname() == "" || u.Opaque != "" ||
		u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	host, port := u.Hostname(), u.Port()
	if (u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return u.Scheme + "://" + host, true
}

// hostOnly strips the port (and IPv6 brackets) from a Host header value and
// normalizes case and a trailing root dot.
func hostOnly(hostport string) string {
	h := strings.TrimSpace(hostport)
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	h = strings.TrimPrefix(strings.TrimSuffix(h, "]"), "[")
	return strings.ToLower(strings.TrimSuffix(h, "."))
}

// isLoopbackName reports whether host can only ever resolve to this machine.
func isLoopbackName(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func (g *Guard) hostAllowed(hostport string) bool {
	h := hostOnly(hostport)
	if h == "" {
		return false
	}
	return isLoopbackName(h) || g.hosts[h]
}

func (g *Guard) originAllowed(origin string) bool {
	o, ok := normalizeOrigin(origin)
	if !ok {
		return false // includes the opaque "null" origin
	}
	if g.origins[o] {
		return true // exact scheme + host + port match of a full-origin entry
	}
	u, err := url.Parse(o)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	h := u.Hostname()
	return isLoopbackName(h) || g.hosts[h]
}

// Wrap returns next behind the Host/Origin checks. Allowed cross-origin callers
// (e.g. a dev server on another localhost port) get the CORS headers they need,
// including preflight handling.
func (g *Guard) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !g.hostAllowed(r.Host) {
			writeError(w, http.StatusForbidden, "forbidden host")
			return
		}
		origin := r.Header.Get("Origin")
		if origin != "" {
			if !g.originAllowed(origin) {
				writeError(w, http.StatusForbidden, "forbidden origin")
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Add("Vary", "Origin")
		} else if strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") {
			writeError(w, http.StatusForbidden, "cross-site request")
			return
		}
		if r.Method == http.MethodOptions && origin != "" && r.Header.Get("Access-Control-Request-Method") != "" {
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			w.Header().Set("Access-Control-Max-Age", "600")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

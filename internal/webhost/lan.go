package webhost

import (
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	qrcode "github.com/skip2/go-qrcode"
	"golang.org/x/net/netutil"
)

// lanState is the optional second listener that makes the handler reachable
// from the local network. The loopback listener is never touched: turning LAN
// access on or off cannot interrupt the desktop UI, and turning it off closes
// every LAN connection (open event streams included) by closing that one
// server.
type lanState struct {
	mu   sync.Mutex
	srv  *http.Server
	ln   net.Listener
	bind string // address the listener is bound to, "ip:port"
	host string // address advertised in URLs
	port int
	err  string // why the last enable failed ("" when it worked)
	// restore is the state of bringing LAN access back at startup (see
	// restoreLAN): "" when there is nothing to say.
	restore string
	// stop is closed when this listener is stopped (see lanHandler).
	stop chan struct{}

	qrMu  sync.Mutex
	qrURL string
	qrPNG string
}

// LANInfo describes LAN access in the remote info body.
type LANInfo struct {
	Enabled bool `json:"enabled"`
	// Addr is the bound address ("192.168.1.20:7655"), URL the base URL
	// phones open. Both are empty while LAN access is off.
	Addr string `json:"addr"`
	URL  string `json:"url"`
	// Candidates are this machine's non-loopback IPv4 addresses, the one
	// used by default first. Pick another with {"addr": ...} if the URL
	// points at the wrong network (VPN, virtual adapter).
	Candidates []string `json:"candidates"`
	Error      string   `json:"error,omitempty"`
	// Keep is the persisted "keep LAN access on" setting: when set, LAN
	// access is turned on again at startup.
	Keep bool `json:"keep"`
	// Host and Port are the two halves of URL: the advertised address (a bare
	// IP, like the candidates) and the port. "" and 0 while LAN access is off.
	Host string `json:"host"`
	Port int    `json:"port"`
	// KeepAddr is the address remembered with Keep (a bare IP): LAN access
	// only comes back at startup on that address. "" when Keep is off.
	KeepAddr string `json:"keepAddr"`
	// Restore says why LAN access is not back although Keep is set:
	// "pending" (still trying), "address_missing" (this machine does not have
	// the remembered address now: another network), "address_unknown" (no
	// address was remembered) or "failed" (the address is there but could not
	// be listened on). Absent otherwise. Error carries a sentence for it.
	Restore string `json:"restore,omitempty"`
}

// CandidateIPv4s lists the non-loopback IPv4 addresses of the interfaces that
// are up, with the address the default route uses first.
func CandidateIPv4s() []string {
	var out []string
	seen := map[string]bool{}
	add := func(ip net.IP) {
		ip4 := ip.To4()
		if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() || ip4.IsUnspecified() {
			return
		}
		if s := ip4.String(); !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	ifaces, _ := net.Interfaces()
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, addr := range addrs {
			switch v := addr.(type) {
			case *net.IPNet:
				add(v.IP)
			case *net.IPAddr:
				add(v.IP)
			}
		}
	}
	// A UDP "connection" sends nothing; it only asks the routing table which
	// local address would be used, which is the interface the phone is most
	// likely on.
	if conn, err := net.Dial("udp4", "192.0.2.1:9"); err == nil {
		if ua, ok := conn.LocalAddr().(*net.UDPAddr); ok {
			pref := ua.IP.String()
			for i, s := range out {
				if s == pref {
					out[0], out[i] = out[i], out[0]
					break
				}
			}
		}
		_ = conn.Close()
	}
	return out
}

// EnableLAN starts the LAN listener. addr optionally picks the address to
// bind: one of the candidates, or "" for Config.LANAddr or else the default
// candidate. Enabling again with another address moves the listener.
func (s *Server) EnableLAN(addr string) error {
	if s.isClosed() {
		return &apiErr{status: http.StatusServiceUnavailable, code: "shutting_down"}
	}
	cands := s.cfg.Candidates()
	bindHost, port := "", s.cfg.Port
	if h, p, ok := splitHostPortLoose(s.cfg.LANAddr); ok {
		bindHost = h
		if p >= 0 {
			port = p
		}
	}
	if addr != "" {
		// A caller-chosen address must be one of this machine's own.
		found := false
		for _, c := range cands {
			found = found || c == addr
		}
		if !found {
			return badRequest("addr is not one of the candidate addresses")
		}
		bindHost = addr
	}
	if bindHost == "" {
		if len(cands) == 0 {
			return s.lanFail(conflict("no_lan_address"))
		}
		bindHost = cands[0]
	}
	advertise := bindHost
	if ip := net.ParseIP(bindHost); ip != nil && ip.IsUnspecified() {
		if len(cands) == 0 {
			return s.lanFail(conflict("no_lan_address"))
		}
		advertise = cands[0]
	}
	bind := net.JoinHostPort(bindHost, strconv.Itoa(port))

	s.lan.mu.Lock()
	defer s.lan.mu.Unlock()
	if s.isClosed() { // Close holds this lock while it tears the listener down
		return &apiErr{status: http.StatusServiceUnavailable, code: "shutting_down"}
	}
	if s.lan.srv != nil {
		if s.lan.bind == bind {
			return nil
		}
		s.stopLANLocked()
	}
	ln, err := s.cfg.Listen("tcp", bind)
	if err != nil {
		s.lan.err = "could not listen on " + bind
		s.logf("web: LAN listener on %s: %v", bind, err)
		return conflict("lan_listen_failed")
	}
	if ta, ok := ln.Addr().(*net.TCPAddr); ok {
		port = ta.Port // the real port when 0 was asked for
	}
	// Every request on this listener goes through the same handler as
	// loopback, so through websession.Middleware: a caller that is not on a
	// loopback socket talking to a local Host is never the implicit host and
	// needs a session for everything but the two public POSTs and the static
	// bundle.
	// Unlike loopback, this side is exposed to strangers: connections are
	// capped and every request but an event stream gets read and write
	// deadlines (lanHandler).
	ln = netutil.LimitListener(ln, lanMaxConns)
	stop := make(chan struct{})
	srv := &http.Server{
		Handler:           s.lanHandler(stop),
		ReadHeaderTimeout: lanHeaderTimeout,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    32 << 10,
	}
	s.lan.srv, s.lan.ln, s.lan.stop, s.lan.bind, s.lan.host, s.lan.port, s.lan.err = srv, ln, stop, ln.Addr().String(), advertise, port, ""
	s.lan.restore = ""
	go func() { _ = srv.Serve(ln) }()
	return nil
}

// Limits of the LAN listener. Variables so tests can shorten them.
var (
	lanHeaderTimeout = 10 * time.Second
	lanReadTimeout   = 15 * time.Second // whole request, body included
	lanWriteTimeout  = 30 * time.Second
	lanMaxConns      = 128
)

// lanHandler bounds how long a LAN request may take to arrive and to be
// answered. Event streams and audio streams are exempt (they set a deadline on
// each write themselves, and a read deadline that fires while the response is
// still being written cancels the request); http.Server's own ReadTimeout and
// WriteTimeout cannot be used because they would end the streams too.
//
// stop is closed when the listener is stopped. The connections get a moment
// to finish what they were answering (stopLANLocked), and http.Server refuses
// what arrives once its Shutdown has begun; that begins on another goroutine,
// so until then it is this check that keeps a request that arrives on a
// connection accepted earlier from being served by a stopped listener.
//
// The deadlines are read once, here, and not by requests that may still be
// running when a test puts the variables back.
func (s *Server) lanHandler(stop <-chan struct{}) http.Handler {
	readTimeout, writeTimeout := lanReadTimeout, lanWriteTimeout
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-stop:
			w.Header().Set("Connection", "close")
			http.Error(w, "LAN access is off", http.StatusServiceUnavailable)
			return
		default:
		}
		if r.Method != http.MethodGet || (!sseRoutes.MatchRequest(r) && !streamRoutes.MatchRequest(r)) {
			rc := http.NewResponseController(w)
			now := time.Now()
			_ = rc.SetReadDeadline(now.Add(readTimeout))
			_ = rc.SetWriteDeadline(now.Add(writeTimeout))
		}
		s.ServeHTTP(w, r)
	})
}

func (s *Server) lanFail(err error) error {
	s.lan.mu.Lock()
	s.lan.err = err.Error()
	s.lan.mu.Unlock()
	return err
}

// DisableLAN stops the LAN listener, switches joining off and signs every
// device out. Integration tokens are kept, and unreachable from the network.
// It also clears "keep LAN access on": what the owner turned off stays off
// after a restart.
func (s *Server) DisableLAN() {
	if err := s.tokens.setKeepLAN(false, ""); err != nil {
		s.logf("web: could not clear the keep-LAN setting: %v", err)
	}
	s.lan.mu.Lock()
	s.stopLANLocked()
	s.lan.err, s.lan.restore = "", ""
	s.lan.mu.Unlock()
	s.syncOff()
	s.tokens.rotateKey() // every signed stream URL ends with LAN access
}

// stopLANLocked closes the listener at once and the connections shortly
// after, so the answer to the request that asked for it (which may have come
// in over the LAN) still gets out.
func (s *Server) stopLANLocked() {
	srv, ln := s.lan.srv, s.lan.ln
	if srv == nil {
		return
	}
	close(s.lan.stop)
	s.lan.srv, s.lan.ln, s.lan.stop, s.lan.bind, s.lan.host, s.lan.port = nil, nil, nil, "", "", 0
	// Closing the listener here frees the address at once, so a caller can
	// rebind it right away; Shutdown then lets in-flight requests finish.
	_ = ln.Close()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			_ = srv.Close() // event streams never go idle
		}
	}()
}

// lanInfo snapshots the LAN state.
func (s *Server) lanInfo() LANInfo {
	info := LANInfo{Candidates: s.cfg.Candidates()}
	info.Keep, info.KeepAddr = s.tokens.keepLAN()
	if !info.Keep {
		info.KeepAddr = ""
	}
	restoring, _ := s.restoreTarget()
	if info.Candidates == nil {
		info.Candidates = []string{}
	}
	s.lan.mu.Lock()
	defer s.lan.mu.Unlock()
	info.Error = s.lan.err
	if s.lan.srv == nil && restoring {
		info.Restore = s.lan.restore
	}
	if s.lan.srv != nil {
		info.Enabled = true
		info.Addr = s.lan.bind
		info.Host, info.Port = s.lan.host, s.lan.port
		info.URL = "http://" + net.JoinHostPort(s.lan.host, strconv.Itoa(s.lan.port))
	}
	return info
}

// qrDataURL renders url as a PNG data URL. The last one is cached: the info
// endpoints are polled and the URL only changes with the code.
func (s *Server) qrDataURL(url string) string {
	if url == "" {
		return ""
	}
	s.lan.qrMu.Lock()
	defer s.lan.qrMu.Unlock()
	if s.lan.qrURL == url {
		return s.lan.qrPNG
	}
	png, err := qrcode.Encode(url, qrcode.Medium, 384)
	if err != nil {
		return ""
	}
	s.lan.qrURL, s.lan.qrPNG = url, "data:image/png;base64,"+base64.StdEncoding.EncodeToString(png)
	return s.lan.qrPNG
}

// splitHostPortLoose parses "", "ip" or "ip:port" (also "[v6]:port"). port is
// -1 when none is given; an explicit 0 asks for a free port.
func splitHostPortLoose(v string) (host string, port int, ok bool) {
	if v == "" {
		return "", 0, false
	}
	if h, p, err := net.SplitHostPort(v); err == nil {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || n > 65535 {
			return "", 0, false
		}
		return h, n, h != ""
	}
	if net.ParseIP(v) == nil {
		return "", 0, false
	}
	return v, -1, true
}

// ValidateLANAddr checks a --lan-addr value: an IP literal, optionally with a
// port.
func ValidateLANAddr(v string) error {
	if v == "" {
		return nil
	}
	h, _, ok := splitHostPortLoose(v)
	if !ok || net.ParseIP(h) == nil {
		return fmt.Errorf("invalid LAN address %q: want an IP literal, optionally with :port", v)
	}
	return nil
}

// lanRestoreDelays space the attempts to bring LAN access back at startup
// when the first one fails (the network may not be up yet when the app starts
// with the machine). A variable so tests can shorten it.
var lanRestoreDelays = []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second,
	time.Minute, time.Minute, 2 * time.Minute}

// Restore states (LANInfo.Restore).
const (
	RestorePending        = "pending"
	RestoreAddressMissing = "address_missing"
	RestoreAddressUnknown = "address_unknown"
	RestoreFailed         = "failed"
)

// restoreLAN turns LAN access back on at startup when the owner asked for it
// to be kept on, or when the join link was on (it needs the listener, and
// switching it on by hand opens it the same way). The first attempt is made before New returns; later ones stop
// as soon as one works, the setting is cleared or the server closes.
//
// LAN access only comes back on the address it was on when the owner turned
// "keep" on (or, without "keep", the one the join link was on: restoreTarget).
// A laptop that starts on another network (a cafe, a hotel) does
// not have that address, and the API stays off there until the owner turns it
// on again; no other address is ever picked in its place. An address that was
// never remembered (a state file written before this rule) restores nothing
// either. What this cannot tell apart is two networks that hand out the very
// same private address.
func (s *Server) restoreLAN() {
	if keep, _ := s.restoreTarget(); !keep {
		return
	}
	if s.tryRestoreLAN(true) {
		return
	}
	go func() {
		for i, d := range lanRestoreDelays {
			select {
			case <-s.closed:
				return
			case <-time.After(d):
			}
			if keep, _ := s.restoreTarget(); !keep || s.lanInfo().Enabled || s.tryRestoreLAN(i < len(lanRestoreDelays)-1) {
				return
			}
		}
	}()
}

// tryRestoreLAN makes one attempt. more says another one follows if it fails.
func (s *Server) tryRestoreLAN(more bool) bool {
	_, addr := s.restoreTarget()
	state, why := "", ""
	switch {
	case addr == "":
		state, why = RestoreAddressUnknown, "LAN access was not turned back on: no address was remembered; turn it on again"
		more = false
	case s.lanPinned(addr):
		// Config.LANAddr names this very address: bind what it says.
		if err := s.EnableLAN(""); err != nil {
			state, why = RestoreFailed, "LAN access was not turned back on: could not listen on "+addr
		}
	case !contains(s.cfg.Candidates(), addr):
		state, why = RestoreAddressMissing, "LAN access was not turned back on: this machine is not at "+addr+" now"
	default:
		if err := s.EnableLAN(addr); err != nil {
			state, why = RestoreFailed, "LAN access was not turned back on: could not listen on "+addr
		}
	}
	if state == "" {
		return true
	}
	if more && state != RestoreAddressUnknown {
		// The network may only be late (the app starts with the machine).
		s.logf("web: LAN access not restored yet (%s)", state)
		state = RestorePending
	} else {
		s.logf("web: %s", why)
	}
	s.lan.mu.Lock()
	if s.lan.srv == nil {
		s.lan.restore, s.lan.err = state, why
	}
	s.lan.mu.Unlock()
	return false
}

// lanPinned reports whether Config.LANAddr fixes the listener to addr.
func (s *Server) lanPinned(addr string) bool {
	h, _, ok := splitHostPortLoose(s.cfg.LANAddr)
	if !ok {
		return false
	}
	ip := net.ParseIP(h)
	return ip != nil && !ip.IsUnspecified() && h == addr
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

package relay

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// Config tunes a Server. The zero value is what cmd/odrelay runs with.
type Config struct {
	// Host is the relay's public host name that answers must be bound to
	// (HostName). Empty: the Host header of each request.
	Host string
	// Rooms, when not empty, are the only rooms admitted: the public keys of
	// the groups that may use this relay. Empty: every room.
	Rooms []ed25519.PublicKey

	// MaxFrame bounds a binary message (default DefaultMaxFrame).
	MaxFrame int
	// MaxConns bounds the connections at once, authenticated or not
	// (default 256). MaxPerRoom bounds the members of a room (default 8),
	// MaxPerIP the connections from one address (default 16; an IPv6 address
	// counts as its /64) and MaxPendingPerIP those of them still
	// authenticating (default 4).
	MaxConns        int
	MaxPerRoom      int
	MaxPerIP        int
	MaxPendingPerIP int
	// MsgRate and MsgBurst bound the messages a connection sends, pings and
	// empty ones included (default 60/s, burst 240); ByteRate and ByteBurst
	// their bytes (default 1 MiB/s, burst 8 MiB). What goes over is dropped.
	MsgRate   float64
	MsgBurst  float64
	ByteRate  float64
	ByteBurst float64
	// ReadBytes bounds the bytes of messages being read, all connections
	// together (default 8 MiB). A message that does not fit is read to the
	// end and dropped.
	ReadBytes int64
	// QueueBytes bounds the bytes waiting to be written, all connections
	// together, a frame for several members counted once (default 16 MiB).
	// ConnQueueBytes and QueueLen bound what waits for one connection
	// (default 4 MiB and 64 messages: the largest Connect frame, in pieces).
	// What does not fit is dropped: delivery is best effort and the devices
	// cope.
	QueueBytes     int64
	ConnQueueBytes int64
	QueueLen       int
	// AuthTimeout is the time to answer the challenge (default 10s).
	// PingEvery is the keepalive period (default 25s) and IdleTimeout how long
	// a connection may stay silent, pongs included (default 75s). FrameTimeout
	// bounds the reading of one message once it started (default 20s).
	// WriteTimeout bounds one write (default 15s).
	AuthTimeout  time.Duration
	PingEvery    time.Duration
	IdleTimeout  time.Duration
	FrameTimeout time.Duration
	WriteTimeout time.Duration
	// TrustProxy takes the client address from CF-Connecting-IP when the
	// connection comes from a loopback address: cloudflared on the same host.
	TrustProxy bool
	Logf       func(format string, args ...any)
}

func (c *Config) defaults() {
	setI := func(v *int, d int) {
		if *v <= 0 {
			*v = d
		}
	}
	setI64 := func(v *int64, d int64) {
		if *v <= 0 {
			*v = d
		}
	}
	setF := func(v *float64, d float64) {
		if *v <= 0 {
			*v = d
		}
	}
	setD := func(v *time.Duration, d time.Duration) {
		if *v <= 0 {
			*v = d
		}
	}
	setI(&c.MaxFrame, DefaultMaxFrame)
	setI(&c.MaxConns, 256)
	setI(&c.MaxPerRoom, 8)
	setI(&c.MaxPerIP, 16)
	setI(&c.MaxPendingPerIP, 4)
	setF(&c.MsgRate, 60)
	setF(&c.MsgBurst, 240)
	setF(&c.ByteRate, 1<<20)
	setF(&c.ByteBurst, 8<<20)
	setI64(&c.ReadBytes, 8<<20)
	setI64(&c.QueueBytes, 16<<20)
	setI64(&c.ConnQueueBytes, 4<<20)
	setI(&c.QueueLen, 64)
	setD(&c.AuthTimeout, 10*time.Second)
	setD(&c.PingEvery, 25*time.Second)
	setD(&c.IdleTimeout, 75*time.Second)
	setD(&c.FrameTimeout, 20*time.Second)
	setD(&c.WriteTimeout, 15*time.Second)
	if c.Logf == nil {
		c.Logf = func(string, ...any) {}
	}
}

// Server is the relay. It is an http.Handler.
type Server struct {
	cfg      Config
	rooms    map[Room]bool // the admitted rooms; nil: all
	upgrader websocket.Upgrader
	inflight atomic.Int64 // bytes queued for writing
	reading  atomic.Int64 // bytes of messages being read

	mu      sync.Mutex
	closed  bool
	conns   int
	perIP   map[string]int
	pending map[string]int
	members map[Room]map[[IDSize]byte]*conn
	all     map[*websocket.Conn]struct{}
	wg      sync.WaitGroup
}

// Stats is a snapshot of a Server.
type Stats struct {
	Conns    int
	Rooms    int
	Inflight int64
	Reading  int64
}

// New builds a relay.
func New(cfg Config) *Server {
	cfg.defaults()
	s := &Server{
		cfg: cfg, perIP: map[string]int{}, pending: map[string]int{},
		members: map[Room]map[[IDSize]byte]*conn{}, all: map[*websocket.Conn]struct{}{},
	}
	if len(cfg.Rooms) > 0 {
		s.rooms = map[Room]bool{}
		for _, k := range cfg.Rooms {
			s.rooms[RoomOf(k)] = true
		}
	}
	s.upgrader = websocket.Upgrader{
		ReadBufferSize: 4096, WriteBufferSize: 4096,
		HandshakeTimeout: 10 * time.Second,
		// Devices are native apps and send no Origin; a browser page would,
		// and has no business here.
		CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "" },
	}
	return s
}

// Stats reports the connections and rooms now.
func (s *Server) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Stats{Conns: s.conns, Rooms: len(s.members), Inflight: s.inflight.Load(), Reading: s.reading.Load()}
}

// Close drops every connection and refuses new ones.
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	for c := range s.all {
		_ = c.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

// ServeHTTP serves Path and HealthPath.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case HealthPath:
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("ok\n"))
	case Path:
		s.serveWS(w, r)
	default:
		http.NotFound(w, r)
	}
}

// clientKey is what the per-address limits count: the address, or its /64
// for IPv6.
func (s *Server) clientKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if s.cfg.TrustProxy && ip != nil && ip.IsLoopback() {
		if h := net.ParseIP(strings.TrimSpace(r.Header.Get("CF-Connecting-IP"))); h != nil {
			ip = h
		}
	}
	if ip == nil {
		return host
	}
	if ip.To4() == nil {
		return ip.Mask(net.CIDRMask(64, 128)).String() + "/64"
	}
	return ip.String()
}

func (s *Server) admit(ip string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.conns >= s.cfg.MaxConns || s.perIP[ip] >= s.cfg.MaxPerIP || s.pending[ip] >= s.cfg.MaxPendingPerIP {
		return false
	}
	s.conns++
	s.perIP[ip]++
	s.pending[ip]++
	return true
}

func (s *Server) release(ip string, pending bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conns--
	if s.perIP[ip]--; s.perIP[ip] <= 0 {
		delete(s.perIP, ip)
	}
	if pending {
		s.donePendingLocked(ip)
	}
}

func (s *Server) donePendingLocked(ip string) {
	if s.pending[ip]--; s.pending[ip] <= 0 {
		delete(s.pending, ip)
	}
}

// payload is a message on its way to one or more connections. Its bytes are
// counted against QueueBytes once, until the last of them has written it.
type payload struct {
	kind int // websocket.TextMessage or BinaryMessage
	b    []byte
	refs atomic.Int32
}

// newPayload charges b to the queue budget, or returns nil when it does not
// fit. The caller holds one reference.
func (s *Server) newPayload(kind int, b []byte) *payload {
	n := int64(len(b))
	if s.inflight.Add(n) > s.cfg.QueueBytes {
		s.inflight.Add(-n)
		return nil
	}
	p := &payload{kind: kind, b: b}
	p.refs.Store(1)
	return p
}

func (s *Server) unref(p *payload) {
	if p.refs.Add(-1) == 0 {
		s.inflight.Add(-int64(len(p.b)))
	}
}

type conn struct {
	s    *Server
	ws   *websocket.Conn
	room Room
	id   [IDSize]byte
	out  chan *payload
	gone chan struct{}
	once sync.Once
	// queued is what waits in out, in bytes.
	queued atomic.Int64
	// closeCode, when set, is sent in the close frame.
	closeCode atomic.Int32

	msgs, bytes bucket
}

func (c *conn) stop(code int) {
	c.once.Do(func() {
		if code != 0 {
			c.closeCode.Store(int32(code))
		}
		close(c.gone)
	})
}

// drain drops what is still queued for c.
func (c *conn) drain() {
	for {
		select {
		case p := <-c.out:
			c.queued.Add(-int64(len(p.b)))
			c.s.unref(p)
		default:
			return
		}
	}
}

func closeWith(ws *websocket.Conn, code int, reason string, timeout time.Duration) {
	_ = ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(timeout))
	_ = ws.Close()
}

func (s *Server) host(r *http.Request) string {
	if s.cfg.Host != "" {
		return s.cfg.Host
	}
	return r.Host
}

func (s *Server) serveWS(w http.ResponseWriter, r *http.Request) {
	ip := s.clientKey(r)
	if !s.admit(ip) {
		http.Error(w, "too many connections", http.StatusTooManyRequests)
		return
	}
	pending := true
	defer func() { s.release(ip, pending) }()
	ws, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = ws.Close()
		return
	}
	s.all[ws] = struct{}{}
	s.wg.Add(1)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.all, ws)
		s.mu.Unlock()
		s.wg.Done()
	}()

	// ---- the challenge ----
	nonce := make([]byte, NonceSize)
	if _, err := rand.Read(nonce); err != nil {
		_ = ws.Close()
		return
	}
	_ = ws.SetWriteDeadline(time.Now().Add(s.cfg.WriteTimeout))
	if ws.WriteJSON(Control{T: TChallenge, V: Version, Nonce: nonce, MaxFrame: s.cfg.MaxFrame}) != nil {
		_ = ws.Close()
		return
	}
	ws.SetReadLimit(1024)
	_ = ws.SetReadDeadline(time.Now().Add(s.cfg.AuthTimeout))
	kind, b, err := ws.ReadMessage()
	if err != nil {
		if ne, ok := err.(net.Error); ok && ne.Timeout() {
			closeWith(ws, CloseAuthTimeout, "auth timeout", time.Second)
			return
		}
		_ = ws.Close()
		return
	}
	var auth Control
	if kind != websocket.TextMessage || json.Unmarshal(b, &auth) != nil {
		closeWith(ws, CloseBadRequest, "auth expected", time.Second)
		return
	}
	room, _, id, ok := VerifyAuth(auth, s.host(r), nonce)
	if !ok {
		closeWith(ws, CloseAuthFailed, "auth failed", time.Second)
		return
	}
	if s.rooms != nil && !s.rooms[room] {
		closeWith(ws, CloseDenied, "room not admitted", time.Second)
		return
	}

	// ---- the room ----
	c := &conn{
		s: s, ws: ws, room: room, id: id,
		out: make(chan *payload, s.cfg.QueueLen), gone: make(chan struct{}),
		msgs:  newBucket(s.cfg.MsgRate, s.cfg.MsgBurst),
		bytes: newBucket(s.cfg.ByteRate, s.cfg.ByteBurst),
	}
	replaced, ok := s.join(c, ip)
	pending = false
	if !ok {
		closeWith(ws, CloseLimit, "room full", time.Second)
		return
	}
	if replaced != nil {
		replaced.stop(CloseReplaced)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		c.writeLoop()
	}()
	c.readLoop()
	// Out of the room first: from then on nothing is queued for c, so what
	// the write loop leaves behind can be dropped for good.
	s.leave(c)
	c.stop(0)
	<-done
	c.drain()
}

// join puts c in its room, queues its "ready" (before anything a member can
// send it) and tells the others.
func (s *Server) join(c *conn, ip string) (replaced *conn, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.donePendingLocked(ip)
	members := s.members[c.room]
	old := members[c.id]
	n := len(members)
	if old != nil {
		n--
	}
	if n >= s.cfg.MaxPerRoom {
		return nil, false
	}
	peers := []string{}
	for id := range members {
		if id != c.id {
			peers = append(peers, hex.EncodeToString(id[:]))
		}
	}
	ready, _ := json.Marshal(Control{T: TReady, Peers: peers})
	if !s.sendLocked([]*conn{c}, websocket.TextMessage, ready) {
		return nil, false
	}
	if members == nil {
		members = map[[IDSize]byte]*conn{}
		s.members[c.room] = members
	}
	members[c.id] = c
	if old == nil {
		note, _ := json.Marshal(Control{T: TJoin, ID: hex.EncodeToString(c.id[:])})
		s.sendLocked(s.othersLocked(c), websocket.TextMessage, note)
	}
	s.cfg.Logf("relay: room %s: +1 member (%d)", c.room, len(members))
	return old, true
}

// leave takes c out of its room, unless a newer connection of the same
// device took its place.
func (s *Server) leave(c *conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	members := s.members[c.room]
	if members[c.id] != c {
		return
	}
	delete(members, c.id)
	if len(members) == 0 {
		delete(s.members, c.room)
	}
	note, _ := json.Marshal(Control{T: TLeave, ID: hex.EncodeToString(c.id[:])})
	s.sendLocked(s.othersLocked(c), websocket.TextMessage, note)
	s.cfg.Logf("relay: room %s: -1 member (%d)", c.room, len(members))
}

func (s *Server) othersLocked(c *conn) []*conn {
	var out []*conn
	for id, m := range s.members[c.room] {
		if id != c.id {
			out = append(out, m)
		}
	}
	return out
}

// sendLocked queues one message for several connections, its bytes counted
// once. It reports whether at least one took it.
func (s *Server) sendLocked(to []*conn, kind int, b []byte) bool {
	if len(to) == 0 {
		return false
	}
	p := s.newPayload(kind, b)
	if p == nil {
		return false
	}
	any := false
	for _, c := range to {
		if c.enqueue(p) {
			any = true
		}
	}
	s.unref(p)
	return any
}

// enqueue queues p for c, or drops it when c is gone or behind. Called with
// s.mu held.
func (c *conn) enqueue(p *payload) bool {
	select {
	case <-c.gone:
		return false
	default:
	}
	n := int64(len(p.b))
	if c.queued.Add(n) > c.s.cfg.ConnQueueBytes {
		c.queued.Add(-n)
		return false
	}
	p.refs.Add(1)
	select {
	case c.out <- p:
		return true
	default:
		c.queued.Add(-n)
		p.refs.Add(-1) // the caller still holds one: never the last
		return false
	}
}

var errOverBudget = errors.New("relay: over the read budget")

// readFrame reads the rest of a binary message into memory charged to the
// read budget. Over the budget it reads the message to its end and drops it.
// The caller gives back what it returns charged (s.reading.Add(-n)).
func (c *conn) readFrame(r io.Reader) (b []byte, charged int64, err error) {
	s := c.s
	const step = 16 << 10
	for {
		if len(b) == cap(b) {
			if s.reading.Add(step) > s.cfg.ReadBytes {
				s.reading.Add(-step)
				if _, err := io.Copy(io.Discard, r); err != nil {
					return nil, charged, err
				}
				return nil, charged, errOverBudget
			}
			charged += step
			nb := make([]byte, len(b), cap(b)+step)
			copy(nb, b)
			b = nb
		}
		n, err := r.Read(b[len(b):cap(b)])
		b = b[:len(b)+n]
		if err == io.EOF {
			return b, charged, nil
		}
		if err != nil {
			return nil, charged, err
		}
	}
}

func (c *conn) readLoop() {
	s := c.s
	c.ws.SetReadLimit(int64(s.cfg.MaxFrame))
	alive := func() { _ = c.ws.SetReadDeadline(time.Now().Add(s.cfg.IdleTimeout)) }
	alive()
	c.ws.SetPongHandler(func(string) error {
		c.msgs.take(time.Now(), 1)
		alive()
		return nil
	})
	c.ws.SetPingHandler(func(data string) error {
		alive()
		if !c.msgs.take(time.Now(), 1) {
			return nil // over the rate: not answered
		}
		_ = c.ws.WriteControl(websocket.PongMessage, []byte(data), time.Now().Add(time.Second))
		return nil
	})
	for {
		kind, r, err := c.ws.NextReader()
		if err != nil {
			return // over MaxFrame included: the library closed with 1009
		}
		if kind != websocket.BinaryMessage {
			c.stop(CloseBadRequest)
			return
		}
		_ = c.ws.SetReadDeadline(time.Now().Add(s.cfg.FrameTimeout))
		b, charged, err := c.readFrame(r)
		if err != nil && err != errOverBudget {
			s.reading.Add(-charged)
			return
		}
		alive()
		now := time.Now()
		okRate := c.msgs.take(now, 1) && c.bytes.take(now, float64(len(b)))
		if err == nil && okRate && len(b) > AddrSize {
			c.route(b)
		}
		s.reading.Add(-charged)
	}
}

// route sends b (to(8) || frame) on, the prefix rewritten in place to the
// sender.
func (c *conn) route(b []byte) {
	s := c.s
	var to [IDSize]byte
	copy(to[:], b)
	copy(b, c.id[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	members := s.members[c.room]
	if members[c.id] != c {
		return // replaced meanwhile
	}
	if to == ([IDSize]byte{}) {
		s.sendLocked(s.othersLocked(c), websocket.BinaryMessage, b)
	} else if peer := members[to]; peer != nil && to != c.id {
		s.sendLocked([]*conn{peer}, websocket.BinaryMessage, b)
	}
}

func (c *conn) writeLoop() {
	s := c.s
	ping := time.NewTicker(s.cfg.PingEvery)
	defer ping.Stop()
	defer c.drain()
	defer c.stop(0) // a write that failed ends the connection: nothing more is queued
	for {
		select {
		case <-c.gone:
			code := int(c.closeCode.Load())
			if code == 0 {
				code = websocket.CloseNormalClosure
			}
			closeWith(c.ws, code, "", time.Second)
			return
		case p := <-c.out:
			_ = c.ws.SetWriteDeadline(time.Now().Add(s.cfg.WriteTimeout))
			err := c.ws.WriteMessage(p.kind, p.b)
			c.queued.Add(-int64(len(p.b)))
			s.unref(p)
			if err != nil {
				_ = c.ws.Close()
				return
			}
		case <-ping.C:
			if c.ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(s.cfg.WriteTimeout)) != nil {
				_ = c.ws.Close()
				return
			}
		}
	}
}

// bucket is a token bucket. Only its connection's read goroutine uses it.
type bucket struct {
	rate, burst, tokens float64
	last                time.Time
}

func newBucket(rate, burst float64) bucket {
	return bucket{rate: rate, burst: burst, tokens: burst}
}

func (b *bucket) take(now time.Time, n float64) bool {
	if !b.last.IsZero() {
		b.tokens += now.Sub(b.last).Seconds() * b.rate
		if b.tokens > b.burst {
			b.tokens = b.burst
		}
	}
	b.last = now
	if n > b.tokens {
		return false
	}
	b.tokens -= n
	return true
}

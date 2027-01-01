package connect

// The relay transport: Connect between devices on different networks.
//
// A device opens one WebSocket to the relay (cmd/odrelay, internal/relay),
// proves it belongs to its group by signing the relay's challenge with an
// Ed25519 key derived from the group secret, and from then on exchanges the
// same sealed frames as on the LAN. The relay learns the group's relay public
// key, the device ids and the frame sizes; it cannot read, forge or replay a
// frame (crypto.go), and it cannot sign, so it cannot let anybody else in.
//
// The relay is a second path next to the LAN, never a replacement: withRelay
// sends a directed frame over the LAN when the peer was heard there lately,
// and over the relay otherwise; a frame for everybody goes over the LAN and,
// when a member of the relay room was not heard on the LAN lately, over the
// relay as well. A frame that arrives twice is dropped by the replay window.
// Pairing is not carried: a device must already hold the group secret.

import (
	"context"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/relay"
)

// RelayOptions turns the relay path on for a Node (Config.Relay).
type RelayOptions struct {
	// URL is the relay ("connect.example.com", "wss://host/v1"). It is read
	// at every connection attempt and every few seconds while connected, so a
	// change applies without a restart; "" keeps the relay off.
	URL func() string
	// OnStatus is told every time the relay connection changes. It is called
	// from the transport's goroutine and must not block.
	OnStatus func(RelayStatus)
}

// Relay connection states (RelayStatus.State).
const (
	RelayOff        = "off"
	RelayConnecting = "connecting"
	RelayConnected  = "connected"
	RelayError      = "error"
)

// RelayStatus is the state of the relay connection.
type RelayStatus struct {
	State string `json:"state"`
	// Peers is how many other devices of the group are on the relay now.
	Peers int `json:"peers"`
	// Error is a short reason when State is RelayError: "url", "dial",
	// "auth", "denied" (the relay admits other groups only), "full",
	// "closed", "replaced".
	Error string `json:"error,omitempty"`
}

const (
	relayHandshakeTimeout = 15 * time.Second
	relayIdleTimeout      = 75 * time.Second
	relayWriteTimeout     = 15 * time.Second
	relayOutQueue         = 128 // pieces: a 4 MiB frame is 32 of them
	// relayMaxRoster bounds the devices this device keeps track of on the
	// relay; a group has far fewer.
	relayMaxRoster = 64
	// relayPieceHeader is id(4) | total(4) | offset(4), after to/from.
	relayPieceHeader = 12
	// relayReassemblyMax bounds the bytes of frames being put back together,
	// all senders together.
	relayReassemblyMax = 8 << 20
	relayURLCheck      = 5 * time.Second
	relayBackoffMin    = time.Second
	relayBackoffMax    = time.Minute
)

// relayLANFresh is how recently a peer must have been heard on the LAN for
// frames to it to skip the relay. Devices speak at least every IdleEvery.
// A variable for tests.
var relayLANFresh = 25 * time.Second

// A Node's redial of a device reached over the relay probes the relay
// socket: a WebSocket ping that must be answered within relayProbeTimeout,
// or the socket is taken for dead and replaced at once. At most one probe per
// relayProbeEvery, so a peer that stays quiet cannot cause a reconnect loop;
// a reconnect that fails falls back to the usual backoff. Variables for tests.
var (
	relayProbeEvery   = 10 * time.Second
	relayProbeTimeout = 5 * time.Second
)

// RelayKey derives the group's relay key from the group secret K:
// HKDF-SHA256(K, salt "opendeezer-connect-v2", info "relay-auth") is the
// Ed25519 seed. Its public key names the group's room on the relay.
func RelayKey(secret []byte) (ed25519.PrivateKey, error) {
	if len(secret) != SecretSize {
		return nil, ErrSecret
	}
	seed, err := hkdf.Key(sha256.New, secret, []byte(hkdfSalt), "relay-auth", ed25519.SeedSize)
	if err != nil {
		return nil, err
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// RelayRoomKey is the public key of the group's room on a relay (hex), what
// the relay's list of admitted rooms holds. It is not secret.
func RelayRoomKey(secret []byte) (string, error) {
	k, err := RelayKey(secret)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(k.Public().(ed25519.PublicKey)), nil
}

// localHost reports whether host is this machine or on a private network:
// the only places plain ws:// is accepted for.
func localHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast())
}

// NormalizeRelayURL turns what the owner typed into the relay's WebSocket
// URL: wss:// when no scheme is given, https/http mapped to wss/ws, path
// relay.Path when none. Plain ws:// is refused but for a local host. ""
// stays "".
func NormalizeRelayURL(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	if !strings.Contains(s, "://") {
		s = "wss://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("connect: invalid relay address")
	}
	switch strings.ToLower(u.Scheme) {
	case "wss", "https":
		u.Scheme = "wss"
	case "ws", "http":
		if !localHost(u.Hostname()) {
			return "", errors.New("connect: a relay on the internet needs wss://")
		}
		u.Scheme = "ws"
	default:
		return "", errors.New("connect: invalid relay address")
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = relay.Path
	}
	return u.String(), nil
}

// RelayTransport is the Transport over a relay.
type RelayTransport struct {
	key      ed25519.PrivateKey
	self     DeviceID
	url      func() string
	onStatus func(RelayStatus)
	logf     func(string, ...any)
	dialer   *websocket.Dialer

	hooks  Hooks
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	probing atomic.Bool // a probe is waiting for its pong
	// dlMu orders the read deadlines a probe and the read loop set.
	dlMu sync.Mutex

	mu        sync.Mutex
	lastProbe time.Time
	piece     int    // the largest piece of a frame the relay takes
	frameID   uint32 // numbers the frames cut in pieces
	ws        *websocket.Conn
	out       chan []byte
	roster    map[DeviceID]bool
	status    RelayStatus
}

// NewRelayTransport builds the relay path of one device of a group. Nothing
// is opened before Start.
func NewRelayTransport(opts RelayOptions, key ed25519.PrivateKey, self DeviceID, logf func(string, ...any)) *RelayTransport {
	if opts.URL == nil {
		opts.URL = func() string { return "" }
	}
	if opts.OnStatus == nil {
		opts.OnStatus = func(RelayStatus) {}
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &RelayTransport{
		key: key, self: self, url: opts.URL, onStatus: opts.OnStatus, logf: logf,
		dialer: &websocket.Dialer{
			Proxy: http.ProxyFromEnvironment, HandshakeTimeout: relayHandshakeTimeout,
			ReadBufferSize: 4096, WriteBufferSize: 4096,
		},
		ctx: ctx, cancel: cancel, status: RelayStatus{State: RelayOff},
	}
}

// Start runs the connection loop. It does not wait for the relay.
func (r *RelayTransport) Start(h Hooks) error {
	r.hooks = h
	r.wg.Add(1)
	go r.run()
	return nil
}

// Close drops the connection and stops the loop.
func (r *RelayTransport) Close() error {
	r.cancel()
	r.mu.Lock()
	if r.ws != nil {
		_ = r.ws.Close()
	}
	r.mu.Unlock()
	r.wg.Wait()
	r.setStatus(RelayStatus{State: RelayOff})
	return nil
}

// Status is the state of the connection now.
func (r *RelayTransport) Status() RelayStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

// Has reports whether device id is on the relay now.
func (r *RelayTransport) Has(id DeviceID) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.roster[id]
}

// members lists the devices on the relay now.
func (r *RelayTransport) members() []DeviceID {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]DeviceID, 0, len(r.roster))
	for id := range r.roster {
		out = append(out, id)
	}
	return out
}

// Redial implements Redialer. drop asks for the link to id to be checked:
// when id is on the relay, the socket is probed (see relayProbeEvery) and
// replaced only if the relay does not answer. Without drop it does nothing:
// the connection loop already reconnects, with its backoff.
func (r *RelayTransport) Redial(id DeviceID, drop bool) {
	if !drop {
		return
	}
	r.mu.Lock()
	ws := r.ws
	if ws == nil || !r.roster[id] || time.Since(r.lastProbe) < relayProbeEvery || r.probing.Load() {
		r.mu.Unlock()
		return
	}
	r.lastProbe = time.Now()
	r.probing.Store(true)
	r.mu.Unlock()
	deadline := time.Now().Add(relayProbeTimeout)
	r.dlMu.Lock()
	if r.probing.Load() { // not answered by something that arrived meanwhile
		_ = ws.SetReadDeadline(deadline)
	}
	r.dlMu.Unlock()
	if ws.WriteControl(websocket.PingMessage, nil, deadline) != nil {
		_ = ws.Close()
	}
}

// Send queues a frame for one device of the room, or for all of them when to
// is zero. A full queue drops the frame.
func (r *RelayTransport) Send(to DeviceID, frame []byte) error {
	if len(frame) > MaxMessageSize+Overhead {
		return errors.New("connect: frame too large")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ws == nil || (!to.IsZero() && !r.roster[to]) {
		return ErrUnreachable
	}
	// Cut in pieces the relay takes; all of them are queued, or none.
	piece := r.piece
	n := (len(frame) + piece - 1) / piece
	if n == 0 {
		n = 1
	}
	if len(r.out)+n > cap(r.out) {
		return nil // behind: dropped, as a full LAN queue does
	}
	r.frameID++
	for off := 0; off < len(frame) || off == 0; off += piece {
		end := min(off+piece, len(frame))
		msg := make([]byte, relay.AddrSize+relayPieceHeader+end-off)
		copy(msg, to[:])
		h := msg[relay.AddrSize:]
		binary.BigEndian.PutUint32(h[0:], r.frameID)
		binary.BigEndian.PutUint32(h[4:], uint32(len(frame)))
		binary.BigEndian.PutUint32(h[8:], uint32(off))
		copy(h[relayPieceHeader:], frame[off:end])
		r.out <- msg
		if end == len(frame) {
			break
		}
	}
	return nil
}

// reassembly puts the pieces of frames back together, per sender. Only the
// read loop of one session uses it.
type reassembly struct {
	parts map[DeviceID]*partial
	bytes int
}

type partial struct {
	id    uint32
	total int
	buf   []byte
}

// add takes one piece (id | total | offset | data) from a sender and returns
// the whole frame once it is complete. Pieces of a frame arrive in order on
// one connection; a gap, a lost piece or a piece that does not fit drops the
// frame.
func (ra *reassembly) add(from DeviceID, p []byte) []byte {
	if len(p) < relayPieceHeader {
		return nil
	}
	id := binary.BigEndian.Uint32(p[0:])
	total := int(binary.BigEndian.Uint32(p[4:]))
	off := int(binary.BigEndian.Uint32(p[8:]))
	data := p[relayPieceHeader:]
	if total > MaxMessageSize+Overhead || off+len(data) > total {
		return nil
	}
	cur := ra.parts[from]
	if off == 0 {
		ra.drop(from)
		if len(data) == total {
			return data // in one piece
		}
		if len(ra.parts) >= relayMaxRoster {
			return nil
		}
		cur = &partial{id: id, total: total}
		ra.parts[from] = cur
	} else if cur == nil || cur.id != id || cur.total != total || off != len(cur.buf) {
		ra.drop(from)
		return nil
	}
	if ra.bytes+len(data) > relayReassemblyMax {
		ra.drop(from)
		return nil
	}
	cur.buf = append(cur.buf, data...)
	ra.bytes += len(data)
	if len(cur.buf) < total {
		return nil
	}
	frame := cur.buf
	ra.drop(from)
	return frame
}

func (ra *reassembly) drop(from DeviceID) {
	if cur := ra.parts[from]; cur != nil {
		ra.bytes -= len(cur.buf)
		delete(ra.parts, from)
	}
}

func (r *RelayTransport) setStatus(st RelayStatus) {
	r.mu.Lock()
	same := r.status == st
	r.status = st
	r.mu.Unlock()
	if !same {
		r.onStatus(st)
	}
}

func (r *RelayTransport) sleep(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-r.ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (r *RelayTransport) run() {
	defer r.wg.Done()
	backoff := relayBackoffMin
	for r.ctx.Err() == nil {
		u, err := NormalizeRelayURL(r.url())
		if err != nil {
			r.setStatus(RelayStatus{State: RelayError, Error: "url"})
			if !r.sleep(relayURLCheck) {
				return
			}
			continue
		}
		if u == "" {
			r.setStatus(RelayStatus{State: RelayOff})
			backoff = relayBackoffMin
			if !r.sleep(relayURLCheck) {
				return
			}
			continue
		}
		r.setStatus(RelayStatus{State: RelayConnecting})
		began := time.Now()
		reason := r.session(u)
		if r.ctx.Err() != nil {
			return
		}
		if reason == "" { // the address changed, or a probe found the socket dead: at once
			backoff = relayBackoffMin
			continue
		}
		r.setStatus(RelayStatus{State: RelayError, Error: reason})
		if time.Since(began) > time.Minute {
			backoff = relayBackoffMin
		}
		wait := backoff/2 + rand.N(backoff/2+1)
		if backoff *= 2; backoff > relayBackoffMax {
			backoff = relayBackoffMax
		}
		if !r.sleep(wait) {
			return
		}
	}
}

// session runs one connection to u until it ends, and says why ("" when it
// was closed because the address changed).
func (r *RelayTransport) session(u string) string {
	ctx, cancel := context.WithTimeout(r.ctx, relayHandshakeTimeout)
	ws, _, err := r.dialer.DialContext(ctx, u, nil)
	cancel()
	if err != nil {
		r.logf("connect: relay: could not connect: %v", redactDialErr(err))
		return "dial"
	}
	defer func() { _ = ws.Close() }()
	stopWatch := context.AfterFunc(r.ctx, func() { _ = ws.Close() })
	defer stopWatch()

	// ---- the challenge ----
	_ = ws.SetReadDeadline(time.Now().Add(relayHandshakeTimeout))
	ws.SetReadLimit(4096)
	var ch relay.Control
	if err := ws.ReadJSON(&ch); err != nil || ch.T != relay.TChallenge || ch.V != relay.Version || len(ch.Nonce) != relay.NonceSize {
		return "dial"
	}
	_ = ws.SetWriteDeadline(time.Now().Add(relayWriteTimeout))
	pu, _ := url.Parse(u)
	if err := ws.WriteJSON(relay.SignAuth(r.key, relay.HostName(pu.Host), ch.Nonce, r.self)); err != nil {
		return "dial"
	}
	var ready relay.Control
	if err := ws.ReadJSON(&ready); err != nil || ready.T != relay.TReady {
		var ce *websocket.CloseError
		if errors.As(err, &ce) {
			switch ce.Code {
			case relay.CloseAuthFailed:
				r.logf("connect: relay: the relay refused this device's proof")
				return "auth"
			case relay.CloseDenied:
				r.logf("connect: relay: the relay does not admit this group")
				return "denied"
			case relay.CloseLimit:
				return "full"
			}
		}
		return "dial"
	}

	// ---- connected ----
	roster := map[DeviceID]bool{}
	for _, s := range ready.Peers {
		if id, ok := ParseDeviceID(s); ok && id != r.self && len(roster) < relayMaxRoster {
			roster[id] = true
		}
	}
	piece := relay.ChunkSize
	if room := ch.MaxFrame - relay.AddrSize - relayPieceHeader; room > 0 && room < piece {
		piece = room
	}
	if piece < 1024 {
		return "dial" // not a relay this client can use
	}
	out := make(chan []byte, relayOutQueue)
	r.mu.Lock()
	r.ws, r.out, r.roster, r.piece = ws, out, roster, piece
	r.mu.Unlock()
	r.logf("connect: relay: connected (%d other devices)", len(roster))
	r.setStatus(RelayStatus{State: RelayConnected, Peers: len(roster)})
	defer func() {
		r.mu.Lock()
		r.ws, r.out, r.roster = nil, nil, nil
		r.mu.Unlock()
	}()

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { // writer
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			case m := <-out:
				_ = ws.SetWriteDeadline(time.Now().Add(relayWriteTimeout))
				if ws.WriteMessage(websocket.BinaryMessage, m) != nil {
					_ = ws.Close()
					return
				}
			}
		}
	}()
	changed := make(chan struct{})
	go func() { // the address
		defer wg.Done()
		t := time.NewTicker(relayURLCheck)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if now, _ := NormalizeRelayURL(r.url()); now != u {
					close(changed)
					_ = ws.Close()
					return
				}
			}
		}
	}()
	defer func() {
		close(done)
		_ = ws.Close()
		wg.Wait()
	}()

	if g := r.hooks.Greeting; g != nil {
		if f := g(); f != nil && len(roster) > 0 {
			_ = r.Send(DeviceID{}, f)
		}
	}

	// What another device sends is at most one piece of relay.ChunkSize.
	ws.SetReadLimit(int64(relay.AddrSize + relayPieceHeader + relay.ChunkSize))
	ra := &reassembly{parts: map[DeviceID]*partial{}}
	alive := func() {
		r.dlMu.Lock()
		r.probing.Store(false) // anything from the relay answers a probe
		_ = ws.SetReadDeadline(time.Now().Add(relayIdleTimeout))
		r.dlMu.Unlock()
	}
	alive()
	ws.SetPongHandler(func(string) error { alive(); return nil })
	ws.SetPingHandler(func(data string) error {
		alive()
		_ = ws.WriteControl(websocket.PongMessage, []byte(data), time.Now().Add(relayWriteTimeout))
		return nil
	})
	for {
		kind, b, err := ws.ReadMessage()
		if err != nil {
			select {
			case <-changed:
				return ""
			default:
			}
			if r.probing.Swap(false) {
				r.logf("connect: relay: the relay did not answer a probe, reconnecting")
				return ""
			}
			var ce *websocket.CloseError
			if errors.As(err, &ce) && ce.Code == relay.CloseReplaced {
				return "replaced"
			}
			return "closed"
		}
		alive()
		switch kind {
		case websocket.TextMessage:
			r.control(b)
		case websocket.BinaryMessage:
			if len(b) <= relay.AddrSize {
				continue
			}
			var from DeviceID
			copy(from[:], b)
			if frame := ra.add(from, b[relay.AddrSize:]); frame != nil {
				r.hooks.Receive(frame, relayLink{})
			}
		}
	}
}

// control handles a join or leave of the room.
func (r *RelayTransport) control(b []byte) {
	var c relay.Control
	if json.Unmarshal(b, &c) != nil {
		return
	}
	id, ok := ParseDeviceID(c.ID)
	if !ok || id == r.self {
		return
	}
	r.mu.Lock()
	if r.roster == nil {
		r.mu.Unlock()
		return
	}
	switch c.T {
	case relay.TJoin:
		if len(r.roster) >= relayMaxRoster {
			r.mu.Unlock()
			return
		}
		r.roster[id] = true
	case relay.TLeave:
		delete(r.roster, id)
	default:
		r.mu.Unlock()
		return
	}
	n := len(r.roster)
	r.mu.Unlock()
	r.setStatus(RelayStatus{State: RelayConnected, Peers: n})
	if c.T == relay.TJoin && r.hooks.Greeting != nil {
		if f := r.hooks.Greeting(); f != nil {
			_ = r.Send(id, f)
		}
	}
}

// relayLink is the link of every frame from the relay. The relay routes by
// the device ids it authenticated, so there is nothing to pin.
type relayLink struct{}

func (relayLink) Trust(DeviceID) {}

// redactDialErr keeps a dial error loggable: the URL carries no secret, but
// a proxy URL from the environment might.
func redactDialErr(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Op + ": " + ue.Err.Error()
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return "network error"
	}
	return err.Error()
}

// ---- LAN + relay ----

// withRelay is the transport of a Node with a relay: the LAN first, the
// relay for the devices the LAN does not reach.
type withRelay struct {
	lan   Transport
	relay *RelayTransport

	mu      sync.Mutex
	lanSeen map[DeviceID]time.Time
}

// withRelayDG is withRelay over a transport that carries enrolment
// datagrams: pairing stays on the LAN.
type withRelayDG struct {
	*withRelay
	dg datagramTransport
}

func (d *withRelayDG) SetDatagramHandler(fn func(b []byte, from *net.UDPAddr)) {
	d.dg.SetDatagramHandler(fn)
}
func (d *withRelayDG) Announce(b []byte)                  { d.dg.Announce(b) }
func (d *withRelayDG) SendTo(addr *net.UDPAddr, b []byte) { d.dg.SendTo(addr, b) }

// attachRelay adds the relay path to tr when the Node has one configured.
func attachRelay(tr Transport, opts *RelayOptions, secret []byte, self DeviceID, logf func(string, ...any)) Transport {
	if opts == nil || opts.URL == nil {
		return tr
	}
	key, err := RelayKey(secret)
	if err != nil {
		return tr
	}
	w := &withRelay{lan: tr, relay: NewRelayTransport(*opts, key, self, logf), lanSeen: map[DeviceID]time.Time{}}
	if dg, ok := tr.(datagramTransport); ok {
		return &withRelayDG{withRelay: w, dg: dg}
	}
	return w
}

func (w *withRelay) Start(h Hooks) error {
	lanHooks := Hooks{
		Receive:  func(frame []byte, l Link) { h.Receive(frame, lanLink{l, w}) },
		Greeting: h.Greeting,
	}
	if err := w.lan.Start(lanHooks); err != nil {
		return err
	}
	return w.relay.Start(h)
}

func (w *withRelay) Close() error {
	err := w.lan.Close()
	_ = w.relay.Close()
	return err
}

func (w *withRelay) heardOnLAN(id DeviceID) {
	w.mu.Lock()
	if len(w.lanSeen) >= 256 {
		w.lanSeen = map[DeviceID]time.Time{}
	}
	w.lanSeen[id] = time.Now()
	w.mu.Unlock()
}

func (w *withRelay) lanFresh(id DeviceID) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	t, ok := w.lanSeen[id]
	return ok && time.Since(t) < relayLANFresh
}

func (w *withRelay) Send(to DeviceID, frame []byte) error {
	if to.IsZero() {
		lanErr := w.lan.Send(to, frame)
		for _, id := range w.relay.members() {
			if !w.lanFresh(id) {
				if w.relay.Send(to, frame) == nil {
					return nil
				}
				break
			}
		}
		return lanErr
	}
	lanErr := w.lan.Send(to, frame)
	if lanErr == nil && w.lanFresh(to) {
		return nil
	}
	if w.relay.Has(to) && w.relay.Send(to, frame) == nil {
		return nil
	}
	return lanErr
}

// Redial passes a Node's redial to the LAN (Redialer, transport.go).
func (w *withRelay) Redial(id DeviceID, drop bool) {
	if r, ok := w.lan.(Redialer); ok {
		r.Redial(id, drop)
	}
	if !w.lanFresh(id) {
		w.relay.Redial(id, drop)
	}
}

// RelayStatus is the state of the relay path.
func (w *withRelay) RelayStatus() RelayStatus { return w.relay.Status() }

// lanLink notes which devices the LAN reaches.
type lanLink struct {
	Link
	w *withRelay
}

func (l lanLink) Trust(id DeviceID) {
	l.Link.Trust(id)
	l.w.heardOnLAN(id)
}

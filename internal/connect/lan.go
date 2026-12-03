package connect

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"time"

	"golang.org/x/net/ipv4"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/discovery"
)

// The LAN transport.
//
// Finding each other: every few seconds a device sends a 31-byte beacon,
//
//	"ODC2B" room(16) sender(8) tcpPort(2)
//
// to the OpenDeezer multicast group (239.255.42.99) on UDP port 7656, to the
// broadcast address of each interface (for networks that filter multicast)
// and to the hosts of peers.txt. A beacon says "a member of this room listens
// on TCP port N at the address this came from" and nothing else: no name, no
// account. It is not authenticated and does not need to be, because all it
// leads to is a TCP connection on which every frame is sealed.
//
// Talking: one TCP connection per pair of devices, on a port the system
// picks, carrying frames as a 4-byte big-endian length and the frame. The
// first frame of a connection must authenticate (Link.Trust) or the
// connection is closed. Only addresses that cannot be on the open internet
// (private, link-local, loopback, 100.64/10) are listened to or dialled.
//
// Nothing here is open while the owner has Connect switched off (it is on by
// default for a signed-in user): the UDP port and the TCP listener exist
// exactly as long as the transport is started.

const (
	// DefaultUDPPort is the rendezvous port: one above the legacy discovery
	// port, so the two never read each other's datagrams.
	DefaultUDPPort = 7656

	beaconMagic = "ODC2B"
	enrolMagic  = "ODC2E"
	beaconSize  = len(beaconMagic) + RoomSize + IDSize + 2
	maxDatagram = 1400

	lanMaxConns        = 32
	lanMaxPendingIn    = 8
	lanFirstFrameLimit = 64 << 10
	lanDialTimeout     = 3 * time.Second
	lanWriteTimeout    = 10 * time.Second
	lanFirstFrameWait  = 10 * time.Second
	lanIdleTimeout     = 30 * time.Second
	lanOutQueue        = 64
	// lanDialGrace is how long the device with the higher id waits for the
	// other one to dial before it dials itself, so that a pair usually ends
	// up with one connection.
	lanDialGrace = 3 * time.Second
	lanRedial    = 5 * time.Second
	// lanUrgentFor is how long after a Redial the beacons of that device are
	// dialled at once, whatever the ids and the back-off.
	lanUrgentFor = 30 * time.Second
	lanMaxAddrs  = 64
)

// LANConfig tunes the LAN transport. The zero value is what the app uses.
type LANConfig struct {
	// ListenUDP is the rendezvous socket, default ":7656". ListenTCP is the
	// frame listener, default ":0" (a port the system picks).
	ListenUDP string
	ListenTCP string
	// Announce, when not nil, replaces the multicast group and the broadcast
	// addresses as the places beacons go to ("host:port"). Tests use it to
	// stay on loopback.
	Announce []string
	// Peers are extra hosts beacons are sent to directly ("host" or
	// "host:port"), for networks that carry neither multicast nor broadcast.
	Peers []string
	// BeaconEvery is the beacon period, default 5s.
	BeaconEvery time.Duration
	Logf        func(format string, args ...any)
}

// LAN is the local-network Transport. It also carries the datagrams of an
// enrolment (Datagrams), which happen before there is a shared key.
type LAN struct {
	cfg  LANConfig
	room [RoomSize]byte
	self DeviceID

	hooks      Hooks
	onDatagram func(b []byte, from *net.UDPAddr)

	sendMu sync.Mutex // the multicast interface of uc is switched per send

	mu        sync.Mutex
	started   bool
	closed    bool
	mc, uc    *net.UDPConn
	ln        net.Listener
	udpPort   int
	conns     []*lanConn
	pendingIn int
	dialing   map[DeviceID]bool
	firstSeen map[DeviceID]time.Time
	nextDial  map[DeviceID]time.Time
	// lastAddr is where each device's beacon said it listens, for Redial;
	// urgent holds the devices a Redial asked for.
	lastAddr map[DeviceID]*net.TCPAddr
	urgent   map[DeviceID]time.Time
	done     chan struct{}
	wg        sync.WaitGroup
}

// NewLAN builds the transport for one room. Nothing is opened before Start.
func NewLAN(cfg LANConfig, room [RoomSize]byte, self DeviceID) *LAN {
	if cfg.ListenUDP == "" {
		cfg.ListenUDP = ":" + strconv.Itoa(DefaultUDPPort)
	}
	if cfg.ListenTCP == "" {
		cfg.ListenTCP = ":0"
	}
	if cfg.BeaconEvery <= 0 {
		cfg.BeaconEvery = 5 * time.Second
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	return &LAN{
		cfg: cfg, room: room, self: self,
		dialing: map[DeviceID]bool{}, firstSeen: map[DeviceID]time.Time{}, nextDial: map[DeviceID]time.Time{},
		lastAddr: map[DeviceID]*net.TCPAddr{}, urgent: map[DeviceID]time.Time{},
		done: make(chan struct{}),
	}
}

// Datagrams is the side channel an enrolment uses: small datagrams to
// everybody nearby or to one address, outside any room.
type Datagrams interface {
	Announce(b []byte)
	SendTo(addr *net.UDPAddr, b []byte)
}

// SetDatagramHandler sets who gets enrolment datagrams. Call before Start.
func (l *LAN) SetDatagramHandler(fn func(b []byte, from *net.UDPAddr)) { l.onDatagram = fn }

// Start opens the sockets and begins to beacon.
func (l *LAN) Start(h Hooks) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.started || l.closed {
		return errors.New("connect: transport already used")
	}
	l.hooks = h

	ln, err := net.Listen("tcp4", l.cfg.ListenTCP)
	if err != nil {
		return err
	}
	lc := net.ListenConfig{Control: discovery.Broadcast}
	pc, err := lc.ListenPacket(context.Background(), "udp4", ":0")
	if err != nil {
		_ = ln.Close()
		return err
	}
	l.ln, l.uc = ln, pc.(*net.UDPConn)

	// The shared rendezvous port. Without it this device is not told about
	// the others, but they still hear its beacons and dial in, so a failure
	// here is not fatal.
	_, portStr, _ := net.SplitHostPort(l.cfg.ListenUDP)
	l.udpPort, _ = strconv.Atoi(portStr)
	rc := net.ListenConfig{Control: discovery.ReusePort}
	if pc, err := rc.ListenPacket(context.Background(), "udp4", l.cfg.ListenUDP); err != nil {
		l.cfg.Logf("connect: UDP %s: %v", l.cfg.ListenUDP, err)
	} else {
		l.mc = pc.(*net.UDPConn)
		if l.udpPort == 0 {
			l.udpPort = l.mc.LocalAddr().(*net.UDPAddr).Port
		}
		l.joinGroups()
		l.wg.Add(1)
		go l.readUDP(l.mc)
	}
	l.started = true
	l.wg.Add(3)
	go l.readUDP(l.uc)
	go l.acceptLoop()
	go l.beaconLoop()
	return nil
}

// UDPPort is the rendezvous port in use (tests bind port 0).
func (l *LAN) UDPPort() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.udpPort
}

func (l *LAN) joinGroups() {
	if l.cfg.Announce != nil || l.mc == nil {
		return
	}
	p := ipv4.NewPacketConn(l.mc)
	group := &net.UDPAddr{IP: discovery.GroupIP()}
	for _, ifi := range discovery.MulticastInterfaces() {
		_ = p.JoinGroup(&ifi, group) // already joined is an error, and fine
	}
}

// Close stops everything and waits for the goroutines.
func (l *LAN) Close() error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	l.closed = true
	close(l.done)
	if l.ln != nil {
		_ = l.ln.Close()
	}
	if l.mc != nil {
		_ = l.mc.Close()
	}
	if l.uc != nil {
		_ = l.uc.Close()
	}
	conns := append([]*lanConn(nil), l.conns...)
	l.mu.Unlock()
	for _, c := range conns {
		c.close()
	}
	l.wg.Wait()
	return nil
}

// ---- datagrams ----

func (l *LAN) tcpPort() int {
	if ta, ok := l.ln.Addr().(*net.TCPAddr); ok {
		return ta.Port
	}
	return 0
}

func (l *LAN) beaconLoop() {
	defer l.wg.Done()
	b := make([]byte, 0, beaconSize)
	b = append(b, beaconMagic...)
	b = append(b, l.room[:]...)
	b = append(b, l.self[:]...)
	b = binary.BigEndian.AppendUint16(b, uint16(l.tcpPort()))

	// A few quick ones first: opening the app should find the others at once.
	delays := []time.Duration{0, 400 * time.Millisecond, 1200 * time.Millisecond}
	rejoin := time.Now()
	for i := 0; ; i++ {
		d := l.cfg.BeaconEvery
		if i < len(delays) {
			d = delays[i]
		}
		select {
		case <-l.done:
			return
		case <-time.After(d):
		}
		if time.Since(rejoin) > 30*time.Second { // interfaces come and go
			rejoin = time.Now()
			l.joinGroups()
		}
		l.Announce(b)
	}
}

// Announce sends b to everybody nearby: the multicast group out of every
// interface, the broadcast addresses and the configured peers.
func (l *LAN) Announce(b []byte) {
	l.mu.Lock()
	uc, port, closed := l.uc, l.udpPort, l.closed
	l.mu.Unlock()
	if uc == nil || closed {
		return
	}
	l.sendMu.Lock()
	defer l.sendMu.Unlock()
	if l.cfg.Announce != nil {
		for _, a := range l.cfg.Announce {
			if ua, err := net.ResolveUDPAddr("udp4", a); err == nil {
				_, _ = uc.WriteToUDP(b, ua)
			}
		}
	} else {
		p := ipv4.NewPacketConn(uc)
		_ = p.SetMulticastTTL(2)
		group := &net.UDPAddr{IP: discovery.GroupIP(), Port: port}
		ifaces := discovery.MulticastInterfaces()
		for i := range ifaces {
			if p.SetMulticastInterface(&ifaces[i]) == nil {
				_, _ = uc.WriteToUDP(b, group)
			}
		}
		if len(ifaces) == 0 {
			_, _ = uc.WriteToUDP(b, group)
		}
		for _, bc := range discovery.BroadcastAddrs() {
			_, _ = uc.WriteToUDP(b, &net.UDPAddr{IP: bc, Port: port})
		}
		_, _ = uc.WriteToUDP(b, &net.UDPAddr{IP: net.IPv4bcast, Port: port})
	}
	for _, peer := range l.cfg.Peers {
		host, pstr, err := net.SplitHostPort(peer)
		if err != nil {
			host, pstr = peer, strconv.Itoa(port)
		}
		if ua, err := net.ResolveUDPAddr("udp4", net.JoinHostPort(host, pstr)); err == nil {
			_, _ = uc.WriteToUDP(b, ua)
		}
	}
}

// SendTo sends b to one address.
func (l *LAN) SendTo(addr *net.UDPAddr, b []byte) {
	l.mu.Lock()
	uc, closed := l.uc, l.closed
	l.mu.Unlock()
	if uc == nil || closed || addr == nil {
		return
	}
	l.sendMu.Lock()
	_, _ = uc.WriteToUDP(b, addr)
	l.sendMu.Unlock()
}

func (l *LAN) readUDP(conn *net.UDPConn) {
	defer l.wg.Done()
	buf := make([]byte, maxDatagram+1)
	for {
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			return // closed
		}
		if n > maxDatagram || src == nil || !discovery.IsLocal(src.IP) {
			continue
		}
		b := buf[:n]
		switch {
		case n == beaconSize && string(b[:len(beaconMagic)]) == beaconMagic:
			l.handleBeacon(b[len(beaconMagic):], src)
		case n > len(enrolMagic) && string(b[:len(enrolMagic)]) == enrolMagic:
			if l.onDatagram != nil {
				l.onDatagram(append([]byte(nil), b[len(enrolMagic):]...), src)
			}
		}
	}
}

func (l *LAN) handleBeacon(b []byte, src *net.UDPAddr) {
	var room [RoomSize]byte
	var sender DeviceID
	copy(room[:], b)
	copy(sender[:], b[RoomSize:])
	port := int(binary.BigEndian.Uint16(b[RoomSize+IDSize:]))
	if room != l.room || sender == l.self || sender.IsZero() || port == 0 {
		return
	}
	now := time.Now()
	addr := &net.TCPAddr{IP: src.IP, Port: port}
	l.mu.Lock()
	if _, ok := l.lastAddr[sender]; !ok && len(l.lastAddr) >= lanMaxAddrs {
		l.lastAddr = map[DeviceID]*net.TCPAddr{}
	}
	l.lastAddr[sender] = addr
	urgent := now.Sub(l.urgent[sender]) < lanUrgentFor
	if l.closed || l.dialing[sender] || (!urgent && now.Before(l.nextDial[sender])) || len(l.conns) >= lanMaxConns {
		l.mu.Unlock()
		return
	}
	for _, c := range l.conns {
		if c.peer() == sender {
			delete(l.firstSeen, sender)
			l.mu.Unlock()
			return
		}
	}
	first, seen := l.firstSeen[sender]
	if !seen {
		first = now
		l.firstSeen[sender] = now
	}
	// The lower id dials at once, the higher one only when nothing came.
	if !urgent && !lessID(l.self, sender) && now.Sub(first) < lanDialGrace {
		l.mu.Unlock()
		return
	}
	l.dialing[sender] = true
	l.wg.Add(1)
	l.mu.Unlock()
	go l.dial(sender, addr)
}

// Redial implements Redialer: close the links to id when drop, then dial
// its last known address at once unless a link is left. Its next beacons
// are dialled at once as well (a device whose address changed).
func (l *LAN) Redial(id DeviceID, drop bool) {
	l.mu.Lock()
	if l.closed || !l.started {
		l.mu.Unlock()
		return
	}
	l.urgent[id] = time.Now()
	delete(l.nextDial, id)
	var victims []*lanConn
	left := false
	for _, c := range l.conns {
		if c.peer() != id {
			continue
		}
		if drop {
			victims = append(victims, c)
		} else {
			left = true
		}
	}
	addr := l.lastAddr[id]
	dial := addr != nil && !left && !l.dialing[id] && len(l.conns)-len(victims) < lanMaxConns
	if dial {
		l.dialing[id] = true
		l.wg.Add(1)
	}
	l.mu.Unlock()
	for _, c := range victims {
		c.closeWhy("rebuilt")
	}
	if dial {
		go l.dial(id, addr)
	}
}

func lessID(a, b DeviceID) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// ---- connections ----

func (l *LAN) dial(peer DeviceID, addr *net.TCPAddr) {
	defer l.wg.Done()
	d := net.Dialer{Timeout: lanDialTimeout}
	ctx, cancel := context.WithCancel(context.Background())
	stop := make(chan struct{})
	go func() {
		select {
		case <-l.done:
			cancel()
		case <-stop:
		}
	}()
	began := time.Now()
	c, err := d.DialContext(ctx, "tcp4", addr.String())
	close(stop)
	cancel()

	l.mu.Lock()
	delete(l.dialing, peer)
	if err != nil || l.closed {
		l.nextDial[peer] = time.Now().Add(lanRedial)
		closed := l.closed
		l.mu.Unlock()
		if c != nil {
			_ = c.Close()
		}
		if err != nil && !closed {
			l.cfg.Logf("connect: dial %s failed after %dms: %v", shortID(peer), time.Since(began).Milliseconds(), err)
		}
		return
	}
	l.cfg.Logf("connect: link to %s open (dialled in %dms)", shortID(peer), time.Since(began).Milliseconds())
	delete(l.firstSeen, peer)
	lc := l.addLocked(c, peer, false)
	l.mu.Unlock()
	if g := l.hooks.Greeting; g != nil {
		if frame := g(); frame != nil {
			lc.enqueue(frame)
		}
	}
}

func (l *LAN) acceptLoop() {
	defer l.wg.Done()
	for {
		c, err := l.ln.Accept()
		if err != nil {
			select {
			case <-l.done:
				return
			default:
			}
			if errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		ta, _ := c.RemoteAddr().(*net.TCPAddr)
		l.mu.Lock()
		if l.closed || ta == nil || !discovery.IsLocal(ta.IP) ||
			l.pendingIn >= lanMaxPendingIn || len(l.conns) >= lanMaxConns {
			l.mu.Unlock()
			_ = c.Close()
			continue
		}
		l.pendingIn++
		l.addLocked(c, DeviceID{}, true)
		l.mu.Unlock()
	}
}

// addLocked registers a connection and starts its two goroutines.
func (l *LAN) addLocked(c net.Conn, peer DeviceID, inbound bool) *lanConn {
	lc := &lanConn{l: l, c: c, id: peer, inbound: inbound, pending: inbound, out: make(chan []byte, lanOutQueue), gone: make(chan struct{})}
	l.conns = append(l.conns, lc)
	l.wg.Add(2)
	go lc.readLoop()
	go lc.writeLoop()
	return lc
}

func (l *LAN) remove(lc *lanConn) {
	l.mu.Lock()
	for i, c := range l.conns {
		if c == lc {
			l.conns = append(l.conns[:i], l.conns[i+1:]...)
			break
		}
	}
	lc.mu.Lock()
	if lc.pending {
		lc.pending = false
		l.pendingIn--
	}
	lc.mu.Unlock()
	l.mu.Unlock()
}

// Send delivers a frame to one device, or to every device there is a
// connection to. Per device the newest connection is used, a trusted one
// before one that was only dialled.
func (l *LAN) Send(to DeviceID, frame []byte) error {
	if len(frame) > MaxMessageSize+Overhead {
		return errors.New("connect: frame too large")
	}
	best := map[DeviceID]*lanConn{}
	l.mu.Lock()
	for _, c := range l.conns {
		id, trusted := c.state()
		if id.IsZero() || (!to.IsZero() && id != to) {
			continue
		}
		if cur, ok := best[id]; ok {
			if _, curTrusted := cur.state(); curTrusted && !trusted {
				continue
			}
		}
		best[id] = c
	}
	l.mu.Unlock()
	if !to.IsZero() && len(best) == 0 {
		return ErrUnreachable
	}
	for _, c := range best {
		c.enqueue(frame)
	}
	return nil
}

// ErrUnreachable is returned when there is no path to a device.
var ErrUnreachable = errors.New("connect: device unreachable")

type lanConn struct {
	l       *LAN
	c       net.Conn
	out     chan []byte
	gone    chan struct{}
	once    sync.Once
	inbound bool

	mu      sync.Mutex
	id      DeviceID
	trusted bool
	pending bool   // an inbound connection that has not authenticated yet
	why     string // why it was closed, for the log
}

// Trust implements Link.
func (c *lanConn) Trust(id DeviceID) {
	c.l.mu.Lock()
	c.mu.Lock()
	if !c.trusted && c.inbound {
		c.l.cfg.Logf("connect: link from %s open (accepted)", shortID(id))
	}
	c.id, c.trusted = id, true
	if c.pending {
		c.pending = false
		c.l.pendingIn--
	}
	c.mu.Unlock()
	c.l.mu.Unlock()
}

func (c *lanConn) state() (DeviceID, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.id, c.trusted
}

func (c *lanConn) peer() DeviceID {
	id, _ := c.state()
	return id
}

func (c *lanConn) close() { c.closeWhy("") }

// closeWhy closes the connection; a link that had authenticated is logged
// with the reason.
func (c *lanConn) closeWhy(why string) {
	c.once.Do(func() {
		close(c.gone)
		_ = c.c.Close()
		c.l.remove(c)
		c.mu.Lock()
		if why == "" {
			why = c.why
		}
		id, trusted := c.id, c.trusted
		c.mu.Unlock()
		if trusted && why != "" {
			c.l.cfg.Logf("connect: link to %s closed (%s)", shortID(id), why)
		}
	})
}

func (c *lanConn) setWhy(why string) {
	c.mu.Lock()
	if c.why == "" {
		c.why = why
	}
	c.mu.Unlock()
}

func (c *lanConn) enqueue(frame []byte) {
	select {
	case c.out <- frame:
	case <-c.gone:
	default:
		c.closeWhy("peer not reading") // the peer stopped reading
	}
}

func (c *lanConn) writeLoop() {
	defer c.l.wg.Done()
	var hdr [4]byte
	for {
		select {
		case <-c.gone:
			return
		case frame := <-c.out:
			binary.BigEndian.PutUint32(hdr[:], uint32(len(frame)))
			_ = c.c.SetWriteDeadline(time.Now().Add(lanWriteTimeout))
			if _, err := c.c.Write(append(hdr[:], frame...)); err != nil {
				c.setWhy("write: " + err.Error())
				c.close()
				return
			}
		}
	}
}

func (c *lanConn) readLoop() {
	defer c.l.wg.Done()
	defer c.close()
	var hdr [4]byte
	for {
		_, trusted := c.state()
		wait, limit := lanIdleTimeout, MaxMessageSize+Overhead
		if !trusted {
			wait, limit = lanFirstFrameWait, lanFirstFrameLimit
		}
		_ = c.c.SetReadDeadline(time.Now().Add(wait))
		if _, err := io.ReadFull(c.c, hdr[:]); err != nil {
			select {
			case <-c.l.done:
				c.setWhy("transport closed")
			default:
				c.setWhy("read: " + err.Error())
			}
			return
		}
		n := int(binary.BigEndian.Uint32(hdr[:]))
		if n < Overhead || n > limit {
			return
		}
		frame := make([]byte, n)
		if _, err := io.ReadFull(c.c, frame); err != nil {
			return
		}
		c.l.hooks.Receive(frame, c)
		if _, trusted := c.state(); !trusted {
			return // the first frame must authenticate
		}
	}
}

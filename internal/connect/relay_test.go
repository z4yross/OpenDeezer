package connect

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"net"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/relay"
)

// deadTransport is a LAN that reaches nobody.
type deadTransport struct{}

func (deadTransport) Start(Hooks) error { return nil }
func (deadTransport) Close() error      { return nil }
func (deadTransport) Send(to DeviceID, _ []byte) error {
	if to.IsZero() {
		return nil
	}
	return ErrUnreachable
}

func newRelayServer(t *testing.T) string {
	t.Helper()
	s := relay.New(relay.Config{})
	hs := httptest.NewServer(s)
	t.Cleanup(func() {
		hs.Close()
		s.Close()
	})
	return "ws" + strings.TrimPrefix(hs.URL, "http")
}

type relayDevice struct {
	*testDevice
	mu     sync.Mutex
	status RelayStatus
	url    string
}

func (d *relayDevice) relayStatus() RelayStatus {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.status
}

func (d *relayDevice) setURL(u string) {
	d.mu.Lock()
	d.url = u
	d.mu.Unlock()
}

// newRelayDevice starts a node of group secret on tr with the relay at url.
func newRelayDevice(t *testing.T, uid, name string, secret []byte, url string, tr func([RoomSize]byte, DeviceID) Transport) *relayDevice {
	t.Helper()
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = store.SetName(name)
	if err := store.SetSecret(uid, secret); err != nil {
		t.Fatal(err)
	}
	d := &relayDevice{url: url}
	p := &fakePlayer{state: State{Status: "stopped", Repeat: "off"}}
	n, err := NewNode(Config{
		Store: store, UserID: uid, Kind: KindDesktop, Version: "test", Handler: p,
		NewTransport: tr, RequestTimeout: 3 * time.Second, TransferTimeout: 5 * time.Second,
		Relay: &RelayOptions{
			URL: func() string {
				d.mu.Lock()
				defer d.mu.Unlock()
				return d.url
			},
			OnStatus: func(st RelayStatus) {
				d.mu.Lock()
				d.status = st
				d.mu.Unlock()
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	d.testDevice = &testDevice{node: n, player: p, store: store}
	return d
}

func dead([RoomSize]byte, DeviceID) Transport { return deadTransport{} }

func mustSecret(t *testing.T) []byte {
	t.Helper()
	k, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestNodesTalkThroughRelayOnly(t *testing.T) {
	url := newRelayServer(t)
	k := mustSecret(t)
	a := newRelayDevice(t, "42", "PC", k, url, dead)
	b := newRelayDevice(t, "42", "Phone", k, url, dead)
	// Another group on the same relay sees nothing and is seen by nobody.
	c := newRelayDevice(t, "42", "Stranger", mustSecret(t), url, dead)

	waitFor(t, "the two devices to see each other over the relay", func() bool {
		return sees(a.node, b.node.ID()) && sees(b.node, a.node.ID())
	})
	if st := a.relayStatus(); st.State != RelayConnected || st.Peers != 1 {
		t.Fatalf("relay status %+v", st)
	}

	// State.
	a.player.mu.Lock()
	a.player.state = State{Status: "playing", PositionMS: 1000, DurationMS: 200000, Repeat: "all", QueueIndex: 4}
	a.player.session = `{"version":1,"index":4}`
	a.player.mu.Unlock()
	a.node.Publish()
	waitFor(t, "the state on the phone", func() bool {
		for _, p := range b.node.Peers() {
			if p.ID == a.node.ID().String() && p.State != nil && p.State.Status == "playing" {
				return p.State.QueueIndex == 4
			}
		}
		return false
	})

	// A command, a queue, a hand-over.
	ctx := context.Background()
	if err := b.node.Command(ctx, a.node.ID(), Command{Name: CmdPause}); err != nil {
		t.Fatal(err)
	}
	if q, err := b.node.QueueOf(ctx, a.node.ID()); err != nil || q.Version != 3 {
		t.Fatalf("queue %+v %v", q, err)
	}
	a.player.mu.Lock()
	a.player.state.Status = "playing"
	a.player.mu.Unlock()
	if err := b.node.Transfer(ctx, a.node.ID(), b.node.ID()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the source to stop", func() bool {
		a.player.mu.Lock()
		defer a.player.mu.Unlock()
		return a.player.released
	})

	if sees(c.node, a.node.ID()) || sees(a.node, c.node.ID()) || sees(c.node, b.node.ID()) {
		t.Fatal("a device of another group is seen through the relay")
	}
	if st := c.relayStatus(); st.State != RelayConnected || st.Peers != 0 {
		t.Fatalf("stranger's relay status %+v", st)
	}

	// Switching the relay off at runtime.
	b.setURL("")
	waitFor(t, "the relay to go off", func() bool { return b.relayStatus().State == RelayOff })
	waitFor(t, "the PC to see the phone leave the relay", func() bool { return a.relayStatus().Peers == 0 })
	b.setURL(url)
	waitFor(t, "the relay to come back", func() bool { return a.relayStatus().Peers == 1 })
	if err := a.node.Command(ctx, b.node.ID(), Command{Name: CmdResume}); err != nil {
		t.Fatal(err)
	}
}

// The LAN first; the relay when the LAN stops carrying frames.
func TestRelayFallbackFromLAN(t *testing.T) {
	old := relayLANFresh
	relayLANFresh = 500 * time.Millisecond
	t.Cleanup(func() { relayLANFresh = old })

	url := newRelayServer(t)
	k := mustSecret(t)
	h := newHub()
	var lanSends sync.Map
	counting := func(room [RoomSize]byte, self DeviceID) Transport {
		return &countingTransport{Transport: h.transport(room, self), n: &lanSends, self: self}
	}
	a := newRelayDevice(t, "42", "PC", k, url, counting)
	b := newRelayDevice(t, "42", "Phone", k, url, counting)
	waitFor(t, "the two devices to see each other", func() bool {
		return sees(a.node, b.node.ID()) && sees(b.node, a.node.ID()) && a.relayStatus().Peers == 1
	})
	ctx := context.Background()
	// On the LAN: commands work (whichever path, at least the LAN is used).
	if err := b.node.Command(ctx, a.node.ID(), Command{Name: CmdPause}); err != nil {
		t.Fatal(err)
	}

	// The LAN goes dark: frames still "leave" but nothing arrives.
	h.mu.Lock()
	h.tamper = func([]byte) []byte { return nil }
	h.mu.Unlock()
	time.Sleep(relayLANFresh + 200*time.Millisecond)
	for i := 0; i < 3; i++ {
		if err := b.node.Command(ctx, a.node.ID(), Command{Name: CmdResume}); err != nil {
			t.Fatalf("command over the relay after the LAN went dark: %v", err)
		}
	}
	if v, _ := lanSends.Load(b.node.ID()); v == nil {
		t.Fatal("the LAN was never used")
	}
}

type countingTransport struct {
	Transport
	n    *sync.Map
	self DeviceID
}

func (c *countingTransport) Send(to DeviceID, frame []byte) error {
	c.n.Store(c.self, true)
	return c.Transport.Send(to, frame)
}

func TestRelayKeyAndURL(t *testing.T) {
	k := mustSecret(t)
	k1, err := RelayKey(k)
	if err != nil {
		t.Fatal(err)
	}
	k2, _ := RelayKey(k)
	if !k1.Equal(k2) {
		t.Fatal("relay key is not deterministic")
	}
	k3, _ := RelayKey(mustSecret(t))
	if k1.Equal(k3) {
		t.Fatal("two groups share a relay key")
	}
	if _, err := RelayKey([]byte("short")); err == nil {
		t.Fatal("short secret accepted")
	}
	for in, want := range map[string]string{
		"":                           "",
		"relay.example.com":          "wss://relay.example.com/v1",
		" https://relay.example/ ":   "wss://relay.example/v1", //nolint:gocritic // the spaces are the point: input is trimmed
		"http://127.0.0.1:8790":      "ws://127.0.0.1:8790/v1",
		"wss://relay.example/x/v1":   "wss://relay.example/x/v1",
		"WSS://relay.example:443/v1": "wss://relay.example:443/v1",
	} {
		got, err := NormalizeRelayURL(in)
		if err != nil || got != want {
			t.Errorf("NormalizeRelayURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if got, err := NormalizeRelayURL("ws://192.168.1.5:8790"); err != nil || got != "ws://192.168.1.5:8790/v1" {
		t.Errorf("ws:// on the LAN: %q %v", got, err)
	}
	for _, bad := range []string{"ftp://x", "wss://user:pw@host", "wss://host/v1?k=1", "://", "wss://", "ws://relay.example", "http://203.0.113.5"} {
		if _, err := NormalizeRelayURL(bad); err == nil {
			t.Errorf("NormalizeRelayURL(%q) accepted", bad)
		}
	}
	s, _ := OpenStore("")
	if err := s.SetRelay("relay.example.com"); err != nil || s.Relay() != "wss://relay.example.com/v1" {
		t.Fatalf("store relay %q %v", s.Relay(), err)
	}
	if err := s.SetRelay("ftp://x"); err == nil || s.Relay() != "wss://relay.example.com/v1" {
		t.Fatal("a bad address replaced the stored one")
	}
}

// blackholeProxy forwards TCP to target; freeze makes the connections open
// so far swallow everything without closing, as a socket that died on the
// way does. Connections opened later are forwarded normally.
type blackholeProxy struct {
	ln     net.Listener
	target string
	mu     sync.Mutex
	frozen []*atomic.Bool
	dials  atomic.Int32
}

func newBlackholeProxy(t *testing.T, target string) *blackholeProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &blackholeProxy{ln: ln, target: target}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			up, err := net.Dial("tcp", target)
			if err != nil {
				_ = c.Close()
				continue
			}
			p.dials.Add(1)
			f := &atomic.Bool{}
			p.mu.Lock()
			p.frozen = append(p.frozen, f)
			p.mu.Unlock()
			pipe := func(dst, src net.Conn) {
				buf := make([]byte, 32<<10)
				for {
					n, err := src.Read(buf)
					if err != nil {
						_ = dst.Close()
						_ = src.Close()
						return
					}
					if !f.Load() {
						_, _ = dst.Write(buf[:n])
					}
				}
			}
			go pipe(up, c)
			go pipe(c, up)
		}
	}()
	return p
}

func (p *blackholeProxy) freeze() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, f := range p.frozen {
		f.Store(true)
	}
}

func TestRelayRedialProbesAndReconnects(t *testing.T) {
	oldEvery, oldTimeout := relayProbeEvery, relayProbeTimeout
	relayProbeEvery, relayProbeTimeout = 500*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { relayProbeEvery, relayProbeTimeout = oldEvery, oldTimeout })

	url := newRelayServer(t)
	proxy := newBlackholeProxy(t, strings.TrimPrefix(url, "ws://"))
	k := mustSecret(t)
	a := newRelayDevice(t, "42", "PC", k, "ws://"+proxy.ln.Addr().String(), dead)
	b := newRelayDevice(t, "42", "Phone", k, url, dead)
	waitFor(t, "the two devices to see each other", func() bool {
		return sees(a.node, b.node.ID()) && sees(b.node, a.node.ID()) && a.relayStatus().Peers == 1
	})
	rt := a.node.tr.(*withRelay).relay
	if rt == nil {
		t.Fatal("no relay transport")
	}

	// A healthy socket answers the probe: no reconnect, however often asked.
	for i := 0; i < 50; i++ {
		rt.Redial(b.node.ID(), true)
		rt.Redial(b.node.ID(), false)
		time.Sleep(20 * time.Millisecond)
	}
	if n := proxy.dials.Load(); n != 1 {
		t.Fatalf("%d connections for a healthy relay, want 1", n)
	}

	// The socket dies silently: a redial finds out and reconnects at once,
	// long before the 75 s idle timeout.
	proxy.freeze()
	time.Sleep(relayProbeEvery)
	start := time.Now()
	rt.Redial(b.node.ID(), true)
	waitFor(t, "a new relay connection", func() bool { return proxy.dials.Load() == 2 })
	waitFor(t, "the relay to be connected again", func() bool {
		st := a.relayStatus()
		return st.State == RelayConnected && st.Peers == 1
	})
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("reconnect took %v", d)
	}
	if err := b.node.Command(context.Background(), a.node.ID(), Command{Name: CmdPause}); err != nil {
		t.Fatalf("command after the reconnect: %v", err)
	}

	// Redials keep coming: still bounded, one probe per relayProbeEvery and
	// no reconnect while the new socket is healthy.
	for i := 0; i < 30; i++ {
		rt.Redial(b.node.ID(), true)
		time.Sleep(20 * time.Millisecond)
	}
	if n := proxy.dials.Load(); n != 2 {
		t.Fatalf("%d connections, want 2", n)
	}
}

func TestRelayRoomKey(t *testing.T) {
	k := mustSecret(t)
	hexKey, err := RelayRoomKey(k)
	if err != nil || len(hexKey) != 64 {
		t.Fatalf("%q %v", hexKey, err)
	}
	priv, _ := RelayKey(k)
	pub, ok := relay.ParseRoomKey(hexKey)
	if !ok || !pub.Equal(priv.Public()) {
		t.Fatal("the room key is not the relay key's public half")
	}
}

// A relay that admits only listed rooms lets a listed group through and
// tells another one why not.
func TestRelayAdmittedRooms(t *testing.T) {
	k := mustSecret(t)
	priv, _ := RelayKey(k)
	s := relay.New(relay.Config{Rooms: []ed25519.PublicKey{priv.Public().(ed25519.PublicKey)}})
	hs := httptest.NewServer(s)
	t.Cleanup(func() { hs.Close(); s.Close() })
	url := "ws" + strings.TrimPrefix(hs.URL, "http")
	a := newRelayDevice(t, "42", "PC", k, url, dead)
	b := newRelayDevice(t, "42", "Phone", k, url, dead)
	other := newRelayDevice(t, "42", "Other", mustSecret(t), url, dead)
	waitFor(t, "the listed group to meet", func() bool { return sees(a.node, b.node.ID()) && sees(b.node, a.node.ID()) })
	waitFor(t, "the other group to be refused", func() bool {
		st := other.relayStatus()
		return st.State == RelayError && st.Error == "denied"
	})
}

type frameSink struct {
	mu     sync.Mutex
	frames [][]byte
}

func (f *frameSink) hooks() Hooks {
	return Hooks{Receive: func(b []byte, _ Link) {
		f.mu.Lock()
		f.frames = append(f.frames, append([]byte(nil), b...))
		f.mu.Unlock()
	}}
}

func (f *frameSink) got() [][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]byte(nil), f.frames...)
}

// Frames larger than a relay message travel in pieces and come out whole.
func TestRelayLargeFramesInPieces(t *testing.T) {
	url := newRelayServer(t)
	priv, _ := RelayKey(mustSecret(t))
	idA, idB := DeviceID{1}, DeviceID{2}
	u := func() string { return url }
	ra := NewRelayTransport(RelayOptions{URL: u}, priv, idA, nil)
	rb := NewRelayTransport(RelayOptions{URL: u}, priv, idB, nil)
	var sa, sb frameSink
	if err := ra.Start(sa.hooks()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ra.Close() })
	if err := rb.Start(sb.hooks()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rb.Close() })
	waitFor(t, "both on the relay", func() bool { return ra.Has(idB) && rb.Has(idA) })

	sizes := []int{0, 100, relay.ChunkSize - relayPieceHeader, relay.ChunkSize, relay.ChunkSize + 1, 3*relay.ChunkSize + 17, MaxMessageSize + Overhead}
	var want [][]byte
	for _, n := range sizes {
		f := make([]byte, n)
		_, _ = rand.Read(f)
		want = append(want, f)
		if err := ra.Send(idB, f); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the frame", func() bool { return len(sb.got()) == len(want) })
	}
	for i, f := range sb.got() {
		if !bytes.Equal(f, want[i]) {
			t.Fatalf("frame %d (%d bytes) came out as %d bytes", i, len(want[i]), len(f))
		}
	}
	if err := ra.Send(idB, make([]byte, MaxMessageSize+Overhead+1)); err == nil {
		t.Fatal("an oversized frame was accepted")
	}
}

func TestReassembly(t *testing.T) {
	piece := func(id uint32, total, off int, data []byte) []byte {
		p := make([]byte, relayPieceHeader+len(data))
		binary.BigEndian.PutUint32(p[0:], id)
		binary.BigEndian.PutUint32(p[4:], uint32(total))
		binary.BigEndian.PutUint32(p[8:], uint32(off))
		copy(p[relayPieceHeader:], data)
		return p
	}
	a, b := DeviceID{1}, DeviceID{2}
	ra := &reassembly{parts: map[DeviceID]*partial{}}
	// Two senders interleaved.
	if ra.add(a, piece(1, 6, 0, []byte("abc"))) != nil || ra.add(b, piece(9, 4, 0, []byte("xy"))) != nil {
		t.Fatal("a frame came out early")
	}
	if got := ra.add(a, piece(1, 6, 3, []byte("def"))); string(got) != "abcdef" {
		t.Fatalf("a: %q", got)
	}
	if got := ra.add(b, piece(9, 4, 2, []byte("zw"))); string(got) != "xyzw" {
		t.Fatalf("b: %q", got)
	}
	// A lost piece drops the frame.
	ra.add(a, piece(2, 9, 0, []byte("abc")))
	if ra.add(a, piece(2, 9, 6, []byte("ghi"))) != nil {
		t.Fatal("a frame with a gap came out")
	}
	// Overruns and oversized totals are refused.
	if ra.add(a, piece(3, 2, 0, []byte("abc"))) != nil || ra.add(a, piece(4, MaxMessageSize+Overhead+1, 0, []byte("a"))) != nil {
		t.Fatal("a bad piece was taken")
	}
	if ra.bytes != 0 || len(ra.parts) != 0 {
		t.Fatalf("left over: %d bytes, %d parts", ra.bytes, len(ra.parts))
	}
	// The total held is bounded.
	for i := 0; i < relayMaxRoster; i++ {
		ra.add(DeviceID{byte(i), 1}, piece(1, relayReassemblyMax, 0, make([]byte, relay.ChunkSize)))
	}
	if ra.bytes > relayReassemblyMax {
		t.Fatalf("%d bytes held", ra.bytes)
	}
}

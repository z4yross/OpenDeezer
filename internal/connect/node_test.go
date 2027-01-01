package connect

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"
)

// ---- an in-memory transport: every member of a hub reaches every other ----

type hub struct {
	mu      sync.Mutex
	members map[*hubTransport]bool
	// datagrams: everyone on the hub hears announcements, whatever the room
	tamper func(frame []byte) []byte
	// dgTamper sees (and may change or drop, returning nil) every enrolment
	// datagram, without its prefix.
	dgTamper func(b []byte, from *net.UDPAddr) []byte
}

func (h *hub) datagram(b []byte, from *net.UDPAddr) []byte {
	h.mu.Lock()
	f := h.dgTamper
	h.mu.Unlock()
	b = append([]byte(nil), b[len(enrolMagic):]...)
	if f != nil {
		return f(b, from)
	}
	return b
}

func newHub() *hub { return &hub{members: map[*hubTransport]bool{}} }

type hubTransport struct {
	h     *hub
	room  [RoomSize]byte
	self  DeviceID
	hooks Hooks
	dg    func(b []byte, from *net.UDPAddr)
	addr  *net.UDPAddr
	sent  chan []byte // copies of frames sent, for replay tests
}

var hubPort = 1

func (h *hub) transport(room [RoomSize]byte, self DeviceID) Transport {
	h.mu.Lock()
	hubPort++
	port := hubPort
	h.mu.Unlock()
	return &hubTransport{h: h, room: room, self: self, addr: &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}, sent: make(chan []byte, 1024)}
}

type nopLink struct{}

func (nopLink) Trust(DeviceID) {}

func (t *hubTransport) Start(h Hooks) error {
	t.hooks = h
	t.h.mu.Lock()
	var others []*hubTransport
	for m := range t.h.members {
		if m.room == t.room {
			others = append(others, m)
		}
	}
	t.h.members[t] = true
	t.h.mu.Unlock()
	for _, o := range others {
		if g := t.hooks.Greeting(); g != nil {
			go o.hooks.Receive(g, nopLink{})
		}
		if g := o.hooks.Greeting(); g != nil {
			go t.hooks.Receive(g, nopLink{})
		}
	}
	return nil
}

func (t *hubTransport) Send(to DeviceID, frame []byte) error {
	select {
	case t.sent <- frame:
	default:
	}
	t.h.mu.Lock()
	var targets []*hubTransport
	for m := range t.h.members {
		if m != t && m.room == t.room && (to.IsZero() || m.self == to) {
			targets = append(targets, m)
		}
	}
	tamper := t.h.tamper
	t.h.mu.Unlock()
	if !to.IsZero() && len(targets) == 0 {
		return ErrUnreachable
	}
	for _, m := range targets {
		f := frame
		if tamper != nil {
			f = tamper(append([]byte(nil), frame...))
		}
		m.hooks.Receive(f, nopLink{})
	}
	return nil
}

func (t *hubTransport) Close() error {
	t.h.mu.Lock()
	delete(t.h.members, t)
	t.h.mu.Unlock()
	return nil
}

func (t *hubTransport) SetDatagramHandler(fn func(b []byte, from *net.UDPAddr)) { t.dg = fn }

func (t *hubTransport) Announce(b []byte) {
	t.h.mu.Lock()
	var targets []*hubTransport
	for m := range t.h.members {
		if m != t {
			targets = append(targets, m)
		}
	}
	t.h.mu.Unlock()
	for _, m := range targets {
		if m.dg != nil {
			if d := t.h.datagram(b, t.addr); d != nil {
				go m.dg(d, t.addr)
			}
		}
	}
}

func (t *hubTransport) SendTo(addr *net.UDPAddr, b []byte) {
	t.h.mu.Lock()
	var target *hubTransport
	for m := range t.h.members {
		if m.addr.String() == addr.String() {
			target = m
		}
	}
	t.h.mu.Unlock()
	if target != nil && target.dg != nil {
		if d := t.h.datagram(b, t.addr); d != nil {
			go target.dg(d, t.addr)
		}
	}
}

// ---- a fake player ----

type fakePlayer struct {
	mu       sync.Mutex
	state    State
	session  string
	commands []string
	released bool
	adopted  *Transfer
	adoptErr error
}

func (f *fakePlayer) State() State {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state
}

func (f *fakePlayer) Command(_ PeerInfo, c Command) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commands = append(f.commands, c.Name)
	switch c.Name {
	case CmdPause:
		f.state.Status = "paused"
	case CmdResume:
		f.state.Status = "playing"
	case "explode":
		return errors.New("boom")
	}
	return nil
}

func (f *fakePlayer) Queue() (*Queue, error) {
	return &Queue{Version: 3, Index: 1, Tracks: json.RawMessage(`[{"id":"1"},{"id":"2"}]`)}, nil
}

func (f *fakePlayer) Snapshot() (*Transfer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.session == "" {
		return nil, nil
	}
	return &Transfer{Session: json.RawMessage(f.session), Playing: f.state.Status == "playing"}, nil
}

func (f *fakePlayer) Adopt(_ PeerInfo, t *Transfer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.adoptErr != nil {
		return f.adoptErr
	}
	f.adopted = t
	f.session = string(t.Session)
	f.state.Status = "playing"
	return nil
}

func (f *fakePlayer) Release(PeerInfo) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.released = true
	f.state.Status = "stopped"
}

// ---- helpers ----

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

type testDevice struct {
	node   *Node
	player *fakePlayer
	store  *Store
}

func newTestDevice(t *testing.T, uid, name string, tr func([RoomSize]byte, DeviceID) Transport) *testDevice {
	t.Helper()
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = store.SetName(name)
	p := &fakePlayer{state: State{Status: "stopped", Repeat: "off"}}
	n, err := NewNode(Config{
		Store: store, UserID: uid, Kind: KindDesktop, Version: "test", Handler: p,
		NewTransport: tr, RequestTimeout: 3 * time.Second, TransferTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	return &testDevice{node: n, player: p, store: store}
}

func sees(n *Node, id DeviceID) bool {
	for _, p := range n.Peers() {
		if p.ID == id.String() && !p.Self {
			return true
		}
	}
	return false
}

// pair runs an enrolment: b joins a's group.
func pair(t *testing.T, a, b *testDevice) {
	t.Helper()
	if err := b.node.StartJoin(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the code on the joiner", func() bool { return b.node.JoinStatus().State == JoinCode })
	waitFor(t, "the request on the member", func() bool { return len(a.node.JoinRequests()) == 1 })
	st := b.node.JoinStatus()
	if st.PeerID != a.node.ID().String() || len(st.Code) != 6 {
		t.Fatalf("join status %+v", st)
	}
	if err := a.node.Approve(b.node.ID(), st.Code); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the join", func() bool { return b.node.JoinStatus().State == JoinJoined })
	waitFor(t, "the two devices to see each other", func() bool {
		return sees(a.node, b.node.ID()) && sees(b.node, a.node.ID())
	})
}

// ---- tests ----

func TestNodesPairControlAndTransfer(t *testing.T) {
	h := newHub()
	a := newTestDevice(t, "42", "PC", h.transport)
	b := newTestDevice(t, "42", "Phone", h.transport)

	// Different groups at first: they do not see each other.
	time.Sleep(100 * time.Millisecond)
	if sees(a.node, b.node.ID()) || sees(b.node, a.node.ID()) {
		t.Fatal("devices of separate groups see each other")
	}
	pair(t, a, b)
	ka, _ := a.store.Secret("42", false)
	kb, _ := b.store.Secret("42", false)
	if string(ka) != string(kb) {
		t.Fatal("secrets differ after pairing")
	}

	// State reaches the other device.
	a.player.mu.Lock()
	a.player.state = State{Status: "playing", PositionMS: 1000, DurationMS: 200000, Repeat: "all", QueueIndex: 4}
	a.player.session = `{"version":1,"index":4}`
	a.player.mu.Unlock()
	a.node.Publish()
	waitFor(t, "the state on the phone", func() bool {
		for _, p := range b.node.Peers() {
			if p.ID == a.node.ID().String() && p.State != nil && p.State.Status == "playing" {
				return p.Name == "PC" && p.State.QueueIndex == 4
			}
		}
		return false
	})

	// Commands.
	ctx := context.Background()
	if err := b.node.Command(ctx, a.node.ID(), Command{Name: CmdPause}); err != nil {
		t.Fatal(err)
	}
	if a.player.State().Status != "paused" {
		t.Fatal("pause not applied")
	}
	var re *RemoteError
	if err := b.node.Command(ctx, a.node.ID(), Command{Name: "explode"}); !errors.As(err, &re) || re.Reason != ReasonFailed {
		t.Fatalf("failing command: %v", err)
	}
	q, err := b.node.QueueOf(ctx, a.node.ID())
	if err != nil || q.Version != 3 || q.Index != 1 {
		t.Fatalf("queue %+v %v", q, err)
	}

	// Transfer to the phone, asked from the phone.
	_ = b.node.Command(ctx, a.node.ID(), Command{Name: CmdResume})
	if err := b.node.Transfer(ctx, a.node.ID(), b.node.ID()); err != nil {
		t.Fatal(err)
	}
	if b.player.adopted == nil || string(b.player.adopted.Session) != `{"version":1,"index":4}` || !b.player.adopted.Playing {
		t.Fatalf("adopted %+v", b.player.adopted)
	}
	waitFor(t, "the PC to stop", func() bool {
		a.player.mu.Lock()
		defer a.player.mu.Unlock()
		return a.player.released
	})

	// And back, asked from the phone for the PC (the target runs it).
	a.player.mu.Lock()
	a.player.released, a.player.session = false, ""
	a.player.mu.Unlock()
	if err := b.node.Transfer(ctx, b.node.ID(), a.node.ID()); err != nil {
		t.Fatal(err)
	}
	if a.player.adopted == nil || string(a.player.adopted.Session) != `{"version":1,"index":4}` {
		t.Fatal("transfer back")
	}
	waitFor(t, "the phone to stop", func() bool {
		b.player.mu.Lock()
		defer b.player.mu.Unlock()
		return b.player.released
	})

	// A failed adoption leaves the source playing.
	b.player.mu.Lock()
	b.player.released, b.player.adoptErr = false, errors.New("no stream")
	b.player.mu.Unlock()
	if err := b.node.Transfer(ctx, a.node.ID(), b.node.ID()); err == nil {
		t.Fatal("failed adoption reported success")
	}
	time.Sleep(100 * time.Millisecond)
	a.player.mu.Lock()
	released := a.player.released
	a.player.mu.Unlock()
	if released {
		t.Fatal("source stopped although the target failed")
	}

	// Nothing to transfer.
	a.player.mu.Lock()
	a.player.session = ""
	a.player.mu.Unlock()
	if err := b.node.Transfer(ctx, a.node.ID(), b.node.ID()); !errors.As(err, &re) {
		t.Fatalf("empty transfer: %v", err)
	}

	// Reset: the phone leaves the group.
	if err := b.node.Reset(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the PC to forget the phone", func() bool { return !sees(a.node, b.node.ID()) })
}

func TestWrongCodeRefusesTheRequest(t *testing.T) {
	h := newHub()
	a := newTestDevice(t, "42", "PC", h.transport)
	b := newTestDevice(t, "42", "Phone", h.transport)
	if err := b.node.StartJoin(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the request", func() bool { return len(a.node.JoinRequests()) == 1 })
	code := b.node.JoinStatus().Code
	wrong := "000000"
	if code == wrong {
		wrong = "111111"
	}
	if err := a.node.Approve(b.node.ID(), wrong); !errors.Is(err, ErrWrongCode) {
		t.Fatalf("wrong code: %v", err)
	}
	// One try only.
	if err := a.node.Approve(b.node.ID(), code); !errors.Is(err, ErrNoRequest) {
		t.Fatalf("second try: %v", err)
	}
	waitFor(t, "the joiner to hear the refusal", func() bool {
		st := b.node.JoinStatus()
		return st.State == JoinFailed && st.Reason == JoinDenied
	})
	ka, _ := a.store.Secret("42", false)
	kb, _ := b.store.Secret("42", false)
	if string(ka) == string(kb) {
		t.Fatal("secret given away")
	}
}

func TestOtherUsersDoNotEnrol(t *testing.T) {
	h := newHub()
	a := newTestDevice(t, "42", "PC", h.transport)
	b := newTestDevice(t, "43", "Someone else", h.transport)
	if err := b.node.StartJoin(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond)
	if len(a.node.JoinRequests()) != 0 || b.node.JoinStatus().State != JoinSearching {
		t.Fatal("a device of another user got an answer")
	}
	b.node.CancelJoin()
	if b.node.JoinStatus().State != JoinIdle {
		t.Fatal("cancel")
	}
}

func TestReplayedAndForgedFramesAreDropped(t *testing.T) {
	h := newHub()
	a := newTestDevice(t, "42", "PC", h.transport)
	b := newTestDevice(t, "42", "Phone", h.transport)
	pair(t, a, b)

	// Record the phone's next command frame.
	bt := func() *hubTransport {
		b.node.mu.Lock()
		defer b.node.mu.Unlock()
		return b.node.tr.(*hubTransport)
	}()
	for len(bt.sent) > 0 {
		<-bt.sent
	}
	if err := b.node.Command(context.Background(), a.node.ID(), Command{Name: CmdPause}); err != nil {
		t.Fatal(err)
	}
	var cmdFrame []byte
	for len(bt.sent) > 0 {
		f := <-bt.sent
		hd, _ := PeekHeader(f)
		if hd.To == a.node.ID() {
			cmdFrame = f
		}
	}
	if cmdFrame == nil {
		t.Fatal("no command frame recorded")
	}
	count := func() int {
		a.player.mu.Lock()
		defer a.player.mu.Unlock()
		return len(a.player.commands)
	}
	before := count()
	// Played back as is: the replay window drops it.
	a.node.receive(cmdFrame, nopLink{})
	// Re-sealed by someone without the key: does not authenticate.
	forged := append([]byte(nil), cmdFrame...)
	forged[len(forged)-1] ^= 1
	a.node.receive(forged, nopLink{})
	time.Sleep(100 * time.Millisecond)
	if count() != before {
		t.Fatal("a replayed or forged command was carried out")
	}

	// After the PC restarts (a new session, fresh windows), the recorded
	// command names the old session and is still dropped.
	a.node.Stop()
	if err := a.node.Start(); err != nil {
		t.Fatal(err)
	}
	a.node.receive(cmdFrame, nopLink{})
	time.Sleep(100 * time.Millisecond)
	if count() != before {
		t.Fatal("a recorded command was carried out after a restart")
	}
}

// TestLANTwoNodes runs two nodes over the real LAN transport on loopback:
// beacons, TCP links, enrolment datagrams, a command and a transfer.
func TestLANTwoNodes(t *testing.T) {
	if testing.Short() {
		t.Skip("network")
	}
	p1, p2 := freeUDPPort(t), freeUDPPort(t)
	lan := func(listen, announce int) func([RoomSize]byte, DeviceID) Transport {
		return func(room [RoomSize]byte, self DeviceID) Transport {
			return NewLAN(LANConfig{
				ListenUDP:   "127.0.0.1:" + strconv.Itoa(listen),
				ListenTCP:   "127.0.0.1:0",
				Announce:    []string{"127.0.0.1:" + strconv.Itoa(announce)},
				BeaconEvery: 300 * time.Millisecond,
				Logf:        t.Logf,
			}, room, self)
		}
	}
	a := newTestDevice(t, "42", "PC", lan(p1, p2))
	b := newTestDevice(t, "42", "Phone", lan(p2, p1))
	pair(t, a, b)

	a.player.mu.Lock()
	a.player.state = State{Status: "playing", PositionMS: 61000, DurationMS: 200000}
	a.player.session = `{"version":1,"index":2,"positionMs":61000}`
	a.player.mu.Unlock()
	a.node.Publish()
	ctx := context.Background()
	if err := b.node.Command(ctx, a.node.ID(), Command{Name: CmdPause}); err != nil {
		t.Fatal(err)
	}
	_ = b.node.Command(ctx, a.node.ID(), Command{Name: CmdResume})
	if err := b.node.Transfer(ctx, a.node.ID(), b.node.ID()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the PC to stop", func() bool {
		a.player.mu.Lock()
		defer a.player.mu.Unlock()
		return a.player.released
	})
	if string(b.player.adopted.Session) != `{"version":1,"index":2,"positionMs":61000}` {
		t.Fatal("session lost in transit")
	}
}

func freeUDPPort(t *testing.T) int {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	return c.LocalAddr().(*net.UDPAddr).Port
}

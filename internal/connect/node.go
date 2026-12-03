package connect

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Handler is the engine side of a Node: the player of this device. The Node
// calls it from its own goroutines; none of the calls may hold a lock the
// engine takes while it calls the Node.
type Handler interface {
	// State is this device's player now.
	State() State
	// Command acts on this device's player at a peer's request.
	Command(from PeerInfo, c Command) error
	// Queue is this device's queue.
	Queue() (*Queue, error)
	// Snapshot is what a peer needs to continue what this device plays. It
	// changes nothing here: playback goes on until Release.
	Snapshot() (*Transfer, error)
	// Adopt loads a peer's snapshot and starts it (when it was playing) at its
	// position. It returns once the stream is ready, or with the reason it
	// could not be.
	Adopt(from PeerInfo, t *Transfer) error
	// Release stops playback here: a peer took it over.
	Release(to PeerInfo)
}

// Error reasons carried by TypeError and RemoteError.
const (
	ReasonBadRequest  = "bad_request"
	ReasonUnsupported = "unsupported"
	ReasonBusy        = "busy"
	ReasonFailed      = "failed"
	ReasonNothing     = "nothing_playing"
)

// RemoteError is a request a peer refused or could not serve.
type RemoteError struct{ Reason string }

func (e *RemoteError) Error() string { return "connect: the device answered: " + e.Reason }

// Errors of the Node.
var (
	ErrNotRunning  = errors.New("connect: not running")
	ErrUnknownPeer = errors.New("connect: unknown device")
	ErrTimeout     = errors.New("connect: the device did not answer")
	ErrSelf        = errors.New("connect: that is this device")
)

// Config configures a Node.
type Config struct {
	Store  *Store
	UserID string
	// Kind and Version are announced in Hello; DefaultName is the name when
	// the owner set none.
	Kind, Version, DefaultName string
	Handler                    Handler
	// NewTransport builds the transport of a room. Default: the LAN.
	NewTransport func(room [RoomSize]byte, self DeviceID) Transport
	// OnChange is called (from any goroutine, without locks) when the peers,
	// their states or the enrolment changed.
	OnChange func()
	Logf     func(format string, args ...any)
	// Account is this device's Deezer session, for automatic pairing with
	// the account's other devices (autopair.go). Nil: pairing takes a code.
	Account Account

	// Timing; the zero values are what the app uses.
	StateEvery      time.Duration // state while playing, default 5s
	IdleEvery       time.Duration // state otherwise (keepalive), default 15s
	PeerTimeout     time.Duration // a silent peer is gone after, default 40s
	RequestTimeout  time.Duration // default 10s
	TransferTimeout time.Duration // default 30s
}

// PeerInfo is a device of the group as this one sees it.
type PeerInfo struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Version string `json:"version"`
	Self    bool   `json:"self"`
	// State is the device's player, its position moved on by the time since it
	// was received when it plays. Null for this device and for a device that
	// sent none yet.
	State *State `json:"state"`
}

type peer struct {
	session uint64
	seen    time.Time
	hello   Hello
	state   *State
	stateAt time.Time
}

type waiter struct {
	from DeviceID
	ch   chan *Message
}

// Node is this device's member of the group of one Deezer user.
type Node struct {
	cfg  Config
	self DeviceID
	// session is drawn again at every start, so that what was recorded before
	// cannot name this run (Message.For); counter never goes back.
	session atomic.Uint64
	counter atomic.Uint64
	en      *enroller

	opMu sync.Mutex // Start, Stop, rekeys

	mu      sync.Mutex
	running bool
	keys    *Keys
	tr      Transport
	peers   map[DeviceID]*peer
	windows map[DeviceID]*Window
	waiters map[string]waiter
	done    chan struct{}
	wg      sync.WaitGroup

	kick       chan struct{}
	handling   chan struct{} // bounds the requests served at once
	takingOver atomic.Bool
}

// NewNode builds a node; nothing runs before Start.
func NewNode(cfg Config) (*Node, error) {
	if cfg.Store == nil || cfg.Handler == nil || !validUID(cfg.UserID) {
		return nil, errNoGroup
	}
	if cfg.NewTransport == nil {
		cfg.NewTransport = func(room [RoomSize]byte, self DeviceID) Transport {
			return NewLAN(LANConfig{Logf: cfg.Logf}, room, self)
		}
	}
	if cfg.OnChange == nil {
		cfg.OnChange = func() {}
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&cfg.StateEvery, 5*time.Second)
	def(&cfg.IdleEvery, 15*time.Second)
	def(&cfg.PeerTimeout, 40*time.Second)
	def(&cfg.RequestTimeout, 10*time.Second)
	def(&cfg.TransferTimeout, 30*time.Second)
	cfg.Kind = cleanKind(cfg.Kind)

	n := &Node{
		cfg: cfg, self: cfg.Store.DeviceID(),
		kick: make(chan struct{}, 1), handling: make(chan struct{}, 8),
	}
	n.en = newEnroller(cfg.Store, cfg.UserID, n.self)
	n.en.name = func() (string, string) { return n.Name(), n.cfg.Kind }
	n.en.logf = cfg.Logf
	n.en.changed = cfg.OnChange
	n.en.acct = cfg.Account
	n.en.joined = func() {
		// Called from a transport goroutine, which a rekey waits for.
		go func() {
			if err := n.rekey(false); err != nil {
				n.cfg.Logf("connect: could not join the group: %v", err)
			}
		}()
	}
	return n, nil
}

// ID is this device's id.
func (n *Node) ID() DeviceID { return n.self }

// UserID is the Deezer user the group belongs to.
func (n *Node) UserID() string { return n.cfg.UserID }

// Name is this device's name.
func (n *Node) Name() string {
	if name := n.cfg.Store.Name(); name != "" {
		return name
	}
	if name := CleanName(n.cfg.DefaultName); name != "" {
		return name
	}
	return "OpenDeezer"
}

// Running reports whether the node is started.
func (n *Node) Running() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.running
}

// Start opens the transport with the user's group secret (a new group of
// this device alone when there is none).
func (n *Node) Start() error {
	n.opMu.Lock()
	defer n.opMu.Unlock()
	n.mu.Lock()
	running := n.running
	n.mu.Unlock()
	if running {
		return nil
	}
	n.en.begin()
	return n.startLocked()
}

func (n *Node) startLocked() error {
	session, err := randomUint64()
	if err != nil {
		return err
	}
	n.session.Store(session)
	secret, err := n.cfg.Store.Secret(n.cfg.UserID, true)
	if err != nil {
		return err
	}
	keys, err := DeriveKeys(secret)
	if err != nil {
		return err
	}
	tr := n.cfg.NewTransport(keys.Room, n.self)
	if dt, ok := tr.(datagramTransport); ok {
		dt.SetDatagramHandler(func(b []byte, from *net.UDPAddr) { n.en.receive(b, from) })
		n.en.setOut(dt)
	} else {
		n.en.setOut(nil)
	}
	n.en.setRoom(keys.Room)
	n.mu.Lock()
	n.keys, n.tr = keys, tr
	n.peers, n.windows, n.waiters = map[DeviceID]*peer{}, map[DeviceID]*Window{}, map[string]waiter{}
	n.done = make(chan struct{})
	n.running = true
	n.mu.Unlock()
	if err := tr.Start(Hooks{Receive: n.receive, Greeting: n.greeting}); err != nil {
		n.mu.Lock()
		n.running, n.keys, n.tr = false, nil, nil
		close(n.done)
		n.mu.Unlock()
		n.en.setOut(nil)
		return err
	}
	n.wg.Add(1)
	go n.loop(n.done)
	n.cfg.OnChange()
	return nil
}

// Stop says goodbye and closes the transport.
func (n *Node) Stop() {
	n.opMu.Lock()
	defer n.opMu.Unlock()
	n.stopLocked()
	n.en.CancelJoin()
	n.en.shutdown() // deletes the pairing playlists still there
}

func (n *Node) stopLocked() {
	n.mu.Lock()
	if !n.running {
		n.mu.Unlock()
		return
	}
	n.mu.Unlock()
	n.broadcast(Message{Type: TypeBye})
	n.mu.Lock()
	n.running = false
	tr := n.tr
	close(n.done)
	for id, w := range n.waiters {
		close(w.ch)
		delete(n.waiters, id)
	}
	n.mu.Unlock()
	time.Sleep(50 * time.Millisecond) // let the goodbye leave
	n.en.setOut(nil)
	_ = tr.Close()
	n.wg.Wait()
	n.mu.Lock()
	n.tr, n.keys, n.peers = nil, nil, nil
	n.mu.Unlock()
	n.cfg.OnChange()
}

// rekey starts over with the stored secret: after a join, or with a new one
// after a reset.
func (n *Node) rekey(fresh bool) error {
	n.opMu.Lock()
	defer n.opMu.Unlock()
	n.mu.Lock()
	running := n.running
	n.mu.Unlock()
	n.stopLocked()
	if fresh {
		k, err := NewSecret()
		if err != nil {
			return err
		}
		if err := n.cfg.Store.SetSecret(n.cfg.UserID, k); err != nil {
			return err
		}
	}
	if !running && !fresh {
		return nil
	}
	return n.startLocked()
}

// Reset leaves the group: this device gets a new secret, so the others no
// longer see it, and it them, until they are paired again.
func (n *Node) Reset() error {
	n.en.CancelJoin()
	n.en.openHereWindow() // a new group: the account's devices find it again
	return n.rekey(true)
}

// netFingerprint names the addresses of this device's interfaces, so a
// network change can be noticed. A variable for tests.
var netFingerprint = func() string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ""
	}
	out := make([]string, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, a.String())
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

// SetName renames this device and tells the others.
func (n *Node) SetName(name string) error {
	if err := n.cfg.Store.SetName(name); err != nil {
		return err
	}
	n.broadcast(n.helloMessage(""))
	n.cfg.OnChange()
	return nil
}

// ---- enrolment ----

// StartJoin asks nearby devices of the same user for their group secret.
func (n *Node) StartJoin() error {
	if !n.Running() {
		return ErrNotRunning
	}
	return n.en.StartJoin()
}

// CancelJoin stops a join.
func (n *Node) CancelJoin() { n.en.CancelJoin() }

// AutoPairPaused reports whether automatic pairing is paused for a while.
func (n *Node) AutoPairPaused() bool { return n.en.AutoPaused() }

// JoinStatus is the state of a join started here.
func (n *Node) JoinStatus() JoinStatus { return n.en.JoinStatus() }

// JoinRequests lists the devices that wait for their code to be typed here.
func (n *Node) JoinRequests() []JoinRequest {
	if !n.Running() {
		return nil
	}
	return n.en.Requests()
}

// Approve sends the group secret to a device whose code is code.
func (n *Node) Approve(id DeviceID, code string) error { return n.en.Approve(id, code) }

// Reject refuses a device's request.
func (n *Node) Reject(id DeviceID) error { return n.en.Reject(id) }

// ---- peers ----

// Peers lists this device first, then the others by name.
func (n *Node) Peers() []PeerInfo {
	out := []PeerInfo{{ID: n.self.String(), Name: n.Name(), Kind: n.cfg.Kind, Version: n.cfg.Version, Self: true}}
	now := time.Now()
	n.mu.Lock()
	var others []PeerInfo
	for id, p := range n.peers {
		if p.hello.Kind == "" {
			continue // not introduced yet
		}
		others = append(others, n.infoLocked(id, p, now))
	}
	n.mu.Unlock()
	sort.Slice(others, func(i, j int) bool {
		if others[i].Name != others[j].Name {
			return others[i].Name < others[j].Name
		}
		return others[i].ID < others[j].ID
	})
	return append(out, others...)
}

func (n *Node) infoLocked(id DeviceID, p *peer, now time.Time) PeerInfo {
	pi := PeerInfo{ID: id.String(), Name: p.hello.Name, Kind: p.hello.Kind, Version: p.hello.Version}
	if p.state != nil {
		st := *p.state
		if st.Status == "playing" {
			st.PositionMS += now.Sub(p.stateAt).Milliseconds()
			if st.DurationMS > 0 && st.PositionMS > st.DurationMS {
				st.PositionMS = st.DurationMS
			}
		}
		pi.State = &st
	}
	return pi
}

func (n *Node) peerInfo(id DeviceID) PeerInfo {
	if id == n.self {
		return PeerInfo{ID: id.String(), Name: n.Name(), Kind: n.cfg.Kind, Version: n.cfg.Version, Self: true}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if p, ok := n.peers[id]; ok {
		return n.infoLocked(id, p, time.Now())
	}
	return PeerInfo{ID: id.String()}
}

// Publish tells the others this device's player changed. Cheap and
// coalescing: call it on every change.
func (n *Node) Publish() {
	select {
	case n.kick <- struct{}{}:
	default:
	}
}

// ---- requests ----

// Command acts on a device's player: a peer's, or this device's own.
func (n *Node) Command(ctx context.Context, to DeviceID, c Command) error {
	if to == n.self {
		return n.cfg.Handler.Command(n.peerInfo(n.self), c)
	}
	if c.Name == CmdTakeOver {
		return n.Transfer(ctx, mustArg(c), to)
	}
	_, err := n.request(ctx, to, Message{Type: TypeCommand, Command: &c}, n.cfg.RequestTimeout)
	return err
}

func mustArg(c Command) DeviceID {
	var a struct {
		From string `json:"from"`
	}
	_ = json.Unmarshal(c.Args, &a)
	id, _ := ParseDeviceID(a.From)
	return id
}

// QueueOf fetches a peer's queue.
func (n *Node) QueueOf(ctx context.Context, id DeviceID) (*Queue, error) {
	if id == n.self {
		return n.cfg.Handler.Queue()
	}
	m, err := n.request(ctx, id, Message{Type: TypeQueueGet}, n.cfg.RequestTimeout)
	if err != nil {
		return nil, err
	}
	if m.Queue == nil {
		return nil, &RemoteError{Reason: ReasonFailed}
	}
	return m.Queue, nil
}

// Transfer moves playback from one device to another; either may be this one.
// It returns when the target has taken over (or failed to).
func (n *Node) Transfer(ctx context.Context, from, to DeviceID) error {
	if from.IsZero() || to.IsZero() {
		return ErrUnknownPeer
	}
	if from == to {
		return ErrSelf
	}
	if to == n.self {
		return n.takeOver(ctx, from)
	}
	args, _ := json.Marshal(map[string]string{"from": from.String()})
	_, err := n.request(ctx, to, Message{Type: TypeCommand, Command: &Command{Name: CmdTakeOver, Args: args}}, n.cfg.TransferTimeout+n.cfg.RequestTimeout)
	return err
}

// takeOver continues here what the device from plays.
func (n *Node) takeOver(ctx context.Context, from DeviceID) error {
	if !n.takingOver.CompareAndSwap(false, true) {
		return &RemoteError{Reason: ReasonBusy}
	}
	defer n.takingOver.Store(false)
	m, err := n.request(ctx, from, Message{Type: TypeTransferGet}, n.cfg.RequestTimeout)
	if err != nil {
		return err
	}
	if m.Transfer == nil {
		return &RemoteError{Reason: ReasonFailed}
	}
	err = n.cfg.Handler.Adopt(n.peerInfo(from), m.Transfer)
	done := &TransferDone{From: from.String(), To: n.self.String(), OK: err == nil}
	if err != nil {
		done.Reason = ReasonFailed
		var re *RemoteError
		if errors.As(err, &re) {
			done.Reason = re.Reason
		}
	}
	n.broadcast(Message{Type: TypeTransferDone, Done: done})
	return err
}

func newRequestID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// request sends a directed message and waits for its answer.
func (n *Node) request(ctx context.Context, to DeviceID, m Message, timeout time.Duration) (*Message, error) {
	if to == n.self {
		return nil, ErrSelf
	}
	n.mu.Lock()
	if !n.running {
		n.mu.Unlock()
		return nil, ErrNotRunning
	}
	p, ok := n.peers[to]
	if !ok {
		n.mu.Unlock()
		return nil, ErrUnknownPeer
	}
	m.ID = newRequestID()
	m.For = sessionString(p.session)
	ch := make(chan *Message, 1)
	n.waiters[m.ID] = waiter{from: to, ch: ch}
	n.mu.Unlock()
	defer func() {
		n.mu.Lock()
		delete(n.waiters, m.ID)
		n.mu.Unlock()
	}()
	if err := n.send(to, m); err != nil {
		return nil, err
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case r, ok := <-ch:
		if !ok {
			return nil, ErrNotRunning
		}
		if r.Type == TypeError {
			return nil, &RemoteError{Reason: r.Error}
		}
		return r, nil
	case <-t.C:
		return nil, ErrTimeout
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ---- frames ----

func (n *Node) seal(to DeviceID, m Message) ([]byte, Transport, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return nil, nil, err
	}
	if len(b) > MaxMessageSize {
		return nil, nil, errors.New("connect: message too large")
	}
	n.mu.Lock()
	keys, tr := n.keys, n.tr
	n.mu.Unlock()
	if keys == nil || tr == nil {
		return nil, nil, ErrNotRunning
	}
	h := Header{Sender: n.self, To: to, Session: n.session.Load(), Counter: n.counter.Add(1)}
	return keys.Seal(h, b), tr, nil
}

func (n *Node) send(to DeviceID, m Message) error {
	frame, tr, err := n.seal(to, m)
	if err != nil {
		return err
	}
	return tr.Send(to, frame)
}

func (n *Node) broadcast(m Message) {
	_ = n.send(DeviceID{}, m)
}

func (n *Node) helloMessage(re string) Message {
	st := n.cfg.Handler.State()
	return Message{Type: TypeHello, Re: re, Hello: &Hello{Name: n.Name(), Kind: n.cfg.Kind, Version: n.cfg.Version}, State: &st}
}

func (n *Node) greeting() []byte {
	frame, _, err := n.seal(DeviceID{}, n.helloMessage(""))
	if err != nil {
		return nil
	}
	return frame
}

// receive is Hooks.Receive.
func (n *Node) receive(frame []byte, link Link) {
	n.mu.Lock()
	keys := n.keys
	n.mu.Unlock()
	if keys == nil {
		return
	}
	h, payload, err := keys.Open(frame)
	if err != nil || h.Sender == n.self || (!h.To.IsZero() && h.To != n.self) {
		return
	}
	n.mu.Lock()
	if !n.running {
		n.mu.Unlock()
		return
	}
	w := n.windows[h.Sender]
	if w == nil {
		if len(n.windows) >= 256 {
			n.windows = map[DeviceID]*Window{}
		}
		w = &Window{}
		n.windows[h.Sender] = w
	}
	fresh := w.Accept(h.Session, h.Counter)
	n.mu.Unlock()
	if !fresh {
		return
	}
	link.Trust(h.Sender)
	var m Message
	if json.Unmarshal(payload, &m) != nil {
		return
	}
	n.handle(h, &m)
}

func (n *Node) handle(h Header, m *Message) {
	now := time.Now()
	changed := false
	n.mu.Lock()
	p, known := n.peers[h.Sender]
	if !known {
		if len(n.peers) >= lanMaxConns {
			n.mu.Unlock()
			return
		}
		p = &peer{}
		n.peers[h.Sender] = p
	}
	restarted := known && p.session != h.Session
	introduced := p.hello.Kind != ""
	p.session, p.seen = h.Session, now
	switch m.Type {
	case TypeHello:
		if m.Hello != nil {
			hello := Hello{Name: CleanName(m.Hello.Name), Kind: cleanKind(m.Hello.Kind), Version: CleanName(m.Hello.Version)}
			if hello.Name == "" {
				hello.Name = "OpenDeezer"
			}
			changed = p.hello != hello
			p.hello = hello
		}
		if m.State != nil {
			p.state, p.stateAt, changed = m.State, now, true
		}
	case TypeBye:
		delete(n.peers, h.Sender)
		n.mu.Unlock()
		n.cfg.OnChange()
		return
	case TypeState:
		if m.State != nil {
			p.state, p.stateAt, changed = m.State, now, true
		}
	case TypeAck, TypeError, TypeQueue, TypeTransfer:
		if w, ok := n.waiters[m.Re]; ok && w.from == h.Sender {
			delete(n.waiters, m.Re)
			w.ch <- m
		}
	}
	n.mu.Unlock()

	// Introduce this device to one that did not know it (or restarted).
	if m.Type == TypeHello && m.Re == "" && (!introduced || restarted) {
		_ = n.send(h.Sender, n.helloMessage("hello"))
	} else if !introduced && m.Type != TypeHello {
		// A device seen before its hello (this end restarted): ask for one.
		_ = n.send(h.Sender, n.helloMessage(""))
	}

	switch m.Type {
	case TypeCommand, TypeQueueGet, TypeTransferGet:
		if m.ID == "" || m.For != sessionString(n.session.Load()) {
			return // not for this run of this device
		}
		select {
		case n.handling <- struct{}{}:
		default:
			_ = n.send(h.Sender, Message{Type: TypeError, Re: m.ID, Error: ReasonBusy})
			return
		}
		n.wg.Add(1)
		go func() {
			defer n.wg.Done()
			defer func() { <-n.handling }()
			_ = n.send(h.Sender, n.serve(h.Sender, m))
		}()
	case TypeTransferDone:
		if d := m.Done; d != nil && d.OK && d.From == n.self.String() && d.To == h.Sender.String() {
			n.cfg.Handler.Release(n.peerInfo(h.Sender))
		}
		changed = true
	}
	if changed {
		n.cfg.OnChange()
	}
}

// serve answers a request of a peer.
func (n *Node) serve(from DeviceID, m *Message) Message {
	fail := func(reason string) Message { return Message{Type: TypeError, Re: m.ID, Error: reason} }
	reason := func(err error) string {
		var re *RemoteError
		if errors.As(err, &re) {
			return re.Reason
		}
		if errors.Is(err, ErrSelf) || errors.Is(err, ErrUnknownPeer) {
			return ReasonBadRequest
		}
		return ReasonFailed
	}
	switch m.Type {
	case TypeCommand:
		if m.Command == nil || m.Command.Name == "" {
			return fail(ReasonBadRequest)
		}
		var err error
		if m.Command.Name == CmdTakeOver {
			src := mustArg(*m.Command)
			if src.IsZero() {
				return fail(ReasonBadRequest)
			}
			ctx, cancel := context.WithTimeout(context.Background(), n.cfg.TransferTimeout)
			err = n.takeOver(ctx, src)
			cancel()
		} else {
			err = n.cfg.Handler.Command(n.peerInfo(from), *m.Command)
		}
		if err != nil {
			return fail(reason(err))
		}
		return Message{Type: TypeAck, Re: m.ID}
	case TypeQueueGet:
		q, err := n.cfg.Handler.Queue()
		if err != nil || q == nil {
			return fail(ReasonFailed)
		}
		return Message{Type: TypeQueue, Re: m.ID, Queue: q}
	default: // TypeTransferGet
		t, err := n.cfg.Handler.Snapshot()
		if err != nil || t == nil {
			if err != nil {
				return fail(reason(err))
			}
			return fail(ReasonNothing)
		}
		return Message{Type: TypeTransfer, Re: m.ID, Transfer: t}
	}
}

// loop publishes the state and runs the timers.
func (n *Node) loop(done chan struct{}) {
	defer n.wg.Done()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var last time.Time
	var lastSent []byte
	publish := func(force bool) {
		st := n.cfg.Handler.State()
		key := st
		key.PositionMS, key.AtMS = 0, 0
		b, _ := json.Marshal(key)
		every := n.cfg.IdleEvery
		if st.Status == "playing" || st.Status == "loading" {
			every = n.cfg.StateEvery
		}
		if !force && string(b) == string(lastSent) && time.Since(last) < every {
			return
		}
		st.AtMS = time.Now().UnixMilli()
		n.broadcast(Message{Type: TypeState, State: &st})
		last, lastSent = time.Now(), b
	}
	var due <-chan time.Time
	netSeen, netTicks := netFingerprint(), 0
	for {
		select {
		case <-done:
			return
		case <-n.kick:
			if due == nil {
				wait := 250*time.Millisecond - time.Since(last)
				if wait < 0 {
					wait = 0
				}
				due = time.After(wait)
			}
		case <-due:
			due = nil
			publish(true) // something changed, the position maybe
		case <-tick.C:
			if netTicks++; netTicks >= 30 {
				// A new network: say "here" again for a while.
				netTicks = 0
				if fp := netFingerprint(); fp != netSeen {
					netSeen = fp
					n.en.openHereWindow()
				}
			}
			n.en.tick()
			publish(false)
			n.expire()
		}
	}
}

func (n *Node) expire() {
	now := time.Now()
	gone := false
	n.mu.Lock()
	for id, p := range n.peers {
		if now.Sub(p.seen) > n.cfg.PeerTimeout {
			delete(n.peers, id)
			gone = true
		}
	}
	n.mu.Unlock()
	if gone {
		n.cfg.OnChange()
	}
}

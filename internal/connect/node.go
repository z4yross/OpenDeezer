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

// ResultHandler is a Handler whose commands may answer something
// (Message.Result). The Node calls CommandResult instead of Command when its
// Handler has it.
type ResultHandler interface {
	CommandResult(from PeerInfo, c Command) (json.RawMessage, error)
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
	// Relay adds a path through a relay for the devices the transport does
	// not reach (relay_transport.go). Nil: the transport alone.
	Relay *RelayOptions

	// Timing; the zero values are what the app uses.
	StateEvery      time.Duration // state while playing, default 5s
	IdleEvery       time.Duration // state otherwise (keepalive), default 15s
	PeerTimeout     time.Duration // a silent peer is gone after, default 40s
	RequestTimeout  time.Duration // default 8s
	TransferTimeout time.Duration // default 30s
	// PingAfter: a peer silent for this long is pinged (default 4s).
	// StaleAfter: a peer silent for this long is shown offline and its link
	// rebuilt; it stays listed until PeerTimeout (default 10s).
	PingAfter  time.Duration
	StaleAfter time.Duration
	// RetryEvery is the first resend of an unanswered request; later ones
	// back off to 2s (default 400ms).
	RetryEvery time.Duration

	// tick is the period of the timers (default 1s); tests shorten it.
	tick time.Duration
}

// PeerInfo is a device of the group as this one sees it.
type PeerInfo struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Version string `json:"version"`
	Self    bool   `json:"self"`
	// Online is false while the device has been quiet for a while (its link
	// is being rebuilt); it stays listed until it has been gone for longer.
	Online bool `json:"online"`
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
	// Liveness: when it was last pinged, whether it ever answered a ping (an
	// older build does not), whether it is shown offline, and when its link
	// was last rebuilt.
	pinged   time.Time
	pongs    bool
	stale    bool
	redialed time.Time
}

type waiter struct {
	from     DeviceID
	ch       chan *Message
	progress chan struct{} // TypeWorking arrived
}

// served is a request of a peer this device has seen: being carried out
// (reply nil), or carried out with that answer. Commands keep their answer,
// so that a copy is answered without doing it twice; reads are served again.
type served struct {
	at    time.Time
	reply *Message
}

const (
	servedPerPeer = 128
	servedFor     = 2 * time.Minute
)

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
	served  map[DeviceID]map[string]*served
	done    chan struct{}
	wg      sync.WaitGroup

	kick       chan struct{}
	handling   chan struct{} // bounds the requests served at once
	takingOver atomic.Bool

	// One player per group (claim.go): this device's claim (State.ActiveAt),
	// the latest claim heard of from anybody, whether the player was playing
	// when last looked at, and a stop for a newer player under way.
	claim     int64
	maxClaim  int64
	wasActive bool
	yielding  atomic.Bool

	// stateMu orders the reads of this device's player with their numbers
	// (State.Seq, stateSeq): a later number is never an older read.
	stateMu  sync.Mutex
	stateSeq uint64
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
	def(&cfg.RequestTimeout, 8*time.Second)
	def(&cfg.TransferTimeout, 30*time.Second)
	def(&cfg.PingAfter, 4*time.Second)
	def(&cfg.StaleAfter, 10*time.Second)
	def(&cfg.RetryEvery, 400*time.Millisecond)
	def(&cfg.tick, time.Second)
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
	tr := attachRelay(n.cfg.NewTransport(keys.Room, n.self), n.cfg.Relay, secret, n.self, n.cfg.Logf)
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
	n.served = map[DeviceID]map[string]*served{}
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
	out := []PeerInfo{{ID: n.self.String(), Name: n.Name(), Kind: n.cfg.Kind, Version: n.cfg.Version, Self: true, Online: true}}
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
	pi := PeerInfo{ID: id.String(), Name: p.hello.Name, Kind: p.hello.Kind, Version: p.hello.Version, Online: !p.stale}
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
		return PeerInfo{ID: id.String(), Name: n.Name(), Kind: n.cfg.Kind, Version: n.cfg.Version, Self: true, Online: true}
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

// CommandResult is Command for a command that answers something (an Invite
// for CmdInviteGet): it returns the recipient's Message.Result. A device
// that answered without one (it predates results) is reported as
// RemoteError ReasonUnsupported.
func (n *Node) CommandResult(ctx context.Context, to DeviceID, c Command) (json.RawMessage, error) {
	if c.Name == CmdTakeOver {
		return nil, &RemoteError{Reason: ReasonBadRequest}
	}
	var (
		res json.RawMessage
		err error
	)
	if to == n.self {
		res, err = n.runCommand(n.peerInfo(n.self), c)
	} else {
		var m *Message
		m, err = n.request(ctx, to, Message{Type: TypeCommand, Command: &c}, n.cfg.RequestTimeout)
		if m != nil {
			res = m.Result
		}
	}
	if err != nil {
		return nil, err
	}
	if len(res) == 0 {
		return nil, &RemoteError{Reason: ReasonUnsupported}
	}
	return res, nil
}

// runCommand carries a command out on this device's player.
func (n *Node) runCommand(from PeerInfo, c Command) (json.RawMessage, error) {
	if rh, ok := n.cfg.Handler.(ResultHandler); ok {
		return rh.CommandResult(from, c)
	}
	return nil, n.cfg.Handler.Command(from, c)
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

// request sends a directed message and waits for its answer. An unanswered
// request is sent again (same ID: the recipient carries it out once), first
// after RetryEvery, then backing off to 2s; after two copies went
// unanswered the link is rebuilt, since it may be dead without either end
// knowing. A device that says it is working on it is waited for without
// suspecting the link.
func (n *Node) request(ctx context.Context, to DeviceID, m Message, timeout time.Duration) (*Message, error) {
	if to == n.self {
		return nil, ErrSelf
	}
	start := time.Now()
	what := m.Type
	if m.Command != nil {
		what = m.Command.Name
	}
	logEnd := func(outcome string, sends int) {
		n.cfg.Logf("connect: -> %s to %s: %s in %dms (%d sent)", what, shortID(to), outcome, time.Since(start).Milliseconds(), sends)
	}
	// A device that restarted a moment ago is known again once it greets.
	if err := n.waitPeer(ctx, to, min(timeout, 2*time.Second)); err != nil {
		logEnd(errString(err), 0)
		return nil, err
	}
	m.ID = newRequestID()
	ch, progress := make(chan *Message, 1), make(chan struct{}, 1)
	n.mu.Lock()
	if !n.running {
		n.mu.Unlock()
		return nil, ErrNotRunning
	}
	n.waiters[m.ID] = waiter{from: to, ch: ch, progress: progress}
	n.mu.Unlock()
	defer func() {
		n.mu.Lock()
		delete(n.waiters, m.ID)
		n.mu.Unlock()
	}()

	overall := time.NewTimer(timeout)
	defer overall.Stop()
	resend := time.NewTimer(0)
	defer resend.Stop()
	sends, working, redialed := 0, false, false
	every := n.cfg.RetryEvery
	for {
		select {
		case r, ok := <-ch:
			if !ok {
				logEnd("stopped", sends)
				return nil, ErrNotRunning
			}
			if r.Type == TypeError {
				logEnd("refused ("+r.Error+")", sends)
				return nil, &RemoteError{Reason: r.Error}
			}
			logEnd("ok", sends)
			return r, nil
		case <-progress:
			working = true
		case <-resend.C:
			n.mu.Lock()
			p, ok := n.peers[to]
			var session uint64
			if ok {
				session = p.session
			}
			n.mu.Unlock()
			if !ok {
				logEnd("device gone", sends)
				return nil, ErrUnknownPeer
			}
			if sends >= 2 && !working && !redialed {
				redialed = true
				n.redial(to, true, "no answer")
			}
			m.For = sessionString(session)
			err := n.send(to, m)
			sends++
			next := every
			switch {
			case errors.Is(err, ErrUnreachable):
				// No link at all right now: ask for one, look again soon.
				n.redial(to, false, "no link")
				next = 150 * time.Millisecond
			case err != nil:
				logEnd(errString(err), sends)
				return nil, err
			case working:
				next = 2 * time.Second
			default:
				every = min(every*3/2, 2*time.Second)
			}
			resend.Reset(next)
		case <-overall.C:
			logEnd("timeout", sends)
			return nil, ErrTimeout
		case <-ctx.Done():
			logEnd(errString(ctx.Err()), sends)
			return nil, ctx.Err()
		}
	}
}

// waitPeer waits up to d for a device to be known and introduced.
func (n *Node) waitPeer(ctx context.Context, id DeviceID, d time.Duration) error {
	deadline := time.Now().Add(d)
	for {
		n.mu.Lock()
		running := n.running
		p, ok := n.peers[id]
		ready := ok && p.hello.Kind != ""
		n.mu.Unlock()
		switch {
		case !running:
			return ErrNotRunning
		case ready:
			return nil
		case time.Now().After(deadline):
			return ErrUnknownPeer
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// redial asks the transport to rebuild the link to id (see Redialer).
func (n *Node) redial(id DeviceID, drop bool, why string) {
	n.mu.Lock()
	tr := n.tr
	if p := n.peers[id]; p != nil && drop {
		p.redialed = time.Now()
	}
	n.mu.Unlock()
	if r, ok := tr.(Redialer); ok {
		if drop {
			n.cfg.Logf("connect: link to %s rebuilt (%s)", shortID(id), why)
		}
		r.Redial(id, drop)
	}
}

// shortID is a device id cut for the log: enough to tell devices apart.
func shortID(id DeviceID) string { return id.String()[:6] }

func errString(err error) string {
	switch {
	case errors.Is(err, ErrUnknownPeer):
		return "unknown device"
	case errors.Is(err, ErrUnreachable):
		return "unreachable"
	case errors.Is(err, ErrNotRunning):
		return "not running"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	return "failed"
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
	st := n.localState()
	hello := &Hello{Name: n.Name(), Kind: n.cfg.Kind, Version: n.cfg.Version}
	if r := n.cfg.Store.RelayChoice(); r.URL != "" || r.At != 0 {
		hello.Relay = &r
	}
	return Message{Type: TypeHello, Re: re, Hello: hello, State: &st}
}

// SetRelay stores the relay address (Store.SetRelay) and shares it with the
// group's devices, which adopt it: the owner types it once. "" switches the
// relay off on all of them.
func (n *Node) SetRelay(addr string) error {
	if err := n.cfg.Store.SetRelay(addr); err != nil {
		return err
	}
	if n.Running() {
		n.broadcast(n.helloMessage(""))
	}
	n.cfg.OnChange()
	return nil
}

// adoptRelay takes the relay setting a device of the group shared, when it
// is later than this device's.
func (n *Node) adoptRelay(from DeviceID, r *RelaySetting) {
	if r == nil {
		return
	}
	ok, err := n.cfg.Store.AdoptRelay(*r)
	switch {
	case err != nil:
		n.cfg.Logf("connect: relay setting of %s refused: %v", shortID(from), err)
	case ok:
		on := "off"
		if r.URL != "" {
			on = "on"
		}
		n.cfg.Logf("connect: relay setting taken from %s (relay %s)", shortID(from), on)
		n.cfg.OnChange()
	}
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
	var heard *State // the sender's player, when this message carries it
	var shared *RelaySetting
	restarted := known && p.session != h.Session
	introduced := p.hello.Kind != ""
	p.session, p.seen = h.Session, now
	if p.stale {
		p.stale, changed = false, true
		n.cfg.Logf("connect: %s is back", shortID(h.Sender))
	}
	if restarted {
		delete(n.served, h.Sender) // its requests of the last run are over
	}
	switch m.Type {
	case TypeHello:
		if m.Hello != nil {
			hello := Hello{Name: CleanName(m.Hello.Name), Kind: cleanKind(m.Hello.Kind), Version: CleanName(m.Hello.Version)}
			if hello.Name == "" {
				hello.Name = "OpenDeezer"
			}
			if p.hello != hello {
				changed = true
				if p.hello.Kind == "" {
					n.cfg.Logf("connect: %s (%s) found", shortID(h.Sender), hello.Kind)
				}
			}
			p.hello = hello
			shared = m.Hello.Relay
		}
		if m.State != nil && p.newerState(m.State, restarted) {
			p.state, p.stateAt, changed = m.State, now, true
			heard = m.State
		}
	case TypeBye:
		delete(n.peers, h.Sender)
		delete(n.served, h.Sender)
		n.mu.Unlock()
		n.cfg.Logf("connect: %s left", shortID(h.Sender))
		n.cfg.OnChange()
		return
	case TypeState:
		if m.State != nil && p.newerState(m.State, restarted) {
			p.state, p.stateAt, changed = m.State, now, true
			heard = m.State
		}
	case TypePong:
		p.pongs = true
	case TypeAck, TypeError, TypeQueue, TypeTransfer:
		if m.Type == TypeAck && m.State != nil && p.newerState(m.State, restarted) {
			// The state right after the command: shown at once.
			p.state, p.stateAt, changed = m.State, now, true
			heard = m.State
		}
		if w, ok := n.waiters[m.Re]; ok && w.from == h.Sender {
			delete(n.waiters, m.Re)
			w.ch <- m
		}
	case TypeWorking:
		if w, ok := n.waiters[m.Re]; ok && w.from == h.Sender {
			select {
			case w.progress <- struct{}{}:
			default:
			}
		}
	}
	if heard != nil && heard.ActiveAt > n.maxClaim {
		n.maxClaim = heard.ActiveAt
	}
	n.mu.Unlock()
	if heard != nil && heard.Status == "playing" {
		// Another device plays: if it started after this one, this one stops.
		n.arbitrate(n.localState())
	}

	n.adoptRelay(h.Sender, shared)

	// Introduce this device to one that did not know it (or restarted).
	if m.Type == TypeHello && m.Re == "" && (!introduced || restarted) {
		_ = n.send(h.Sender, n.helloMessage("hello"))
	} else if !introduced && m.Type != TypeHello {
		// A device seen before its hello (this end restarted): ask for one.
		_ = n.send(h.Sender, n.helloMessage(""))
	}

	switch m.Type {
	case TypePing:
		_ = n.send(h.Sender, Message{Type: TypePong, Re: m.ID})
	case TypeCommand, TypeQueueGet, TypeTransferGet:
		if m.ID == "" || m.For != sessionString(n.session.Load()) {
			break // not for this run of this device
		}
		n.serveRequest(h.Sender, m)
	case TypeTransferDone:
		if d := m.Done; d != nil && d.OK && d.From == n.self.String() && d.To == h.Sender.String() {
			n.cfg.Logf("connect: playback taken over by %s", shortID(h.Sender))
			n.cfg.Handler.Release(n.peerInfo(h.Sender))
			n.released()
		}
		changed = true
	}
	if changed {
		n.cfg.OnChange()
	}
}

// serveRequest carries out a peer's request once, however many copies of it
// arrive: a copy of one under way is answered "working", a copy of a
// command carried out gets the answer again (with the state now).
func (n *Node) serveRequest(from DeviceID, m *Message) {
	now := time.Now()
	n.mu.Lock()
	if !n.running {
		n.mu.Unlock()
		return
	}
	seen := n.served[from]
	if seen == nil {
		seen = map[string]*served{}
		n.served[from] = seen
	}
	if e, ok := seen[m.ID]; ok {
		var reply Message
		if e.reply == nil {
			reply = Message{Type: TypeWorking, Re: m.ID}
		} else {
			reply = *e.reply
		}
		n.mu.Unlock()
		if reply.Type == TypeAck {
			st := n.localState()
			reply.State = &st
		}
		_ = n.send(from, reply)
		return
	}
	if len(seen) >= servedPerPeer {
		var oldest string
		for id, e := range seen {
			if oldest == "" || e.at.Before(seen[oldest].at) {
				oldest = id
			}
		}
		delete(seen, oldest)
	}
	entry := &served{at: now}
	seen[m.ID] = entry
	n.mu.Unlock()

	forget := func() {
		n.mu.Lock()
		if s := n.served[from]; s != nil && s[m.ID] == entry {
			delete(s, m.ID)
		}
		n.mu.Unlock()
	}
	select {
	case n.handling <- struct{}{}:
	default:
		forget() // a copy may be served once there is room
		_ = n.send(from, Message{Type: TypeError, Re: m.ID, Error: ReasonBusy})
		return
	}
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		defer func() { <-n.handling }()
		what := m.Type
		if m.Command != nil {
			what = m.Command.Name
		}
		reply := n.serve(from, m)
		if m.Type == TypeCommand {
			n.mu.Lock()
			r := reply
			r.State = nil
			entry.reply = &r
			n.mu.Unlock()
		} else {
			forget() // reads are cheap to serve again, and their answers large
		}
		outcome := "ok"
		if reply.Type == TypeError {
			outcome = "refused (" + reply.Error + ")"
		}
		n.cfg.Logf("connect: <- %s from %s: %s in %dms", what, shortID(from), outcome, time.Since(now).Milliseconds())
		_ = n.send(from, reply)
		if m.Type == TypeCommand {
			n.Publish()
		}
	}()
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
		var (
			err    error
			result json.RawMessage
		)
		if m.Command.Name == CmdTakeOver {
			src := mustArg(*m.Command)
			if src.IsZero() {
				return fail(ReasonBadRequest)
			}
			ctx, cancel := context.WithTimeout(context.Background(), n.cfg.TransferTimeout)
			err = n.takeOver(ctx, src)
			cancel()
		} else {
			result, err = n.runCommand(n.peerInfo(from), *m.Command)
		}
		if err != nil {
			return fail(reason(err))
		}
		st := n.localState()
		return Message{Type: TypeAck, Re: m.ID, State: &st, Result: result}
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

// stateRepeats are the extra copies of a changed state, after the first:
// a transport may lose frames, and a state that changed is what the other
// devices are waiting for. A newer change starts the series again.
var stateRepeats = []time.Duration{300 * time.Millisecond, 1200 * time.Millisecond}

// loop publishes the state and runs the timers.
func (n *Node) loop(done chan struct{}) {
	defer n.wg.Done()
	tick := time.NewTicker(n.cfg.tick)
	defer tick.Stop()
	var last time.Time
	var lastSent []byte
	publish := func(force bool) {
		st := n.localState()
		n.arbitrate(st)
		key := st
		key.PositionMS, key.AtMS, key.Seq = 0, 0, 0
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
	var due, again <-chan time.Time
	repeat := 0
	netSeen, netTicks := netFingerprint(), 0
	for {
		select {
		case <-done:
			return
		case <-n.kick:
			if due == nil {
				// Coalesce a burst of changes, but not for long: the other
				// devices show this player.
				wait := 50*time.Millisecond - time.Since(last)
				if wait < 0 {
					wait = 0
				}
				due = time.After(wait)
			}
		case <-due:
			due = nil
			publish(true) // something changed, the position maybe
			repeat, again = 0, time.After(stateRepeats[0])
		case <-again:
			again = nil
			publish(true)
			if repeat++; repeat < len(stateRepeats) {
				again = time.After(stateRepeats[repeat] - stateRepeats[repeat-1])
			}
		case <-tick.C:
			if netTicks++; netTicks >= 30 {
				netTicks = 0
				// Say hello again now and then: it carries the relay
				// setting, for a device that missed its change.
				n.broadcast(n.helloMessage(""))
				// A new network: say "here" again for a while.
				if fp := netFingerprint(); fp != netSeen {
					netSeen = fp
					n.en.openHereWindow()
				}
			}
			n.en.tick()
			publish(false)
			n.liveness()
			n.expire()
		}
	}
}

// liveness pings the devices that have been quiet, shows offline (and
// rebuilds the link to) those quiet for too long. An offline device stays
// listed: it comes back with its next frame, and only goes after
// PeerTimeout, so a short drop-out does not make it blink in the list.
func (n *Node) liveness() {
	now := time.Now()
	var ping, rebuild []DeviceID
	changed := false
	n.mu.Lock()
	for id, p := range n.peers {
		if p.hello.Kind == "" {
			continue
		}
		quiet := now.Sub(p.seen)
		if quiet >= n.cfg.PingAfter && now.Sub(p.pinged) >= n.cfg.PingAfter/2 {
			p.pinged = now
			ping = append(ping, id)
		}
		staleAfter := n.cfg.StaleAfter
		if !p.pongs {
			// An older build answers no ping; it says "here" every IdleEvery.
			staleAfter = max(staleAfter, n.cfg.IdleEvery+n.cfg.StaleAfter/2)
		}
		if quiet < staleAfter {
			continue
		}
		if !p.stale {
			p.stale, changed = true, true
			n.cfg.Logf("connect: %s quiet for %dms, shown offline", shortID(id), quiet.Milliseconds())
		}
		if now.Sub(p.redialed) >= n.cfg.StaleAfter/2 {
			rebuild = append(rebuild, id)
		}
	}
	n.mu.Unlock()
	for _, id := range ping {
		_ = n.send(id, Message{Type: TypePing, ID: newRequestID()})
	}
	for _, id := range rebuild {
		n.redial(id, true, "quiet")
	}
	if changed {
		n.cfg.OnChange()
	}
}

func (n *Node) expire() {
	now := time.Now()
	gone := false
	n.mu.Lock()
	for id, p := range n.peers {
		if now.Sub(p.seen) > n.cfg.PeerTimeout {
			delete(n.peers, id)
			delete(n.served, id)
			gone = true
			n.cfg.Logf("connect: %s gone (quiet for %ds)", shortID(id), int(now.Sub(p.seen).Seconds()))
		}
	}
	for id, seen := range n.served {
		for rid, e := range seen {
			if e.reply != nil && now.Sub(e.at) > servedFor {
				delete(seen, rid)
			}
		}
		if len(seen) == 0 {
			delete(n.served, id)
		}
	}
	n.mu.Unlock()
	if gone {
		n.cfg.OnChange()
	}
}

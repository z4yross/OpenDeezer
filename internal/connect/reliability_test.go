package connect

import (
	"context"
	"fmt"
	"math/rand"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ---- a lossy network: frames are dropped, delayed and reordered ----
//
// It stands for the worst a Transport may do under its contract (best effort:
// frames may be dropped, duplicated or reordered). A link can also be cut
// one way, the way a TCP connection to a phone that was frozen goes dead
// without either end noticing: frames vanish until the link is rebuilt
// (Redial with drop).

type lossyNet struct {
	mu      sync.Mutex
	rng     *rand.Rand
	members map[DeviceID]*lossyTransport
	loss    float64
	delay   time.Duration
	jitter  time.Duration
	cut     map[[2]DeviceID]bool // from, to: frames vanish
	redials atomic.Int64
	dropped atomic.Int64
	sent    atomic.Int64
}

func newLossyNet(loss float64, delay, jitter time.Duration) *lossyNet {
	return &lossyNet{rng: rand.New(rand.NewSource(7)), members: map[DeviceID]*lossyTransport{}, loss: loss, delay: delay, jitter: jitter, cut: map[[2]DeviceID]bool{}}
}

func (ln *lossyNet) transport(room [RoomSize]byte, self DeviceID) Transport {
	return &lossyTransport{n: ln, self: self}
}

func (ln *lossyNet) setLoss(loss float64) {
	ln.mu.Lock()
	ln.loss = loss
	ln.mu.Unlock()
}

func (ln *lossyNet) cutLink(from, to DeviceID) {
	ln.mu.Lock()
	ln.cut[[2]DeviceID{from, to}] = true
	ln.mu.Unlock()
}

type lossyTransport struct {
	n      *lossyNet
	self   DeviceID
	hooks  Hooks
	closed atomic.Bool
}

func (t *lossyTransport) Start(h Hooks) error {
	t.hooks = h
	t.n.mu.Lock()
	var others []*lossyTransport
	for _, m := range t.n.members {
		others = append(others, m)
	}
	t.n.members[t.self] = t
	t.n.mu.Unlock()
	// A new link: both ends greet, reliably (it is the connection set-up).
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

func (t *lossyTransport) Send(to DeviceID, frame []byte) error {
	t.n.mu.Lock()
	var targets []*lossyTransport
	for id, m := range t.n.members {
		if id != t.self && (to.IsZero() || id == to) {
			targets = append(targets, m)
		}
	}
	type hop struct {
		m     *lossyTransport
		after time.Duration
	}
	var hops []hop
	for _, m := range targets {
		t.n.sent.Add(1)
		if t.n.cut[[2]DeviceID{t.self, m.self}] || t.n.rng.Float64() < t.n.loss {
			t.n.dropped.Add(1)
			continue
		}
		d := t.n.delay
		if t.n.jitter > 0 {
			d += time.Duration(t.n.rng.Int63n(int64(t.n.jitter)))
		}
		hops = append(hops, hop{m, d})
	}
	t.n.mu.Unlock()
	if !to.IsZero() && len(targets) == 0 {
		return ErrUnreachable
	}
	for _, h := range hops {
		f := append([]byte(nil), frame...)
		go func(h hop) {
			time.Sleep(h.after)
			if !h.m.closed.Load() {
				h.m.hooks.Receive(f, nopLink{})
			}
		}(h)
	}
	return nil
}

// Redial rebuilds the links to id: a cut link works again, and both ends
// greet each other as on a new connection.
func (t *lossyTransport) Redial(id DeviceID, drop bool) {
	t.n.redials.Add(1)
	if !drop {
		return
	}
	t.n.mu.Lock()
	cutAny := t.n.cut[[2]DeviceID{t.self, id}] || t.n.cut[[2]DeviceID{id, t.self}]
	delete(t.n.cut, [2]DeviceID{t.self, id})
	delete(t.n.cut, [2]DeviceID{id, t.self})
	o := t.n.members[id]
	t.n.mu.Unlock()
	if cutAny && o != nil {
		go func() {
			time.Sleep(20 * time.Millisecond) // a TCP connect on the LAN
			if g := t.hooks.Greeting(); g != nil {
				o.hooks.Receive(g, nopLink{})
			}
			if g := o.hooks.Greeting(); g != nil {
				t.hooks.Receive(g, nopLink{})
			}
		}()
	}
}

func (t *lossyTransport) Close() error {
	t.closed.Store(true)
	t.n.mu.Lock()
	if t.n.members[t.self] == t {
		delete(t.n.members, t.self)
	}
	t.n.mu.Unlock()
	return nil
}

// countingPlayer records every command it carries out.
type countingPlayer struct {
	fakePlayer
	cmu  sync.Mutex
	seen map[string]int
}

func (c *countingPlayer) Command(from PeerInfo, cmd Command) error {
	c.cmu.Lock()
	c.seen[cmd.Name+string(cmd.Args)]++
	c.cmu.Unlock()
	return c.fakePlayer.Command(from, cmd)
}

// lossyPair builds two nodes of one group (the secret is shared up front:
// pairing is not what is tested) on a lossy network.
func lossyPair(t *testing.T, ln *lossyNet, tune func(*Config)) (a, b *Node, pa, pb *countingPlayer) {
	t.Helper()
	secret, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name string) (*Node, *countingPlayer) {
		store, err := OpenStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		_ = store.SetName(name)
		if err := store.SetSecret("42", secret); err != nil {
			t.Fatal(err)
		}
		p := &countingPlayer{fakePlayer: fakePlayer{state: State{Status: "paused", Repeat: "off"}}, seen: map[string]int{}}
		cfg := Config{
			Store: store, UserID: "42", Kind: KindDesktop, Version: "test", Handler: p,
			NewTransport: ln.transport, RequestTimeout: 4 * time.Second, TransferTimeout: 5 * time.Second,
			Logf: t.Logf,
		}
		if tune != nil {
			tune(&cfg)
		}
		n, err := NewNode(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := n.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(n.Stop)
		return n, p
	}
	a, pa = mk("PC")
	b, pb = mk("Phone")
	waitFor(t, "the two devices to see each other", func() bool { return sees(a, b.ID()) && sees(b, a.ID()) })
	return a, b, pa, pb
}

type latencies []time.Duration

func (l latencies) pct(p float64) time.Duration {
	if len(l) == 0 {
		return 0
	}
	s := append(latencies(nil), l...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	i := int(float64(len(s)-1) * p)
	return s[i]
}

func (l latencies) String() string {
	return fmt.Sprintf("p50 %v p95 %v max %v", l.pct(0.5).Round(time.Millisecond), l.pct(0.95).Round(time.Millisecond), l.pct(1).Round(time.Millisecond))
}

// TestCommandsLandOnceUnderLoss sends commands over a network that loses a
// quarter of the frames and delays the rest by up to 80 ms: every command is
// carried out, and exactly once.
func TestCommandsLandOnceUnderLoss(t *testing.T) {
	ln := newLossyNet(0, 10*time.Millisecond, 70*time.Millisecond)
	a, b, pa, _ := lossyPair(t, ln, nil)
	ln.setLoss(0.25)
	const n = 40
	var lat latencies
	failed := 0
	for i := 0; i < n; i++ {
		start := time.Now()
		err := b.Command(context.Background(), a.ID(), Command{Name: "count", Args: []byte(`{"i":` + strconv.Itoa(i) + `}`)})
		lat = append(lat, time.Since(start))
		if err != nil {
			failed++
		}
	}
	time.Sleep(300 * time.Millisecond) // late duplicates
	pa.cmu.Lock()
	dups, missing := 0, 0
	for i := 0; i < n; i++ {
		switch c := pa.seen[`count{"i":`+strconv.Itoa(i)+`}`]; {
		case c == 0:
			missing++
		case c > 1:
			dups++
		}
	}
	pa.cmu.Unlock()
	t.Logf("commands at 25%% loss: %d/%d failed, %d missing, %d carried out twice; latency %v; frames %d sent, %d dropped",
		failed, n, missing, dups, lat, ln.sent.Load(), ln.dropped.Load())
	if failed > 0 || missing > 0 || dups > 0 {
		t.Fatalf("%d failed, %d missing, %d duplicated", failed, missing, dups)
	}
	if lat.pct(0.95) > 2*time.Second {
		t.Fatalf("p95 latency %v", lat.pct(0.95))
	}
}

// TestCommandOverDeadLink: the link to the PC died without either end
// noticing (a phone that was frozen in the background). The next command
// still lands, quickly: the link is rebuilt and the command sent again.
func TestCommandOverDeadLink(t *testing.T) {
	ln := newLossyNet(0, 5*time.Millisecond, 5*time.Millisecond)
	a, b, pa, _ := lossyPair(t, ln, nil)
	ln.cutLink(b.ID(), a.ID())
	ln.cutLink(a.ID(), b.ID())
	start := time.Now()
	err := b.Command(context.Background(), a.ID(), Command{Name: CmdPause})
	took := time.Since(start)
	t.Logf("command over a dead link: err=%v in %v (redials %d)", err, took.Round(time.Millisecond), ln.redials.Load())
	if err != nil {
		t.Fatal(err)
	}
	if took > 3*time.Second {
		t.Fatalf("took %v", took)
	}
	pa.cmu.Lock()
	defer pa.cmu.Unlock()
	if pa.seen[CmdPause] != 1 {
		t.Fatalf("pause carried out %d times", pa.seen[CmdPause])
	}
}

// TestStateConvergesUnderLoss: the PC's player changes; the phone's view of
// it catches up within a bound although a fifth of the frames are lost.
func TestStateConvergesUnderLoss(t *testing.T) {
	ln := newLossyNet(0, 10*time.Millisecond, 40*time.Millisecond)
	a, b, pa, _ := lossyPair(t, ln, nil)
	ln.setLoss(0.2)
	view := func() string {
		for _, p := range b.Peers() {
			if p.ID == a.ID().String() && p.State != nil {
				return p.State.Status + "/" + strconv.Itoa(p.State.QueueIndex)
			}
		}
		return ""
	}
	var lat latencies
	worst := time.Duration(0)
	for i := 1; i <= 20; i++ {
		status := "playing"
		if i%2 == 0 {
			status = "paused"
		}
		pa.mu.Lock()
		pa.state.Status, pa.state.QueueIndex = status, i
		pa.mu.Unlock()
		start := time.Now()
		a.Publish()
		want := status + "/" + strconv.Itoa(i)
		for view() != want && time.Since(start) < 20*time.Second {
			time.Sleep(5 * time.Millisecond)
		}
		d := time.Since(start)
		lat = append(lat, d)
		if d > worst {
			worst = d
		}
	}
	t.Logf("state convergence at 20%% loss: %v", lat)
	if worst > 2*time.Second {
		t.Fatalf("state took %v to converge", worst)
	}
}

func peerOnline(p PeerInfo) bool { return p.Online }

// TestPresenceDoesNotFlap: on a network that loses half of the frames, then
// with the link dead both ways, the PC never drops off the phone's list:
// it is shown offline while its link is rebuilt, and is back soon after.
func TestPresenceDoesNotFlap(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	ln := newLossyNet(0, 5*time.Millisecond, 20*time.Millisecond)
	a, b, _, _ := lossyPair(t, ln, func(c *Config) {
		c.IdleEvery = 2 * time.Second
		c.PeerTimeout = 6 * time.Second
		c.PingAfter = 1 * time.Second
		c.StaleAfter = 2500 * time.Millisecond
		c.tick = 200 * time.Millisecond
	})
	ln.setLoss(0.5)
	gone, offline := 0, 0
	listed, online := true, true
	var offlineAt, backAfter time.Duration
	begin := time.Now()
	watch := func(until time.Duration) {
		for time.Since(begin) < until {
			l, o := false, false
			for _, p := range b.Peers() {
				if p.ID == a.ID().String() {
					l, o = true, peerOnline(p)
				}
			}
			if listed && !l {
				gone++
			}
			if online && !o {
				offline++
				offlineAt = time.Since(begin)
			}
			if !online && o && backAfter == 0 && offlineAt > 10*time.Second {
				backAfter = time.Since(begin) - offlineAt
			}
			listed, online = l, o
			time.Sleep(20 * time.Millisecond)
		}
	}
	watch(10 * time.Second)
	lossyOffline := offline
	// The link dies both ways without either end noticing.
	ln.setLoss(0)
	cutAt := time.Since(begin)
	ln.cutLink(a.ID(), b.ID())
	ln.cutLink(b.ID(), a.ID())
	watch(20 * time.Second)
	t.Logf("presence: 50%% loss for 10s: dropped off the list %d times, shown offline %d times; "+
		"dead link: shown offline after %v, back online %v later (redials %d); total drops off the list %d",
		gone, lossyOffline, (offlineAt - cutAt).Round(time.Millisecond), backAfter.Round(time.Millisecond), ln.redials.Load(), gone)
	if gone > 0 {
		t.Fatalf("the PC dropped off the list %d times", gone)
	}
	if !online {
		t.Fatal("the PC did not come back after its link was rebuilt")
	}
}

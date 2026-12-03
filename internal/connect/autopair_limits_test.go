package connect

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"sync"
	"testing"
	"time"
)

// ---- one enroller driven by hand, as a host on the LAN would ----

type sentDG struct {
	to  *net.UDPAddr // nil: to everybody
	msg enrolMsg
}

type captureOut struct {
	mu   sync.Mutex
	sent []sentDG
}

func (c *captureOut) record(to *net.UDPAddr, b []byte) {
	var m enrolMsg
	if json.Unmarshal(b[len(enrolMagic):], &m) != nil {
		return
	}
	c.mu.Lock()
	c.sent = append(c.sent, sentDG{to: to, msg: m})
	c.mu.Unlock()
}

func (c *captureOut) Announce(b []byte)                  { c.record(nil, b) }
func (c *captureOut) SendTo(addr *net.UDPAddr, b []byte) { c.record(addr, b) }

func (c *captureOut) count(kind string, broadcast bool) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, s := range c.sent {
		if s.msg.K == kind && (s.to == nil) == broadcast {
			n++
		}
	}
	return n
}

func (c *captureOut) last(kind string) (enrolMsg, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := len(c.sent) - 1; i >= 0; i-- {
		if c.sent[i].msg.K == kind {
			return c.sent[i].msg, true
		}
	}
	return enrolMsg{}, false
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type rig struct {
	e     *enroller
	out   *captureOut
	clock *fakeClock
	d     *fakeDeezer
}

// newRig is an enroller of user 42 in the highest room, so that any "here"
// with a lower one makes it join.
func newRig(t *testing.T) *rig {
	t.Helper()
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d := newFakeDeezer()
	clock := &fakeClock{t: time.Now()}
	e := newEnroller(store, "42", store.DeviceID())
	e.now = clock.now
	e.acct = &fakeSession{d: d, uid: "42", arl: "A"}
	out := &captureOut{}
	e.setOut(out)
	var room [RoomSize]byte
	for i := range room {
		room[i] = 0xff
	}
	e.setRoom(room)
	e.begin()
	t.Cleanup(e.shutdown)
	e.bgWait() // the stale cleanup
	return &rig{e: e, out: out, clock: clock, d: d}
}

func (r *rig) dg(m enrolMsg, from *net.UDPAddr) {
	m.V, m.U = enrolVersion, r.e.tag
	b, _ := json.Marshal(m)
	r.e.receive(b, from)
}

func lanAddr(i int) *net.UDPAddr {
	return &net.UDPAddr{IP: net.IPv4(10, 0, byte(i>>8), byte(i)), Port: DefaultUDPPort}
}

// fakePeer is a host that plays the member's part of an automatic join.
type fakePeer struct {
	id   DeviceID
	priv *ecdh.PrivateKey
	addr *net.UDPAddr
}

func newFakePeer(i int) *fakePeer {
	id, _ := NewDeviceID()
	priv, _ := ecdh.X25519().GenerateKey(rand.Reader)
	return &fakePeer{id: id, priv: priv, addr: lanAddr(i)}
}

// lure makes the rig join p: a "here" with room 0, then an offer.
func (r *rig) lure(p *fakePeer) {
	r.dg(enrolMsg{K: "here", J: p.id.String(), G: hex.EncodeToString(make([]byte, RoomSize))}, p.addr)
	r.dg(enrolMsg{K: "offer", J: r.e.self.String(), M: p.id.String(), P: p.priv.PublicKey().Bytes(), A: true}, p.addr)
}

// keysWith are the attempt keys the rig (joiner) shares with p.
func (r *rig) keysWith(t *testing.T, p *fakePeer) attemptKeys {
	t.Helper()
	r.e.mu.Lock()
	defer r.e.mu.Unlock()
	if !r.e.joinAuto || r.e.joinPeer != p.id {
		t.Fatalf("not joining %s: %+v", p.id, r.e.join)
	}
	return r.e.joinKeys
}

// ---- 1: what a stranger can make this device do to the account ----

// A host that lures this device into join after join, each time with a new
// device id, gets at most proofHourlyCap writes an hour out of it, spaced
// proofCreateEvery apart; then automatic pairing pauses. Every playlist is
// deleted.
func TestStrangerCannotFloodTheAccountAsJoiner(t *testing.T) {
	r := newRig(t)
	for i := 0; i < 3*proofHourlyCap; i++ {
		r.lure(newFakePeer(i + 1))
		r.e.bgWait()
		r.clock.add(autoJoinTimeout + time.Second)
		r.e.tick() // the attempt times out
		r.e.bgWait()
	}
	if c, _ := r.d.stats(); c != proofHourlyCap {
		t.Fatalf("%d writes in an hour, want %d", c, proofHourlyCap)
	}
	r.e.mu.Lock()
	paused := r.e.autoPaused
	r.e.mu.Unlock()
	if !paused {
		t.Fatal("automatic pairing not paused")
	}
	if n := r.d.count("42"); n != 0 {
		t.Fatalf("%d playlists left", n)
	}
}

func TestProofWritesAreSpaced(t *testing.T) {
	r := newRig(t)
	r.e.mu.Lock()
	now := r.e.now()
	first := r.e.takeCreateLocked(now)
	second := r.e.takeCreateLocked(now.Add(proofCreateEvery / 2))
	third := r.e.takeCreateLocked(now.Add(proofCreateEvery))
	r.e.mu.Unlock()
	if !first || second || !third {
		t.Fatalf("spacing: %v %v %v", first, second, third)
	}
}

// As the member, this device writes nothing for a host that cannot show a
// proof in the account, however often it starts over with the same device
// id; its reads are bounded too, and the request stays with its address.
func TestStrangerCannotMakeTheMemberWrite(t *testing.T) {
	r := newRig(t)
	j, _ := NewDeviceID()
	from := lanAddr(7)
	for i := 0; i < 3*proofReadHourlyCap; i++ {
		privJ, _ := ecdh.X25519().GenerateKey(rand.Reader)
		rJ := make([]byte, 32)
		_, _ = rand.Read(rJ)
		c := commitment(privJ.PublicKey().Bytes(), rJ)
		r.dg(enrolMsg{K: "req", J: j.String(), M: r.e.self.String(), C: c, A: true}, from)
		offer, ok := r.out.last("offer")
		if !ok {
			t.Fatal("no offer")
		}
		r.dg(enrolMsg{K: "reveal", J: j.String(), M: r.e.self.String(), P: privJ.PublicKey().Bytes(), R: rJ, A: true}, from)
		pubM, _ := ecdh.X25519().NewPublicKey(offer.P)
		shared, _ := privJ.ECDH(pubM)
		k, _ := enrolKeys(shared, r.e.tag, j, r.e.self, c, privJ.PublicKey().Bytes(), offer.P, rJ)
		// A proof it made up (properly authenticated: it is a party).
		ref := "777"
		r.dg(enrolMsg{K: "proof", J: j.String(), M: r.e.self.String(), L: ref, T: attemptMAC(k.msg, "proof", j, r.e.self, ref)}, from)
		r.e.bgWait()
		r.clock.add(time.Second)
	}
	c, reads := r.d.stats()
	if c != 0 {
		t.Fatalf("the member wrote %d playlists for a stranger", c)
	}
	if reads > proofReadHourlyCap {
		t.Fatalf("%d reads, cap %d", reads, proofReadHourlyCap)
	}

	// Another address cannot take over that device id's request.
	r.e.mu.Lock()
	p := r.e.pending[j]
	r.e.mu.Unlock()
	if p == nil {
		t.Fatal("no pending request")
	}
	r.dg(enrolMsg{K: "req", J: j.String(), M: r.e.self.String(), C: commitment([]byte("x"), []byte("y")), A: true}, lanAddr(8))
	r.e.mu.Lock()
	same := r.e.pending[j] == p && sameAddr(p.addr, from)
	r.e.mu.Unlock()
	if !same {
		t.Fatal("a request from another address replaced the pinned one")
	}
}

// ---- 3: datagrams from outside the attempt ----

// Proof datagrams without the attempt's MAC are ignored and do not use up the
// checks; a deny ends nothing and sets no backoff; an offer from another
// address than the device's is ignored.
func TestUnauthenticatedDatagramsDoNotDisturbAnAttempt(t *testing.T) {
	r := newRig(t)
	p := newFakePeer(1)
	r.dg(enrolMsg{K: "here", J: p.id.String(), G: hex.EncodeToString(make([]byte, RoomSize))}, p.addr)
	// A racing offer from elsewhere, under the same device id.
	other, _ := ecdh.X25519().GenerateKey(rand.Reader)
	r.dg(enrolMsg{K: "offer", J: r.e.self.String(), M: p.id.String(), P: other.PublicKey().Bytes(), A: true}, lanAddr(99))
	if st := r.e.JoinStatus(); st.State != JoinSearching {
		t.Fatalf("an offer from another address was taken: %+v", st)
	}
	r.dg(enrolMsg{K: "offer", J: r.e.self.String(), M: p.id.String(), P: p.priv.PublicKey().Bytes(), A: true}, p.addr)
	r.e.bgWait()
	k := r.keysWith(t, p)

	for i := 0; i < 2*maxProofChecks; i++ {
		ref := "80" + string(rune('0'+i))
		r.dg(enrolMsg{K: "proof", J: r.e.self.String(), M: p.id.String(), L: ref, T: []byte("0123456789abcdef")}, p.addr)
		r.dg(enrolMsg{K: "proof", J: r.e.self.String(), M: p.id.String(), L: ref}, p.addr)
	}
	r.e.bgWait()
	if _, reads := r.d.stats(); reads != 0 {
		t.Fatalf("%d reads for unauthenticated proofs", reads)
	}
	r.dg(enrolMsg{K: "deny", J: r.e.self.String(), M: p.id.String()}, p.addr)
	r.e.mu.Lock()
	active, backoff := r.e.joinActiveLocked(), r.e.backoff[p.id]
	checked := len(r.e.joinChecked)
	r.e.mu.Unlock()
	if !active || !backoff.IsZero() || checked != 0 {
		t.Fatalf("active %v backoff %v checked %d", active, backoff, checked)
	}
	// The genuine one is still checked.
	ref := "901"
	r.dg(enrolMsg{K: "proof", J: r.e.self.String(), M: p.id.String(), L: ref, T: attemptMAC(k.msg, "proof", r.e.self, p.id, ref)}, p.addr)
	r.e.bgWait()
	if _, reads := r.d.stats(); reads != 1 {
		t.Fatalf("the authenticated proof was not read (%d reads)", reads)
	}
}

// ---- 2: saying "here" ----

// "here" goes out only in its window; afterwards the device stays quiet and
// only answers a newcomer that should join it, directly and not too often.
func TestHereOnlyInItsWindow(t *testing.T) {
	r := newRig(t)
	// This rig must be the lower room to be answered: make it room 0x00…01.
	var low [RoomSize]byte
	low[RoomSize-1] = 1
	r.e.setRoom(low)
	r.e.tick()
	if n := r.out.count("here", true); n != 1 {
		t.Fatalf("%d broadcasts in the window", n)
	}
	r.clock.add(hereWindow + time.Second)
	for i := 0; i < 10; i++ {
		r.clock.add(hereEvery)
		r.e.tick()
	}
	if n := r.out.count("here", true); n != 1 {
		t.Fatalf("%d broadcasts after the window", n)
	}
	// A newcomer in a higher room: answered once, to it alone.
	newcomer := newFakePeer(5)
	high := hex.EncodeToString(func() []byte {
		b := make([]byte, RoomSize)
		for i := range b {
			b[i] = 0xee
		}
		return b
	}())
	for i := 0; i < 3; i++ {
		r.dg(enrolMsg{K: "here", J: newcomer.id.String(), G: high}, newcomer.addr)
	}
	if n := r.out.count("here", false); n != 1 {
		t.Fatalf("%d answers to a newcomer, want 1", n)
	}
	r.clock.add(hereReplyEvery)
	r.dg(enrolMsg{K: "here", J: newcomer.id.String(), G: high}, newcomer.addr)
	if n := r.out.count("here", false); n != 2 {
		t.Fatalf("%d answers after the pause, want 2", n)
	}
	// A network change opens the window again.
	r.e.openHereWindow()
	r.e.tick()
	if n := r.out.count("here", true); n != 2 {
		t.Fatalf("%d broadcasts after a network change", n)
	}
}

// ---- 4: a stop does not hang on Deezer ----

type hangingSession struct {
	fakeSession
	release chan struct{}
}

func (h *hangingSession) DeleteProof(context.Context, string) error {
	<-h.release
	return nil
}

func TestShutdownDoesNotWaitForeverOnTheAccount(t *testing.T) {
	prev := shutdownWait
	shutdownWait = 200 * time.Millisecond
	t.Cleanup(func() { shutdownWait = prev })
	r := newRig(t)
	h := &hangingSession{fakeSession: fakeSession{d: r.d, uid: "42"}, release: make(chan struct{})}
	defer close(h.release)
	r.e.mu.Lock()
	r.e.acct = h
	r.e.own["123"] = struct{}{}
	r.e.joinRef = "123"
	r.e.mu.Unlock()
	start := time.Now()
	r.e.shutdown()
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("shutdown took %v", d)
	}
}

// ---- the member's write, read failures, the pause ----

// joinAsPeer runs the joiner's part against the rig (the member) up to its
// proof, written in the account as a genuine device of it would.
func (r *rig) joinAsPeer(t *testing.T, i int) (DeviceID, *net.UDPAddr, attemptKeys) {
	t.Helper()
	j, _ := NewDeviceID()
	from := lanAddr(i)
	privJ, _ := ecdh.X25519().GenerateKey(rand.Reader)
	rJ := make([]byte, 32)
	_, _ = rand.Read(rJ)
	c := commitment(privJ.PublicKey().Bytes(), rJ)
	r.dg(enrolMsg{K: "req", J: j.String(), M: r.e.self.String(), C: c, A: true}, from)
	offer, ok := r.out.last("offer")
	if !ok {
		t.Fatal("no offer")
	}
	r.dg(enrolMsg{K: "reveal", J: j.String(), M: r.e.self.String(), P: privJ.PublicKey().Bytes(), R: rJ, A: true}, from)
	pubM, _ := ecdh.X25519().NewPublicKey(offer.P)
	shared, _ := privJ.ECDH(pubM)
	k, _ := enrolKeys(shared, r.e.tag, j, r.e.self, c, privJ.PublicKey().Bytes(), offer.P, rJ)
	peer := &fakeSession{d: r.d, uid: "42", arl: "P"}
	ref, _ := peer.CreateProof(context.Background(), "42", ProofTitle, proofDescription(j, time.Now(), k.tagJ))
	r.dg(enrolMsg{K: "proof", J: j.String(), M: r.e.self.String(), L: ref, T: attemptMAC(k.msg, "proof", j, r.e.self, ref)}, from)
	r.e.bgWait()
	return j, from, k
}

func (r *rig) memberRef(j DeviceID) string {
	r.e.mu.Lock()
	defer r.e.mu.Unlock()
	if p := r.e.pending[j]; p != nil {
		return p.ref
	}
	return ""
}

// The member writes its proof right after a verified joiner proof, even
// within proofCreateEvery of another write.
func TestMemberWriteIsNotSpaced(t *testing.T) {
	r := newRig(t)
	r.e.mu.Lock()
	r.e.takeCreateLocked(r.e.now()) // a write a moment ago
	r.e.mu.Unlock()
	j, _, _ := r.joinAsPeer(t, 1)
	if _, ok := r.out.last("grant"); !ok {
		t.Fatal("no grant")
	}
	if r.memberRef(j) == "" {
		t.Fatal("the member did not write its proof")
	}
}

// When the member's write failed, tick tries it again.
func TestMemberWriteIsRetried(t *testing.T) {
	r := newRig(t)
	sess := r.e.acct.(*fakeSession)
	r.d.mu.Lock()
	sess.failCreates = 1
	r.d.mu.Unlock()
	j, _, _ := r.joinAsPeer(t, 1)
	if _, ok := r.out.last("grant"); !ok || r.memberRef(j) != "" {
		t.Fatal("expected a grant and a failed write")
	}
	r.clock.add(time.Second)
	r.e.tick()
	r.e.bgWait()
	if r.memberRef(j) == "" {
		t.Fatal("tick did not write the member's proof")
	}
}

// The pause ends by itself when the hour rolls over.
func TestThePauseEndsWithTheHour(t *testing.T) {
	r := newRig(t)
	r.e.mu.Lock()
	now := r.e.now()
	for i := 0; i < proofHourlyCap; i++ {
		r.e.creates.times = append(r.e.creates.times, now.Add(-59*time.Minute))
	}
	r.e.mu.Unlock()
	if !r.e.AutoPaused() {
		t.Fatal("not paused with the hour's writes used")
	}
	r.e.mu.Lock()
	member := r.e.takeMemberCreateLocked(now)
	r.e.mu.Unlock()
	if member {
		t.Fatal("the member's write went past the hourly cap")
	}
	r.clock.add(2 * time.Minute)
	if r.e.AutoPaused() {
		t.Fatal("still paused after the hour rolled over")
	}
	r.e.mu.Lock()
	ok := r.e.mayCreateLocked(r.e.now())
	r.e.mu.Unlock()
	if !ok {
		t.Fatal("cannot write after the pause")
	}
}

// A proof that could not be read is read again when it comes again; one that
// was read and is wrong is not.
func TestUnreadableProofIsReadAgain(t *testing.T) {
	r := newRig(t)
	sess := r.e.acct.(*fakeSession)
	p := newFakePeer(1)
	r.lure(p)
	r.e.bgWait()
	k := r.keysWith(t, p)
	peer := &fakeSession{d: r.d, uid: "42", arl: "P"}
	ref, _ := peer.CreateProof(context.Background(), "42", ProofTitle, proofDescription(p.id, time.Now(), k.tagM))
	send := func() {
		r.dg(enrolMsg{K: "proof", J: r.e.self.String(), M: p.id.String(), L: ref, T: attemptMAC(k.msg, "proof", r.e.self, p.id, ref)}, p.addr)
		r.e.bgWait()
	}
	r.d.mu.Lock()
	sess.failReads = true
	r.d.mu.Unlock()
	send()
	r.d.mu.Lock()
	sess.failReads = false
	r.d.mu.Unlock()
	send()
	_, reads := r.d.stats()
	r.e.mu.Lock()
	ok := r.e.joinPeerOK
	r.e.mu.Unlock()
	if reads != 2 || !ok {
		t.Fatalf("reads %d, peer ok %v", reads, ok)
	}

	// A wrong proof is final.
	r2 := newRig(t)
	p2 := newFakePeer(2)
	r2.lure(p2)
	r2.e.bgWait()
	k2 := r2.keysWith(t, p2)
	bad, _ := (&fakeSession{d: r2.d, uid: "42"}).CreateProof(context.Background(), "42", ProofTitle, proofDescription(p2.id, time.Now(), make([]byte, 32)))
	for i := 0; i < 3; i++ {
		r2.dg(enrolMsg{K: "proof", J: r2.e.self.String(), M: p2.id.String(), L: bad, T: attemptMAC(k2.msg, "proof", r2.e.self, p2.id, bad)}, p2.addr)
		r2.e.bgWait()
	}
	if _, reads := r2.d.stats(); reads != 1 {
		t.Fatalf("a wrong proof was read %d times", reads)
	}
}

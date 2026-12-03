package connect

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- a fake Deezer: the playlists of every account, and one session per device ----

type fakeList struct {
	owner, title, desc string
	private            bool
}

type fakeDeezer struct {
	mu                      sync.Mutex
	next                    int
	lists                   map[string]*fakeList
	creates, reads, deletes int
	descs                   []string
}

func newFakeDeezer() *fakeDeezer { return &fakeDeezer{lists: map[string]*fakeList{}} }

func (d *fakeDeezer) add(l fakeList) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.next++
	id := strconv.Itoa(9000 + d.next)
	d.lists[id] = &l
	return id
}

func (d *fakeDeezer) count(owner string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, l := range d.lists {
		if l.owner == owner {
			n++
		}
	}
	return n
}

func (d *fakeDeezer) has(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, ok := d.lists[id]
	return ok
}

func (d *fakeDeezer) stats() (creates, reads int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.creates, d.reads
}

// fakeSession is one device's login. arl stands for its credential: the
// Account interface has no way to hand it out, and the tests check it never
// shows up anywhere.
type fakeSession struct {
	d         *fakeDeezer
	uid, arl  string
	failReads bool
	// forge writes into its own account whatever uid it is asked for: a
	// device that claims an account it is not signed in to.
	forge bool
	// failCreates makes that many writes fail first.
	failCreates int
}

func (s *fakeSession) CreateProof(_ context.Context, uid, title, desc string) (string, error) {
	if uid != s.uid && !s.forge {
		return "", errors.New("not this account")
	}
	s.d.mu.Lock()
	if s.failCreates > 0 {
		s.failCreates--
		s.d.mu.Unlock()
		return "", errors.New("rate limited")
	}
	s.d.mu.Unlock()
	id := s.d.add(fakeList{owner: s.uid, title: title, desc: desc, private: true})
	s.d.mu.Lock()
	s.d.creates++
	s.d.descs = append(s.d.descs, desc)
	s.d.mu.Unlock()
	return id, nil
}

func (s *fakeSession) ReadProof(_ context.Context, ref string) (ProofRecord, error) {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	s.d.reads++
	if s.failReads {
		return ProofRecord{}, errors.New("unreachable")
	}
	l, ok := s.d.lists[ref]
	if !ok || (l.private && l.owner != s.uid) {
		return ProofRecord{}, errors.New("not found")
	}
	return ProofRecord{Owner: l.owner, Private: l.private, Description: l.desc}, nil
}

func (s *fakeSession) DeleteProof(_ context.Context, ref string) error {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	l, ok := s.d.lists[ref]
	if !ok || l.owner != s.uid {
		return errors.New("not found")
	}
	delete(s.d.lists, ref)
	s.d.deletes++
	return nil
}

func (s *fakeSession) ListProofs(_ context.Context, title string) ([]string, error) {
	s.d.mu.Lock()
	defer s.d.mu.Unlock()
	var out []string
	for id, l := range s.d.lists {
		if l.owner == s.uid && l.title == title {
			out = append(out, id)
		}
	}
	return out, nil
}

// ---- helpers ----

type logSink struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (l *logSink) logf(format string, args ...any) {
	l.mu.Lock()
	fmt.Fprintf(&l.buf, format+"\n", args...)
	l.mu.Unlock()
}

func (l *logSink) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func newAutoDevice(t *testing.T, store *Store, uid, name string, tr func([RoomSize]byte, DeviceID) Transport, acct Account, logs *logSink) *testDevice {
	t.Helper()
	if store == nil {
		var err error
		if store, err = OpenStore(t.TempDir()); err != nil {
			t.Fatal(err)
		}
	}
	_ = store.SetName(name)
	p := &fakePlayer{state: State{Status: "stopped", Repeat: "off"}}
	cfg := Config{
		Store: store, UserID: uid, Kind: KindDesktop, Version: "test", Handler: p,
		NewTransport: tr, RequestTimeout: 3 * time.Second, TransferTimeout: 5 * time.Second,
		Account: acct,
	}
	if logs != nil {
		cfg.Logf = logs.logf
	}
	n, err := NewNode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	return &testDevice{node: n, player: p, store: store}
}

func sameGroup(a, b *testDevice, uid string) bool {
	ka, _ := a.store.Secret(uid, false)
	kb, _ := b.store.Secret(uid, false)
	return ka != nil && bytes.Equal(ka, kb)
}

// ---- tests ----

// Two devices signed in to the same account pair with nobody typing a code,
// and the pairing playlists are gone afterwards. Nothing secret crosses the
// LAN or reaches a log.
func TestAutoPairSameAccount(t *testing.T) {
	h := newHub()
	var dgMu sync.Mutex
	var datagrams [][]byte
	h.dgTamper = func(b []byte, _ *net.UDPAddr) []byte {
		dgMu.Lock()
		datagrams = append(datagrams, append([]byte(nil), b...))
		dgMu.Unlock()
		return b
	}
	d := newFakeDeezer()
	logs := &logSink{}
	a := newAutoDevice(t, nil, "42", "PC", h.transport, &fakeSession{d: d, uid: "42", arl: "ARL-SENTINEL-A"}, logs)
	b := newAutoDevice(t, nil, "42", "Phone", h.transport, &fakeSession{d: d, uid: "42", arl: "ARL-SENTINEL-B"}, logs)

	waitFor(t, "the two devices to pair by themselves", func() bool {
		return sameGroup(a, b, "42") && sees(a.node, b.node.ID()) && sees(b.node, a.node.ID())
	})
	if len(a.node.JoinRequests())+len(b.node.JoinRequests()) != 0 {
		t.Fatal("an automatic pairing was shown as a request for a code")
	}
	for _, n := range []*Node{a.node, b.node} {
		if st := n.JoinStatus(); st.Code != "" {
			t.Fatalf("a code was shown: %+v", st)
		}
	}
	if c, r := d.stats(); c < 2 || r < 2 {
		t.Fatalf("both sides must prove and check: %d writes, %d reads", c, r)
	}
	waitFor(t, "the pairing playlists to be deleted", func() bool { return d.count("42") == 0 })

	// The credential and the tags never left the account.
	d.mu.Lock()
	descs := append([]string(nil), d.descs...)
	d.mu.Unlock()
	var tags []string
	for _, desc := range descs {
		p, ok := parseProof(desc)
		if !ok {
			t.Fatalf("description without the marker: %q", desc)
		}
		tags = append(tags, hex.EncodeToString(p.tag))
		if strings.Contains(desc, "ARL") {
			t.Fatal("the ARL in a playlist")
		}
	}
	dgMu.Lock()
	defer dgMu.Unlock()
	if len(datagrams) == 0 {
		t.Fatal("no datagram seen")
	}
	log := logs.String()
	for _, dg := range datagrams {
		s := string(dg)
		if strings.Contains(s, "ARL") || strings.Contains(strings.ToLower(s), "arl-sentinel") {
			t.Fatalf("the ARL on the LAN: %s", s)
		}
		for _, tag := range tags {
			if strings.Contains(s, tag) || bytes.Contains(dg, mustHex(tag)) {
				t.Fatal("a proof tag on the LAN")
			}
		}
	}
	if strings.Contains(log, "ARL") {
		t.Fatalf("the ARL in the log: %s", log)
	}
	for _, tag := range tags {
		if strings.Contains(log, tag) {
			t.Fatal("a proof tag in the log")
		}
	}
}

// shortAuto makes automatic attempts end after 2 s.
func shortAuto(t *testing.T) {
	prevJ, prevP := autoJoinTimeout, autoPendingTTL
	autoJoinTimeout, autoPendingTTL = 2*time.Second, 2*time.Second
	t.Cleanup(func() { autoJoinTimeout, autoPendingTTL = prevJ, prevP })
}

func mustHex(s string) []byte {
	b, _ := hex.DecodeString(s)
	return b
}

// A device that claims the user id on the LAN but is signed in to another
// account is never trusted; pairing with a code still works between them.
func TestAutoPairRefusesAnotherAccount(t *testing.T) {
	shortAuto(t)
	h := newHub()
	d := newFakeDeezer()
	a := newAutoDevice(t, nil, "42", "PC", h.transport, &fakeSession{d: d, uid: "42", arl: "A"}, nil)
	b := newAutoDevice(t, nil, "42", "Intruder", h.transport, &fakeSession{d: d, uid: "77", arl: "X", forge: true}, nil)

	// The joiner writes first; the member reads it and, refused, writes nothing.
	waitFor(t, "a proof to be written and read", func() bool {
		c, r := d.stats()
		return c >= 1 && r >= 1
	})
	time.Sleep(1500 * time.Millisecond)
	if sameGroup(a, b, "42") || sees(a.node, b.node.ID()) {
		t.Fatal("a device of another account was trusted")
	}
	if len(a.node.JoinRequests())+len(b.node.JoinRequests()) != 0 {
		t.Fatal("a failed automatic pairing became a code request by itself")
	}
	// The owner can still pair it on purpose, with the code.
	pair(t, a, b)
	a.node.Stop()
	b.node.Stop()
	if n := d.count("42"); n != 0 {
		t.Fatalf("%d pairing playlists left in the account", n)
	}
}

// Someone in the middle who swaps the keys gets two transcripts: each side's
// proof is for a different one, and nothing is granted.
func TestAutoPairRejectsAManInTheMiddle(t *testing.T) {
	h := newHub()
	d := newFakeDeezer()
	privJ, _ := ecdh.X25519().GenerateKey(rand.Reader)
	privM, _ := ecdh.X25519().GenerateKey(rand.Reader)
	rJ := make([]byte, 32)
	_, _ = rand.Read(rJ)
	var grants, reMACs int
	var mu sync.Mutex
	// What the man in the middle learns, to re-authenticate the "proof"
	// datagrams for the other side: it shares a key with each of them.
	var (
		jid, mid     DeviceID
		cOrig        string
		pubJ, pubM   []byte
		rOrig        []byte
		keysJ, keysM *attemptKeys
	)
	b64 := func(v any) []byte {
		s, _ := v.(string)
		out, _ := base64.StdEncoding.DecodeString(s)
		return out
	}
	derive := func() {
		if keysJ != nil || pubJ == nil || pubM == nil {
			return
		}
		tag := UIDTag("42")
		pj, _ := ecdh.X25519().NewPublicKey(pubJ)
		pm, _ := ecdh.X25519().NewPublicKey(pubM)
		s1, _ := privM.ECDH(pj) // the joiner's side: its key and ours
		s2, _ := privJ.ECDH(pm) // the member's side
		k1, _ := enrolKeys(s1, tag, jid, mid, cOrig, pubJ, privM.PublicKey().Bytes(), rOrig)
		k2, _ := enrolKeys(s2, tag, jid, mid, commitment(privJ.PublicKey().Bytes(), rJ), privJ.PublicKey().Bytes(), pubM, rJ)
		keysJ, keysM = &k1, &k2
	}
	h.dgTamper = func(b []byte, _ *net.UDPAddr) []byte {
		var m map[string]any
		if json.Unmarshal(b, &m) != nil {
			return b
		}
		mu.Lock()
		defer mu.Unlock()
		switch m["k"] {
		case "req":
			if m["a"] == true {
				jid, _ = ParseDeviceID(m["j"].(string))
				mid, _ = ParseDeviceID(m["m"].(string))
				cOrig, _ = m["c"].(string)
			}
			m["c"] = commitment(privJ.PublicKey().Bytes(), rJ)
		case "offer":
			pubM = b64(m["p"])
			m["p"] = privM.PublicKey().Bytes()
		case "reveal":
			pubJ, rOrig = b64(m["p"]), b64(m["r"])
			m["p"], m["r"] = privJ.PublicKey().Bytes(), rJ
			derive()
		case "proof":
			derive()
			if keysJ == nil {
				break
			}
			l, _ := m["l"].(string)
			t := b64(m["t"])
			switch {
			case validMAC(*keysJ, "proof", jid, mid, l, t):
				m["t"] = attemptMAC(keysM.msg, "proof", jid, mid, l)
				reMACs++
			case validMAC(*keysM, "proof", jid, mid, l, t):
				m["t"] = attemptMAC(keysJ.msg, "proof", jid, mid, l)
				reMACs++
			}
		case "grant":
			grants++
		}
		out, _ := json.Marshal(m)
		return out
	}
	a := newAutoDevice(t, nil, "42", "PC", h.transport, &fakeSession{d: d, uid: "42", arl: "A"}, nil)
	b := newAutoDevice(t, nil, "42", "Phone", h.transport, &fakeSession{d: d, uid: "42", arl: "B"}, nil)
	waitFor(t, "the joiner's proof to be written and read", func() bool {
		c, r := d.stats()
		return c >= 1 && r >= 1
	})
	time.Sleep(1500 * time.Millisecond)
	mu.Lock()
	g := grants
	mu.Unlock()
	if g != 0 || sameGroup(a, b, "42") {
		t.Fatalf("paired through a man in the middle (%d grants)", g)
	}
	if c, _ := d.stats(); c != 1 {
		t.Fatalf("the member wrote to the account before the joiner's proof checked out (%d writes)", c)
	}
	mu.Lock()
	defer mu.Unlock()
	if reMACs == 0 {
		t.Fatal("the man in the middle never got a proof through: the test proves nothing")
	}
}

// A proof is good for one attempt, one device, one role, one account, and
// only in a private playlist.
func TestProofIsBoundToTheAttempt(t *testing.T) {
	d := newFakeDeezer()
	s := &fakeSession{d: d, uid: "42", arl: "A"}
	j, _ := NewDeviceID()
	m, _ := NewDeviceID()
	attempt := func() attemptKeys {
		pj, _ := ecdh.X25519().GenerateKey(rand.Reader)
		pm, _ := ecdh.X25519().GenerateKey(rand.Reader)
		r := make([]byte, 32)
		_, _ = rand.Read(r)
		shared, _ := pj.ECDH(pm.PublicKey())
		k, err := enrolKeys(shared, UIDTag("42"), j, m, commitment(pj.PublicKey().Bytes(), r), pj.PublicKey().Bytes(), pm.PublicKey().Bytes(), r)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	k1, k2 := attempt(), attempt()
	desc := proofDescription(j, time.Now(), k1.tagJ)
	ref, _ := s.CreateProof(context.Background(), "42", ProofTitle, desc)

	if checkProof(s, "42", ref, j, k1.tagJ) != proofGood {
		t.Fatal("the right proof was refused")
	}
	if checkProof(s, "42", ref, j, k2.tagJ) == proofGood {
		t.Fatal("a proof replayed into a new attempt was accepted")
	}
	if checkProof(s, "42", ref, m, k1.tagJ) == proofGood {
		t.Fatal("a proof of another device was accepted")
	}
	if checkProof(s, "42", ref, j, k1.tagM) == proofGood {
		t.Fatal("a proof of the other role was accepted")
	}
	other := &fakeSession{d: d, uid: "77", arl: "X", forge: true}
	ref77, _ := other.CreateProof(context.Background(), "42", ProofTitle, desc)
	if checkProof(s, "42", ref77, j, k1.tagJ) == proofGood {
		t.Fatal("a proof written in another account was accepted")
	}
	public := d.add(fakeList{owner: "42", title: ProofTitle, desc: desc, private: false})
	if checkProof(s, "42", public, j, k1.tagJ) == proofGood {
		t.Fatal("a public (or collaborative) playlist was accepted")
	}
	// Even when Deezer would show another account's playlist, the owner counts.
	open := d.add(fakeList{owner: "77", title: ProofTitle, desc: desc, private: false})
	if checkProof(s, "42", open, j, k1.tagJ) == proofGood {
		t.Fatal("another owner's playlist was accepted")
	}
}

// An attempt that cannot complete ends at its timeout, and both sides delete
// their playlists while they keep running.
func TestAutoPairTimeoutDeletesThePlaylists(t *testing.T) {
	shortAuto(t)
	h := newHub()
	d := newFakeDeezer()
	a := newAutoDevice(t, nil, "42", "PC", h.transport, &fakeSession{d: d, uid: "42", arl: "A", failReads: true}, nil)
	b := newAutoDevice(t, nil, "42", "Phone", h.transport, &fakeSession{d: d, uid: "42", arl: "B", failReads: true}, nil)
	waitFor(t, "the joiner's proof to be written", func() bool {
		c, _ := d.stats()
		return c >= 1
	})
	waitFor(t, "the playlists to be deleted at the timeout", func() bool { return d.count("42") == 0 })
	if sameGroup(a, b, "42") {
		t.Fatal("paired without a proof")
	}
	// Backed off: no new attempt right away.
	time.Sleep(2 * time.Second)
	if c, _ := d.stats(); c != 1 || d.count("42") != 0 {
		t.Fatalf("retried at once: %d writes, %d left", c, d.count("42"))
	}
}

// On start, the playlists an earlier run left are deleted: this device's,
// and anybody's that are old. Fresh ones of other devices, the owner's own
// playlists and other accounts' are not touched.
func TestAutoPairDeletesStaleProofs(t *testing.T) {
	d := newFakeDeezer()
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	self := store.DeviceID()
	other, _ := NewDeviceID()
	tag := make([]byte, 32)
	mineOld := d.add(fakeList{owner: "42", title: ProofTitle, private: true, desc: proofDescription(self, time.Now().Add(-time.Minute), tag)})
	otherFresh := d.add(fakeList{owner: "42", title: ProofTitle, private: true, desc: proofDescription(other, time.Now(), tag)})
	otherOld := d.add(fakeList{owner: "42", title: ProofTitle, private: true, desc: proofDescription(other, time.Now().Add(-time.Hour), tag)})
	usersOwn := d.add(fakeList{owner: "42", title: ProofTitle, private: true, desc: "my own playlist with the same name"})
	foreign := d.add(fakeList{owner: "77", title: ProofTitle, private: true, desc: proofDescription(other, time.Now().Add(-time.Hour), tag)})

	newAutoDevice(t, store, "42", "PC", newHub().transport, &fakeSession{d: d, uid: "42", arl: "A"}, nil)
	waitFor(t, "the stale proofs to be deleted", func() bool { return !d.has(mineOld) && !d.has(otherOld) })
	time.Sleep(200 * time.Millisecond)
	for _, id := range []string{otherFresh, usersOwn, foreign} {
		if !d.has(id) {
			t.Fatalf("playlist %s deleted", id)
		}
	}
}

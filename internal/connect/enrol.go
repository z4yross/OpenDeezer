package connect

import (
	"bytes"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
)

// Enrolment: how a device gets the group secret of its owner's other devices.
//
// Both devices are signed in to the same Deezer user and have Connect on. On
// the new device (the joiner, J) the owner asks to pair; an enrolled device
// (the member, M) answers; J shows a 6-digit code and the owner types it on M.
// M then sends the group secret to J, encrypted. The datagrams travel on the
// rendezvous port with the "ODC2E" prefix, as JSON:
//
//	J → all  req     {u, j, c, n, d}   c = SHA-256(pubJ || rJ)
//	M → J    offer   {u, j, m, p, n, d} p = pubM
//	J → M    reveal  {u, j, m, p, r}   p = pubJ, r = rJ
//	M → J    grant   {u, j, m, x}      x = nonce || XChaCha20-Poly1305(K)
//	M → J    deny    {u, j, m}
//
// Automatic pairing (autopair.go) adds, with a = true on req, offer and reveal:
//
//	any → all here    {u, j, g}          g = room id of the sender
//	J ↔ M    proof   {u, j, m, l, t}    l = id of the sender's proof playlist
//	J → M    done    {u, j, m, t}       the member may delete its proof
//
// t is an HMAC under a key of the attempt (HKDF info "proof-msg").
//
// u is a tag of the user id (HMAC-SHA256 keyed with a constant, 16 bytes), so
// a datagram does not carry the account id in clear; j and m are device ids;
// n and d the device's name and kind. The keys are X25519, drawn for each
// attempt. Both sides derive, with HKDF-SHA256 over the shared secret and the
// transcript (u, j, m, c, pubJ, pubM, rJ), the code (info "sas") and the key
// that seals the grant (info "grant"; the additional data is u || j || m).
//
// Why the code works: J commits to its key before it sees M's, and M
// discloses its key before it sees J's. Someone in the middle has to pick its
// keys before it can know the code each side will compute, so it matches the
// code shown on J with probability 1e-6, and M allows one try per request.

const (
	enrolVersion = 1

	enrolRequestEvery = time.Second
	enrolJoinTimeout  = 2 * time.Minute
	enrolPendingTTL   = 2 * time.Minute
	enrolGrantTTL     = time.Minute
	enrolMaxPending   = 4
)

// Join states (JoinStatus.State).
const (
	JoinIdle      = "idle"
	JoinSearching = "searching" // asking nearby devices
	JoinCode      = "code"      // a device answered: show Code, confirm on it
	JoinJoined    = "joined"    // the secret arrived and is stored
	JoinFailed    = "failed"    // Reason says why
)

// Reasons a join failed (JoinStatus.Reason).
const (
	JoinDenied  = "denied"  // refused on the other device, or a wrong code
	JoinTimeout = "timeout" // nobody answered, or nobody confirmed in time
	JoinError   = "error"   // the secret could not be stored
)

// JoinStatus is the joiner's side of an enrolment.
type JoinStatus struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	// Code is the 6-digit code to type on the device named Peer.
	Code     string `json:"code,omitempty"`
	PeerID   string `json:"peerId,omitempty"`
	PeerName string `json:"peerName,omitempty"`
	PeerKind string `json:"peerKind,omitempty"`
	// Auto is set for an automatic pairing (no code, autopair.go).
	Auto bool `json:"auto,omitempty"`
}

// JoinRequest is a device asking this one for the group secret: shown to the
// owner, who types the code the device shows.
type JoinRequest struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// ErrWrongCode is returned by Approve for a code that does not match. The
// request is refused then: every request gets one try.
var ErrWrongCode = errors.New("connect: wrong code")

// ErrNoRequest is returned by Approve and Reject for an unknown request.
var ErrNoRequest = errors.New("connect: no such request")

type enrolMsg struct {
	K string `json:"k"`
	V int    `json:"v"`
	U string `json:"u"`
	J string `json:"j"`
	M string `json:"m,omitempty"`
	C string `json:"c,omitempty"`
	P []byte `json:"p,omitempty"`
	R []byte `json:"r,omitempty"`
	X []byte `json:"x,omitempty"`
	N string `json:"n,omitempty"`
	D string `json:"d,omitempty"`
	// A marks an automatic pairing (autopair.go): no code, a proof through
	// the account instead.
	A bool `json:"a,omitempty"`
	// G is the sender's room id (hex), in "here".
	G string `json:"g,omitempty"`
	// L is the id of the sender's proof playlist, in "proof".
	L string `json:"l,omitempty"`
	// T authenticates "proof" and "done" with the attempt's message key, so
	// that nobody outside the attempt can inject them.
	T []byte `json:"t,omitempty"`
}

// UIDTag is the tag of a user id that enrolment datagrams carry.
func UIDTag(uid string) string {
	m := hmac.New(sha256.New, []byte("opendeezer-connect-uid"))
	m.Write([]byte(uid))
	return hex.EncodeToString(m.Sum(nil)[:16])
}

func commitment(pub, r []byte) string {
	h := sha256.New()
	h.Write(pub)
	h.Write(r)
	return hex.EncodeToString(h.Sum(nil))
}

// attemptKeys is what one enrolment attempt derives.
type attemptKeys struct {
	code  string // the 6 digits the owner compares
	grant []byte // seals the group secret
	// tagJ and tagM are the proofs of automatic pairing, one per role.
	tagJ, tagM []byte
	// msg authenticates the "proof" and "done" datagrams of the attempt.
	msg []byte
}

// enrolKeys derives the code, the grant key and the proof tags of one
// attempt.
func enrolKeys(shared []byte, u string, j, m DeviceID, c string, pubJ, pubM, rJ []byte) (attemptKeys, error) {
	t := sha256.New()
	for _, part := range [][]byte{[]byte(u), j[:], m[:], []byte(c), pubJ, pubM, rJ} {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(part)))
		t.Write(n[:])
		t.Write(part)
	}
	salt := t.Sum(nil)
	var k attemptKeys
	sas, err := hkdf.Key(sha256.New, shared, salt, "sas", 8)
	if err != nil {
		return k, err
	}
	if k.grant, err = hkdf.Key(sha256.New, shared, salt, "grant", chacha20poly1305.KeySize); err != nil {
		return k, err
	}
	if k.tagJ, err = hkdf.Key(sha256.New, shared, salt, "proof-joiner", 32); err != nil {
		return k, err
	}
	if k.tagM, err = hkdf.Key(sha256.New, shared, salt, "proof-member", 32); err != nil {
		return k, err
	}
	if k.msg, err = hkdf.Key(sha256.New, shared, salt, "proof-msg", 32); err != nil {
		return k, err
	}
	k.code = fmt.Sprintf("%06d", binary.BigEndian.Uint64(sas)%1_000_000)
	return k, nil
}

func grantAD(u string, j, m DeviceID) []byte {
	ad := append([]byte(u), j[:]...)
	return append(ad, m[:]...)
}

// datagramTransport is a Transport that also carries enrolment datagrams.
type datagramTransport interface {
	Transport
	Datagrams
	SetDatagramHandler(fn func(b []byte, from *net.UDPAddr))
}

// enroller runs both sides of enrolment for one device and one user.
type enroller struct {
	store *Store
	uid   string
	tag   string
	self  DeviceID
	name  func() (name, kind string)
	logf  func(string, ...any)
	// joined is called (without the lock) when this device received a secret.
	joined  func()
	changed func()
	// acct is this device's Deezer session for automatic pairing; nil turns
	// it off (the code still works).
	acct Account

	mu  sync.Mutex
	out Datagrams // nil while there is no transport
	now func() time.Time

	room      [RoomSize]byte
	roomSet   bool
	lastHere  time.Time
	backoff   map[DeviceID]time.Time // automatic pairing paused with a device
	own       map[string]struct{}    // proof playlists created and not deleted yet
	stopped   bool
	startedAt time.Time
	bg        atomic.Pointer[sync.WaitGroup] // this run's background work
	// hereUntil ends the window in which this device says "here"; replied
	// limits the answers to a newcomer's.
	hereUntil time.Time
	replied   map[DeviceID]time.Time
	// The account is written at most once per proofCreateEvery and
	// proofHourlyCap times an hour, and read proofReadHourlyCap times; past
	// that, automatic pairing pauses until the hour rolls over. acctSem lets one
	// account call run at a time.
	creates    budget
	reads      budget
	autoPaused bool // a budget is used up for the hour (logged once)
	acctSem    chan struct{}

	// joiner side
	join        JoinStatus
	attempt     uint64 // changes with every join started or ended
	joinUntil   time.Time
	joinPriv    *ecdh.PrivateKey
	joinR       []byte
	joinCommit  string
	joinPeer    DeviceID
	joinPeerPub []byte
	joinAddr    *net.UDPAddr
	joinKeys    attemptKeys
	lastReq     time.Time
	// automatic join
	joinAuto       bool
	joinTarget     DeviceID
	joinTargetAddr *net.UDPAddr
	joinRef        string // this device's proof playlist
	joinPublishing bool
	joinPeerOK     bool // the member's proof checked out
	joinChecking   bool
	joinChecked    map[string]bool
	joinHeld       []byte // a group secret that arrived before the member's proof checked out

	// member side
	pending map[DeviceID]*enrolPending
}

type enrolPending struct {
	name, kind string
	commit     string
	priv       *ecdh.PrivateKey
	addr       *net.UDPAddr
	created    time.Time
	ready      bool // the reveal arrived: code and grant key are known
	keys       attemptKeys
	grantedAt  time.Time
	granted    []byte // the grant datagram, sent again on a repeated reveal
	// automatic pairing
	auto       bool
	ref        string // this device's proof playlist
	publishing bool
	checking   bool
	checked    map[string]bool
}

func newEnroller(store *Store, uid string, self DeviceID) *enroller {
	e := &enroller{
		store: store, uid: uid, tag: UIDTag(uid), self: self,
		name:    func() (string, string) { return "", "" },
		logf:    func(string, ...any) {},
		joined:  func() {},
		changed: func() {},
		join:    JoinStatus{State: JoinIdle},
		pending: map[DeviceID]*enrolPending{},
		backoff: map[DeviceID]time.Time{},
		own:     map[string]struct{}{},
		replied: map[DeviceID]time.Time{},
		acctSem: make(chan struct{}, 1),
		creates: budget{every: proofCreateEvery, cap: proofHourlyCap},
		reads:   budget{cap: proofReadHourlyCap},
		now:     time.Now,
	}
	e.bg.Store(&sync.WaitGroup{})
	return e
}

func (e *enroller) setOut(d Datagrams) {
	e.mu.Lock()
	e.out = d
	e.mu.Unlock()
}

// setRoom tells the enroller the room this device is in now.
func (e *enroller) setRoom(room [RoomSize]byte) {
	e.mu.Lock()
	e.room, e.roomSet, e.lastHere = room, true, time.Time{}
	e.mu.Unlock()
}

func (e *enroller) send(addr *net.UDPAddr, m enrolMsg) {
	m.V, m.U = enrolVersion, e.tag
	b, err := json.Marshal(m)
	if err != nil || len(b)+len(enrolMagic) > maxDatagram {
		return
	}
	b = append([]byte(enrolMagic), b...)
	if e.out == nil {
		return
	}
	if addr == nil {
		e.out.Announce(b)
	} else {
		e.out.SendTo(addr, b)
	}
}

// ---- joiner ----

// StartJoin begins to ask nearby devices for the group secret.
func (e *enroller) StartJoin() error { return e.startJoin(false, DeviceID{}, nil) }

// startJoin begins a join: by code, asking everybody, or automatic, asking
// the device target at addr.
func (e *enroller) startJoin(auto bool, target DeviceID, addr *net.UDPAddr) error {
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	r := make([]byte, 32)
	if _, err := rand.Read(r); err != nil {
		return err
	}
	e.mu.Lock()
	if auto && (e.joinActiveLocked() || e.acct == nil || e.stopped) {
		e.mu.Unlock()
		return nil
	}
	e.resetJoinLocked(JoinStatus{})
	e.joinPriv, e.joinR = priv, r
	e.joinCommit = commitment(priv.PublicKey().Bytes(), r)
	e.joinAuto, e.joinTarget, e.joinTargetAddr = auto, target, addr
	e.join = JoinStatus{State: JoinSearching, Auto: auto}
	timeout := enrolJoinTimeout
	if auto {
		timeout = autoJoinTimeout
	}
	e.joinUntil = e.now().Add(timeout)
	e.lastReq = time.Time{}
	e.mu.Unlock()
	e.tick()
	e.changed()
	return nil
}

func (e *enroller) joinActiveLocked() bool {
	return e.join.State == JoinSearching || e.join.State == JoinCode
}

// CancelJoin stops a join in progress.
func (e *enroller) CancelJoin() {
	e.mu.Lock()
	active := e.joinActiveLocked()
	e.resetJoinLocked(JoinStatus{State: JoinIdle})
	e.mu.Unlock()
	if active {
		e.changed()
	}
}

// resetJoinLocked ends the current attempt (deleting its proof playlist) and
// sets the state.
func (e *enroller) resetJoinLocked(st JoinStatus) {
	if e.joinRef != "" {
		e.dropRefLocked(e.joinRef)
	}
	e.attempt++
	e.join = st
	e.joinPriv, e.joinR, e.joinCommit = nil, nil, ""
	e.joinPeer, e.joinPeerPub, e.joinAddr, e.joinKeys = DeviceID{}, nil, nil, attemptKeys{}
	e.joinAuto, e.joinTarget, e.joinTargetAddr = false, DeviceID{}, nil
	e.joinRef, e.joinPublishing, e.joinPeerOK, e.joinChecking = "", false, false, false
	e.joinChecked, e.joinHeld = nil, nil
}

// autoFailLocked ends an automatic join that did not succeed: quietly (the
// owner did not ask for it), and with a pause before that device is tried
// again.
func (e *enroller) autoFailLocked() {
	e.backoff[e.joinTarget] = e.now().Add(autoBackoff)
	e.resetJoinLocked(JoinStatus{State: JoinIdle})
	e.logf("connect: automatic pairing did not complete; pairing with a code still works")
}

// JoinStatus is the joiner side's state.
func (e *enroller) JoinStatus() JoinStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	st := e.join
	if st.Auto {
		st.Code = ""
	}
	return st
}

// ---- member ----

// Requests lists the devices waiting for a code to be typed here.
func (e *enroller) Requests() []JoinRequest {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []JoinRequest
	for id, p := range e.pending {
		if p.ready && !p.auto && p.granted == nil {
			out = append(out, JoinRequest{ID: id.String(), Name: p.name, Kind: p.kind})
		}
	}
	return out
}

// Approve sends the group secret to the device id if code is the one it
// shows. A wrong code refuses the request.
func (e *enroller) Approve(id DeviceID, code string) error {
	e.mu.Lock()
	p, ok := e.pending[id]
	if !ok || !p.ready || p.auto || p.granted != nil {
		e.mu.Unlock()
		return ErrNoRequest
	}
	if subtle.ConstantTimeCompare([]byte(code), []byte(p.keys.code)) != 1 {
		e.removePendingLocked(id, p)
		e.send(p.addr, enrolMsg{K: "deny", J: id.String(), M: e.self.String()})
		e.mu.Unlock()
		e.changed()
		return ErrWrongCode
	}
	err := e.grantLocked(id, p)
	e.mu.Unlock()
	e.changed()
	return err
}

// grantLocked seals the group secret for a pending device and sends it.
func (e *enroller) grantLocked(id DeviceID, p *enrolPending) error {
	secret, err := e.store.Secret(e.uid, true)
	if err != nil {
		return err
	}
	aead, err := chacha20poly1305.NewX(p.keys.grant)
	if err != nil {
		return err
	}
	nonce := make([]byte, chacha20poly1305.NonceSizeX)
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	x := aead.Seal(nonce, nonce, secret, grantAD(e.tag, id, e.self))
	p.granted, p.grantedAt = x, e.now()
	e.send(p.addr, enrolMsg{K: "grant", J: id.String(), M: e.self.String(), X: x})
	return nil
}

// Reject refuses a request.
func (e *enroller) Reject(id DeviceID) error {
	e.mu.Lock()
	p, ok := e.pending[id]
	if !ok {
		e.mu.Unlock()
		return ErrNoRequest
	}
	e.removePendingLocked(id, p)
	e.send(p.addr, enrolMsg{K: "deny", J: id.String(), M: e.self.String()})
	e.mu.Unlock()
	e.changed()
	return nil
}

func (e *enroller) removePendingLocked(id DeviceID, p *enrolPending) {
	if e.pending[id] == p {
		delete(e.pending, id)
	}
	if p.ref != "" {
		e.dropRefLocked(p.ref)
		p.ref = ""
	}
}

// ---- timers and datagrams ----

// tick resends what needs resending and expires what is old. Called about
// once a second while the transport runs.
func (e *enroller) tick() {
	changed := false
	e.mu.Lock()
	now := e.now()
	switch e.join.State {
	case JoinSearching, JoinCode:
		if now.After(e.joinUntil) {
			if e.joinAuto {
				e.autoFailLocked()
			} else {
				e.resetJoinLocked(JoinStatus{State: JoinFailed, Reason: JoinTimeout})
			}
			changed = true
			break
		}
		if now.Sub(e.lastReq) >= enrolRequestEvery-50*time.Millisecond {
			e.lastReq = now
			switch {
			case e.join.State == JoinSearching && e.joinAuto:
				n, k := e.name()
				e.send(e.joinTargetAddr, enrolMsg{K: "req", J: e.self.String(), M: e.joinTarget.String(), C: e.joinCommit, N: n, D: k, A: true})
			case e.join.State == JoinSearching:
				n, k := e.name()
				e.send(nil, enrolMsg{K: "req", J: e.self.String(), C: e.joinCommit, N: n, D: k})
			default:
				e.sendRevealLocked()
				if e.joinAuto && e.joinRef != "" {
					e.send(e.joinAddr, e.proofMsg(e.joinKeys, e.self, e.joinPeer, e.joinRef))
				} else if e.joinAuto {
					e.publishJoinerLocked() // the account was busy: try again
				}
			}
		}
	}
	for id, p := range e.pending {
		ttl := enrolPendingTTL
		if p.auto {
			ttl = autoPendingTTL
		}
		if (p.granted == nil && now.Sub(p.created) > ttl) ||
			(p.granted != nil && now.Sub(p.grantedAt) > enrolGrantTTL) {
			e.removePendingLocked(id, p)
			changed = changed || p.ready && !p.auto && p.granted == nil
			continue
		}
		if p.auto && p.ref != "" {
			e.send(p.addr, e.proofMsg(p.keys, id, e.self, p.ref))
		} else if p.auto {
			e.publishMemberLocked(id, p) // granted, but the account was busy
		}
	}
	// "here" goes out only in a window (after a start or a network change):
	// a device does not announce its account on a network forever.
	if e.acct != nil && e.roomSet && !e.stopped && now.Before(e.hereUntil) && now.Sub(e.lastHere) >= hereEvery {
		e.lastHere = now
		e.send(nil, enrolMsg{K: "here", J: e.self.String(), G: hex.EncodeToString(e.room[:])})
	}
	e.mu.Unlock()
	if changed {
		e.changed()
	}
}

func (e *enroller) sendRevealLocked() {
	e.send(e.joinAddr, enrolMsg{K: "reveal", J: e.self.String(), M: e.joinPeer.String(),
		P: e.joinPriv.PublicKey().Bytes(), R: e.joinR, A: e.joinAuto})
}

// receive handles one enrolment datagram (without its prefix).
func (e *enroller) receive(b []byte, from *net.UDPAddr) {
	var m enrolMsg
	if json.Unmarshal(b, &m) != nil || m.V != enrolVersion || m.U != e.tag {
		return
	}
	j, okJ := ParseDeviceID(m.J)
	if !okJ {
		return
	}
	mm, okM := ParseDeviceID(m.M)
	switch m.K {
	case "here":
		if j != e.self {
			e.onHere(j, m, from)
		}
	case "req":
		if j != e.self {
			e.onRequest(j, m, from)
		}
	case "reveal":
		if okM && mm == e.self && j != e.self {
			e.onReveal(j, m, from)
		}
	case "offer", "grant", "deny":
		if j == e.self && okM && mm != e.self {
			e.onAnswer(mm, m, from)
		}
	case "proof":
		switch {
		case !okM:
		case j == e.self && mm != e.self:
			e.onMemberProof(mm, m, from)
		case mm == e.self && j != e.self:
			e.onJoinerProof(j, m, from)
		}
	case "done":
		if okM && mm == e.self && j != e.self {
			e.onDone(j, m, from)
		}
	}
}

// onHere: a device of the same uid tag is around. When its room id is lower,
// this device joins it, automatically.
func (e *enroller) onHere(j DeviceID, m enrolMsg, from *net.UDPAddr) {
	g, err := hex.DecodeString(m.G)
	if err != nil || len(g) != RoomSize {
		return
	}
	e.mu.Lock()
	if e.acct == nil || !e.roomSet || e.stopped {
		e.mu.Unlock()
		return
	}
	now := e.now()
	cmp := bytes.Compare(g, e.room[:])
	if cmp > 0 {
		// A newcomer that should join this device: answer it directly (this
		// device's own "here" may be outside its window), not too often.
		if e.replyLocked(j, now) {
			e.send(from, enrolMsg{K: "here", J: e.self.String(), G: hex.EncodeToString(e.room[:])})
		}
		e.mu.Unlock()
		return
	}
	start := cmp < 0 && !e.joinActiveLocked() && !now.Before(e.backoff[j]) && e.mayCreateLocked(now)
	e.mu.Unlock()
	if start {
		_ = e.startJoin(true, j, from)
	}
}

func (e *enroller) onRequest(j DeviceID, m enrolMsg, from *net.UDPAddr) {
	if len(m.C) != 64 {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if m.A {
		// Automatic: only for this device, and only when it can prove itself.
		if mm, ok := ParseDeviceID(m.M); !ok || mm != e.self || e.acct == nil || e.stopped {
			return
		}
	}
	if e.joinActiveLocked() {
		return // a device that is joining has nothing to give
	}
	p, ok := e.pending[j]
	if ok && p.granted != nil {
		return
	}
	if ok && p.auto && !sameAddr(p.addr, from) {
		return // an automatic request stays with the address it came from
	}
	if !ok || p.commit != m.C || p.auto != m.A {
		if !ok && len(e.pending) >= enrolMaxPending {
			return
		}
		priv, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			return
		}
		if ok {
			e.removePendingLocked(j, p)
		}
		p = &enrolPending{commit: m.C, priv: priv, created: e.now(), auto: m.A}
		e.pending[j] = p
	}
	p.name, p.kind, p.addr = CleanName(m.N), cleanKind(m.D), from
	n, k := e.name()
	e.send(from, enrolMsg{K: "offer", J: j.String(), M: e.self.String(), P: p.priv.PublicKey().Bytes(), N: n, D: k, A: p.auto})
}

func (e *enroller) onReveal(j DeviceID, m enrolMsg, from *net.UDPAddr) {
	e.mu.Lock()
	p, ok := e.pending[j]
	if !ok {
		e.mu.Unlock()
		return
	}
	if p.granted != nil {
		// The grant was lost: send it again.
		e.send(from, enrolMsg{K: "grant", J: j.String(), M: e.self.String(), X: p.granted})
		e.mu.Unlock()
		return
	}
	if p.ready || commitment(m.P, m.R) != p.commit || (p.auto && !sameAddr(p.addr, from)) {
		e.mu.Unlock()
		return
	}
	pubJ, err := ecdh.X25519().NewPublicKey(m.P)
	if err != nil {
		e.mu.Unlock()
		return
	}
	shared, err := p.priv.ECDH(pubJ)
	if err != nil {
		e.mu.Unlock()
		return
	}
	keys, err := enrolKeys(shared, e.tag, j, e.self, p.commit, m.P, p.priv.PublicKey().Bytes(), m.R)
	if err != nil {
		e.mu.Unlock()
		return
	}
	p.ready, p.keys, p.addr = true, keys, from
	if p.auto {
		// The member writes nothing before the joiner's proof checked out
		// (onJoinerProof): a stranger cannot make it write to the account.
		e.mu.Unlock()
		return
	}
	e.mu.Unlock()
	e.logf("connect: a device asks to join")
	e.changed()
}

func (e *enroller) onAnswer(mid DeviceID, m enrolMsg, from *net.UDPAddr) {
	e.mu.Lock()
	switch {
	case m.K == "offer" && e.join.State == JoinSearching:
		if e.joinAuto && (mid != e.joinTarget || !m.A || !sameAddr(from, e.joinTargetAddr)) {
			break
		}
		pubM, err := ecdh.X25519().NewPublicKey(m.P)
		if err != nil {
			break
		}
		shared, err := e.joinPriv.ECDH(pubM)
		if err != nil {
			break
		}
		keys, err := enrolKeys(shared, e.tag, e.self, mid, e.joinCommit, e.joinPriv.PublicKey().Bytes(), m.P, e.joinR)
		if err != nil {
			break
		}
		e.joinPeer, e.joinPeerPub, e.joinAddr, e.joinKeys = mid, m.P, from, keys
		e.join = JoinStatus{State: JoinCode, PeerID: mid.String(), PeerName: CleanName(m.N), PeerKind: cleanKind(m.D), Auto: e.joinAuto}
		if e.joinAuto {
			e.publishJoinerLocked()
		} else {
			e.join.Code = keys.code
		}
		e.sendRevealLocked()
		e.lastReq = e.now()
		e.mu.Unlock()
		e.changed()
		return
	case m.K == "offer" && e.join.State == JoinCode && mid == e.joinPeer && bytes.Equal(m.P, e.joinPeerPub):
		e.sendRevealLocked() // the reveal was lost
	case m.K == "deny" && e.join.State == JoinCode && mid == e.joinPeer && !e.joinAuto:
		// An automatic attempt has no deny: an unauthenticated one would let
		// anybody end it. It ends by its timeout.
		e.resetJoinLocked(JoinStatus{State: JoinFailed, Reason: JoinDenied})
		e.mu.Unlock()
		e.changed()
		return
	case m.K == "grant" && e.join.State == JoinCode && mid == e.joinPeer:
		secret, ok := e.openGrantLocked(mid, m.X)
		if !ok {
			break
		}
		if e.joinAuto && !e.joinPeerOK {
			e.joinHeld = secret // used once the member's proof checked out
			break
		}
		joined := e.finishJoinLocked(mid, secret)
		e.mu.Unlock()
		e.changed()
		if joined {
			e.joined()
		}
		return
	}
	e.mu.Unlock()
}

// openGrantLocked opens a grant of the current attempt.
func (e *enroller) openGrantLocked(mid DeviceID, x []byte) ([]byte, bool) {
	aead, err := chacha20poly1305.NewX(e.joinKeys.grant)
	if err != nil || len(x) < chacha20poly1305.NonceSizeX {
		return nil, false
	}
	secret, err := aead.Open(nil, x[:chacha20poly1305.NonceSizeX], x[chacha20poly1305.NonceSizeX:], grantAD(e.tag, e.self, mid))
	if err != nil || len(secret) != SecretSize {
		return nil, false
	}
	return secret, true
}

// finishJoinLocked stores the group secret and ends the attempt.
func (e *enroller) finishJoinLocked(mid DeviceID, secret []byte) bool {
	st := JoinStatus{State: JoinJoined, PeerID: e.join.PeerID, PeerName: e.join.PeerName, PeerKind: e.join.PeerKind, Auto: e.joinAuto}
	if err := e.store.SetSecret(e.uid, secret); err != nil {
		st = JoinStatus{State: JoinFailed, Reason: JoinError}
	}
	if e.joinAuto {
		// The member may delete its proof now.
		e.send(e.joinAddr, enrolMsg{K: "done", J: e.self.String(), M: mid.String(), T: attemptMAC(e.joinKeys.msg, "done", e.self, mid, "")})
	}
	e.resetJoinLocked(st)
	return st.State == JoinJoined
}

func cleanKind(k string) string {
	switch k {
	case KindDesktop, KindPhone, KindWeb:
		return k
	}
	return KindDesktop
}

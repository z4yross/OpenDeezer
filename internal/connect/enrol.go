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

// enrolKeys derives the code and the grant key of one attempt.
func enrolKeys(shared []byte, u string, j, m DeviceID, c string, pubJ, pubM, rJ []byte) (code string, grant []byte, err error) {
	t := sha256.New()
	for _, part := range [][]byte{[]byte(u), j[:], m[:], []byte(c), pubJ, pubM, rJ} {
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(part)))
		t.Write(n[:])
		t.Write(part)
	}
	salt := t.Sum(nil)
	sas, err := hkdf.Key(sha256.New, shared, salt, "sas", 8)
	if err != nil {
		return "", nil, err
	}
	grant, err = hkdf.Key(sha256.New, shared, salt, "grant", chacha20poly1305.KeySize)
	if err != nil {
		return "", nil, err
	}
	return fmt.Sprintf("%06d", binary.BigEndian.Uint64(sas)%1_000_000), grant, nil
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

	mu  sync.Mutex
	out Datagrams // nil while there is no transport
	now func() time.Time

	// joiner side
	join        JoinStatus
	joinUntil   time.Time
	joinPriv    *ecdh.PrivateKey
	joinR       []byte
	joinCommit  string
	joinPeer    DeviceID
	joinPeerPub []byte
	joinAddr    *net.UDPAddr
	joinGrant   []byte
	lastReq     time.Time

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
	code       string
	grant      []byte
	grantedAt  time.Time
	granted    []byte // the grant datagram, sent again on a repeated reveal
}

func newEnroller(store *Store, uid string, self DeviceID) *enroller {
	return &enroller{
		store: store, uid: uid, tag: UIDTag(uid), self: self,
		name:    func() (string, string) { return "", "" },
		logf:    func(string, ...any) {},
		joined:  func() {},
		changed: func() {},
		join:    JoinStatus{State: JoinIdle},
		pending: map[DeviceID]*enrolPending{},
		now:     time.Now,
	}
}

func (e *enroller) setOut(d Datagrams) {
	e.mu.Lock()
	e.out = d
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
func (e *enroller) StartJoin() error {
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	r := make([]byte, 32)
	if _, err := rand.Read(r); err != nil {
		return err
	}
	e.mu.Lock()
	e.joinPriv, e.joinR = priv, r
	e.joinCommit = commitment(priv.PublicKey().Bytes(), r)
	e.joinPeer, e.joinPeerPub, e.joinAddr, e.joinGrant = DeviceID{}, nil, nil, nil
	e.join = JoinStatus{State: JoinSearching}
	e.joinUntil = e.now().Add(enrolJoinTimeout)
	e.lastReq = time.Time{}
	e.mu.Unlock()
	e.tick()
	e.changed()
	return nil
}

// CancelJoin stops a join in progress.
func (e *enroller) CancelJoin() {
	e.mu.Lock()
	active := e.join.State == JoinSearching || e.join.State == JoinCode
	e.resetJoinLocked(JoinStatus{State: JoinIdle})
	e.mu.Unlock()
	if active {
		e.changed()
	}
}

func (e *enroller) resetJoinLocked(st JoinStatus) {
	e.join = st
	e.joinPriv, e.joinR, e.joinCommit = nil, nil, ""
	e.joinPeerPub, e.joinAddr, e.joinGrant = nil, nil, nil
}

// JoinStatus is the joiner side's state.
func (e *enroller) JoinStatus() JoinStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.join
}

// ---- member ----

// Requests lists the devices waiting for a code to be typed here.
func (e *enroller) Requests() []JoinRequest {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []JoinRequest
	for id, p := range e.pending {
		if p.ready && p.granted == nil {
			out = append(out, JoinRequest{ID: id.String(), Name: p.name, Kind: p.kind})
		}
	}
	return out
}

// Approve sends the group secret to the device id if code is the one it
// shows. A wrong code refuses the request.
func (e *enroller) Approve(id DeviceID, code string) error {
	secret, err := e.store.Secret(e.uid, true)
	if err != nil {
		return err
	}
	e.mu.Lock()
	p, ok := e.pending[id]
	if !ok || !p.ready || p.granted != nil {
		e.mu.Unlock()
		return ErrNoRequest
	}
	if subtle.ConstantTimeCompare([]byte(code), []byte(p.code)) != 1 {
		delete(e.pending, id)
		e.send(p.addr, enrolMsg{K: "deny", J: id.String(), M: e.self.String()})
		e.mu.Unlock()
		e.changed()
		return ErrWrongCode
	}
	aead, err := chacha20poly1305.NewX(p.grant)
	if err != nil {
		e.mu.Unlock()
		return err
	}
	nonce := make([]byte, chacha20poly1305.NonceSizeX)
	if _, err := rand.Read(nonce); err != nil {
		e.mu.Unlock()
		return err
	}
	x := aead.Seal(nonce, nonce, secret, grantAD(e.tag, id, e.self))
	msg := enrolMsg{K: "grant", J: id.String(), M: e.self.String(), X: x}
	p.granted, p.grantedAt = x, e.now()
	e.send(p.addr, msg)
	e.mu.Unlock()
	e.changed()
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
	delete(e.pending, id)
	e.send(p.addr, enrolMsg{K: "deny", J: id.String(), M: e.self.String()})
	e.mu.Unlock()
	e.changed()
	return nil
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
			e.resetJoinLocked(JoinStatus{State: JoinFailed, Reason: JoinTimeout})
			changed = true
			break
		}
		if now.Sub(e.lastReq) >= enrolRequestEvery-50*time.Millisecond {
			e.lastReq = now
			if e.join.State == JoinSearching {
				n, k := e.name()
				e.send(nil, enrolMsg{K: "req", J: e.self.String(), C: e.joinCommit, N: n, D: k})
			} else {
				e.sendRevealLocked()
			}
		}
	}
	for id, p := range e.pending {
		if (p.granted == nil && now.Sub(p.created) > enrolPendingTTL) ||
			(p.granted != nil && now.Sub(p.grantedAt) > enrolGrantTTL) {
			delete(e.pending, id)
			changed = changed || p.ready && p.granted == nil
		}
	}
	e.mu.Unlock()
	if changed {
		e.changed()
	}
}

func (e *enroller) sendRevealLocked() {
	e.send(e.joinAddr, enrolMsg{K: "reveal", J: e.self.String(), M: e.joinPeer.String(),
		P: e.joinPriv.PublicKey().Bytes(), R: e.joinR})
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
	switch m.K {
	case "req":
		if j != e.self {
			e.onRequest(j, m, from)
		}
	case "reveal":
		if mm, ok := ParseDeviceID(m.M); ok && mm == e.self && j != e.self {
			e.onReveal(j, m, from)
		}
	case "offer", "grant", "deny":
		if j == e.self {
			if mm, ok := ParseDeviceID(m.M); ok && mm != e.self {
				e.onAnswer(mm, m, from)
			}
		}
	}
}

func (e *enroller) onRequest(j DeviceID, m enrolMsg, from *net.UDPAddr) {
	if len(m.C) != 64 {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.join.State == JoinSearching || e.join.State == JoinCode {
		return // a device that is joining has nothing to give
	}
	p, ok := e.pending[j]
	if ok && p.granted != nil {
		return
	}
	if !ok || p.commit != m.C {
		if !ok && len(e.pending) >= enrolMaxPending {
			return
		}
		priv, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			return
		}
		p = &enrolPending{commit: m.C, priv: priv, created: e.now()}
		e.pending[j] = p
	}
	p.name, p.kind, p.addr = CleanName(m.N), cleanKind(m.D), from
	n, k := e.name()
	e.send(from, enrolMsg{K: "offer", J: j.String(), M: e.self.String(), P: p.priv.PublicKey().Bytes(), N: n, D: k})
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
	if p.ready || commitment(m.P, m.R) != p.commit {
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
	code, grant, err := enrolKeys(shared, e.tag, j, e.self, p.commit, m.P, p.priv.PublicKey().Bytes(), m.R)
	if err != nil {
		e.mu.Unlock()
		return
	}
	p.ready, p.code, p.grant, p.addr = true, code, grant, from
	e.mu.Unlock()
	e.logf("connect: a device asks to join")
	e.changed()
}

func (e *enroller) onAnswer(mid DeviceID, m enrolMsg, from *net.UDPAddr) {
	e.mu.Lock()
	switch {
	case m.K == "offer" && e.join.State == JoinSearching:
		pubM, err := ecdh.X25519().NewPublicKey(m.P)
		if err != nil {
			break
		}
		shared, err := e.joinPriv.ECDH(pubM)
		if err != nil {
			break
		}
		code, grant, err := enrolKeys(shared, e.tag, e.self, mid, e.joinCommit, e.joinPriv.PublicKey().Bytes(), m.P, e.joinR)
		if err != nil {
			break
		}
		e.joinPeer, e.joinPeerPub, e.joinAddr, e.joinGrant = mid, m.P, from, grant
		e.join = JoinStatus{State: JoinCode, Code: code, PeerID: mid.String(), PeerName: CleanName(m.N), PeerKind: cleanKind(m.D)}
		e.sendRevealLocked()
		e.lastReq = e.now()
		e.mu.Unlock()
		e.changed()
		return
	case m.K == "offer" && e.join.State == JoinCode && mid == e.joinPeer && bytes.Equal(m.P, e.joinPeerPub):
		e.sendRevealLocked() // the reveal was lost
	case m.K == "deny" && e.join.State == JoinCode && mid == e.joinPeer:
		e.resetJoinLocked(JoinStatus{State: JoinFailed, Reason: JoinDenied})
		e.mu.Unlock()
		e.changed()
		return
	case m.K == "grant" && e.join.State == JoinCode && mid == e.joinPeer:
		aead, err := chacha20poly1305.NewX(e.joinGrant)
		if err != nil || len(m.X) < chacha20poly1305.NonceSizeX {
			break
		}
		secret, err := aead.Open(nil, m.X[:chacha20poly1305.NonceSizeX], m.X[chacha20poly1305.NonceSizeX:], grantAD(e.tag, e.self, mid))
		if err != nil || len(secret) != SecretSize {
			break
		}
		st := JoinStatus{State: JoinJoined, PeerID: e.join.PeerID, PeerName: e.join.PeerName, PeerKind: e.join.PeerKind}
		if err := e.store.SetSecret(e.uid, secret); err != nil {
			st = JoinStatus{State: JoinFailed, Reason: JoinError}
		}
		e.resetJoinLocked(st)
		e.mu.Unlock()
		e.changed()
		if st.State == JoinJoined {
			e.joined()
		}
		return
	}
	e.mu.Unlock()
}

func cleanKind(k string) string {
	switch k {
	case KindDesktop, KindPhone, KindWeb:
		return k
	}
	return KindDesktop
}

package connect

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"sync"
	"time"
)

// Automatic pairing: devices signed in to the same Deezer account pair with
// no code, with Deezer itself as the witness.
//
// The uid tag every enrolment datagram carries is only a hint: anybody on the
// LAN can claim any user id. What a device cannot fake is a write into the
// account. So the enrolment of enrol.go runs as for a code (commit, offer,
// reveal, X25519 keys and nonces drawn for this attempt), and each side then
// derives, from the shared secret and the transcript, a 32-byte proof tag of
// its own role (HKDF info "proof-joiner" / "proof-member"). Instead of the
// owner comparing a code, each device writes its tag into a private playlist
// of its account (Account.CreateProof) and sends the playlist id; the other
// device reads that playlist with its OWN session (Account.ReadProof) and
// accepts only when
//
//   - Deezer says its owner is the user id this device is signed in as,
//   - it is private and not collaborative (nobody else can have written it),
//   - its description names the peer's device id and holds exactly the tag
//     this device expects from the peer's role (constant-time compare).
//
// The joiner writes first. The member reads the joiner's proof before it
// writes anything: only then does it send the group secret and write its own
// proof, so a stranger on the LAN cannot make it write to the account. A
// joiner keeps a grant it receives until the member's proof checked out. Someone in
// the middle has different keys with each side, so the tags each side
// expects differ from what the other side wrote; an old playlist holds a tag
// of an old transcript; a device of another account cannot write into this
// one. Nothing secret crosses the LAN: a playlist id is useless without a
// session of the account, and the tag is never sent on the LAN.
//
// The playlists are temporary: deleted when the attempt ends (joined, failed,
// timed out, cancelled, node stopped), and on start every proof playlist of
// this device, or older than proofStaleAfter, is deleted (matched by the
// marker in its description, not by its title alone).
//
// Who joins whom: a device that can pair this way says "here" with its room
// id every few seconds, but only for hereWindow after a start, a reset or a
// network change, so that it does not announce its account on a network for
// ever. Outside that window it only answers, directly and at most every
// hereReplyEvery, a device whose room id is higher. A device that hears a
// device of the same uid tag in a room with a lower id joins that device's
// group, so all of an account's devices end up in one room. A failed attempt
// backs off from that device.
//
// Bounds against a host that keeps starting attempts: the account is written
// at most once per proofCreateEvery and proofHourlyCap times an hour, read
// proofReadHourlyCap times an hour (past either, automatic pairing pauses
// until the hour rolls over), and one account call runs at a time. The
// member's write, which follows a verified joiner proof, is not spaced but
// counts towards the cap. In an
// automatic attempt the "proof" and "done" datagrams carry an HMAC under a
// key of the attempt, a deny is ignored, and the joiner takes answers only
// from the address it asked; only authenticated proofs count towards
// maxProofChecks.

// Account is this device's own Deezer session, seen only through what
// automatic pairing needs. It never exposes a credential: a playlist id goes
// in and out, and the description is what this package wrote.
type Account interface {
	// CreateProof creates a private, empty playlist in the account signed in
	// as uid and returns its id. It fails when the session is not uid's.
	CreateProof(ctx context.Context, uid, title, description string) (ref string, err error)
	// ReadProof reads a playlist with this device's own session.
	ReadProof(ctx context.Context, ref string) (ProofRecord, error)
	// DeleteProof deletes a playlist this account owns.
	DeleteProof(ctx context.Context, ref string) error
	// ListProofs lists the ids of the account's playlists titled title.
	ListProofs(ctx context.Context, title string) ([]string, error)
}

// ProofRecord is a playlist as Deezer reports it to this device's session.
type ProofRecord struct {
	Owner       string // creator user id (gw PARENT_USER_ID)
	Private     bool   // private and not collaborative
	Description string
}

const (
	// ProofTitle names the temporary playlists in the owner's library.
	ProofTitle  = "OpenDeezer pairing (temporary)"
	proofMarker = "odc2-pair"

	autoBackoff     = 10 * time.Minute
	hereEvery       = 5 * time.Second
	hereReplyEvery  = 5 * time.Second
	proofCallLimit  = 20 * time.Second
	proofStaleAfter = 10 * time.Minute
	proofHourlyCap  = 6
	// proofReadHourlyCap bounds the playlists read in an hour.
	proofReadHourlyCap = 30
	// maxProofChecks bounds the playlists one attempt reads: a forged "proof"
	// datagram costs one read and cannot end the attempt by itself.
	maxProofChecks = 4
)

// How long an automatic attempt may take on each side, how long "here" is
// said after a start or a network change, and how often the account may be
// written (tests shorten them).
var (
	autoJoinTimeout  = 60 * time.Second
	autoPendingTTL   = 60 * time.Second
	hereWindow       = 2 * time.Minute
	proofCreateEvery = 15 * time.Second
	// shutdownWait bounds how long a stop waits for the account calls (the
	// engine stops a node holding its Connect lock).
	shutdownWait = 5 * time.Second
)

var proofRe = regexp.MustCompile(proofMarker + ` ([0-9a-f]{16}) ([0-9]{1,12}) ([0-9a-f]{64})`)

// proofDescription is the description of a proof playlist: a line for the
// owner, then the marker, the device id, the creation time and the tag.
func proofDescription(dev DeviceID, at time.Time, tag []byte) string {
	return fmt.Sprintf("Created by OpenDeezer to pair your devices. It deletes itself. %s %s %d %s",
		proofMarker, dev, at.Unix(), hex.EncodeToString(tag))
}

type proofContent struct {
	dev DeviceID
	at  time.Time
	tag []byte
}

func parseProof(desc string) (proofContent, bool) {
	m := proofRe.FindStringSubmatch(desc)
	if m == nil {
		return proofContent{}, false
	}
	dev, ok := ParseDeviceID(m[1])
	if !ok {
		return proofContent{}, false
	}
	sec, err := strconv.ParseInt(m[2], 10, 64)
	if err != nil {
		return proofContent{}, false
	}
	tag, err := hex.DecodeString(m[3])
	if err != nil {
		return proofContent{}, false
	}
	return proofContent{dev: dev, at: time.Unix(sec, 0), tag: tag}, true
}

// What reading a proof found.
type proofVerdict int

const (
	proofGood     proofVerdict = iota
	proofBad                   // read, and not the expected proof: final
	proofReadFail              // could not be read (Deezer unreachable, or not this account's): may be tried again
)

// checkProof reads ref with this device's session and reports whether it is
// the proof of device dev with tag want, written in this device's account.
func checkProof(acct Account, uid, ref string, dev DeviceID, want []byte) proofVerdict {
	if !validUID(ref) || len(want) == 0 {
		return proofBad
	}
	ctx, cancel := context.WithTimeout(context.Background(), proofCallLimit)
	defer cancel()
	rec, err := acct.ReadProof(ctx, ref)
	if err != nil {
		return proofReadFail
	}
	if !rec.Private || rec.Owner != uid {
		return proofBad
	}
	p, ok := parseProof(rec.Description)
	if !ok || p.dev != dev || subtle.ConstantTimeCompare(p.tag, want) != 1 {
		return proofBad
	}
	return proofGood
}

// ---- the enroller's side of automatic pairing ----

// attemptMAC authenticates a "proof" or "done" datagram of one attempt.
func attemptMAC(key []byte, kind string, j, m DeviceID, ref string) []byte {
	if len(key) == 0 {
		return nil
	}
	h := hmac.New(sha256.New, key)
	h.Write([]byte(kind))
	h.Write([]byte{0})
	h.Write(j[:])
	h.Write(m[:])
	h.Write([]byte(ref))
	return h.Sum(nil)[:16]
}

func (e *enroller) proofMsg(k attemptKeys, j, m DeviceID, ref string) enrolMsg {
	return enrolMsg{K: "proof", J: j.String(), M: m.String(), L: ref, T: attemptMAC(k.msg, "proof", j, m, ref)}
}

func validMAC(k attemptKeys, kind string, j, m DeviceID, ref string, t []byte) bool {
	want := attemptMAC(k.msg, kind, j, m, ref)
	return want != nil && hmac.Equal(want, t)
}

func sameAddr(a, b *net.UDPAddr) bool {
	return a != nil && b != nil && a.IP.Equal(b.IP) && a.Port == b.Port
}

// goBG runs fn in the background; the shutdown of this run waits for it.
// Each run has its own WaitGroup, so a shutdown that stopped waiting cannot
// race the next run's Add.
func (e *enroller) goBG(fn func()) {
	wg := e.bg.Load()
	wg.Add(1)
	go func() {
		defer wg.Done()
		fn()
	}()
}

// bgWait waits for the background work of the current run.
func (e *enroller) bgWait() { e.bg.Load().Wait() }

// tryAccount takes the account for one call, without waiting: when another
// call runs, the caller tries again later (the datagrams are sent again).
func (e *enroller) tryAccount() bool {
	select {
	case e.acctSem <- struct{}{}:
		return true
	default:
		return false
	}
}

func (e *enroller) releaseAccount() { <-e.acctSem }

// budget bounds how often the account is called: at most one call per
// every, and cap calls an hour.
type budget struct {
	every time.Duration
	cap   int
	times []time.Time
}

// may reports whether a call fits; full is set when the hourly cap is hit.
func (b *budget) may(now time.Time) (ok, full bool) {
	b.prune(now)
	if len(b.times) >= b.cap {
		return false, true
	}
	if n := len(b.times); n > 0 && now.Sub(b.times[n-1]) < b.every {
		return false, false
	}
	return true, false
}

// full reports whether the hourly cap is reached now.
func (b *budget) full(now time.Time) bool {
	b.prune(now)
	return len(b.times) >= b.cap
}

func (b *budget) prune(now time.Time) {
	keep := b.times[:0]
	for _, t := range b.times {
		if now.Sub(t) < time.Hour {
			keep = append(keep, t)
		}
	}
	b.times = keep
}

// pausedLocked reports whether automatic pairing is paused: a budget is used
// up for the hour. It resumes by itself when the hour rolls over.
func (e *enroller) pausedLocked(now time.Time) bool {
	paused := e.creates.full(now) || e.reads.full(now)
	if paused && !e.autoPaused {
		e.logf("connect: automatic pairing paused for a while (too many attempts)")
	}
	e.autoPaused = paused
	return paused
}

// AutoPaused reports whether automatic pairing is paused for now.
func (e *enroller) AutoPaused() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.acct != nil && e.pausedLocked(e.now())
}

// mayCreateLocked reports whether the account may be written now.
func (e *enroller) mayCreateLocked(now time.Time) bool {
	if e.pausedLocked(now) {
		return false
	}
	ok, _ := e.creates.may(now)
	return ok
}

// takeCreateLocked spends one write of the budget.
func (e *enroller) takeCreateLocked(now time.Time) bool {
	if !e.mayCreateLocked(now) {
		return false
	}
	e.creates.times = append(e.creates.times, now)
	return true
}

// takeMemberCreateLocked spends one write for the member's proof. It comes
// after a joiner's proof checked out, so it is not spaced; the hourly cap
// still holds.
func (e *enroller) takeMemberCreateLocked(now time.Time) bool {
	if e.creates.full(now) {
		e.pausedLocked(now)
		return false
	}
	e.creates.times = append(e.creates.times, now)
	return true
}

// takeReadLocked spends one read of the budget: a peer can make this device
// read a playlist, so reads are bounded as well.
func (e *enroller) takeReadLocked(now time.Time) bool {
	if e.pausedLocked(now) {
		return false
	}
	ok, _ := e.reads.may(now)
	if ok {
		e.reads.times = append(e.reads.times, now)
	}
	return ok
}

// replyLocked reports whether a newcomer's "here" may be answered now.
func (e *enroller) replyLocked(j DeviceID, now time.Time) bool {
	if now.Sub(e.replied[j]) < hereReplyEvery {
		return false
	}
	if len(e.replied) >= 64 {
		for id, t := range e.replied {
			if now.Sub(t) >= hereReplyEvery {
				delete(e.replied, id)
			}
		}
		if len(e.replied) >= 64 {
			return false
		}
	}
	e.replied[j] = now
	return true
}

// openHereWindow lets this device say "here" for a while: after a start or a
// network change.
func (e *enroller) openHereWindow() {
	e.mu.Lock()
	e.hereUntil = e.now().Add(hereWindow)
	e.lastHere = time.Time{}
	e.mu.Unlock()
}

// begin is called when the node starts: automatic pairing may run, and the
// proof playlists an earlier run left behind are deleted.
func (e *enroller) begin() {
	e.bg.Store(&sync.WaitGroup{})
	e.mu.Lock()
	e.stopped = false
	e.startedAt = e.now()
	e.hereUntil = e.startedAt.Add(hereWindow)
	e.creates = budget{every: proofCreateEvery, cap: proofHourlyCap}
	e.reads = budget{cap: proofReadHourlyCap}
	acct := e.acct
	e.mu.Unlock()
	if acct != nil {
		e.goBG(e.cleanupStale)
	}
}

// shutdown ends everything automatic pairing has running and deletes its
// playlists, waiting for that at most shutdownWait (a later start deletes
// what is left).
func (e *enroller) shutdown() {
	e.mu.Lock()
	e.stopped = true
	e.resetJoinLocked(JoinStatus{State: JoinIdle})
	for id, p := range e.pending {
		e.removePendingLocked(id, p)
	}
	e.mu.Unlock()
	wg := e.bg.Load()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(shutdownWait):
		e.logf("connect: the pairing playlists are still being deleted")
	}
}

// dropRefLocked deletes a proof playlist of this device, in the background.
// Deletions wait their turn for the account: the writes are bounded, so are
// they.
func (e *enroller) dropRefLocked(ref string) {
	delete(e.own, ref)
	if e.acct == nil {
		return
	}
	e.goBG(func() {
		e.acctSem <- struct{}{}
		defer e.releaseAccount()
		e.deleteProof(ref)
	})
}

func (e *enroller) deleteProof(ref string) {
	ctx, cancel := context.WithTimeout(context.Background(), proofCallLimit)
	defer cancel()
	if err := e.acct.DeleteProof(ctx, ref); err != nil {
		// Left for the stale cleanup of a later start.
		e.logf("connect: could not delete a pairing playlist")
	}
}

// createProof writes tag into a new proof playlist of the account. Called
// holding the account; the caller registers the playlist (or deletes it).
func (e *enroller) createProof(tag []byte) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), proofCallLimit)
	defer cancel()
	ref, err := e.acct.CreateProof(ctx, e.uid, ProofTitle, proofDescription(e.self, e.now(), tag))
	if err != nil || !validUID(ref) {
		e.logf("connect: could not write the pairing proof to the account")
		return "", false
	}
	return ref, true
}

// publishJoinerLocked writes the joiner's proof and sends its id. The joiner
// writes first; tick calls it again while the account is busy.
func (e *enroller) publishJoinerLocked() {
	if e.joinPublishing || e.joinRef != "" || e.stopped {
		return
	}
	if !e.tryAccount() {
		return
	}
	if !e.takeCreateLocked(e.now()) {
		e.releaseAccount()
		return
	}
	e.joinPublishing = true
	attempt, tag := e.attempt, e.joinKeys.tagJ
	e.goBG(func() {
		ref, ok := e.createProof(tag)
		e.releaseAccount()
		e.mu.Lock()
		if e.attempt != attempt || e.stopped {
			e.mu.Unlock()
			if ok {
				e.mu.Lock()
				e.dropRefLocked(ref)
				e.mu.Unlock()
			}
			return
		}
		e.joinPublishing = false
		if ok {
			e.own[ref] = struct{}{}
			e.joinRef = ref
			e.send(e.joinAddr, e.proofMsg(e.joinKeys, e.self, e.joinPeer, ref))
		}
		e.mu.Unlock()
	})
}

// onMemberProof: on the joiner, the member says where its proof is.
func (e *enroller) onMemberProof(mid DeviceID, m enrolMsg, from *net.UDPAddr) {
	ref := m.L
	e.mu.Lock()
	if !e.joinAuto || e.join.State != JoinCode || mid != e.joinPeer || e.joinPeerOK || e.joinChecking ||
		!sameAddr(from, e.joinAddr) || !validMAC(e.joinKeys, "proof", e.self, mid, ref, m.T) ||
		e.joinChecked[ref] || len(e.joinChecked) >= maxProofChecks || e.acct == nil || e.stopped {
		e.mu.Unlock()
		return
	}
	if !e.tryAccount() {
		e.mu.Unlock()
		return // checked when the proof comes again
	}
	if !e.takeReadLocked(e.now()) {
		e.releaseAccount()
		e.mu.Unlock()
		return
	}
	if e.joinChecked == nil {
		e.joinChecked = map[string]bool{}
	}
	e.joinChecked[ref] = true
	e.joinChecking = true
	attempt, want := e.attempt, e.joinKeys.tagM
	e.mu.Unlock()
	e.goBG(func() {
		v := checkProof(e.acct, e.uid, ref, mid, want)
		e.releaseAccount()
		e.mu.Lock()
		if e.attempt != attempt {
			e.mu.Unlock()
			return
		}
		e.joinChecking = false
		if v == proofReadFail {
			delete(e.joinChecked, ref) // read again when the proof comes again
			e.mu.Unlock()
			return
		}
		if v != proofGood {
			e.mu.Unlock()
			e.logf("connect: a pairing proof did not check out")
			return
		}
		e.joinPeerOK = true
		held := e.joinHeld
		joined := false
		if held != nil {
			joined = e.finishJoinLocked(mid, held)
		}
		e.mu.Unlock()
		if held != nil {
			e.changed()
		}
		if joined {
			e.logf("connect: paired automatically with a device of this account")
			e.joined()
		}
	})
}

// onJoinerProof: on the member, the joiner says where its proof is. Once it
// checked out, the member sends the group secret and only then writes its own
// proof.
func (e *enroller) onJoinerProof(j DeviceID, m enrolMsg, from *net.UDPAddr) {
	ref := m.L
	e.mu.Lock()
	p, ok := e.pending[j]
	if !ok || !p.auto || !p.ready || p.granted != nil || p.checking || !sameAddr(from, p.addr) ||
		!validMAC(p.keys, "proof", j, e.self, ref, m.T) ||
		p.checked[ref] || len(p.checked) >= maxProofChecks || e.acct == nil || e.stopped {
		e.mu.Unlock()
		return
	}
	if !e.tryAccount() {
		e.mu.Unlock()
		return
	}
	if !e.takeReadLocked(e.now()) {
		e.releaseAccount()
		e.mu.Unlock()
		return
	}
	if p.checked == nil {
		p.checked = map[string]bool{}
	}
	p.checked[ref] = true
	p.checking = true
	want := p.keys.tagJ
	e.mu.Unlock()
	e.goBG(func() {
		v := checkProof(e.acct, e.uid, ref, j, want)
		e.releaseAccount()
		e.mu.Lock()
		if e.pending[j] != p || e.stopped {
			e.mu.Unlock()
			return
		}
		p.checking = false
		if v == proofReadFail {
			delete(p.checked, ref) // read again when the proof comes again
			e.mu.Unlock()
			return
		}
		if v != proofGood {
			e.mu.Unlock()
			e.logf("connect: a pairing proof did not check out")
			return
		}
		err := e.grantLocked(j, p)
		if err == nil {
			// The joiner only takes the secret once this proof checked out;
			// tick tries again while the account is busy.
			e.publishMemberLocked(j, p)
		}
		e.mu.Unlock()
		e.changed()
		if err == nil {
			e.logf("connect: paired automatically with a device of this account")
		}
	})
}

// publishMemberLocked writes the member's proof, once the group secret was
// granted, and sends its id.
func (e *enroller) publishMemberLocked(j DeviceID, p *enrolPending) {
	if p.granted == nil || p.ref != "" || p.publishing || e.stopped || e.acct == nil {
		return
	}
	if !e.tryAccount() {
		return
	}
	if !e.takeMemberCreateLocked(e.now()) {
		e.releaseAccount()
		return
	}
	p.publishing = true
	tag := p.keys.tagM
	e.goBG(func() {
		ref, ok := e.createProof(tag)
		e.releaseAccount()
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.pending[j] != p || e.stopped {
			if ok {
				e.dropRefLocked(ref)
			}
			return
		}
		p.publishing = false
		if ok {
			e.own[ref] = struct{}{}
			p.ref = ref
			e.send(p.addr, e.proofMsg(p.keys, j, e.self, ref))
		}
	})
}

// onDone: the joiner has the secret; this device's proof can go.
func (e *enroller) onDone(j DeviceID, m enrolMsg, from *net.UDPAddr) {
	e.mu.Lock()
	if p, ok := e.pending[j]; ok && p.auto && p.granted != nil && sameAddr(from, p.addr) &&
		validMAC(p.keys, "done", j, e.self, "", m.T) {
		e.removePendingLocked(j, p)
	}
	e.mu.Unlock()
}

// cleanupStale deletes the proof playlists an earlier run left: this
// device's from before this start, and anybody's older than proofStaleAfter
// (a device that crashed mid-pairing). Only playlists of this account with
// the marker are touched.
func (e *enroller) cleanupStale() {
	e.acctSem <- struct{}{}
	defer e.releaseAccount()
	ctx, cancel := context.WithTimeout(context.Background(), 2*proofCallLimit)
	defer cancel()
	refs, err := e.acct.ListProofs(ctx, ProofTitle)
	if err != nil {
		return
	}
	e.mu.Lock()
	started := e.startedAt
	e.mu.Unlock()
	for _, ref := range refs {
		e.mu.Lock()
		_, mine := e.own[ref]
		stopped := e.stopped
		e.mu.Unlock()
		if stopped {
			return
		}
		if mine || !validUID(ref) {
			continue
		}
		rec, err := e.acct.ReadProof(ctx, ref)
		if err != nil || rec.Owner != e.uid {
			continue
		}
		p, ok := parseProof(rec.Description)
		if !ok {
			continue
		}
		if (p.dev == e.self && p.at.Unix() < started.Unix()) || e.now().Sub(p.at) > proofStaleAfter {
			_ = e.acct.DeleteProof(ctx, ref)
		}
	}
}

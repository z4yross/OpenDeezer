package connect

import (
	"bytes"
	"time"
)

// One player per group.
//
// The devices of a group share one session, as with Spotify Connect: one of
// them plays it, the others show it and control it. Each device stamps its
// state with a claim (State.ActiveAt): the time it last started playback,
// and at least one more than any claim it had heard of then, so a start
// always beats the starts it knew about whatever the clocks say. When a
// device that plays hears of another that plays with a later claim (equal
// claims: the larger device id), it stops: the latest start wins.
//
// Nothing more is needed for the hard cases. Two devices that start at the
// same moment both hear the other's claim and agree on the winner. A device
// cut off from the others keeps playing (a device shown offline is not
// listened to); when the link comes back the claims meet again and the older
// start stops. A hand-over is a start on the target: once it plays, its claim
// is the newest and the source stops (TransferDone says the same).

// claimClock is the clock of the claims (Unix ms); tests replace it.
var claimClock = func() int64 { return time.Now().UnixMilli() }

// active reports whether a player status counts as playing for the group.
func active(status string) bool { return status == "playing" || status == "loading" }

// newerClaim reports whether claim a of device ida beats claim b of idb.
func newerClaim(a int64, ida DeviceID, b int64, idb DeviceID) bool {
	if a != b {
		return a > b
	}
	return bytes.Compare(ida[:], idb[:]) > 0
}

// localState is this device's player, stamped with its claim. A player that
// has just started playing makes a new claim.
func (n *Node) localState() State {
	n.stateMu.Lock()
	defer n.stateMu.Unlock()
	st := n.cfg.Handler.State()
	n.stateSeq++
	st.Seq = n.stateSeq
	on := active(st.Status)
	n.mu.Lock()
	if on && !n.wasActive {
		n.claim = max(claimClock(), n.maxClaim+1)
		n.maxClaim = n.claim
	}
	n.wasActive = on
	st.ActiveAt = n.claim
	n.mu.Unlock()
	return st
}

// arbitrate stops playback here when another device of the group, online
// now, plays with a newer claim. st is this device's state (localState).
//
// Only a peer that plays (not one still loading) makes this device stop: a
// hand-over whose target fails to start leaves the source playing.
func (n *Node) arbitrate(st State) {
	if !active(st.Status) || st.ActiveAt == 0 {
		return
	}
	var winner DeviceID
	found := false
	n.mu.Lock()
	for id, p := range n.peers {
		if p.stale || p.hello.Kind == "" || p.state == nil || p.state.Status != "playing" {
			continue
		}
		if newerClaim(p.state.ActiveAt, id, st.ActiveAt, n.self) {
			if !found || newerClaim(p.state.ActiveAt, id, n.peers[winner].state.ActiveAt, winner) {
				winner, found = id, true
			}
		}
	}
	n.mu.Unlock()
	if !found || !n.yielding.CompareAndSwap(false, true) {
		return
	}
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		defer n.yielding.Store(false)
		n.cfg.Logf("connect: %s plays since later, stopping here", shortID(winner))
		n.cfg.Handler.Release(n.peerInfo(winner))
		n.released()
		n.Publish()
		n.cfg.OnChange()
	}()
}

// ActiveInfo is the device whose session the group follows.
type ActiveInfo struct {
	ID      DeviceID
	Playing bool
	Online  bool
}

// Active is the device that holds the group's session: of the devices that
// play, the one with the latest claim; when none plays, the one that started
// last (its session, paused, is the one to resume). ok is false when no
// device has played since these devices met. A device shown offline still
// counts, as not playing, until it is dropped from the list.
func (n *Node) Active() (ActiveInfo, bool) {
	st := n.localState()
	type cand struct {
		id      DeviceID
		claim   int64
		playing bool
		online  bool
	}
	var best *cand
	consider := func(c cand) {
		if c.claim == 0 {
			return
		}
		if best == nil || (c.playing && !best.playing) ||
			(c.playing == best.playing && newerClaim(c.claim, c.id, best.claim, best.id)) {
			cc := c
			best = &cc
		}
	}
	consider(cand{id: n.self, claim: st.ActiveAt, playing: active(st.Status), online: true})
	n.mu.Lock()
	for id, p := range n.peers {
		if p.hello.Kind == "" || p.state == nil {
			continue
		}
		// What an offline device plays is not known: it does not outrank one
		// heard playing.
		consider(cand{id: id, claim: p.state.ActiveAt, playing: !p.stale && active(p.state.Status), online: !p.stale})
	}
	n.mu.Unlock()
	if best == nil {
		return ActiveInfo{}, false
	}
	return ActiveInfo{ID: best.id, Playing: best.playing, Online: best.online}, true
}

// newerState reports whether st, heard from the peer, is not older than the
// state held for it (State.Seq): a state message overtaken by a command's
// answer must not put the player back the way it was. A peer that restarted
// counts again from 1.
func (p *peer) newerState(st *State, restarted bool) bool {
	return restarted || p.state == nil || st.Seq == 0 || st.Seq >= p.state.Seq
}

// released notes that playback here was stopped for another device: the next
// start here is a new claim, even when it comes before the stop was seen.
func (n *Node) released() {
	n.mu.Lock()
	n.wasActive = false
	n.mu.Unlock()
}

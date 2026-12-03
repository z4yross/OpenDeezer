package connect

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// fastClaims shortens the timers so that states, staleness and reconnects
// happen within a test.
func fastClaims(c *Config) {
	c.StateEvery = 100 * time.Millisecond
	c.IdleEvery = 200 * time.Millisecond
	c.PingAfter = 150 * time.Millisecond
	c.StaleAfter = 400 * time.Millisecond
	c.PeerTimeout = 30 * time.Second
	c.RetryEvery = 50 * time.Millisecond
	c.tick = 50 * time.Millisecond
}

func setStatus(n *Node, p *countingPlayer, s string) {
	p.mu.Lock()
	p.state.Status = s
	p.mu.Unlock()
	n.Publish()
}

func statusOf(p *countingPlayer) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state.Status
}

func releasedOf(p *countingPlayer) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.released
}

// peerState is the state n holds for id, nil when none.
func peerState(n *Node, id DeviceID) (*State, bool) {
	for _, p := range n.Peers() {
		if p.ID == id.String() && !p.Self {
			return p.State, p.Online
		}
	}
	return nil, false
}

func activeIs(n *Node, id DeviceID, playing bool) bool {
	a, ok := n.Active()
	return ok && a.ID == id && a.Playing == playing
}

// fixClock makes every claim's clock read what now returns, for the test.
func fixClock(t *testing.T, now func() int64) {
	t.Helper()
	old := claimClock
	claimClock = now
	t.Cleanup(func() { claimClock = old })
}

// stillPlaying checks that p plays all along d.
func stillPlaying(t *testing.T, what string, p *countingPlayer, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if statusOf(p) != "playing" || releasedOf(p) {
			t.Fatalf("%s stopped", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A start on the phone while the PC plays: the PC stops, the phone plays on,
// and both say the phone holds the session.
func TestStartElsewhereStopsThePlayingDevice(t *testing.T) {
	a, b, pa, pb := lossyPair(t, newLossyNet(0, 0, 0), fastClaims)

	setStatus(a, pa, "playing")
	waitFor(t, "the PC's claim on the phone", func() bool {
		st, _ := peerState(b, a.ID())
		return st != nil && st.Status == "playing" && st.ActiveAt > 0
	})
	if !activeIs(b, a.ID(), true) || !activeIs(a, a.ID(), true) {
		t.Fatal("the PC does not hold the session")
	}

	setStatus(b, pb, "playing")
	waitFor(t, "the PC to stop", func() bool { return releasedOf(pa) && statusOf(pa) != "playing" })
	stillPlaying(t, "the phone", pb, 400*time.Millisecond)
	waitFor(t, "both to follow the phone", func() bool { return activeIs(a, b.ID(), true) && activeIs(b, b.ID(), true) })

	// Once paused, the phone still holds the session: it is the one to resume.
	setStatus(b, pb, "paused")
	waitFor(t, "the paused session on the PC", func() bool { return activeIs(a, b.ID(), false) })
}

// The claim of a start is newer than every claim heard of, whatever the
// clocks: a phone whose clock is behind still wins over the PC it heard.
func TestClaimBeatsAClockBehind(t *testing.T) {
	var clock atomic.Int64
	clock.Store(1_000_000)
	fixClock(t, clock.Load)
	a, b, pa, pb := lossyPair(t, newLossyNet(0, 0, 0), fastClaims)

	setStatus(a, pa, "playing")
	waitFor(t, "the PC's claim on the phone", func() bool {
		st, _ := peerState(b, a.ID())
		return st != nil && st.ActiveAt == 1_000_000
	})
	clock.Store(400_000) // the phone's clock is ten minutes behind
	setStatus(b, pb, "playing")
	waitFor(t, "the PC to stop", func() bool { return releasedOf(pa) })
	st, _ := peerState(a, b.ID())
	if st == nil || st.ActiveAt != 1_000_001 {
		t.Fatalf("phone's claim %+v, want 1000001", st)
	}
	stillPlaying(t, "the phone", pb, 300*time.Millisecond)
}

// Two devices that start at the same moment, unaware of each other: when
// they hear each other, the same one wins on both (equal claims: the larger
// id), and the other stops.
func TestSimultaneousStartsLeaveOnePlayer(t *testing.T) {
	fixClock(t, func() int64 { return 5_000_000 })
	ln := newLossyNet(0, 0, 0)
	a, b, pa, pb := lossyPair(t, ln, fastClaims)

	ln.setLoss(1) // neither hears the other's start
	setStatus(a, pa, "playing")
	setStatus(b, pb, "playing")
	time.Sleep(200 * time.Millisecond)
	if statusOf(pa) != "playing" || statusOf(pb) != "playing" {
		t.Fatal("a device stopped while alone")
	}
	ln.setLoss(0)

	winner, loser, pw, pl := b, a, pb, pa
	if newerClaim(5_000_000, a.ID(), 5_000_000, b.ID()) {
		winner, loser, pw, pl = a, b, pa, pb
	}
	waitFor(t, "the loser to stop", func() bool { return releasedOf(pl) && statusOf(pl) != "playing" })
	stillPlaying(t, "the winner", pw, 400*time.Millisecond)
	if releasedOf(pw) {
		t.Fatal("the winner was stopped too")
	}
	waitFor(t, "both to follow the winner", func() bool {
		return activeIs(winner, winner.ID(), true) && activeIs(loser, winner.ID(), true)
	})
}

// A device cut off from the group keeps playing; a start elsewhere during
// the cut wins once the link is back, and the older player stops then.
func TestPartitionKeepsPlayingThenLatestStartWins(t *testing.T) {
	ln := newLossyNet(0, 0, 0)
	a, b, pa, pb := lossyPair(t, ln, fastClaims)

	setStatus(a, pa, "playing")
	waitFor(t, "the PC's claim on the phone", func() bool {
		st, _ := peerState(b, a.ID())
		return st != nil && st.Status == "playing"
	})

	ln.setLoss(1)
	waitFor(t, "both to see the other offline", func() bool {
		_, onA := peerState(a, b.ID())
		_, onB := peerState(b, a.ID())
		return !onA && !onB
	})
	// The phone does not follow an offline PC as the one playing.
	if a, ok := b.Active(); ok && a.Playing {
		t.Fatalf("the phone counts an offline device as playing: %+v", a)
	}
	time.Sleep(5 * time.Millisecond) // a later start than the PC's, to the millisecond
	setStatus(b, pb, "playing")
	stillPlaying(t, "the cut-off PC", pa, 500*time.Millisecond)

	ln.setLoss(0)
	waitFor(t, "the PC to stop once the phone is heard again", func() bool { return releasedOf(pa) })
	stillPlaying(t, "the phone", pb, 400*time.Millisecond)
	waitFor(t, "the PC to follow the phone", func() bool { return activeIs(a, b.ID(), true) })
}

// A device that is still loading does not stop the one that plays: a
// hand-over whose target never starts leaves the music where it was.
func TestLoadingDeviceDoesNotStopThePlayer(t *testing.T) {
	a, b, pa, pb := lossyPair(t, newLossyNet(0, 0, 0), fastClaims)
	setStatus(a, pa, "playing")
	waitFor(t, "the PC's claim on the phone", func() bool {
		st, _ := peerState(b, a.ID())
		return st != nil && st.ActiveAt > 0
	})
	setStatus(b, pb, "loading")
	waitFor(t, "the phone's claim on the PC", func() bool {
		st, _ := peerState(a, b.ID())
		return st != nil && st.Status == "loading" && st.ActiveAt > 0
	})
	stillPlaying(t, "the PC", pa, 400*time.Millisecond)
	setStatus(b, pb, "error")
	stillPlaying(t, "the PC", pa, 300*time.Millisecond)
}

// A paused device with a newer claim does not stop one that plays.
func TestPausedNewerDeviceDoesNotStopThePlayer(t *testing.T) {
	a, b, pa, pb := lossyPair(t, newLossyNet(0, 0, 0), fastClaims)
	setStatus(a, pa, "playing")
	waitFor(t, "the PC's claim", func() bool { st, _ := peerState(b, a.ID()); return st != nil && st.ActiveAt > 0 })
	setStatus(b, pb, "playing")
	waitFor(t, "the PC to stop", func() bool { return releasedOf(pa) })
	setStatus(b, pb, "paused")
	pa.mu.Lock()
	pa.released = false
	pa.mu.Unlock()
	setStatus(a, pa, "playing") // the PC starts again: a newer claim
	stillPlaying(t, "the PC", pa, 400*time.Millisecond)
	waitFor(t, "the phone to follow the PC", func() bool { return activeIs(b, a.ID(), true) })
}

// A hand-over leaves the target holding the session and the source stopped.
func TestTransferMovesTheSession(t *testing.T) {
	a, b, pa, pb := lossyPair(t, newLossyNet(0, 0, 0), fastClaims)
	pa.mu.Lock()
	pa.session = `{"version":1,"index":2}`
	pa.mu.Unlock()
	setStatus(a, pa, "playing")
	waitFor(t, "the PC's claim", func() bool { st, _ := peerState(b, a.ID()); return st != nil && st.ActiveAt > 0 })

	if err := b.Transfer(context.Background(), a.ID(), b.ID()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the PC to stop", func() bool { return releasedOf(pa) && statusOf(pa) != "playing" })
	if statusOf(pb) != "playing" {
		t.Fatal("the phone does not play")
	}
	waitFor(t, "both to follow the phone", func() bool { return activeIs(a, b.ID(), true) && activeIs(b, b.ID(), true) })
}

func TestNewerClaim(t *testing.T) {
	lo, hi := DeviceID{1}, DeviceID{2}
	switch {
	case !newerClaim(2, lo, 1, hi):
		t.Fatal("a later claim must win")
	case newerClaim(1, hi, 2, lo):
		t.Fatal("an earlier claim must lose")
	case !newerClaim(5, hi, 5, lo) || newerClaim(5, lo, 5, hi):
		t.Fatal("equal claims: the larger id wins, on both sides")
	}
}

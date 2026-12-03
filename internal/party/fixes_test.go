package party

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// A guest that leaves and joins again after each track used to come back
// with a fresh turn counter and play first every time.
func TestRejoinDoesNotJumpTheLine(t *testing.T) {
	cases := []struct {
		name   string
		device string
		// order after the first and after the second rejoin
		first, second []string
	}{
		// Without a device key the returning guest is a newcomer: back of
		// the line, behind everybody who is still waiting.
		{"no device key", "", []string{"b1", "x", "b2"}, []string{"b2", "y"}},
		// With one it keeps its real place: served after b the first time,
		// and ahead of b's second song once b has been served again.
		{"device key", "10.0.0.7", []string{"b1", "x", "b2"}, []string{"y", "b2"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := New("p", "", rules(func(r *Rules) { r.TakeTurns = true }), Options{Clock: newClock().Now})
			if err := p.JoinDevice("a-1", "A", tc.device); err != nil {
				t.Fatal(err)
			}
			if err := p.Join("b", "B"); err != nil {
				t.Fatal(err)
			}
			propose(t, p, "a-1", "a1")
			propose(t, p, "b", "b1")
			propose(t, p, "b", "b2")
			if e, _ := p.PopNext(); e.Track.ID != "a1" {
				t.Fatalf("first PopNext = %s", e.Track.ID)
			}

			// a's track played: leave, come back under a new id, propose.
			if err := p.Leave("a-1"); err != nil {
				t.Fatal(err)
			}
			if err := p.JoinDevice("a-2", "A", tc.device); err != nil {
				t.Fatal(err)
			}
			propose(t, p, "a-2", "x")
			wantOrder(t, p, tc.first...)

			if e, _ := p.PopNext(); e.Track.ID != "b1" {
				t.Fatalf("second PopNext = %s", e.Track.ID)
			}
			if err := p.Leave("a-2"); err != nil { // drops x
				t.Fatal(err)
			}
			if err := p.JoinDevice("a-3", "A", tc.device); err != nil {
				t.Fatal(err)
			}
			propose(t, p, "a-3", "y")
			wantOrder(t, p, tc.second...)
		})
	}
}

// With KeepProposalsOnLeave, leaving and joining again used to reset the
// pending count, so one device could fill the pool.
func TestKeptProposalsCountAgainstTheDevice(t *testing.T) {
	p := New("p", "", rules(func(r *Rules) { r.KeepProposalsOnLeave = true; r.MaxPendingPerGuest = 2 }), Options{Clock: newClock().Now})
	const device = "192.168.1.30"
	n := 0
	for round := 0; round < 10; round++ {
		id := fmt.Sprintf("sess-%d", round)
		if err := p.JoinDevice(id, "Ana", device); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 5; i++ {
			n++
			_, err := p.Propose(id, tr(fmt.Sprintf("t%d", n)))
			if round == 0 && i < 2 {
				if err != nil {
					t.Fatalf("proposal %d: %v", i, err)
				}
				continue
			}
			var pe *Error
			if !errors.As(err, &pe) || pe.Reason != "max_pending" {
				t.Fatalf("round %d proposal %d: err = %v, want max_pending", round, i, err)
			}
		}
		snap := p.Snapshot(id)
		if len(snap.Entries) != 2 || snap.You.Pending != 2 || snap.You.CanPropose {
			t.Fatalf("round %d: %d entries, You = %+v", round, len(snap.Entries), snap.You)
		}
		// The kept proposals belong to the returning device again.
		for _, e := range snap.Entries {
			if !e.Yours || e.ProposerID != snap.You.ID {
				t.Fatalf("round %d: entry %+v not handed back", round, e)
			}
		}
		if err := p.Leave(id); err != nil {
			t.Fatal(err)
		}
	}

	// A handed-back proposal can be retracted by the new session, which
	// frees a slot.
	if err := p.JoinDevice("last", "Ana", device); err != nil {
		t.Fatal(err)
	}
	if err := p.Retract("last", p.Snapshot("last").Entries[0].ID); err != nil {
		t.Fatalf("Retract of a handed-back proposal: %v", err)
	}
	propose(t, p, "last", "fresh")

	// Two live sessions of one device share the allowance.
	if err := p.JoinDevice("twin", "Ana 2", device); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Propose("twin", tr("more")); !errors.Is(err, ErrLimitReached) {
		t.Fatalf("second session of the device: err = %v, want ErrLimitReached", err)
	}
	// Another device is not affected.
	if err := p.JoinDevice("other", "Ben", "192.168.1.31"); err != nil {
		t.Fatal(err)
	}
	propose(t, p, "other", "ben1")
}

// Kick and Leave used to leave the guest's subscriptions open, so a removed
// guest kept receiving snapshots.
func TestRemovedGuestSubscriptionsAreClosed(t *testing.T) {
	removals := map[string]func(*Party, string) error{
		"kick":  (*Party).Kick,
		"leave": (*Party).Leave,
	}
	for name, remove := range removals {
		t.Run(name, func(t *testing.T) {
			p := newParty(t, DefaultRules(), "a", "b")
			chA1, cancelA1 := p.Subscribe("a")
			chA2, _ := p.Subscribe("a")
			chB, cancelB := p.Subscribe("b")
			defer cancelB()
			<-chA1 // initial snapshot read; chA2 keeps an undelivered one
			<-chB

			if err := remove(p, "a"); err != nil {
				t.Fatal(err)
			}
			for i, ch := range []<-chan Snapshot{chA1, chA2} {
				select {
				case s, ok := <-ch:
					if ok {
						t.Fatalf("subscription %d of the removed guest got snapshot v%d", i, s.Version)
					}
				default:
					t.Fatalf("subscription %d of the removed guest is still open", i)
				}
			}
			cancelA1() // cancelling a force-closed subscription must not panic

			// The others keep receiving, and nothing is published to a.
			select {
			case s := <-chB:
				if len(s.Guests) != 1 {
					t.Fatalf("b sees %d guests", len(s.Guests))
				}
			default:
				t.Fatal("remaining guest got no snapshot")
			}
			p.mu.Lock()
			left := len(p.subs)
			p.mu.Unlock()
			if left != 1 {
				t.Fatalf("%d subscriptions left, want 1", left)
			}
		})
	}
}

func TestSubscriptionsPerIDAreCapped(t *testing.T) {
	cases := []struct {
		name  string
		forID string
		limit int // Options.MaxSubsPerGuest, 0 for the default
		open  int
		live  int
	}{
		{"guest default cap", "a", 0, 7, defaultMaxSubsPerGuest},
		{"guest custom cap", "a", 2, 5, 2},
		{"below the cap", "a", 0, 3, 3},
		{"host shares a larger cap", HostID, 0, maxSharedSubs + 5, maxSharedSubs},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := New("p", "", DefaultRules(), Options{Clock: newClock().Now, MaxSubsPerGuest: tc.limit})
			p.Join("a", "A")
			var chans []<-chan Snapshot
			for i := 0; i < tc.open; i++ {
				ch, cancel := p.Subscribe(tc.forID)
				defer cancel()
				<-ch
				chans = append(chans, ch)
			}
			p.mu.Lock()
			live := len(p.subs)
			p.mu.Unlock()
			if live != tc.live {
				t.Fatalf("%d live subscriptions, want %d", live, tc.live)
			}
			// The oldest ones were closed, the newest survive.
			for i, ch := range chans {
				wantClosed := i < tc.open-tc.live
				select {
				case _, ok := <-ch:
					if ok || !wantClosed {
						t.Fatalf("subscription %d: unexpected receive (ok=%v)", i, ok)
					}
				default:
					if wantClosed {
						t.Fatalf("subscription %d should have been closed", i)
					}
				}
			}
		})
	}
}

// With TakeTurns and Votes a heavily downvoted entry used to keep its turn
// ahead of a popular one.
func TestTurnsWithVotesDemoteDownvotedEntries(t *testing.T) {
	cases := []struct {
		name      string
		downvotes int
		second    bool // a also proposes a2
		want      []string
	}{
		{"not voted down keeps its turn", 0, false, []string{"a1", "b1"}},
		{"score -1 keeps its turn", 2, false, []string{"a1", "b1"}},
		{"score -2 goes to the back", 3, false, []string{"b1", "a1"}},
		{"score -3 goes to the back", 4, false, []string{"b1", "a1"}},
		{"the proposer's next entry takes the turn", 3, true, []string{"b1", "a2", "a1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newParty(t, rules(func(r *Rules) { r.TakeTurns = true; r.Votes = true }), "a", "b", "c", "d", "e", "f")
			a1 := propose(t, p, "a", "a1")
			b1 := propose(t, p, "b", "b1")
			if tc.second {
				propose(t, p, "a", "a2")
			}
			voters := []string{"c", "d", "e", "f"}
			for _, v := range voters[:tc.downvotes] {
				vote(t, p, v, a1, -1)
			}
			for _, v := range voters {
				vote(t, p, v, b1, 1) // +5 with the proposer's own vote
			}
			wantOrder(t, p, tc.want...)
			if e, ok := p.PinNext(); !ok || e.Track.ID != tc.want[0] {
				t.Fatalf("PinNext = %s, want %s", e.Track.ID, tc.want[0])
			}
		})
	}

	// With votes off nothing is demoted.
	p := newParty(t, rules(func(r *Rules) { r.TakeTurns = true; r.Votes = true }), "a", "b", "c", "d", "e")
	a1 := propose(t, p, "a", "a1")
	propose(t, p, "b", "b1")
	for _, v := range []string{"c", "d", "e"} {
		vote(t, p, v, a1, -1)
	}
	wantOrder(t, p, "b1", "a1")
	r := p.Rules()
	r.Votes = false
	p.SetRules(r)
	wantOrder(t, p, "a1", "b1")
}

// A threshold of 0.5 with two present guests used to need a single vote.
func TestVoteSkipMinimumVotes(t *testing.T) {
	cases := []struct {
		present  int
		minVotes int // 0 selects the default (2)
		needed   int
	}{
		{1, 0, 1}, // a lone guest can still skip
		{2, 0, 2},
		{3, 0, 2},
		{2, 1, 1}, // the host may opt back into one vote
		{4, 3, 3},
		{2, 5, 2}, // capped at the number of present guests
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%d present min %d", tc.present, tc.minVotes), func(t *testing.T) {
			fired := 0
			p := New("p", "", rules(func(r *Rules) { r.VoteSkip = true; r.VoteSkipMinVotes = tc.minVotes }), Options{OnSkip: func() { fired++ }})
			for i := 0; i < tc.present; i++ {
				p.Join(fmt.Sprintf("g%d", i), "G")
			}
			p.SetNowPlaying(&NowPlaying{Track: tr("t1")})
			for i := 0; i < tc.needed; i++ {
				st, err := p.VoteSkip(fmt.Sprintf("g%d", i))
				if err != nil || st.Needed != tc.needed {
					t.Fatalf("vote %d: %+v, %v", i, st, err)
				}
				if wantPassed := i == tc.needed-1; st.Passed != wantPassed {
					t.Fatalf("vote %d: passed = %v", i, st.Passed)
				}
			}
			if fired != 1 {
				t.Fatalf("OnSkip fired %d times", fired)
			}
		})
	}

	// Two sessions of one device are one presence and one vote.
	fired := 0
	p := New("p", "", rules(func(r *Rules) { r.VoteSkip = true }), Options{OnSkip: func() { fired++ }})
	p.JoinDevice("s1", "Ana", "10.0.0.7")
	p.JoinDevice("s2", "Ana 2", "10.0.0.7")
	p.JoinDevice("s3", "Ben", "10.0.0.8")
	p.SetNowPlaying(&NowPlaying{Track: tr("t1")})
	p.VoteSkip("s1")
	st, _ := p.VoteSkip("s2")
	if st.Present != 2 || st.Votes != 1 || st.Needed != 2 || st.Passed || fired != 0 {
		t.Fatalf("one device skipped on its own: %+v fired=%d", st, fired)
	}
	if st, _ := p.VoteSkip("s3"); !st.Passed || fired != 1 {
		t.Fatalf("second device: %+v fired=%d", st, fired)
	}
}

// Replaying the same track from outside the pool used to keep the skip vote
// latched as passed.
func TestPlayIDResetsTheSkipTally(t *testing.T) {
	fired := 0
	p := New("p", "", rules(func(r *Rules) { r.VoteSkip = true; r.NoRepeatWithin = 5 }), Options{OnSkip: func() { fired++ }})
	p.Join("a", "A")

	steps := []struct {
		name       string
		playID     string
		wantVotes  int
		wantPassed bool
		vote       bool
		wantFired  int
	}{
		{"first play, vote passes", "1", 0, false, true, 1},
		{"same play reported again keeps the tally", "1", 1, true, false, 1},
		{"same track, new play: tally reset, vote passes again", "2", 0, false, true, 2},
		{"and again", "3", 0, false, true, 3},
	}
	for _, s := range steps {
		p.SetNowPlaying(&NowPlaying{Track: tr("flow1"), FromFlow: true, PlayID: s.playID, StartedAt: time.Time{}})
		if st := p.Snapshot("a").Skip; st.Votes != s.wantVotes || st.Passed != s.wantPassed {
			t.Fatalf("%s: skip = %+v", s.name, st)
		}
		if s.vote {
			if st, err := p.VoteSkip("a"); err != nil || !st.Passed {
				t.Fatalf("%s: VoteSkip = %+v, %v", s.name, st, err)
			}
		}
		if fired != s.wantFired {
			t.Fatalf("%s: OnSkip fired %d times, want %d", s.name, fired, s.wantFired)
		}
	}
	// Each play was recorded once: three plays.
	p.mu.Lock()
	played := len(p.played)
	p.mu.Unlock()
	if played != 3 {
		t.Fatalf("%d plays recorded, want 3", played)
	}
}

// Snapshots used to expose the ids guests joined with (session ids).
func TestSnapshotsNeverCarryGuestIDs(t *testing.T) {
	const idA, idB = "sess-aaaaaaaaaaaaaaaa", "sess-bbbbbbbbbbbbbbbb"
	p := New("p1", "Friday", DefaultRules(), Options{Clock: newClock().Now})
	p.JoinDevice(idA, "Ana", "192.168.1.30")
	p.JoinDevice(idB, "Ben", "192.168.1.31")
	ea := propose(t, p, idA, "a1")
	propose(t, p, idB, "b1")
	vote(t, p, idB, ea, 1)
	pinned, _ := p.PinNext()
	popped, _ := p.PopNext()
	p.SetNowPlaying(popped.NowPlaying(time.Time{}))
	p.VoteSkip(idB)

	check := func(what string, v any) {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"sess-", "192.168.1."} {
			if strings.Contains(string(raw), secret) {
				t.Fatalf("%s leaks %q: %s", what, secret, raw)
			}
		}
	}
	for _, viewer := range []string{idA, idB, HostID, ""} {
		check("snapshot for "+viewer, p.Snapshot(viewer))
	}
	check("pinned entry", pinned)
	check("popped entry", popped)
	if popped.ProposerGuestID != idA {
		t.Fatalf("the caller should still get the guest id: %+v", popped)
	}
	// A hand-built report carrying a guest id is translated too.
	p.SetNowPlaying(&NowPlaying{Track: tr("x"), ProposerID: idB, PlayID: "2"})
	check("hand-built now playing", p.Snapshot(idA))

	// Public ids resolve both ways for live guests only.
	pubA := pub(t, p, idA)
	snap := p.Snapshot(idA)
	if snap.You.ID != pubA || snap.Guests[0].ID != pubA || !snap.Guests[0].You {
		t.Fatalf("You = %+v guests = %+v", snap.You, snap.Guests)
	}
	if got, ok := p.GuestID(pubA); !ok || got != idA {
		t.Fatalf("GuestID(%q) = %q, %v", pubA, got, ok)
	}
	if got, ok := p.GuestID(HostID); !ok || got != HostID {
		t.Fatalf("GuestID(host) = %q, %v", got, ok)
	}
	if _, ok := p.GuestID(idA); ok {
		t.Fatal("a guest id must not resolve as a public id")
	}
	p.Kick(idA)
	if _, ok := p.GuestID(pubA); ok {
		t.Fatal("public id of a removed guest still resolves")
	}
	if _, ok := p.PublicID(idA); ok {
		t.Fatal("removed guest still has a public id")
	}
}

// The turn table used to grow with every guest that ever joined.
func TestTurnStateIsPruned(t *testing.T) {
	size := func(p *Party) int {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.served)
	}
	cases := []struct {
		name   string
		device bool
		keep   bool
		max    int
	}{
		{"guest ids, proposals dropped", false, false, 2},
		{"guest ids, proposals kept until played", false, true, 2},
		{"device keys are bounded", true, false, maxIdleDevices + 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := New("p", "", rules(func(r *Rules) { r.TakeTurns = true; r.KeepProposalsOnLeave = tc.keep }), Options{Clock: newClock().Now})
			for i := 0; i < 1000; i++ {
				id := fmt.Sprintf("g%d", i)
				device := ""
				if tc.device {
					device = "dev-" + id
				}
				if err := p.JoinDevice(id, "G", device); err != nil {
					t.Fatal(err)
				}
				propose(t, p, id, "t-"+id)
				if err := p.Leave(id); err != nil {
					t.Fatal(err)
				}
				p.PopNext() // plays the kept proposal, if any
			}
			if n := size(p); n > tc.max {
				t.Fatalf("turn table holds %d keys, want at most %d", n, tc.max)
			}
			p.End()
			if n := size(p); n != 0 {
				t.Fatalf("turn table holds %d keys after End", n)
			}
		})
	}

	// Kept proposals of a guest that left do not jump the line while their
	// turn state is still needed.
	p := New("p", "", rules(func(r *Rules) { r.TakeTurns = true; r.KeepProposalsOnLeave = true }), Options{Clock: newClock().Now})
	p.Join("a", "A")
	p.Join("b", "B")
	propose(t, p, "a", "a1")
	propose(t, p, "a", "a2")
	propose(t, p, "b", "b1")
	p.PopNext() // a1
	p.Leave("a")
	wantOrder(t, p, "b1", "a2")
}

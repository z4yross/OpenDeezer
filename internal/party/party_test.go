package party

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(time.Second) // every reading is distinct and ordered
	return c.now
}

func newClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 1, 2, 22, 0, 0, 0, time.UTC)}
}

// rules returns permissive rules with only the given switches turned on.
func rules(mutate func(*Rules)) Rules {
	r := Rules{VoteSkipThreshold: 0.5}
	if mutate != nil {
		mutate(&r)
	}
	return r
}

func newParty(t *testing.T, r Rules, guests ...string) *Party {
	t.Helper()
	p := New("p1", "Friday", r, Options{Clock: newClock().Now})
	for _, g := range guests {
		if err := p.Join(g, strings.ToUpper(g)); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

// pub returns the public id of a live guest.
func pub(t *testing.T, p *Party, guestID string) string {
	t.Helper()
	id, ok := p.PublicID(guestID)
	if !ok {
		t.Fatalf("no public id for %q", guestID)
	}
	return id
}

func tr(id string) Track { return Track{ID: id, Title: "Song " + id, Artist: "Artist"} }

func propose(t *testing.T, p *Party, who, track string) string {
	t.Helper()
	e, err := p.Propose(who, tr(track))
	if err != nil {
		t.Fatalf("Propose(%s, %s): %v", who, track, err)
	}
	return e.ID
}

func vote(t *testing.T, p *Party, who, entry string, v int) {
	t.Helper()
	if _, err := p.Vote(who, entry, v); err != nil {
		t.Fatalf("Vote(%s, %s, %d): %v", who, entry, v, err)
	}
}

// order returns the track ids of the pool in play order.
func order(p *Party) []string {
	var out []string
	for _, e := range p.Snapshot("").Entries {
		out = append(out, e.Track.ID)
	}
	return out
}

func wantOrder(t *testing.T, p *Party, want ...string) {
	t.Helper()
	got := order(p)
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

func TestOrderingByVotes(t *testing.T) {
	type step struct {
		voter, track string
		value        int
	}
	cases := []struct {
		name  string
		votes bool
		steps []step
		want  []string
	}{
		{"no votes: by age", true, nil, []string{"t1", "t2", "t3"}},
		{"upvote moves a song up", true, []step{{"c", "t3", 1}}, []string{"t3", "t1", "t2"}},
		{"equal score: older first", true, []step{{"c", "t3", 1}, {"b", "t2", 1}}, []string{"t2", "t3", "t1"}},
		{"downvote moves a song down", true, []step{{"c", "t1", -1}}, []string{"t2", "t3", "t1"}},
		{"a vote replaces the previous one", true, []step{{"c", "t3", 1}, {"c", "t3", -1}}, []string{"t1", "t2", "t3"}},
		{"clearing a vote", true, []step{{"c", "t3", 1}, {"c", "t3", 0}}, []string{"t1", "t2", "t3"}},
		{"votes rule off: age only", false, nil, []string{"t1", "t2", "t3"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newParty(t, rules(func(r *Rules) { r.Votes = tc.votes }), "a", "b", "c")
			ids := map[string]string{
				"t1": propose(t, p, "a", "t1"),
				"t2": propose(t, p, "a", "t2"),
				"t3": propose(t, p, "b", "t3"),
			}
			for _, s := range tc.steps {
				vote(t, p, s.voter, ids[s.track], s.value)
			}
			wantOrder(t, p, tc.want...)
		})
	}
}

func TestVoteRules(t *testing.T) {
	p := newParty(t, rules(func(r *Rules) { r.Votes = true }), "a", "b")
	e1 := propose(t, p, "a", "t1")

	cases := []struct {
		name         string
		voter, entry string
		value        int
		want         error
	}{
		{"own entry", "a", e1, -1, ErrNotAllowed},
		{"stranger", "zz", e1, 1, ErrNotAllowed},
		{"unknown entry", "b", "nope", 1, ErrNotFound},
		{"out of range", "b", e1, 2, ErrInvalid},
		{"ok", "b", e1, 1, nil},
		{"host may vote", HostID, e1, 1, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := p.Vote(tc.voter, tc.entry, tc.value)
			if tc.want == nil && err != nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}

	// One vote per guest per entry: voting again does not stack.
	vote(t, p, "b", e1, 1)
	vote(t, p, "b", e1, 1)
	ev := p.Snapshot("b").Entries[0]
	if ev.Score != 3 || ev.Upvotes != 3 || ev.Downvotes != 0 { // proposer + b + host
		t.Fatalf("score/up/down = %d/%d/%d, want 3/3/0", ev.Score, ev.Upvotes, ev.Downvotes)
	}

	off := newParty(t, rules(nil), "a", "b")
	e := propose(t, off, "a", "t1")
	if _, err := off.Vote("b", e, 1); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("votes disabled: err = %v", err)
	}
}

func TestOrderingRoundRobin(t *testing.T) {
	p := newParty(t, rules(func(r *Rules) { r.TakeTurns = true; r.Votes = true }), "a", "b", "c")
	propose(t, p, "a", "a1")
	a2 := propose(t, p, "a", "a2")
	a3 := propose(t, p, "a", "a3")
	propose(t, p, "b", "b1")
	propose(t, p, "c", "c1")

	// One song each before anybody gets a second one.
	wantOrder(t, p, "a1", "b1", "c1", "a2", "a3")

	// Votes order a proposer's own songs but cannot buy an extra turn.
	vote(t, p, "b", a3, 1)
	vote(t, p, "c", a3, 1)
	wantOrder(t, p, "a3", "b1", "c1", "a1", "a2")
	vote(t, p, "b", a3, 0)
	vote(t, p, "c", a3, 0)
	_ = a2
	wantOrder(t, p, "a1", "b1", "c1", "a2", "a3")

	// Once a's song is taken, a goes to the back of the line.
	if e, ok := p.PopNext(); !ok || e.Track.ID != "a1" {
		t.Fatalf("PopNext = %+v, %v", e, ok)
	}
	wantOrder(t, p, "b1", "c1", "a2", "a3")
	if e, ok := p.PopNext(); !ok || e.Track.ID != "b1" {
		t.Fatalf("PopNext = %+v, %v", e, ok)
	}
	// b comes back with a new song: c (never served) and a (served before b)
	// still go first.
	propose(t, p, "b", "b2")
	wantOrder(t, p, "c1", "a2", "b2", "a3")

	// With the rule off the pool falls back to score, then age.
	r := p.Rules()
	r.TakeTurns = false
	if err := p.SetRules(r); err != nil {
		t.Fatal(err)
	}
	wantOrder(t, p, "a2", "a3", "c1", "b2")
}

func TestOrderingIsDeterministic(t *testing.T) {
	p := newParty(t, DefaultRules(), "a", "b", "c", "d")
	n := 0
	for _, g := range []string{"a", "b", "c", "d"} {
		for i := 0; i < 3; i++ {
			n++
			propose(t, p, g, fmt.Sprintf("t%02d", n))
		}
	}
	first := order(p)
	for i := 0; i < 200; i++ { // map iteration order must not leak
		if got := order(p); !reflect.DeepEqual(got, first) {
			t.Fatalf("run %d: order changed: %v vs %v", i, got, first)
		}
	}
	want := []string{"t01", "t04", "t07", "t10", "t02", "t05", "t08", "t11", "t03", "t06", "t09", "t12"}
	if !reflect.DeepEqual(first, want) {
		t.Fatalf("order = %v, want %v", first, want)
	}
}

func TestPinStability(t *testing.T) {
	p := newParty(t, rules(func(r *Rules) { r.Votes = true }), "a", "b", "c")
	e1 := propose(t, p, "a", "t1")
	e2 := propose(t, p, "b", "t2")
	e3 := propose(t, p, "c", "t3")

	pinned, ok := p.PinNext()
	if !ok || pinned.ID != e1 || !pinned.Pinned {
		t.Fatalf("PinNext = %+v, %v", pinned, ok)
	}

	// Nothing reorders the pinned entry.
	vote(t, p, "a", e2, 1)
	vote(t, p, "c", e2, 1)
	vote(t, p, "b", e1, -1)
	vote(t, p, "c", e1, -1)
	wantOrder(t, p, "t1", "t2", "t3")
	if err := p.Promote(e3); err != nil {
		t.Fatal(err)
	}
	wantOrder(t, p, "t1", "t3", "t2") // promoted goes right after the pin
	if err := p.Move(e2, 0); err != nil {
		t.Fatal(err)
	}
	wantOrder(t, p, "t1", "t2", "t3") // index 0 is clamped below the pin
	r := p.Rules()
	r.TakeTurns = true
	p.SetRules(r)
	if again, _ := p.PinNext(); again.ID != e1 {
		t.Fatalf("PinNext changed its mind: %s", again.ID)
	}
	snap := p.Snapshot("")
	if !snap.Entries[0].Pinned || snap.Entries[0].ID != e1 || snap.Entries[1].Pinned {
		t.Fatalf("pinned flags wrong: %+v", snap.Entries)
	}

	// The pinned entry cannot be moved or retracted...
	if err := p.Move(e1, 2); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("Move pinned: %v", err)
	}
	if err := p.Retract("a", e1); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("Retract pinned: %v", err)
	}
	// ...and survives its proposer leaving,
	if err := p.Leave("a"); err != nil {
		t.Fatal(err)
	}
	if again, ok := p.PinNext(); !ok || again.ID != e1 {
		t.Fatal("pinned entry must survive its proposer leaving")
	}
	// ...but the host can remove it, which frees the pin.
	if err := p.Remove(e1); err != nil {
		t.Fatal(err)
	}
	next, ok := p.PinNext()
	if !ok || next.ID != e2 {
		t.Fatalf("after removing the pin, PinNext = %+v", next)
	}

	// PopNext returns the pinned entry, not whatever is on top by now.
	vote(t, p, "b", e3, 1)
	if e, _ := p.PopNext(); e.ID != e2 {
		t.Fatalf("PopNext = %s, want pinned %s", e.ID, e2)
	}
	// Unpin releases it back to normal ordering.
	p.PinNext()
	p.Unpin()
	if p.Snapshot("").Entries[0].Pinned {
		t.Fatal("Unpin should clear the pin")
	}
	if e, ok := p.PopNext(); !ok || e.ID != e3 {
		t.Fatalf("last PopNext = %+v", e)
	}
	if _, ok := p.PopNext(); ok {
		t.Fatal("PopNext on an empty pool should report false")
	}
	if _, ok := p.PinNext(); ok {
		t.Fatal("PinNext on an empty pool should report false")
	}
}

func TestHostMoveAndResetOrder(t *testing.T) {
	p := newParty(t, rules(func(r *Rules) { r.Votes = true }), "a", "b")
	ids := map[string]string{}
	for _, tk := range []string{"t1", "t2", "t3", "t4"} {
		ids[tk] = propose(t, p, "a", tk)
	}
	wantOrder(t, p, "t1", "t2", "t3", "t4")

	steps := []struct {
		name  string
		do    func() error
		order []string
	}{
		{"promote t3", func() error { return p.Promote(ids["t3"]) }, []string{"t3", "t1", "t2", "t4"}},
		{"votes only reorder below the arranged head", func() error { _, err := p.Vote("b", ids["t4"], 1); return err }, []string{"t3", "t4", "t1", "t2"}},
		{"move t2 to index 1", func() error { return p.Move(ids["t2"], 1) }, []string{"t3", "t2", "t4", "t1"}},
		{"move t3 down to index 2 fixes everything above", func() error { return p.Move(ids["t3"], 2) }, []string{"t2", "t4", "t3", "t1"}},
		{"arranged head ignores later votes", func() error { _, err := p.Vote("b", ids["t1"], 1); return err }, []string{"t2", "t4", "t3", "t1"}},
		{"index is clamped", func() error { return p.Move(ids["t2"], 99) }, []string{"t4", "t3", "t1", "t2"}},
		{"reset returns to the rules", func() error { p.ResetOrder(); return nil }, []string{"t1", "t4", "t2", "t3"}},
	}
	for _, s := range steps {
		if err := s.do(); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		if got := order(p); !reflect.DeepEqual(got, s.order) {
			t.Fatalf("%s: order = %v, want %v", s.name, got, s.order)
		}
	}
	if err := p.Move("nope", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Move unknown: %v", err)
	}
	if err := p.Remove("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Remove unknown: %v", err)
	}
}

func TestProposalLimits(t *testing.T) {
	p := newParty(t, DefaultRules(), "a", "b")
	var ids []string
	for i := 1; i <= 3; i++ {
		ids = append(ids, propose(t, p, "a", fmt.Sprintf("a%d", i)))
	}
	_, err := p.Propose("a", tr("a4"))
	var pe *Error
	if !errors.Is(err, ErrLimitReached) || !errors.As(err, &pe) || pe.Reason != "max_pending" {
		t.Fatalf("4th proposal: err = %v", err)
	}
	if you := p.Snapshot("a").You; you.Pending != 3 || you.MaxPending != 3 || you.CanPropose {
		t.Fatalf("You = %+v", you)
	}
	// Other guests have their own allowance.
	propose(t, p, "b", "b1")
	// Retracting frees a slot.
	if err := p.Retract("a", ids[2]); err != nil {
		t.Fatal(err)
	}
	propose(t, p, "a", "a4")
	// So does a song getting played.
	if _, err := p.Propose("a", tr("a5")); !errors.Is(err, ErrLimitReached) {
		t.Fatalf("err = %v", err)
	}
	p.PopNext()
	propose(t, p, "a", "a5")
	// The host is exempt.
	for i := 0; i < 6; i++ {
		propose(t, p, HostID, fmt.Sprintf("h%d", i))
	}
	// Strangers and bad input.
	if _, err := p.Propose("zz", tr("x")); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("stranger: %v", err)
	}
	if _, err := p.Propose("b", Track{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty track: %v", err)
	}
	// Retract checks ownership.
	if err := p.Retract("b", ids[1]); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("retract someone else's: %v", err)
	}
	if err := p.Retract("b", "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("retract unknown: %v", err)
	}

	// Pool cap.
	small := New("p2", "", rules(nil), Options{MaxPool: 2})
	small.Join("a", "A")
	small.Propose("a", tr("1"))
	small.Propose("a", tr("2"))
	if _, err := small.Propose(HostID, tr("3")); !errors.Is(err, ErrLimitReached) {
		t.Fatalf("pool cap: %v", err)
	}
}

func TestDuplicatePolicy(t *testing.T) {
	reason := func(err error) string {
		var pe *Error
		if errors.As(err, &pe) {
			return pe.Reason
		}
		return ""
	}

	t.Run("not twice in pool", func(t *testing.T) {
		p := newParty(t, rules(func(r *Rules) { r.NoDuplicateInPool = true }), "a", "b")
		propose(t, p, "a", "t1")
		_, err := p.Propose("b", tr("t1"))
		if !errors.Is(err, ErrDuplicate) || reason(err) != "in_pool" {
			t.Fatalf("err = %v", err)
		}
		// Not while it is playing either.
		e, _ := p.PopNext()
		p.SetNowPlaying(e.NowPlaying(time.Time{}))
		_, err = p.Propose("b", tr("t1"))
		if !errors.Is(err, ErrDuplicate) || reason(err) != "now_playing" {
			t.Fatalf("err = %v", err)
		}
		// Once it is over it may come back (no repeat window configured).
		p.SetNowPlaying(nil)
		propose(t, p, "b", "t1")
	})

	t.Run("rule off allows duplicates", func(t *testing.T) {
		p := newParty(t, rules(nil), "a", "b")
		propose(t, p, "a", "t1")
		propose(t, p, "b", "t1")
	})

	t.Run("not within the last N played", func(t *testing.T) {
		p := newParty(t, rules(func(r *Rules) { r.NoRepeatWithin = 2 }), "a")
		for _, tk := range []string{"t1", "t2"} {
			propose(t, p, "a", tk)
			p.PopNext()
		}
		for _, tk := range []string{"t1", "t2"} {
			if _, err := p.Propose("a", tr(tk)); !errors.Is(err, ErrDuplicate) || reason(err) != "recently_played" {
				t.Fatalf("%s: err = %v", tk, err)
			}
		}
		// A Flow track reported by the player counts as played too and
		// pushes t1 out of the window.
		p.SetNowPlaying(&NowPlaying{Track: tr("flow1"), FromFlow: true})
		if _, err := p.Propose("a", tr("flow1")); !errors.Is(err, ErrDuplicate) {
			t.Fatalf("flow track: err = %v", err)
		}
		propose(t, p, "a", "t1")
		if _, err := p.Propose("a", tr("t2")); !errors.Is(err, ErrDuplicate) {
			t.Fatalf("t2 still in window: err = %v", err)
		}
		// Reporting the same track again does not count twice.
		p.SetNowPlaying(&NowPlaying{Track: tr("flow1"), FromFlow: true})
		if _, err := p.Propose("a", tr("t2")); !errors.Is(err, ErrDuplicate) {
			t.Fatalf("t2 pushed out by a repeated report: err = %v", err)
		}
	})
}

func TestVoteSkipThreshold(t *testing.T) {
	cases := []struct {
		present   int
		threshold float64
		needed    int
	}{
		{1, 0.5, 1},
		{2, 0.5, 2}, // never a single vote when two guests are present
		{3, 0.5, 2},
		{4, 0.5, 2},
		{5, 0.5, 3},
		{4, 0.75, 3},
		{4, 1, 4},
		{3, 0.34, 2},
		{10, 0.3, 3},
		{4, 0, 2},   // invalid threshold falls back to 0.5
		{4, 1.5, 2}, // invalid threshold falls back to 0.5
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%d guests at %.2f", tc.present, tc.threshold), func(t *testing.T) {
			fired := 0
			p := New("p", "", rules(func(r *Rules) { r.VoteSkip = true; r.VoteSkipThreshold = tc.threshold }), Options{OnSkip: func() { fired++ }})
			for i := 0; i < tc.present; i++ {
				p.Join(fmt.Sprintf("g%d", i), "G")
			}
			p.SetNowPlaying(&NowPlaying{Track: tr("t1")})
			for i := 0; i < tc.needed-1; i++ {
				st, err := p.VoteSkip(fmt.Sprintf("g%d", i))
				if err != nil || st.Passed || st.Needed != tc.needed || st.Votes != i+1 {
					t.Fatalf("vote %d: %+v, %v", i, st, err)
				}
			}
			if fired != 0 {
				t.Fatal("skip fired below the threshold")
			}
			// Voting twice does not count twice.
			if tc.needed > 1 {
				if st, _ := p.VoteSkip("g0"); st.Votes != tc.needed-1 || st.Passed {
					t.Fatalf("double vote: %+v", st)
				}
			}
			st, err := p.VoteSkip(fmt.Sprintf("g%d", tc.needed-1))
			if err != nil || !st.Passed || st.Votes != tc.needed || st.Present != tc.present {
				t.Fatalf("deciding vote: %+v, %v", st, err)
			}
			if fired != 1 {
				t.Fatalf("OnSkip fired %d times, want 1", fired)
			}
			// Further votes on the same track do not fire again.
			if tc.needed < tc.present {
				p.VoteSkip(fmt.Sprintf("g%d", tc.present-1))
			}
			if fired != 1 {
				t.Fatalf("OnSkip fired %d times after extra votes", fired)
			}
			if !p.Snapshot("g0").Skip.Passed || !p.Snapshot("g0").You.SkipVoted {
				t.Fatal("snapshot should show the passed vote")
			}
		})
	}
}

func TestVoteSkipResetAndPresence(t *testing.T) {
	fired := 0
	p := New("p", "", rules(func(r *Rules) { r.VoteSkip = true }), Options{OnSkip: func() { fired++ }})
	for _, g := range []string{"a", "b", "c", "d"} {
		p.Join(g, g)
	}

	if _, err := p.VoteSkip("a"); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("nothing playing: %v", err)
	}
	p.SetNowPlaying(&NowPlaying{Track: tr("t1")})
	if _, err := p.VoteSkip("zz"); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("stranger: %v", err)
	}
	if _, err := p.VoteSkip(HostID); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("host does not vote-skip: %v", err)
	}

	// Tally resets on track change.
	p.VoteSkip("a")
	p.SetNowPlaying(&NowPlaying{Track: tr("t1")}) // same track reported again: no reset
	if st := p.Snapshot("").Skip; st.Votes != 1 {
		t.Fatalf("re-reporting the same track reset the tally: %+v", st)
	}
	p.SetNowPlaying(&NowPlaying{Track: tr("t2")})
	if st := p.Snapshot("a"); st.Skip.Votes != 0 || st.Skip.Passed || st.You.SkipVoted {
		t.Fatalf("tally not reset: %+v", st.Skip)
	}
	if fired != 0 {
		t.Fatal("unexpected skip")
	}

	// Guests going away lower the bar, but one vote never passes while two
	// guests are present: 1 vote of 4 present needs 2, so does 1 of 2, and
	// only a guest left alone can skip.
	p.VoteSkip("a")
	if err := p.SetPresent("c", false); err != nil {
		t.Fatal(err)
	}
	if fired != 0 { // 1 of 3 needs 2
		t.Fatal("skip fired too early")
	}
	if err := p.Leave("d"); err != nil {
		t.Fatal(err)
	}
	if fired != 0 { // 1 of 2 still needs 2
		t.Fatal("one vote of two present guests must not skip")
	}
	if err := p.SetPresent("b", false); err != nil {
		t.Fatal(err)
	}
	if fired != 1 {
		t.Fatalf("OnSkip fired %d times, want 1 after the room emptied", fired)
	}

	// Absent voters do not count.
	p.SetNowPlaying(&NowPlaying{Track: tr("t3")})
	p.SetPresent("b", true)
	p.SetPresent("c", true) // a, b, c present: needs 2
	p.VoteSkip("a")
	p.SetPresent("a", false) // a's vote no longer counts; b, c present: needs 2
	if st := p.Snapshot("").Skip; st.Votes != 0 || st.Needed != 2 || st.Passed {
		t.Fatalf("absent voter counted: %+v", st)
	}

	// Rule off.
	r := p.Rules()
	r.VoteSkip = false
	p.SetRules(r)
	if _, err := p.VoteSkip("b"); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("vote-skip disabled: %v", err)
	}
}

func TestLeaveKeepsOrDropsProposals(t *testing.T) {
	for _, keep := range []bool{false, true} {
		t.Run(fmt.Sprintf("keep=%v", keep), func(t *testing.T) {
			p := newParty(t, rules(func(r *Rules) { r.Votes = true; r.KeepProposalsOnLeave = keep }), "a", "b")
			propose(t, p, "a", "a1")
			b1 := propose(t, p, "b", "b1")
			vote(t, p, "a", b1, 1)
			if err := p.Leave("a"); err != nil {
				t.Fatal(err)
			}
			if keep {
				wantOrder(t, p, "a1", "b1")
			} else {
				wantOrder(t, p, "b1")
			}
			snap := p.Snapshot("b")
			if len(snap.Guests) != 1 || snap.Guests[0].ID != pub(t, p, "b") {
				t.Fatalf("guests = %+v", snap.Guests)
			}
			if b := snap.Entries[len(snap.Entries)-1]; b.ID != b1 || b.Score != 1 {
				t.Fatalf("leaver's vote should be withdrawn, score = %d", b.Score)
			}
			if err := p.Leave("a"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("second Leave: %v", err)
			}
		})
	}

	// Kick always drops everything, even with the keep rule on.
	p := newParty(t, rules(func(r *Rules) { r.KeepProposalsOnLeave = true }), "a", "b")
	propose(t, p, "a", "a1")
	propose(t, p, "b", "b1")
	p.PinNext() // a1 is pinned
	if err := p.Kick("a"); err != nil {
		t.Fatal(err)
	}
	wantOrder(t, p, "b1")
	if _, err := p.Propose("a", tr("x")); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("kicked guest proposed: %v", err)
	}
}

func TestSnapshotYoursMarking(t *testing.T) {
	p := newParty(t, DefaultRules(), "a", "b")
	a1 := propose(t, p, "a", "a1")
	b1 := propose(t, p, "b", "b1")
	h1 := propose(t, p, HostID, "h1")
	vote(t, p, "a", b1, 1)
	vote(t, p, "b", a1, -1)
	e, _ := p.PinNext()
	p.SetNowPlaying(&NowPlaying{Track: tr("np"), FromFlow: true})
	p.VoteSkip("b")

	type mark struct {
		yours bool
		vote  int
	}
	cases := []struct {
		viewer  string
		marks   map[string]mark
		you     bool
		isHost  bool
		pending int
		skipped bool
	}{
		{"a", map[string]mark{a1: {true, 1}, b1: {false, 1}, h1: {false, 0}}, true, false, 1, false},
		{"b", map[string]mark{a1: {false, -1}, b1: {true, 1}, h1: {false, 0}}, true, false, 1, true},
		{HostID, map[string]mark{a1: {false, 0}, b1: {false, 0}, h1: {true, 1}}, true, true, 1, false},
		{"", map[string]mark{a1: {false, 0}, b1: {false, 0}, h1: {false, 0}}, false, false, 0, false},
		{"stranger", map[string]mark{a1: {false, 0}, b1: {false, 0}, h1: {false, 0}}, false, false, 0, false},
	}
	for _, tc := range cases {
		t.Run("viewer="+tc.viewer, func(t *testing.T) {
			snap := p.Snapshot(tc.viewer)
			if len(snap.Entries) != 3 {
				t.Fatalf("%d entries", len(snap.Entries))
			}
			for i, ev := range snap.Entries {
				want := tc.marks[ev.ID]
				if ev.Yours != want.yours || ev.YourVote != want.vote {
					t.Errorf("entry %s: yours=%v vote=%d, want %+v", ev.ID, ev.Yours, ev.YourVote, want)
				}
				if ev.Position != i || ev.Pinned != (ev.ID == e.ID) {
					t.Errorf("entry %s: position=%d pinned=%v", ev.ID, ev.Position, ev.Pinned)
				}
			}
			if (snap.You != nil) != tc.you {
				t.Fatalf("You = %+v", snap.You)
			}
			if snap.You != nil && (snap.You.IsHost != tc.isHost || snap.You.Pending != tc.pending || snap.You.SkipVoted != tc.skipped || !snap.You.CanPropose) {
				t.Fatalf("You = %+v", snap.You)
			}
			for _, g := range snap.Guests {
				viewerPub, _ := p.PublicID(tc.viewer)
				if g.You != (g.ID == viewerPub) || g.Pending != 1 {
					t.Errorf("guest %+v", g)
				}
			}
		})
	}

	// The DTO is JSON-serialisable and round-trips.
	snap := p.Snapshot("a")
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"partyId":"p1"`, `"entries":[`, `"yours":true`, `"yourVote":1`, `"rules":{`, `"nowPlaying":{`, `"guests":[`, `"skip":{`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("JSON misses %s: %s", key, raw)
		}
	}
	var back Snapshot
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, snap) {
		t.Fatalf("round trip differs:\n%+v\n%+v", back, snap)
	}

	// An empty party serialises empty lists, not null.
	empty, _ := json.Marshal(New("e", "", DefaultRules(), Options{}).Snapshot(""))
	if !strings.Contains(string(empty), `"entries":[]`) || !strings.Contains(string(empty), `"guests":[]`) || !strings.Contains(string(empty), `"needsFlow":true`) {
		t.Fatalf("empty snapshot: %s", empty)
	}
}

func TestNeedsFlow(t *testing.T) {
	p := newParty(t, rules(func(r *Rules) { r.FlowFill = true }), "a")
	if !p.NeedsFlow() {
		t.Fatal("empty pool with FlowFill should need Flow")
	}
	propose(t, p, "a", "t1")
	if p.NeedsFlow() || p.Snapshot("").NeedsFlow {
		t.Fatal("pool is not empty")
	}
	p.PopNext()
	if !p.NeedsFlow() {
		t.Fatal("pool drained")
	}
	off := newParty(t, rules(nil), "a")
	if off.NeedsFlow() {
		t.Fatal("FlowFill is off")
	}
}

func TestSubscribe(t *testing.T) {
	p := newParty(t, DefaultRules(), "a", "b")
	recv := func(ch <-chan Snapshot) Snapshot {
		t.Helper()
		select {
		case s, ok := <-ch:
			if !ok {
				t.Fatal("channel closed")
			}
			return s
		default:
			t.Fatal("no snapshot pending")
			return Snapshot{}
		}
	}
	empty := func(ch <-chan Snapshot) {
		t.Helper()
		select {
		case s, ok := <-ch:
			if ok {
				t.Fatalf("unexpected snapshot v%d", s.Version)
			}
		default:
		}
	}

	chA, cancelA := p.Subscribe("a")
	chB, cancelB := p.Subscribe("b")
	defer cancelB()

	// The current state arrives immediately.
	first := recv(chA)
	if first.You == nil || first.You.ID != pub(t, p, "a") || len(first.Entries) != 0 {
		t.Fatalf("initial snapshot: %+v", first)
	}
	recv(chB)

	// Each change is published, personalised per subscriber.
	id := propose(t, p, "a", "t1")
	sa, sb := recv(chA), recv(chB)
	if sa.Version <= first.Version || !sa.Entries[0].Yours || sb.Entries[0].Yours {
		t.Fatalf("after propose: a=%+v b=%+v", sa.Entries, sb.Entries)
	}
	empty(chA)

	// A slow reader only sees the latest state.
	vote(t, p, "b", id, 1)
	propose(t, p, "b", "t2")
	propose(t, p, "a", "t3")
	latest := recv(chA)
	if len(latest.Entries) != 3 || latest.Version != p.Snapshot("a").Version {
		t.Fatalf("latest-wins broken: %d entries, v%d", len(latest.Entries), latest.Version)
	}
	empty(chA)

	// Cancel closes the channel and is idempotent.
	cancelA()
	cancelA()
	if _, ok := <-chA; ok {
		t.Fatal("cancelled channel should be closed")
	}
	propose(t, p, "b", "t4") // must not panic on the closed subscriber

	// Ending the party delivers a final snapshot and closes.
	p.End()
	final, ok := <-chB
	if !ok || !final.Ended || len(final.Entries) != 0 {
		t.Fatalf("final snapshot: ok=%v %+v", ok, final)
	}
	if _, ok := <-chB; ok {
		t.Fatal("channel should be closed after End")
	}
	// Subscribing to an ended party yields the final state, then closes.
	chC, cancelC := p.Subscribe("a")
	if s, ok := <-chC; !ok || !s.Ended {
		t.Fatal("late subscriber should get the ended snapshot")
	}
	if _, ok := <-chC; ok {
		t.Fatal("late subscription should be closed")
	}
	cancelC()
}

func TestEndParty(t *testing.T) {
	p := newParty(t, DefaultRules(), "a")
	e := propose(t, p, "a", "t1")
	p.End()
	p.End() // idempotent
	if !p.Ended() {
		t.Fatal("Ended should be true")
	}
	checks := map[string]error{
		"Join":       p.Join("b", "B"),
		"Leave":      p.Leave("a"),
		"Kick":       p.Kick("a"),
		"SetPresent": p.SetPresent("a", false),
		"Retract":    p.Retract("a", e),
		"Remove":     p.Remove(e),
		"Move":       p.Move(e, 0),
		"SetRules":   p.SetRules(DefaultRules()),
	}
	_, checks["Propose"] = p.Propose("a", tr("t2"))
	_, checks["Vote"] = p.Vote("a", e, 1)
	_, checks["VoteSkip"] = p.VoteSkip("a")
	for name, err := range checks {
		if !errors.Is(err, ErrEnded) {
			t.Errorf("%s after End: err = %v, want ErrEnded", name, err)
		}
	}
	if _, ok := p.PinNext(); ok {
		t.Error("PinNext after End")
	}
	if _, ok := p.PopNext(); ok {
		t.Error("PopNext after End")
	}
	if p.NeedsFlow() {
		t.Error("an ended party needs nothing")
	}
}

func TestErrorKinds(t *testing.T) {
	all := []*Error{ErrLimitReached, ErrDuplicate, ErrNotFound, ErrNotAllowed, ErrEnded, ErrInvalid}
	for i, a := range all {
		for j, b := range all {
			if got := errors.Is(error(&Error{Kind: a.Kind, Reason: "x"}), b); got != (i == j) {
				t.Errorf("errors.Is(%s, %s) = %v", a.Kind, b.Kind, got)
			}
		}
	}
	if msg := errDuplicate("in_pool").Error(); msg != "party: duplicate (in_pool)" {
		t.Errorf("message = %q", msg)
	}
}

func TestConcurrentUse(t *testing.T) {
	skips := 0
	var mu sync.Mutex
	p := New("p", "", DefaultRules(), Options{OnSkip: func() { mu.Lock(); skips++; mu.Unlock() }})
	p.SetNowPlaying(&NowPlaying{Track: tr("np")})
	ch, cancel := p.Subscribe(HostID)
	done := make(chan struct{})
	go func() {
		for range ch {
		}
		close(done)
	}()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			id := fmt.Sprintf("g%d", g)
			p.Join(id, id)
			for i := 0; i < 20; i++ {
				if e, err := p.Propose(id, tr(fmt.Sprintf("%s-%d", id, i))); err == nil {
					p.Vote(fmt.Sprintf("g%d", (g+1)%8), e.ID, 1)
				}
				p.Snapshot(id)
				p.PinNext()
				if i%3 == 0 {
					p.PopNext()
				}
				p.VoteSkip(id)
			}
		}(g)
	}
	wg.Wait()
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if skips != 1 {
		t.Fatalf("OnSkip fired %d times for one track, want 1", skips)
	}
}

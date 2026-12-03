package flowmix

import (
	"fmt"
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

// batch makes n tracks for a lane, each by its own artist unless artists is
// smaller than n (then artists repeat round-robin).
func batch(lane string, n, artists int) []deezer.Track {
	out := make([]deezer.Track, n)
	for i := range out {
		a := i
		if artists > 0 {
			a = i % artists
		}
		out[i] = deezer.Track{
			ID:      fmt.Sprintf("%s-t%d", lane, i),
			Artists: []deezer.Artist{{ID: fmt.Sprintf("%s-a%d", lane, a), Name: fmt.Sprintf("Artist %s%d", lane, a)}},
		}
	}
	return out
}

// checkRules fails when picks break a diversity rule.
// The run rule gives way when the other lanes have nothing the artist rule
// allows; lanes 0 checks the artist rule only.
func checkRules(t *testing.T, picks []Pick, lanes int) {
	t.Helper()
	run, last := 0, -1
	for i, p := range picks {
		if p.Lane == last {
			run++
		} else {
			last, run = p.Lane, 1
		}
		if lanes > 1 && run > MaxRun {
			t.Fatalf("pick %d: %d in a row from lane %d", i, run, p.Lane)
		}
		k := ArtistKey(p.Track)
		for j := max(0, i-ArtistWindow+1); j < i; j++ {
			if ArtistKey(picks[j].Track) == k {
				t.Fatalf("pick %d: artist %s again within %d tracks (also at %d)", i, k, ArtistWindow, j)
			}
		}
	}
}

func TestMixerInterleavesByWeight(t *testing.T) {
	m := NewMixer([]int{2, 1, 1})
	m.Feed(0, batch("a", 60, 0))
	m.Feed(1, batch("b", 60, 0))
	m.Feed(2, batch("c", 60, 0))
	picks := m.Take(40)
	if len(picks) != 40 {
		t.Fatalf("took %d, want 40", len(picks))
	}
	checkRules(t, picks, 3)
	count := map[int]int{}
	for _, p := range picks {
		count[p.Lane]++
	}
	if count[0] != 20 || count[1] != 10 || count[2] != 10 {
		t.Fatalf("shares = %v, want 20/10/10", count)
	}
}

func TestMixerRunLimitHoldsWithHeavyWeight(t *testing.T) {
	m := NewMixer([]int{10, 1})
	m.Feed(0, batch("a", 100, 0))
	m.Feed(1, batch("b", 100, 0))
	picks := m.Take(40)
	checkRules(t, picks, 2)
	if len(picks) != 40 {
		t.Fatalf("took %d", len(picks))
	}
}

func TestMixerArtistWindowAcrossTakes(t *testing.T) {
	m := NewMixer([]int{1, 1})
	// Lane a has only 3 artists: it can give at most 3 tracks per window.
	m.Feed(0, batch("a", 30, 3))
	m.Feed(1, batch("b", 30, 0))
	var all []Pick
	for i := 0; i < 6; i++ {
		all = append(all, m.Take(5)...)
	}
	// Lane a's three artists leave it nothing in some windows; then lane b
	// may run longer. The artist rule always holds.
	checkRules(t, all, 0)
	if len(all) == 0 {
		t.Fatal("nothing taken")
	}
}

// The review's probe: lane a has tracks, lane b has none. The run rule must
// not stop the mix for a lane with nothing to offer.
func TestMixerRunRuleGivesWayToAnEmptyLane(t *testing.T) {
	m := NewMixer([]int{1, 1})
	m.Feed(0, batch("a", 20, 0))
	if got := len(m.Take(12)); got != 12 {
		t.Fatalf("took %d with lane b empty, want 12", got)
	}
	if m.Hungriest() != 1 {
		t.Fatalf("hungriest = %d, want the unfed lane 1", m.Hungriest())
	}
	// Once b has tracks the rule holds again.
	m.Feed(0, batch("a2", 20, 0))
	m.Feed(1, batch("b", 20, 0))
	more := m.Take(20)
	checkRules(t, more, 2)
	if len(more) != 20 {
		t.Fatalf("took %d after feeding, want 20", len(more))
	}
}

// A lane whose fetch adds nothing (its batch was all on the Not for me list,
// or only repeats) rests, so the other lane is fetched and the mix goes on.
func TestMixerDryLaneRestsAndMixGoesOn(t *testing.T) {
	m := NewMixer([]int{1, 1})
	m.Feed(0, batch("a", 4, 0))
	m.Feed(1, nil) // everything lane b sent was filtered out
	if m.Dry(1) != 1 {
		t.Fatalf("dry = %d", m.Dry(1))
	}
	total := len(m.Take(12))
	fetchesB := 0
	for round := 0; round < 12; round++ {
		lane := m.Hungriest()
		if lane == 1 {
			fetchesB++
			m.Feed(1, nil)
		} else {
			m.Feed(0, batch(fmt.Sprintf("a%d-", round), 4, 0))
		}
		total += len(m.Take(12))
	}
	if total < 40 {
		t.Fatalf("only %d tracks with lane b dry", total)
	}
	if fetchesB == 0 || fetchesB > 4 {
		t.Fatalf("the dry lane was fetched %d times in 12 rounds", fetchesB)
	}
	// A fetch that adds tracks ends the rest.
	m.Feed(1, batch("b", 5, 0))
	if m.Dry(1) != 0 {
		t.Fatal("still dry")
	}
}

func TestMixerForgetClearsArtistWindow(t *testing.T) {
	m := NewMixer([]int{1})
	m.Feed(0, batch("a", 4, 1)) // one artist
	if got := len(m.Take(4)); got != 1 {
		t.Fatalf("took %d of one artist", got)
	}
	m.Forget()
	if got := len(m.Take(1)); got != 1 {
		t.Fatal("the artist window held after Forget")
	}
}

func TestMixerSingleLaneHasNoRunLimit(t *testing.T) {
	m := NewMixer([]int{1})
	m.Feed(0, batch("a", 20, 0))
	if got := len(m.Take(15)); got != 15 {
		t.Fatalf("took %d, want 15", got)
	}
}

func TestMixerDropsSeenAndDuplicates(t *testing.T) {
	m := NewMixer([]int{1, 1})
	a := batch("a", 5, 0)
	if n := m.Feed(0, a); n != 5 {
		t.Fatalf("fed %d", n)
	}
	if n := m.Feed(1, a); n != 0 { // already held by lane 0
		t.Fatalf("duplicate fed %d", n)
	}
	m.Feed(1, batch("b", 5, 0))
	picks := m.Take(10)
	if len(picks) != 10 {
		t.Fatalf("took %d", len(picks))
	}
	if n := m.Feed(0, a); n != 0 { // handed out already
		t.Fatalf("seen fed %d", n)
	}
	m.Forget()
	if n := m.Feed(0, a); n != 5 {
		t.Fatalf("after Forget fed %d, want 5", n)
	}
}

func TestMixerSetWeightsKeepsBuffers(t *testing.T) {
	m := NewMixer([]int{1, 1})
	m.Feed(0, batch("a", 5, 0))
	m.SetWeights([]int{1, 1, 1})
	if m.Buffered(0) != 5 || m.Lanes() != 3 || m.Fed(2) {
		t.Fatalf("buffers %d lanes %d", m.Buffered(0), m.Lanes())
	}
	m.SetWeights([]int{1})
	if m.Lanes() != 1 || m.Buffered(0) != 5 {
		t.Fatal("shrink lost lane 0")
	}
}

func TestMixerDownLaneDoesNotStall(t *testing.T) {
	m := NewMixer([]int{1, 1})
	m.Feed(0, batch("a", 20, 0))
	m.SetDown(1, true)
	if got := len(m.Take(8)); got != 8 {
		t.Fatalf("took %d with the other lane down, want 8", got)
	}
	if m.Hungriest() != 0 {
		t.Fatalf("hungriest = %d, want 0 (lane 1 is down)", m.Hungriest())
	}
}

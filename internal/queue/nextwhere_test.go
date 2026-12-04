package queue

import (
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

func skipIDs(ids ...string) func(deezer.Track) bool {
	m := map[string]bool{}
	for _, id := range ids {
		m[id] = true
	}
	return func(t deezer.Track) bool { return m[t.ID] }
}

// NextWhere goes past skipped tracks and records one history entry: Prev
// goes back to the track left, not to one gone past.
func TestNextWhereLinear(t *testing.T) {
	q := New()
	q.Set(tracks(5), 0) // a b c d e
	if !q.NextWhere(skipIDs("b", "c")) || curID(q) != "d" {
		t.Fatalf("landed on %q, want d", curID(q))
	}
	if !q.Prev() || curID(q) != "a" {
		t.Fatalf("prev went to %q, want a", curID(q))
	}
	// Everything left is skipped: nothing moves and nothing is recorded.
	q.Set(tracks(5), 2)
	v := q.Version()
	if q.NextWhere(skipIDs("d", "e")) || curID(q) != "c" || len(q.history) != 0 || q.Version() != v {
		t.Fatalf("all skipped: at %q, history %v", curID(q), q.history)
	}
	// Repeat-all wraps, but never onto the track itself.
	q.SetRepeat(RepeatAll)
	if !q.NextWhere(skipIDs("d", "e")) || curID(q) != "a" {
		t.Fatalf("wrap: %q, want a", curID(q))
	}
	q.Set(tracks(3), 0)
	if q.NextWhere(skipIDs("b", "c")) || curID(q) != "a" {
		t.Fatalf("only the current one left: moved to %q", curID(q))
	}
}

// Under shuffle it finishes the cycle, and with repeat-all it looks at a
// whole new cycle before giving up, which then leaves the cycle as it was.
func TestNextWhereShuffle(t *testing.T) {
	q := New()
	q.intn = func(n int) int { return 0 }
	q.SetShuffle(true)
	q.Set(tracks(6), 0)
	order := append([]int(nil), q.order...)
	last := q.tracks[q.order[len(q.order)-1]].ID
	var skipped []string
	for _, i := range q.order[1 : len(q.order)-1] {
		skipped = append(skipped, q.tracks[i].ID)
	}
	if !q.NextWhere(skipIDs(skipped...)) || curID(q) != last {
		t.Fatalf("landed on %q, want the last of the cycle %q", curID(q), last)
	}
	if !q.Prev() || curID(q) != "a" {
		t.Fatalf("prev: %q", curID(q))
	}

	// Repeat-all: the unplayed track sits early in the next cycle.
	q.Set(tracks(6), 0)
	q.SetRepeat(RepeatAll)
	for q.pos < len(q.order)-1 {
		q.Next()
	}
	at := curID(q)
	want := "a"
	if at == "a" {
		want = "b"
	}
	var all []string
	for _, tr := range q.tracks {
		if tr.ID != want {
			all = append(all, tr.ID)
		}
	}
	if !q.NextWhere(skipIDs(all...)) || curID(q) != want {
		t.Fatalf("across the reshuffle: %q, want %q", curID(q), want)
	}
	// Nothing playable anywhere: the cycle stays as it was.
	order = append(order[:0], q.order...)
	pos, h := q.pos, len(q.history)
	if q.NextWhere(func(deezer.Track) bool { return true }) || q.pos != pos || len(q.history) != h {
		t.Fatal("moved although every track is skipped")
	}
	for i := range order {
		if q.order[i] != order[i] {
			t.Fatal("the cycle changed although nothing moved")
		}
	}
}

package queue

import (
	"strconv"
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

func numbered(from, n int) []deezer.Track {
	out := make([]deezer.Track, n)
	for i := range out {
		out[i] = deezer.Track{ID: strconv.Itoa(from + i)}
	}
	return out
}

func TestSourceIsClearedBySetOnly(t *testing.T) {
	q := New()
	q.Set(numbered(0, 3), 0)
	gen, ver := q.Generation(), q.Version()
	q.SetSource(Source{Kind: SourceFlow})
	if !q.Source().Endless() || q.Version() == ver {
		t.Fatalf("SetSource: %+v version %d -> %d", q.Source(), ver, q.Version())
	}
	ver = q.Version()
	q.SetSource(Source{Kind: SourceFlow}) // unchanged: no bump
	if q.Version() != ver {
		t.Fatal("an unchanged source bumped the version")
	}
	q.Append(deezer.Track{ID: "x"})
	q.InsertAfterCurrent(deezer.Track{ID: "y"})
	q.Remove(2)
	q.Move(0, 1)
	q.Next()
	if q.Source().Kind != SourceFlow || q.Generation() != gen {
		t.Fatalf("edits must keep the source and generation: %+v gen %d -> %d", q.Source(), gen, q.Generation())
	}
	q.Set(numbered(0, 2), 0)
	if q.Source().Endless() || q.Generation() == gen {
		t.Fatalf("Set must clear the source and change the generation: %+v", q.Source())
	}
	if (Source{}).Endless() {
		t.Fatal("the zero source is finite")
	}
}

func TestRemaining(t *testing.T) {
	q := New()
	if q.Remaining() != 0 {
		t.Fatal("empty queue")
	}
	q.Set(numbered(0, 5), 1)
	if q.Remaining() != 3 {
		t.Fatalf("linear remaining = %d, want 3", q.Remaining())
	}
	q.SetShuffle(true) // cursor pinned first in the cycle
	if q.Remaining() != 4 {
		t.Fatalf("shuffle remaining = %d, want 4", q.Remaining())
	}
	q.Next()
	q.Next()
	if q.Remaining() != 2 {
		t.Fatalf("shuffle remaining after 2 = %d, want 2", q.Remaining())
	}
}

// A refill under shuffle must not replay what was heard: the cycle continues
// and visits every remaining and every new track exactly once.
func TestAppendUnplayedKeepsShuffleCycle(t *testing.T) {
	q := New()
	q.Set(numbered(0, 6), 0)
	q.SetShuffle(true)
	heard := map[string]int{curID(q): 1}
	for i := 0; i < 3; i++ {
		q.Next()
		heard[curID(q)]++
	}
	cur := curID(q)
	q.AppendUnplayed(numbered(100, 5)...)
	if curID(q) != cur || q.Remaining() != 2+5 {
		t.Fatalf("after refill: cur %q (want %q), remaining %d", curID(q), cur, q.Remaining())
	}
	for q.Next() {
		heard[curID(q)]++
	}
	if len(heard) != 11 {
		t.Fatalf("visited %d tracks, want 11", len(heard))
	}
	for id, n := range heard {
		if n != 1 {
			t.Fatalf("track %q played %d times", id, n)
		}
	}
	// Linear: plain append.
	l := New()
	l.Set(numbered(0, 2), 1)
	l.AppendUnplayed(numbered(5, 2)...)
	if ids(l) != "0156" || l.Index() != 1 {
		t.Fatalf("linear: %q idx %d", ids(l), l.Index())
	}
}

func TestDropPlayedLinear(t *testing.T) {
	q := New()
	q.Set(numbered(0, 8), 0)
	for i := 0; i < 5; i++ {
		q.Next() // cursor on 5, history 0..4
	}
	ver := q.Version()
	if got := q.DropPlayed(3); got != 3 {
		t.Fatalf("dropped %d, want 3", got)
	}
	if ids(q) != "34567" || curID(q) != "5" || q.Index() != 2 || q.Version() == ver {
		t.Fatalf("after drop: %q cur %q idx %d", ids(q), curID(q), q.Index())
	}
	if n, ok := q.PeekNext(); !ok || n.ID != "6" {
		t.Fatalf("next after drop = %q", n.ID)
	}
	if !q.Prev() || curID(q) != "4" || !q.Prev() || curID(q) != "3" {
		t.Fatalf("Prev must retrace the kept rows, at %q", curID(q))
	}
	if q.Prev() {
		t.Fatalf("Prev went past the trimmed rows to %q", curID(q))
	}
	// Never more than what was played; never the current row.
	q.Set(numbered(0, 3), 1)
	if got := q.DropPlayed(10); got != 1 || ids(q) != "12" || curID(q) != "1" {
		t.Fatalf("clamped drop: %d %q cur %q", got, ids(q), curID(q))
	}
	if q.DropPlayed(10) != 0 || q.DropPlayed(0) != 0 {
		t.Fatal("nothing left to drop")
	}
}

func TestDropPlayedUnderShuffle(t *testing.T) {
	q := New()
	q.Set(numbered(0, 8), 0)
	q.SetShuffle(true)
	heard := []string{curID(q)}
	for i := 0; i < 4; i++ {
		q.Next()
		heard = append(heard, curID(q))
	}
	cur, left := curID(q), q.Remaining()
	if got := q.DropPlayed(3); got != 3 {
		t.Fatalf("dropped %d, want 3", got)
	}
	if curID(q) != cur || q.Len() != 5 || q.Remaining() != left {
		t.Fatalf("after drop: cur %q (want %q) len %d remaining %d (want %d)", curID(q), cur, q.Len(), q.Remaining(), left)
	}
	for _, tr := range q.Tracks() {
		for _, gone := range heard[:3] {
			if tr.ID == gone {
				t.Fatalf("played track %q is still queued", gone)
			}
		}
	}
	seen := map[string]bool{}
	for q.Next() {
		if seen[curID(q)] {
			t.Fatalf("track %q repeated after the drop", curID(q))
		}
		seen[curID(q)] = true
	}
	if len(seen) != left {
		t.Fatalf("played %d more, want %d", len(seen), left)
	}
}

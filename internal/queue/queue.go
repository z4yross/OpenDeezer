// Package queue is the playback queue model shared by the TUI and the C API
// (via corelib), so shuffle/repeat/prev-history behaviour is defined once
// instead of being re-implemented per frontend.
package queue

import (
	"math/rand"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

// Repeat is the loop mode.
type Repeat int

const (
	RepeatOff Repeat = iota
	RepeatAll
	RepeatOne
)

func (r Repeat) String() string {
	switch r {
	case RepeatAll:
		return "all"
	case RepeatOne:
		return "one"
	default:
		return "off"
	}
}

// maxHistory bounds the visited-index history so an endless shuffle+RepeatAll
// session can't grow it without limit.
const maxHistory = 500

// Queue holds an ordered track list plus a cursor, shuffle/repeat state and a
// visited-index history (so Prev under shuffle retraces the real path). The zero
// value is a valid empty queue. Not safe for concurrent use; callers serialize.
type Queue struct {
	tracks  []deezer.Track
	index   int
	repeat  Repeat
	shuffle bool
	history []int

	// version increments on every mutation of the track-list contents
	// (Set/Append/Remove/Move/InsertAfterCurrent), so callers can cache derived
	// snapshots of the list and rebuild them only when it changed. Cursor moves
	// (Next/Prev/SetIndex) don't bump it: the list itself is unchanged.
	version uint64

	// order is a shuffled permutation of track indices (a full no-replacement
	// traversal) and pos is the current track's position within it, so shuffle
	// plays every track exactly once per cycle. Maintained only while shuffle is
	// on; the invariant is order[pos] == index.
	order []int
	pos   int

	// source is where the list came from when that origin can supply more
	// tracks (see Source). Set clears it; generation counts Set calls so a
	// caller can tell "the same list, edited" from "a new list".
	source     Source
	generation uint64

	// intn is rand.Intn by default; tests override for determinism.
	intn func(n int) int
}

// New returns an empty queue.
func New() *Queue { return &Queue{index: -1, intn: rand.Intn} }

func (q *Queue) rnd(n int) int {
	if q.intn == nil {
		q.intn = rand.Intn
	}
	return q.intn(n)
}

// pushHistory records a visited index, keeping history bounded by maxHistory.
func (q *Queue) pushHistory(i int) {
	q.history = append(q.history, i)
	if len(q.history) > maxHistory {
		// Drop the oldest entries into a fresh backing array so memory is bounded.
		q.history = append(q.history[:0:0], q.history[len(q.history)-maxHistory:]...)
	}
}

// shuffleOrder rebuilds order as a random permutation of all track indices with
// `first` pinned at position 0 (when 0 <= first < len), and resets pos to 0 so
// order[pos] is the current track. A negative/out-of-range first shuffles the
// whole set freely.
func (q *Queue) shuffleOrder(first int) {
	n := len(q.tracks)
	q.order = make([]int, 0, n)
	pinned := first >= 0 && first < n
	if pinned {
		q.order = append(q.order, first)
	}
	for i := 0; i < n; i++ {
		if pinned && i == first {
			continue
		}
		q.order = append(q.order, i)
	}
	// Fisher–Yates over the tail, leaving a pinned first element in place.
	k := 0
	if pinned {
		k = 1
	}
	for i := len(q.order) - 1; i > k; i-- {
		j := k + q.rnd(i-k+1)
		q.order[i], q.order[j] = q.order[j], q.order[i]
	}
	q.pos = 0
}

// ensureOrder rebuilds the shuffle permutation if it has drifted out of sync
// with the track list (e.g. after Append).
func (q *Queue) ensureOrder() {
	if len(q.order) != len(q.tracks) {
		q.reshuffleKeepingRequests()
	}
}

// waitingRun returns the requests that wait (Request), as list positions in
// the order they play: the marked rows that follow the current one without a
// gap. Under shuffle that is read off the cycle, also off one that an Append
// left short; without a usable cycle, off the list, where requests are kept
// together right after the current row.
func (q *Queue) waitingRun() []int {
	n := len(q.tracks)
	var run []int
	if q.shuffle && q.index >= 0 && q.pos < len(q.order) && q.order[q.pos] == q.index {
		for p := q.pos + 1; p < len(q.order); p++ {
			i := q.order[p]
			if i < 0 || i >= n || !q.tracks[i].Requested {
				break
			}
			run = append(run, i)
		}
		return run
	}
	for i := q.index + 1; i >= 0 && i < n && q.tracks[i].Requested; i++ {
		run = append(run, i)
	}
	return run
}

// pinRun puts the rows of run, in that order, right after the current
// position of the shuffle cycle. Everything that draws or redraws the unplayed
// part of a cycle calls it with the run read before the draw, so that waiting
// requests play next, in their order, whatever was drawn.
func (q *Queue) pinRun(run []int) {
	if len(run) == 0 || !q.shuffle || len(q.order) != len(q.tracks) || q.pos >= len(q.order) {
		return
	}
	want := make(map[int]bool, len(run))
	for _, i := range run {
		want[i] = true
	}
	tail := q.order[q.pos+1:]
	found := 0
	rest := make([]int, 0, len(tail))
	for _, i := range tail {
		if want[i] {
			found++
			continue
		}
		rest = append(rest, i)
	}
	if found != len(run) {
		return // not all of them are still to play in this cycle: leave it
	}
	copy(tail, run)
	copy(tail[len(run):], rest)
}

// reshuffleKeepingRequests rebuilds the cycle around the current track
// (shuffleOrder) with the waiting requests still first.
func (q *Queue) reshuffleKeepingRequests() {
	run := q.waitingRun()
	q.shuffleOrder(q.index)
	q.pinRun(run)
}

// syncPos repositions pos onto the current index within order after the cursor
// moved outside of Next (Prev history retrace, manual pick).
func (q *Queue) syncPos() {
	if !q.shuffle {
		return
	}
	for i, idx := range q.order {
		if idx == q.index {
			q.pos = i
			return
		}
	}
}

// Set replaces the queue contents and positions the cursor at start (clamped).
// History is cleared.
func (q *Queue) Set(tracks []deezer.Track, start int) {
	q.tracks = tracks
	q.version++
	q.generation++
	q.source = Source{} // a replaced list is finite until its loader says otherwise
	q.history = nil
	q.order = nil
	if len(tracks) == 0 {
		q.index = -1
		return
	}
	if start < 0 {
		start = 0
	} else if start >= len(tracks) {
		start = len(tracks) - 1
	}
	q.index = start
	if q.shuffle {
		q.shuffleOrder(q.index)
	}
}

// Append adds tracks to the end without moving the cursor. Under shuffle the
// stale permutation is rebuilt lazily (see ensureOrder).
func (q *Queue) Append(tracks ...deezer.Track) {
	if len(tracks) == 0 {
		return
	}
	q.tracks = append(q.tracks, tracks...)
	q.version++
}

// Source kinds: origins that can supply more tracks on request.
const (
	SourceFlow      = "flow"       // the user's Flow
	SourceMixTrack  = "mix_track"  // a mix seeded from the track ID
	SourceMixArtist = "mix_artist" // a mix seeded from the artist ID
	SourceFlowLanes = "flow_lanes" // a varied Flow: the saved mix with that ID
)

// Source names an endless origin of the queue's tracks. The zero value means
// the list is finite (album, playlist, explicit tracks). The queue only stores
// it; whoever loaded the list is responsible for fetching more.
type Source struct {
	Kind string
	ID   string // seed id for the mix kinds
}

// Endless reports whether the source can supply more tracks.
func (s Source) Endless() bool { return s.Kind != "" }

// Source returns the queue's endless source (zero when the list is finite).
func (q *Queue) Source() Source { return q.source }

// SetSource records the endless source of the current list; the zero Source
// clears it. Set always clears it, so call this after Set. A change bumps the
// version: the source is part of what a queue view shows.
func (q *Queue) SetSource(s Source) {
	if q.source == s {
		return
	}
	q.source = s
	q.version++
}

// Generation counts Set calls: it changes when the list is replaced, not when
// it is edited.
func (q *Queue) Generation() uint64 { return q.generation }

// Remaining reports how many tracks Next can still move onto before the list
// runs out, ignoring repeat: the rows after the cursor in linear order, the
// rest of the current cycle under shuffle.
func (q *Queue) Remaining() int {
	n := len(q.tracks)
	if n == 0 {
		return 0
	}
	if q.shuffle && n > 1 {
		q.ensureOrder()
		return len(q.order) - 1 - q.pos
	}
	return n - 1 - q.index
}

// AppendUnplayed is Append for a refill. Under shuffle it keeps the current
// cycle and mixes the new tracks into its unplayed remainder, where Append
// lets the whole cycle be rebuilt (replaying tracks already heard).
func (q *Queue) AppendUnplayed(tracks ...deezer.Track) {
	if len(tracks) == 0 {
		return
	}
	n := len(q.tracks)
	live := q.shuffle && n > 0 && len(q.order) == n && q.pos < n && q.order[q.pos] == q.index
	run := q.waitingRun() // before the draw below moves them
	q.tracks = append(q.tracks, tracks...)
	q.version++
	if !q.shuffle {
		return
	}
	if !live {
		q.order = nil // drifted; rebuilt lazily by ensureOrder
		return
	}
	for i := n; i < len(q.tracks); i++ {
		q.order = append(q.order, i)
	}
	k := q.pos + 1
	for i := len(q.order) - 1; i > k; i-- {
		j := k + q.rnd(i-k+1)
		q.order[i], q.order[j] = q.order[j], q.order[i]
	}
	q.pinRun(run)
}

// DropPlayed removes up to n tracks that were already played, oldest first,
// and returns how many it removed: the rows before the cursor in linear
// order, the head of the current cycle under shuffle. The current track and
// everything still to play stay; the cursor, history and cycle follow.
func (q *Queue) DropPlayed(n int) int {
	total := len(q.tracks)
	if n <= 0 || total == 0 || q.index < 0 {
		return 0
	}
	drop := make([]bool, total)
	cnt := 0
	if q.shuffle && total > 1 {
		q.ensureOrder()
		for i := 0; i < q.pos && cnt < n; i++ {
			drop[q.order[i]] = true
			cnt++
		}
	} else {
		for i := 0; i < q.index && cnt < n; i++ {
			drop[i] = true
			cnt++
		}
	}
	if cnt == 0 {
		return 0
	}
	remap := make([]int, total)
	kept := make([]deezer.Track, 0, total-cnt)
	for i, t := range q.tracks {
		if drop[i] {
			remap[i] = -1
			continue
		}
		remap[i] = len(kept)
		kept = append(kept, t)
	}
	q.tracks = kept
	q.version++
	q.index = remap[q.index]
	hist := q.history[:0]
	for _, h := range q.history {
		if h >= 0 && h < total && remap[h] >= 0 {
			hist = append(hist, remap[h])
		}
	}
	q.history = hist
	if q.shuffle {
		order := q.order[:0]
		for _, idx := range q.order {
			if remap[idx] >= 0 {
				order = append(order, remap[idx])
			}
		}
		q.order = order
		q.syncPos()
	}
	return cnt
}

// InsertAfterCurrent inserts tracks immediately after the current one (at the
// head when the queue is empty or has no current track), without moving the
// cursor, and returns the insertion position. Under shuffle the new tracks are
// spliced directly after the current position in the cycle, so "play next"
// holds there too.
//
// When requests wait right after the current track (Request), the new rows
// go in front of them and join them: they are marked like requests, so the
// waiting run stays in one piece and a later request still goes behind all of
// it instead of in front of the requests made before.
func (q *Queue) InsertAfterCurrent(tracks ...deezer.Track) int {
	if len(tracks) == 0 {
		return -1
	}
	n := len(q.tracks)
	next := q.index + 1 // the row that plays next
	if q.shuffle && q.index >= 0 && len(q.order) == n {
		next = n
		if q.pos+1 < n {
			next = q.order[q.pos+1]
		}
	}
	if next >= 0 && next < n && q.tracks[next].Requested {
		marked := make([]deezer.Track, len(tracks))
		for i, t := range tracks {
			t.Requested = true
			marked[i] = t
		}
		tracks = marked
	}
	return q.splice(q.index+1, 0, tracks)
}

// splice inserts tracks at list position at without moving the cursor and
// returns at. Under shuffle they enter the cycle skip places after the current
// position, so skip 0 is "play next".
func (q *Queue) splice(at, skip int, tracks []deezer.Track) int {
	k := len(tracks)
	n := len(q.tracks)
	q.tracks = append(q.tracks, tracks...) // grow, then shift the tail right
	copy(q.tracks[at+k:], q.tracks[at:n])
	copy(q.tracks[at:at+k], tracks)
	q.version++
	// History entries at/after the insertion point now name shifted tracks.
	for hi, h := range q.history {
		if h >= at {
			q.history[hi] = h + k
		}
	}
	if q.shuffle {
		if len(q.order) == n && q.index >= 0 {
			// Renumber the existing permutation, then splice the new indices in
			// after the current position so they play next.
			for oi, idx := range q.order {
				if idx >= at {
					q.order[oi] = idx + k
				}
			}
			ins := make([]int, k)
			for i := range ins {
				ins[i] = at + i
			}
			cut := q.pos + 1 + skip
			q.order = append(q.order[:cut:cut], append(ins, q.order[cut:]...)...)
		} else {
			q.order = nil // drifted; rebuilt lazily by ensureOrder
		}
	}
	return at
}

// mendOrder brings a shuffle cycle that Append left short back in step with
// the list without starting a new cycle: the rows it does not know yet are
// mixed into its unplayed remainder, so nothing already played comes again.
// The rows it does not know are looked up, not assumed to be the last ones: a
// Move since the Append renumbers the short cycle. A cycle that cannot be
// mended (none yet, one that lost the cursor, one that names a row twice or
// a row that is not there) is rebuilt around the current track.
func (q *Queue) mendOrder() {
	n := len(q.tracks)
	if !q.shuffle || q.index < 0 || len(q.order) == n {
		return
	}
	m := len(q.order)
	if m == 0 || m > n || q.pos >= m || q.order[q.pos] != q.index {
		q.reshuffleKeepingRequests()
		return
	}
	run := q.waitingRun() // before the new rows are mixed in
	known := make([]bool, n)
	for _, idx := range q.order {
		if idx < 0 || idx >= n || known[idx] {
			q.reshuffleKeepingRequests()
			return
		}
		known[idx] = true
	}
	for i, ok := range known {
		if !ok {
			q.order = append(q.order, i)
		}
	}
	k := q.pos + 1
	for i := n - 1; i >= m && i > k; i-- {
		j := k + q.rnd(i-k+1)
		q.order[i], q.order[j] = q.order[j], q.order[i]
	}
	// A new row may have been drawn into the place of a waiting request.
	q.pinRun(run)
}

// Request queues tracks a listener asked for (a guest's pick): after the
// current track and behind the requests already waiting there, so requests
// play in the order they were made and before the rest of the queue, under
// shuffle too. The rows it adds are marked (Track.Requested); the requests
// that wait are the marked rows that follow the current one without a gap, in
// play order. A row that is not among them any more (it played, it was moved
// away, the cursor jumped past it) loses its mark here, so a request that has
// played can be asked for again and an ordinary row is never taken for one. A
// track already waiting is not added a second time.
//
// It returns the list position of the request that plays next (the head of
// the waiting run, -1 when there is none) and how many rows were added. The
// requests sit together right after the current row in the list as well, in
// the order they play.
func (q *Queue) Request(tracks ...deezer.Track) (head, added int) {
	q.mendOrder()
	n := len(q.tracks)
	run := q.waitingRun() // list positions, in play order
	waiting := make(map[int]bool, len(run))
	ids := make(map[string]bool, len(run)+len(tracks))
	for _, i := range run {
		waiting[i] = true
		ids[q.tracks[i].ID] = true
	}
	for i := range q.tracks {
		if q.tracks[i].Requested && !waiting[i] {
			q.tracks[i].Requested = false
		}
	}
	add := make([]deezer.Track, 0, len(tracks))
	for _, t := range tracks {
		if t.ID == "" || ids[t.ID] {
			continue
		}
		ids[t.ID] = true
		t.Requested = true
		add = append(add, t)
	}
	head = -1
	if len(run) > 0 {
		head = run[0]
	}
	if len(add) == 0 {
		return head, 0
	}
	// In the list the requests follow the current row, whatever the cycle.
	at := q.index + 1
	for at < n && q.tracks[at].Requested {
		at++
	}
	q.splice(at, len(run), add)
	if head < 0 {
		head = at
	} else if head >= at {
		head += len(add)
	}
	return head, len(add)
}

// AdvanceToRequest moves the cursor onto the request that waits right after
// the current track (Request) and returns it; ok is false, and nothing moves,
// when the row that plays next is not a request.
func (q *Queue) AdvanceToRequest() (t deezer.Track, ok bool) {
	q.mendOrder()
	n := len(q.tracks)
	next := q.index + 1
	if q.shuffle && q.index >= 0 && len(q.order) == n {
		next = n
		if q.pos+1 < n {
			next = q.order[q.pos+1]
		}
	}
	if next < 0 || next >= n || !q.tracks[next].Requested {
		return deezer.Track{}, false
	}
	q.SetIndex(next)
	return q.tracks[next], true
}

// Remove deletes the track at i and reports whether it did. The cursor keeps
// following the track it was on; removing the current track leaves the cursor
// in place (the next track slides in), clamped to the new end. History entries
// are remapped and references to the removed track dropped. Under shuffle the
// removed index is deleted from the cycle, which otherwise continues unchanged.
func (q *Queue) Remove(i int) bool {
	if i < 0 || i >= len(q.tracks) {
		return false
	}
	q.tracks = append(q.tracks[:i], q.tracks[i+1:]...)
	q.version++
	hist := q.history[:0]
	for _, h := range q.history {
		if h == i {
			continue
		}
		if h > i {
			h--
		}
		hist = append(hist, h)
	}
	q.history = hist
	if len(q.tracks) == 0 {
		q.index = -1
		q.order = nil
		q.pos = 0
		return true
	}
	if q.index > i {
		q.index--
	} else if q.index >= len(q.tracks) {
		q.index = len(q.tracks) - 1
	}
	if q.shuffle {
		order := q.order[:0]
		for _, idx := range q.order {
			if idx == i {
				continue
			}
			if idx > i {
				idx--
			}
			order = append(order, idx)
		}
		q.order = order
		q.syncPos() // restore the order[pos] == index invariant
	}
	return true
}

// Replace puts t in place of the track at i and reports whether it did. The
// cursor, history and shuffle cycle stay as they are: the row is the same
// row, holding another track.
func (q *Queue) Replace(i int, t deezer.Track) bool {
	if i < 0 || i >= len(q.tracks) {
		return false
	}
	q.tracks[i] = t
	q.version++
	return true
}

// ReplaceCurrent puts t in place of the current track, provided the current
// track is still oldID (a caller that looked the replacement up without the
// lock passes what it saw), and reports whether it did. Like Replace it
// leaves the cursor, history, shuffle cycle, source and generation alone:
// the rest of the queue and what comes next are unchanged.
func (q *Queue) ReplaceCurrent(oldID string, t deezer.Track) bool {
	cur, ok := q.Current()
	if !ok || oldID == "" || cur.ID != oldID || t.ID == "" {
		return false
	}
	return q.Replace(q.index, t)
}

// Move relocates the track at i to position j, reporting whether it did. The
// cursor, history and shuffle cycle all follow the tracks they referenced, so
// reordering never changes what's playing or what Prev retraces to.
func (q *Queue) Move(i, j int) bool {
	n := len(q.tracks)
	if i < 0 || i >= n || j < 0 || j >= n || i == j {
		return false
	}
	t := q.tracks[i]
	q.tracks = append(q.tracks[:i], q.tracks[i+1:]...)
	q.tracks = append(q.tracks, deezer.Track{})
	copy(q.tracks[j+1:], q.tracks[j:])
	q.tracks[j] = t
	q.version++
	// Remap an index through the remove-at-i + insert-at-j shuffle of positions.
	remap := func(x int) int {
		if x == i {
			return j
		}
		if x > i {
			x--
		}
		if x >= j {
			x++
		}
		return x
	}
	q.index = remap(q.index)
	for hi, h := range q.history {
		q.history[hi] = remap(h)
	}
	for oi, idx := range q.order {
		q.order[oi] = remap(idx) // order[pos]==index is preserved by the remap
	}
	return true
}

// Version returns the mutation counter for the track-list contents. See the
// field doc: bumped by Set/Append/Remove/Move/InsertAfterCurrent only.
func (q *Queue) Version() uint64 { return q.version }

// Tracks returns the underlying slice (read-only; do not mutate).
func (q *Queue) Tracks() []deezer.Track { return q.tracks }

// Len reports the number of queued tracks.
func (q *Queue) Len() int { return len(q.tracks) }

// Index returns the current cursor (−1 if empty).
func (q *Queue) Index() int { return q.index }

// Current returns the current track and whether one exists.
func (q *Queue) Current() (deezer.Track, bool) {
	if q.index < 0 || q.index >= len(q.tracks) {
		return deezer.Track{}, false
	}
	return q.tracks[q.index], true
}

// SetIndex moves the cursor (clamped); use when the user picks a row directly.
// The previous position is recorded so Prev retraces to the track that was
// actually playing before the pick. For a remote/GUI client that only needs to
// align the engine cursor to a row that is ALREADY playing (no user pick),
// use AlignIndex instead so no synthetic history entry is created.
func (q *Queue) SetIndex(i int) {
	if i < 0 || i >= len(q.tracks) || i == q.index {
		return
	}
	if q.index >= 0 {
		q.pushHistory(q.index)
	}
	q.index = i
	q.syncPos()
}

// AlignIndex moves the cursor (clamped) WITHOUT recording navigation history.
// It exists for remote/GUI cursor synchronisation: a client that owns its own
// queue calls Set(tracks, 0) then AlignIndex(N) to point the engine cursor at
// the row it is already playing. Because the row was not "picked", pushing it
// onto history would make a later Prev jump to a never-played track. Genuine
// jumps (a queue-view pick, a remote QueueJump command) use SetIndex instead.
func (q *Queue) AlignIndex(i int) {
	if i < 0 || i >= len(q.tracks) || i == q.index {
		return
	}
	q.index = i
	q.syncPos()
}

// Shuffle / Repeat accessors.
func (q *Queue) Shuffle() bool { return q.shuffle }
func (q *Queue) SetShuffle(on bool) {
	was := q.shuffle
	q.shuffle = on
	if on {
		if !was {
			q.order = nil // the run is read off the list: requests sit together there
		}
		q.reshuffleKeepingRequests()
	} else {
		q.order = nil
	}
}
func (q *Queue) ToggleShuffle() bool { q.SetShuffle(!q.shuffle); return q.shuffle }
func (q *Queue) Repeat() Repeat      { return q.repeat }
func (q *Queue) SetRepeat(r Repeat)  { q.repeat = r }
func (q *Queue) CycleRepeat() Repeat { q.repeat = (q.repeat + 1) % 3; return q.repeat }

// Next advances the cursor following shuffle/repeat rules and reports whether it
// moved to a playable track. RepeatOne is treated as a normal advance here (the
// caller decides whether a natural finish should instead replay current — see
// AdvanceAuto).
func (q *Queue) Next() bool {
	if len(q.tracks) == 0 {
		return false
	}
	if q.shuffle && len(q.tracks) > 1 {
		q.ensureOrder()
		if q.pos+1 < len(q.order) {
			q.pushHistory(q.index)
			q.pos++
			q.index = q.order[q.pos]
			return true
		}
		// End of the shuffled cycle: stop under RepeatOff (matching linear
		// semantics), reshuffle and continue under RepeatAll.
		if q.repeat != RepeatAll {
			return false
		}
		q.pushHistory(q.index)
		q.reshuffleWrap()
		q.index = q.order[q.pos]
		return true
	}
	q.pushHistory(q.index)
	switch {
	case q.index+1 < len(q.tracks):
		q.index++
	case q.repeat == RepeatAll:
		q.index = 0
	default:
		q.history = q.history[:len(q.history)-1] // nothing to advance to
		return false
	}
	return true
}

// NextWhere is Next that goes past the tracks skip reports, each track looked
// at once at most: the rest of the order (the rest of the shuffled cycle),
// then under RepeatAll the wrap (a fresh cycle under shuffle), never the
// current track itself. It reports whether it moved; the history records the
// move once, not the tracks gone past. When every candidate is skipped the
// queue is left exactly as it was.
func (q *Queue) NextWhere(skip func(deezer.Track) bool) bool {
	n := len(q.tracks)
	if n == 0 || q.index < 0 {
		return false
	}
	if q.shuffle && n > 1 {
		q.ensureOrder()
		for p := q.pos + 1; p < len(q.order); p++ {
			if !skip(q.tracks[q.order[p]]) {
				q.pushHistory(q.index)
				q.pos, q.index = p, q.order[p]
				return true
			}
		}
		if q.repeat != RepeatAll {
			return false
		}
		prevOrder, prevPos := q.order, q.pos
		q.reshuffleWrap()
		for p, i := range q.order {
			if i != q.index && !skip(q.tracks[i]) {
				q.pushHistory(q.index)
				q.pos, q.index = p, i
				return true
			}
		}
		q.order, q.pos = prevOrder, prevPos
		return false
	}
	for k := 1; k < n; k++ {
		i := q.index + k
		if i >= n {
			if q.repeat != RepeatAll {
				return false
			}
			i -= n
		}
		if !skip(q.tracks[i]) {
			q.pushHistory(q.index)
			q.index = i
			return true
		}
	}
	return false
}

// reshuffleWrap builds a fresh shuffled cycle for RepeatAll, avoiding an
// immediate repeat of the track that just finished.
func (q *Queue) reshuffleWrap() {
	prev := q.index
	q.shuffleOrder(-1)
	if len(q.order) > 1 && q.order[0] == prev {
		q.order[0], q.order[1] = q.order[1], q.order[0]
	}
}

// Prev steps back, retracing shuffle history when present.
func (q *Queue) Prev() bool {
	if len(q.tracks) == 0 {
		return false
	}
	if n := len(q.history); n > 0 {
		q.index = q.history[n-1]
		q.history = q.history[:n-1]
		q.syncPos()
		return true
	}
	if q.index > 0 {
		q.index--
		q.syncPos()
		return true
	}
	return false
}

// PeekNext returns the track Next would advance to, WITHOUT mutating the queue,
// for the deterministic cases only (linear order, with RepeatAll wrap). Under
// shuffle or RepeatOne it returns ok=false, since the next track isn't fixed —
// callers use this to decide whether a gapless preload is safe.
func (q *Queue) PeekNext() (deezer.Track, bool) {
	if len(q.tracks) == 0 || q.shuffle || q.repeat == RepeatOne {
		return deezer.Track{}, false
	}
	ni := -1
	if q.index+1 < len(q.tracks) {
		ni = q.index + 1
	} else if q.repeat == RepeatAll {
		ni = 0
	}
	if ni < 0 {
		return deezer.Track{}, false
	}
	return q.tracks[ni], true
}

// AdvanceLinear advances the cursor to the deterministic next track (linear +1,
// or a RepeatAll wrap) regardless of shuffle/RepeatOne, matching exactly what
// PeekNext returned. Used to sync the cursor after the player gaplessly swapped
// in the preloaded (always deterministic) next track, so the cursor can't jump
// to a random shuffle pick that differs from the audio. Reports whether it moved.
func (q *Queue) AdvanceLinear() bool {
	if len(q.tracks) == 0 {
		return false
	}
	ni := -1
	if q.index+1 < len(q.tracks) {
		ni = q.index + 1
	} else if q.repeat == RepeatAll {
		ni = 0
	}
	if ni < 0 {
		return false
	}
	q.pushHistory(q.index)
	q.index = ni
	q.syncPos()
	return true
}

// AdvanceAuto is called when a track ends naturally: RepeatOne replays the
// current track (reports true, cursor unchanged); otherwise it behaves like
// Next. Returns whether playback should continue.
func (q *Queue) AdvanceAuto() bool {
	if q.repeat == RepeatOne {
		_, ok := q.Current()
		return ok
	}
	return q.Next()
}

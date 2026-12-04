package podmarks

// The episode of a show to go on with. The web UI picks it the same way
// (gui/web/src/data/nextUp.ts).

// Next-up states.
const (
	// NextResume: the newest episode the listener touched is half heard.
	NextResume = "resume"
	// NextEpisode: the oldest episode not heard that is newer than the newest
	// one heard.
	NextEpisode = "next"
	// NextLatest: nothing of the show was heard yet; the newest episode.
	NextLatest = "latest"
	// NextWaiting: every episode newer than the newest one heard was heard
	// too; the newest episode, while a new one is awaited.
	NextWaiting = "waiting"
)

// Standing is where the listener stands in one episode, for NextUp: the
// merged Where (Merge) when Known, and the episode's length (0 when unknown).
type Standing struct {
	Known      bool
	Where      Where
	DurationMS int64
}

// Heard reports whether the episode was heard to the end or marked played.
func (s Standing) Heard() bool {
	return s.Known && (s.Where.Played || Listened(s.Where.PositionMS, s.DurationMS))
}

// Started reports whether the episode was begun and not heard to the end.
func (s Standing) Started() bool {
	return s.Known && !s.Heard() && s.Where.PositionMS > 0
}

// NextUp picks the episode to go on with from a show's episodes, newest
// first, and says why: the index in the list and a Next* state. Only the
// newest episode the listener touched matters (one half heard before it is
// taken as left behind):
//
//   - nothing touched: the newest episode (NextLatest);
//   - the newest touched one is half heard: that one (NextResume);
//   - it was heard: the oldest episode newer than it not heard
//     (NextEpisode), or, when there is none, the newest (NextWaiting).
//
// The index is -1 for an empty list.
func NextUp(newestFirst []Standing) (int, string) {
	if len(newestFirst) == 0 {
		return -1, ""
	}
	touched := -1
	for i, s := range newestFirst {
		if s.Heard() || s.Started() {
			touched = i
			break
		}
	}
	switch {
	case touched < 0:
		return 0, NextLatest
	case !newestFirst[touched].Heard():
		return touched, NextResume
	}
	for i := touched - 1; i >= 0; i-- {
		if !newestFirst[i].Heard() {
			return i, NextEpisode
		}
	}
	return 0, NextWaiting
}

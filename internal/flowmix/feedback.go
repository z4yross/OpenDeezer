package flowmix

import (
	"encoding/json"
	"math"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

// Implicit feedback (docs/flow-modes.md, section 2): plays completed and
// skipped, recorded from the day this ships, per track and per artist, with
// exponential decay. A modest, capped adjustment to the taste, never the
// main signal.

const (
	// IgnoreBelowMS: a song stopped before this (a double tap on Next, a
	// track passed over) says nothing: neither a skip nor a play.
	IgnoreBelowMS = 2_000
	// SkipBeforeMS: a song stopped before this is a skip.
	SkipBeforeMS = 30_000
	// CompleteShare of a song's length played is a complete play.
	CompleteShare = 0.8
	// CompleteUnknownMS is a complete play of a song of unknown length.
	CompleteUnknownMS = 240_000
	// FeedbackHalfLife: an event weighs half after this long.
	FeedbackHalfLife = 21 * 24 * time.Hour
	// FeedbackWeight caps the artist adjustment: at most ±FeedbackWeight on
	// an affinity of 0..1.
	FeedbackWeight = 0.15
	// feedbackArtistScale net events make the full adjustment.
	feedbackArtistScale = 4.0
	// TrackSkipped: a track whose decayed score is at or below this is not
	// sent again while it holds (one fresh skip is -1).
	TrackSkipped = -0.5
	// Bounds of the store: the least recently touched entries go first.
	feedbackMaxTracks  = 5000
	feedbackMaxArtists = 2000
	// feedbackSaveDelay: events are written at most this long after they
	// happen, batched.
	feedbackSaveDelay = 5 * time.Second
)

// Outcome is what one play says.
type Outcome int

const (
	Skipped  Outcome = -1
	Neutral  Outcome = 0
	Complete Outcome = 1
	// Ignored is not recorded at all.
	Ignored Outcome = 2
)

// Classify reads a play of playedMS (audio actually heard, seeks left out)
// of a song of durationMS (0: unknown).
func Classify(playedMS, durationMS int64) Outcome {
	switch {
	case playedMS < IgnoreBelowMS && (durationMS <= 0 || playedMS < durationMS):
		return Ignored
	case playedMS < SkipBeforeMS && (durationMS <= 0 || playedMS < durationMS):
		return Skipped
	case durationMS > 0 && float64(playedMS) >= CompleteShare*float64(durationMS):
		return Complete
	case durationMS <= 0 && playedMS >= CompleteUnknownMS:
		return Complete
	}
	return Neutral
}

// fbEntry is a decaying score and the last play.
type fbEntry struct {
	Score float64 `json:"s"`
	At    int64   `json:"t"` // unix seconds: when Score was last set
	Play  int64   `json:"p"` // unix seconds: the last play (tracks only)
}

func (e fbEntry) decayed(now time.Time) float64 {
	if e.Score == 0 {
		return 0
	}
	age := now.Sub(time.Unix(e.At, 0))
	if age <= 0 {
		return e.Score
	}
	return e.Score * math.Pow(0.5, float64(age)/float64(FeedbackHalfLife))
}

// FeedbackView is what the judge reads of the feedback.
type FeedbackView interface {
	TrackScore(id string) float64
	ArtistAdjust(key string) float64
	LastPlayed(id string) time.Time
}

// Feedback is the implicit feedback of one user. Safe for concurrent use. A
// nil *Feedback reads as no feedback.
type Feedback struct {
	mu      sync.Mutex
	wmu     sync.Mutex // serialises Flush
	path    string
	tracks  map[string]fbEntry
	artists map[string]fbEntry
	now     func() time.Time
	timer   *time.Timer
}

type feedbackFile struct {
	Version int                `json:"version"`
	Tracks  map[string]fbEntry `json:"tracks"`
	Artists map[string]fbEntry `json:"artists"`
}

// FeedbackFileName is the file a user's feedback is stored in.
func FeedbackFileName(userID string) (string, bool) {
	if !validID(userID) {
		return "", false
	}
	return "flowfeedback-" + userID + ".json", true
}

// OpenFeedback loads the feedback stored at path ("" keeps it in memory). A
// missing file is an empty store; a broken one is an empty store and err.
func OpenFeedback(path string) (*Feedback, error) {
	f := &Feedback{path: path, tracks: map[string]fbEntry{}, artists: map[string]fbEntry{}, now: time.Now}
	if path == "" {
		return f, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return f, nil
		}
		return f, err
	}
	var st feedbackFile
	if err := json.Unmarshal(b, &st); err != nil {
		return f, err
	}
	for k, e := range st.Tracks {
		if k != "" && validEntry(e) {
			f.tracks[k] = e
		}
	}
	for k, e := range st.Artists {
		if k != "" && validEntry(e) {
			f.artists[k] = e
		}
	}
	bound(f.tracks, feedbackMaxTracks)
	bound(f.artists, feedbackMaxArtists)
	return f, nil
}

func validEntry(e fbEntry) bool {
	return !math.IsNaN(e.Score) && !math.IsInf(e.Score, 0) && math.Abs(e.Score) < 1e6
}

// SetClock replaces the clock (tests).
func (f *Feedback) SetClock(now func() time.Time) {
	f.mu.Lock()
	f.now = now
	f.mu.Unlock()
}

// Record notes a play of a song: playedMS of it played before it stopped.
func (f *Feedback) Record(t deezer.Track, playedMS int64) Outcome {
	if f == nil || t.ID == "" {
		return Neutral
	}
	o := Classify(playedMS, t.DurationMS)
	if o == Ignored {
		return o
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	touch := func(m map[string]fbEntry, key string, play bool) {
		e := m[key]
		e.Score = e.decayed(now) + float64(o)
		e.At = now.Unix()
		if play {
			e.Play = now.Unix()
		}
		m[key] = e
	}
	touch(f.tracks, t.ID, true)
	if k := ArtistKey(t); k != "" && o != Neutral {
		touch(f.artists, k, false)
	}
	bound(f.tracks, feedbackMaxTracks)
	bound(f.artists, feedbackMaxArtists)
	f.scheduleLocked()
	return o
}

// bound drops the least recently touched entries above max.
func bound(m map[string]fbEntry, max int) {
	if len(m) <= max {
		return
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := m[keys[i]], m[keys[j]]
		ta, tb := max64(a.At, a.Play), max64(b.At, b.Play)
		if ta != tb {
			return ta < tb
		}
		return keys[i] < keys[j]
	})
	for _, k := range keys[:len(m)-max] {
		delete(m, k)
	}
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// TrackScore is the track's decayed score: negative after skips.
func (f *Feedback) TrackScore(id string) float64 {
	if f == nil {
		return 0
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tracks[id].decayed(f.now())
}

// ArtistAdjust is the artist's adjustment to its affinity, within
// ±FeedbackWeight.
func (f *Feedback) ArtistAdjust(key string) float64 {
	if f == nil || key == "" {
		return 0
	}
	f.mu.Lock()
	s := f.artists[key].decayed(f.now())
	f.mu.Unlock()
	return FeedbackWeight * math.Max(-1, math.Min(1, s/feedbackArtistScale))
}

// LastPlayed is when the track last played (zero: not since this shipped).
func (f *Feedback) LastPlayed(id string) time.Time {
	if f == nil {
		return time.Time{}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if p := f.tracks[id].Play; p > 0 {
		return time.Unix(p, 0)
	}
	return time.Time{}
}

func (f *Feedback) scheduleLocked() {
	if f.path == "" || f.timer != nil {
		return
	}
	f.timer = time.AfterFunc(feedbackSaveDelay, func() { _ = f.Flush() })
}

// Flush writes what was recorded. Callers need not: events are written
// within feedbackSaveDelay.
func (f *Feedback) Flush() error {
	if f == nil {
		return nil
	}
	// One write at a time, each of the state when it starts: an older
	// snapshot never lands after a newer one.
	f.wmu.Lock()
	defer f.wmu.Unlock()
	f.mu.Lock()
	if f.timer != nil {
		f.timer.Stop()
		f.timer = nil
	}
	if f.path == "" {
		f.mu.Unlock()
		return nil
	}
	b, err := json.Marshal(feedbackFile{Version: 1, Tracks: f.tracks, Artists: f.artists})
	path := f.path
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return writeAtomic(path, b)
}

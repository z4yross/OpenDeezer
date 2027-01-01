// Package podmarks is where the listener stands in podcast episodes on this
// machine: how far the engine played each one, and the episodes marked played
// or unplayed by hand. It is local to this app and never written to the
// Deezer account; Deezer's own bookmarks are read separately and merged by
// the client (see "Podcast marks" in docs/web-api.md).
//
// One JSON file per Deezer user, written atomically.
package podmarks

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Limits. The oldest marks go first past MaxEntries.
const (
	MaxEntries = 2000
	maxIDLen   = 32
)

// When an episode counts as heard to the end: what is left is at most 5% of
// its length, and never more than three minutes (an outro, the credits, an
// ad). A 30 s clip is played at 28.5 s, an hour at 57 min, three hours at
// 2 h 57 min. The web UI uses the same rule (gui/web/src/data/format.ts).
const (
	ListenedPercent = 95
	ListenedMaxTail = 180_000
)

// saveStepMS: a recorded position that moved less than this is kept in
// memory and written with the next change or Flush, not on its own. Playback
// writes the file about twice a minute; a pause or a stop flushes the rest.
const saveStepMS = 30_000

// ErrInvalid is a missing or malformed episode id.
var ErrInvalid = errors.New("invalid episode id")

// Mark is one episode.
type Mark struct {
	EpisodeID string `json:"episodeId"`
	// PositionMS is where the engine last was in it; DurationMS its length,
	// 0 when unknown.
	PositionMS int64 `json:"positionMs"`
	DurationMS int64 `json:"durationMs"`
	// Played: heard to the end (see Listened) or marked played. It stays set
	// when the episode is played again, until it is marked unplayed.
	Played bool `json:"played"`
	// Override: marked played or unplayed by hand. The mark then says where
	// the episode stands, whatever Deezer's bookmark says.
	Override bool `json:"override"`
	// UpdatedAt is unix milliseconds.
	UpdatedAt int64 `json:"updatedAt"`
}

// Listened reports whether a position counts as heard to the end.
func Listened(positionMS, durationMS int64) bool {
	if durationMS <= 0 || positionMS <= 0 {
		return false
	}
	tail := durationMS * (100 - ListenedPercent) / 100
	if tail > ListenedMaxTail {
		tail = ListenedMaxTail
	}
	return durationMS-positionMS <= tail
}

// ResumeLeadMS is the lead of a resume: a resumed episode starts this far before where it was left,
// to pick up the thread of the sentence.
const ResumeLeadMS = 5_000

// Where is where an episode stands, from Deezer's bookmark or from a mark.
type Where struct {
	PositionMS int64
	Played     bool
	// Override: marked by hand on this machine; wins over Deezer's bookmark.
	Override bool
}

// Merge combines Deezer's bookmark of an episode with the mark of this
// machine: a mark set by hand wins; otherwise the episode is played when
// either says so, and the position is the further of the two. ok is false
// when neither knows the episode. The web UI merges the same way.
func Merge(deezer, local *Where) (w Where, ok bool) {
	switch {
	case local == nil && deezer == nil:
		return Where{}, false
	case local == nil:
		return Where{PositionMS: deezer.PositionMS, Played: deezer.Played}, true
	case local.Override || deezer == nil:
		return Where{PositionMS: local.PositionMS, Played: local.Played}, true
	}
	pos := deezer.PositionMS
	if local.PositionMS > pos {
		pos = local.PositionMS
	}
	return Where{PositionMS: pos, Played: deezer.Played || local.Played}, true
}

// StartMS is where an episode of durationMS (0 when unknown) starts when it
// is played: from the beginning when it was heard to the end or barely
// started, else ResumeLeadMS before where it was left.
func StartMS(w Where, durationMS int64) int64 {
	if w.Played || Listened(w.PositionMS, durationMS) {
		return 0
	}
	start := w.PositionMS - ResumeLeadMS
	if start < ResumeLeadMS {
		return 0
	}
	if durationMS > 0 && start >= durationMS {
		return 0
	}
	return start
}

// FileName is the file a user's marks are stored in, inside the config
// directory. ok is false when userID cannot be part of a file name.
func FileName(userID string) (name string, ok bool) {
	if !ValidID(userID) {
		return "", false
	}
	return "podcast-marks-" + userID + ".json", true
}

// ValidID reports whether id is a Deezer id: 1 to 32 ASCII digits.
func ValidID(id string) bool {
	if id == "" || len(id) > maxIDLen {
		return false
	}
	for _, c := range id {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// Store holds the marks of one Deezer user. Safe for concurrent use.
type Store struct {
	mu    sync.Mutex
	path  string // "" keeps the marks in memory only
	marks map[string]Mark
	dirty bool // a change is not on disk yet
	now   func() time.Time
	// standing counts changes to where an episode stands (new, played,
	// marked by hand, begun), not a position moving on: see StandingVersion.
	standing uint64
}

// StandingVersion changes whenever an episode becomes known, played or
// unplayed, or begun: what a next-up pick (NextUp) depends on. A position
// that only moves on leaves it.
func (s *Store) StandingVersion() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.standing
}

type fileState struct {
	Version int    `json:"version"`
	Marks   []Mark `json:"marks"`
}

// Open loads the marks stored at path. A missing file is an empty store; a
// file that cannot be read or parsed is one too, err says why, and the file
// is replaced by the next change. An empty path keeps the marks in memory.
func Open(path string) (*Store, error) {
	s := &Store{path: path, marks: map[string]Mark{}, now: time.Now}
	if path == "" {
		return s, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		return s, err
	}
	var st fileState
	if err := json.Unmarshal(b, &st); err != nil {
		return s, err
	}
	for _, m := range st.Marks {
		if ValidID(m.EpisodeID) && m.PositionMS >= 0 && m.DurationMS >= 0 {
			s.marks[m.EpisodeID] = m
		}
	}
	s.trimLocked()
	return s, nil
}

// List returns every mark, the most recent first.
func (s *Store) List() []Mark {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Mark, 0, len(s.marks))
	for _, m := range s.marks {
		out = append(out, m)
	}
	sortNewest(out)
	return out
}

// Get returns the mark of one episode.
func (s *Store) Get(id string) (Mark, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.marks[id]
	return m, ok
}

// SetPlayed marks an episode played, or unplayed: then it starts over from
// the beginning. Either way the mark overrides Deezer's bookmark.
func (s *Store) SetPlayed(id string, played bool) error {
	if !ValidID(id) {
		return ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.marks[id]
	m.EpisodeID, m.Played, m.Override, m.UpdatedAt = id, played, true, s.now().UnixMilli()
	if !played {
		m.PositionMS = 0
	}
	return s.putLocked(m, true)
}

// Record notes that the engine is at positionMS in an episode of durationMS
// (0 when unknown). Reaching the end (Listened) marks it played. A small step
// forward is written to disk later, with the next bigger change or Flush.
func (s *Store) Record(id string, positionMS, durationMS int64) error {
	if !ValidID(id) {
		return ErrInvalid
	}
	if positionMS < 0 {
		positionMS = 0
	}
	if durationMS < 0 {
		durationMS = 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, had := s.marks[id]
	m := prev
	m.EpisodeID, m.PositionMS, m.UpdatedAt = id, positionMS, s.now().UnixMilli()
	if durationMS > 0 {
		m.DurationMS = durationMS
	}
	m.Played = prev.Played || Listened(positionMS, m.DurationMS)
	step := positionMS - prev.PositionMS
	if step < 0 {
		step = -step
	}
	save := !had || m.Played != prev.Played || m.DurationMS != prev.DurationMS || step >= saveStepMS
	return s.putLocked(m, save)
}

// Flush writes a change that is only in memory.
func (s *Store) Flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.dirty {
		return nil
	}
	return s.saveLocked()
}

// putLocked stores m; with save it is written now, otherwise later. A failed
// write keeps the change in memory and is retried with the next one.
func (s *Store) putLocked(m Mark, save bool) error {
	old, had := s.marks[m.EpisodeID]
	if !had || old.Played != m.Played || old.Override != m.Override || (old.PositionMS > 0) != (m.PositionMS > 0) {
		s.standing++
	}
	s.marks[m.EpisodeID] = m
	s.trimLocked()
	s.dirty = true
	if !save {
		return nil
	}
	return s.saveLocked()
}

func (s *Store) trimLocked() {
	over := len(s.marks) - MaxEntries
	if over <= 0 {
		return
	}
	all := make([]Mark, 0, len(s.marks))
	for _, m := range s.marks {
		all = append(all, m)
	}
	sortNewest(all)
	for _, m := range all[len(all)-over:] {
		delete(s.marks, m.EpisodeID)
	}
}

func sortNewest(ms []Mark) {
	sort.Slice(ms, func(i, j int) bool {
		if ms[i].UpdatedAt != ms[j].UpdatedAt {
			return ms[i].UpdatedAt > ms[j].UpdatedAt
		}
		return ms[i].EpisodeID < ms[j].EpisodeID
	})
}

// saveLocked writes the marks atomically: a temp file in the same directory
// (0600), synced, then renamed over the target.
func (s *Store) saveLocked() error {
	if s.path == "" {
		s.dirty = false
		return nil
	}
	all := make([]Mark, 0, len(s.marks))
	for _, m := range s.marks {
		all = append(all, m)
	}
	sortNewest(all)
	b, err := json.Marshal(fileState{Version: 1, Marks: all})
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(s.path)+".tmp*") // created 0600
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(append(b, '\n'))
	if werr == nil {
		werr = tmp.Sync()
	}
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(name, s.path)
	}
	if werr != nil {
		_ = os.Remove(name)
		return werr
	}
	s.dirty = false
	return nil
}

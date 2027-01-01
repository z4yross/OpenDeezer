// Package flowmix holds the varied Flow: named mixes of "lanes" (the
// listener's own Flow, the Flow of a Deezer Family profile, radios seeded from
// artists and tracks) that the engine interleaves into one endless queue.
//
// The package holds the saved mixes (Store, one JSON file per Deezer user,
// written atomically), the style labels of the Family profiles, the seeds a
// taste import suggested, and the interleaving (Mixer). Fetching the lanes is
// the engine's business.
package flowmix

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// LaneKind says where a lane's tracks come from.
type LaneKind string

const (
	// KindFlow is the listener's own Flow (radio.getUserRadio).
	KindFlow LaneKind = "flow"
	// KindProfile is the Flow of a Deezer Family profile of the same plan.
	KindProfile LaneKind = "profile"
	// KindSeeds plays radios seeded from artists (smart radio) and tracks
	// (track mix), one seed after the other.
	KindSeeds LaneKind = "seeds"
)

// Limits. A mix is small by nature; the caps keep the file and every response
// bounded whatever a client sends.
const (
	MaxMixes      = 50
	MaxLanes      = 100 // a technical ceiling only, not a design limit
	MaxSeeds      = 50  // per lane, artists and tracks together
	MaxNameLen    = 80
	MaxLabelLen   = 40
	MaxWeight     = 10
	MaxProfiles   = 32
	maxIDLen      = 64
	maxImportLane = 12
)

var (
	// ErrInvalid: a mix that breaks one of the rules of Validate.
	ErrInvalid = errors.New("invalid mix")
	// ErrFull: MaxMixes mixes are saved already.
	ErrFull = errors.New("too many mixes")
	// ErrNotFound: no mix with that id.
	ErrNotFound = errors.New("no such mix")
)

// Seed is one artist or track a seeds lane starts radios from.
type Seed struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Lane is one source of a mix.
type Lane struct {
	// ID tells the lanes of one mix apart ("l1", "l2", ...). Assigned when
	// missing.
	ID   string   `json:"id"`
	Kind LaneKind `json:"kind"`
	// Label is what the queue shows as "from <label>".
	Label string `json:"label"`
	// ProfileID is the Deezer user id of a profile lane.
	ProfileID string `json:"profileId,omitempty"`
	// Artists and Tracks are the seeds of a seeds lane.
	Artists []Seed `json:"artists,omitempty"`
	Tracks  []Seed `json:"tracks,omitempty"`
	// Weight is the lane's share of the mix, 1..MaxWeight. 0 (absent)
	// counts as 1: every lane plays as often as the others.
	Weight int `json:"weight,omitempty"`
}

// EffectiveWeight is Weight with the default applied.
func (l Lane) EffectiveWeight() int {
	if l.Weight <= 0 {
		return 1
	}
	return l.Weight
}

// Mix is one saved varied Flow.
type Mix struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Lanes []Lane `json:"lanes"`
	// Learn false: playing this mix is not reported to Deezer and not
	// written to the local history, like private mode.
	Learn bool `json:"learn"`
	// Mode is how familiar the mix plays (see Mode). Stored "" for
	// ModeDiscover, so mixes saved before modes existed read the same.
	Mode      Mode      `json:"mode,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// ProfileStyle is the listener's label for a Family profile ("Techno"), by
// profile id. Hidden profiles are never offered as a lane and never played.
type ProfileStyle struct {
	ID string `json:"id"`
	// Name is the profile's name when the style was stored (for reading the
	// file; matching is by id).
	Name   string `json:"name"`
	Label  string `json:"label"`
	Hidden bool   `json:"hidden"`
	// Suggest: the profile is part of the suggested first mix.
	Suggest bool `json:"suggest,omitempty"`
}

// Import is what the last taste import suggested: seeds lanes grouped by
// genre, ready to be added to a mix.
type Import struct {
	Source    string    `json:"source"` // "spotify"
	At        time.Time `json:"at"`
	Lanes     []Lane    `json:"lanes"`
	Artists   int       `json:"artists"`   // artists matched on Deezer
	Tracks    int       `json:"tracks"`    // tracks matched on Deezer
	Unmatched int       `json:"unmatched"` // items that matched nothing
}

// fileState is the on-disk form.
type fileState struct {
	Version  int            `json:"version"`
	Mixes    []Mix          `json:"mixes"`
	Profiles []ProfileStyle `json:"profiles"`
	Import   *Import        `json:"import,omitempty"`
}

// Store is the mixes of one Deezer user. All methods are safe for concurrent
// use. A change that cannot be saved is undone and reported.
type Store struct {
	mu      sync.Mutex
	path    string // "" keeps everything in memory only
	st      fileState
	version uint64
	now     func() time.Time
}

// FileName is the file a user's mixes are stored in, inside the config
// directory. ok is false when userID cannot be part of a file name.
func FileName(userID string) (name string, ok bool) {
	if !validID(userID) {
		return "", false
	}
	return "flowmixes-" + userID + ".json", true
}

// Open loads the mixes stored at path. A missing file is an empty store. A
// file that cannot be read or parsed is an empty store too and err says why;
// the file is left alone until the next change overwrites it. Entries that
// break the rules are dropped. An empty path keeps the store in memory.
func Open(path string) (*Store, error) {
	s := &Store{path: path, now: time.Now, version: uint64(time.Now().UnixMilli())}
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
	seen := map[string]bool{}
	for _, m := range st.Mixes {
		if err := Validate(&m); err != nil || !validID(m.ID) || seen[m.ID] || len(s.st.Mixes) >= MaxMixes {
			continue
		}
		seen[m.ID] = true
		s.st.Mixes = append(s.st.Mixes, m)
	}
	pseen := map[string]bool{}
	for _, p := range st.Profiles {
		if !validProfileID(p.ID) || pseen[p.ID] || len(s.st.Profiles) >= MaxProfiles {
			continue
		}
		pseen[p.ID] = true
		p.Name = cleanText(p.Name, MaxLabelLen)
		p.Label = cleanText(p.Label, MaxLabelLen)
		s.st.Profiles = append(s.st.Profiles, p)
	}
	if st.Import != nil {
		imp := *st.Import
		imp.Lanes = cleanImportLanes(imp.Lanes)
		s.st.Import = &imp
	}
	return s, nil
}

// SetClock replaces the store's clock (tests).
func (s *Store) SetClock(now func() time.Time) {
	s.mu.Lock()
	s.now = now
	s.mu.Unlock()
}

// Version changes whenever anything in the store changes.
func (s *Store) Version() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.version
}

// List returns the mixes, oldest first.
func (s *Store) List() []Mix {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneMixes(s.st.Mixes)
}

// Get returns one mix.
func (s *Store) Get(id string) (Mix, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.find(id); i >= 0 {
		return cloneMix(s.st.Mixes[i]), true
	}
	return Mix{}, false
}

// Create validates m, gives it a new id and saves it.
func (s *Store) Create(m Mix) (Mix, error) {
	if err := Validate(&m); err != nil {
		return Mix{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.st.Mixes) >= MaxMixes {
		return Mix{}, ErrFull
	}
	m.ID = newID()
	m.CreatedAt = s.now().UTC()
	m.UpdatedAt = m.CreatedAt
	next := append(cloneMixes(s.st.Mixes), m)
	if err := s.commit(func(st *fileState) { st.Mixes = next }); err != nil {
		return Mix{}, err
	}
	return cloneMix(m), nil
}

// Update replaces the mix with that id (its id and creation time stay).
func (s *Store) Update(id string, m Mix) (Mix, error) {
	if err := Validate(&m); err != nil {
		return Mix{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.find(id)
	if i < 0 {
		return Mix{}, ErrNotFound
	}
	next := cloneMixes(s.st.Mixes)
	m.ID, m.CreatedAt, m.UpdatedAt = id, next[i].CreatedAt, s.now().UTC()
	next[i] = m
	if err := s.commit(func(st *fileState) { st.Mixes = next }); err != nil {
		return Mix{}, err
	}
	return cloneMix(m), nil
}

// SetMode changes the mode of the mix with that id and nothing else. before
// is the mode it had.
func (s *Store) SetMode(id string, mode Mode) (saved Mix, before Mode, err error) {
	mode, ok := ParseMode(string(mode))
	if !ok {
		return Mix{}, "", fmt.Errorf("%w: mode is comfy or discover", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.find(id)
	if i < 0 {
		return Mix{}, "", ErrNotFound
	}
	next := cloneMixes(s.st.Mixes)
	before = next[i].EffectiveMode()
	if before == mode {
		return cloneMix(next[i]), before, nil
	}
	next[i].Mode, next[i].UpdatedAt = mode.stored(), s.now().UTC()
	if err := s.commit(func(st *fileState) { st.Mixes = next }); err != nil {
		return Mix{}, "", err
	}
	return cloneMix(next[i]), before, nil
}

// Delete removes the mix with that id.
func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.find(id)
	if i < 0 {
		return ErrNotFound
	}
	next := cloneMixes(s.st.Mixes)
	next = append(next[:i], next[i+1:]...)
	return s.commit(func(st *fileState) { st.Mixes = next })
}

// Profiles returns the stored profile styles.
func (s *Store) Profiles() []ProfileStyle {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]ProfileStyle(nil), s.st.Profiles...)
}

// SetProfileStyle stores the label and the hidden switch of one profile.
func (s *Store) SetProfileStyle(p ProfileStyle) (ProfileStyle, error) {
	if !validProfileID(p.ID) {
		return ProfileStyle{}, fmt.Errorf("%w: profile id", ErrInvalid)
	}
	p.Name = cleanText(p.Name, MaxLabelLen)
	p.Label = cleanText(p.Label, MaxLabelLen)
	s.mu.Lock()
	defer s.mu.Unlock()
	next := append([]ProfileStyle(nil), s.st.Profiles...)
	found := false
	for i := range next {
		if next[i].ID == p.ID {
			next[i], found = p, true
		}
	}
	if !found {
		if len(next) >= MaxProfiles {
			return ProfileStyle{}, fmt.Errorf("%w: too many profiles", ErrInvalid)
		}
		next = append(next, p)
	}
	if err := s.commit(func(st *fileState) { st.Profiles = next }); err != nil {
		return ProfileStyle{}, err
	}
	return p, nil
}

// Import returns the last taste import, or nil.
func (s *Store) Import() *Import {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.st.Import == nil {
		return nil
	}
	imp := *s.st.Import
	imp.Lanes = cloneLanes(imp.Lanes)
	return &imp
}

// SetImport stores the result of a taste import, replacing the last one.
func (s *Store) SetImport(imp Import) error {
	imp.Lanes = cleanImportLanes(imp.Lanes)
	if imp.At.IsZero() {
		imp.At = s.now().UTC()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commit(func(st *fileState) { st.Import = &imp })
}

func (s *Store) find(id string) int {
	for i, m := range s.st.Mixes {
		if m.ID == id {
			return i
		}
	}
	return -1
}

// commit applies change to a copy of the state, saves it, and keeps it only
// when the save worked. Callers hold mu.
func (s *Store) commit(change func(st *fileState)) error {
	prev := s.st
	next := s.st
	change(&next)
	s.st = next
	if err := s.saveLocked(); err != nil {
		s.st = prev
		return err
	}
	s.version++
	return nil
}

func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}
	st := s.st
	st.Version = 1
	if st.Mixes == nil {
		st.Mixes = []Mix{}
	}
	if st.Profiles == nil {
		st.Profiles = []ProfileStyle{}
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(s.path, append(b, '\n'))
}

// writeAtomic writes b to path through a temporary file renamed over it, so
// a reader never sees half a file. The file is created 0600.
func writeAtomic(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp*") // created 0600
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(b)
	if werr == nil {
		werr = tmp.Sync()
	}
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(name, path)
	}
	if werr != nil {
		_ = os.Remove(name)
	}
	return werr
}

// Validate checks m and normalises it in place: names trimmed, empty labels
// defaulted, lane ids assigned, weights clamped to the default. It returns an
// error wrapping ErrInvalid on the first rule broken.
func Validate(m *Mix) error {
	m.Name = cleanText(m.Name, MaxNameLen)
	if m.Name == "" {
		return fmt.Errorf("%w: a name is required", ErrInvalid)
	}
	mode, ok := ParseMode(string(m.Mode))
	if !ok {
		return fmt.Errorf("%w: mode is comfy or discover", ErrInvalid)
	}
	m.Mode = mode.stored()
	if len(m.Lanes) == 0 || len(m.Lanes) > MaxLanes {
		return fmt.Errorf("%w: a mix has 1 to %d lanes", ErrInvalid, MaxLanes)
	}
	lanes := make([]Lane, len(m.Lanes))
	ids := map[string]bool{}
	profiles := map[string]bool{}
	flows := 0
	for i, l := range m.Lanes {
		l.Label = cleanText(l.Label, MaxLabelLen)
		if l.Weight < 0 || l.Weight > MaxWeight {
			return fmt.Errorf("%w: weight must be between 1 and %d", ErrInvalid, MaxWeight)
		}
		switch l.Kind {
		case KindFlow:
			if flows++; flows > 1 {
				return fmt.Errorf("%w: your Flow can be one lane only", ErrInvalid)
			}
			l.ProfileID, l.Artists, l.Tracks = "", nil, nil
			if l.Label == "" {
				l.Label = "My Flow"
			}
		case KindProfile:
			if !validProfileID(l.ProfileID) {
				return fmt.Errorf("%w: a profile lane needs a profile id", ErrInvalid)
			}
			if profiles[l.ProfileID] {
				return fmt.Errorf("%w: a profile can be one lane only", ErrInvalid)
			}
			profiles[l.ProfileID] = true
			l.Artists, l.Tracks = nil, nil
			if l.Label == "" {
				l.Label = "Profile"
			}
		case KindSeeds:
			l.ProfileID = ""
			var err error
			if l.Artists, err = cleanSeeds(l.Artists); err != nil {
				return err
			}
			if l.Tracks, err = cleanSeeds(l.Tracks); err != nil {
				return err
			}
			n := len(l.Artists) + len(l.Tracks)
			if n == 0 || n > MaxSeeds {
				return fmt.Errorf("%w: a seeds lane has 1 to %d seeds", ErrInvalid, MaxSeeds)
			}
			if l.Label == "" {
				l.Label = "Seeds"
			}
		default:
			return fmt.Errorf("%w: unknown lane kind", ErrInvalid)
		}
		l.ID = strings.TrimSpace(l.ID)
		if !validID(l.ID) || ids[l.ID] {
			l.ID = ""
		}
		if l.ID != "" {
			ids[l.ID] = true
		}
		lanes[i] = l
	}
	for i := range lanes { // ids for the lanes that had none (or a bad one)
		for n := 1; lanes[i].ID == ""; n++ {
			if id := "l" + strconv.Itoa(n); !ids[id] {
				lanes[i].ID, ids[id] = id, true
			}
		}
	}
	m.Lanes = lanes
	return nil
}

func cleanSeeds(in []Seed) ([]Seed, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make([]Seed, 0, len(in))
	seen := map[string]bool{}
	for _, s := range in {
		s.ID = strings.TrimSpace(s.ID)
		if !validID(s.ID) {
			return nil, fmt.Errorf("%w: seed id", ErrInvalid)
		}
		if seen[s.ID] {
			continue
		}
		seen[s.ID] = true
		s.Name = cleanText(s.Name, MaxNameLen)
		out = append(out, s)
	}
	return out, nil
}

// cleanImportLanes keeps the seeds lanes of an import that pass Validate.
func cleanImportLanes(in []Lane) []Lane {
	out := make([]Lane, 0, len(in))
	for _, l := range in {
		if l.Kind != KindSeeds || len(out) >= maxImportLane {
			continue
		}
		m := Mix{Name: "import", Lanes: []Lane{l}}
		if Validate(&m) == nil {
			l = m.Lanes[0]
			l.ID = "s" + strconv.Itoa(len(out)+1)
			out = append(out, l)
		}
	}
	return out
}

// validID accepts Deezer ids and the ids this package makes: letters,
// digits, '_' and a leading '-'.
func validID(id string) bool {
	if id == "" || len(id) > maxIDLen {
		return false
	}
	for i, c := range id {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_':
		case c == '-' && i == 0 && len(id) > 1:
		default:
			return false
		}
	}
	return true
}

// validProfileID is a plain numeric Deezer user id.
func validProfileID(id string) bool {
	if id == "" || id == "0" || len(id) > 20 {
		return false
	}
	_, err := strconv.ParseUint(id, 10, 64)
	return err == nil
}

// ValidProfileID reports whether id can name a Family profile.
func ValidProfileID(id string) bool { return validProfileID(id) }

// cleanText trims s, drops control characters and bounds its length.
func cleanText(s string, max int) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s))
	if r := []rune(s); len(r) > max {
		s = strings.TrimSpace(string(r[:max]))
	}
	return s
}

func newID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "m" + hex.EncodeToString(b[:])
}

func cloneLanes(in []Lane) []Lane {
	out := make([]Lane, len(in))
	for i, l := range in {
		l.Artists = append([]Seed(nil), l.Artists...)
		l.Tracks = append([]Seed(nil), l.Tracks...)
		out[i] = l
	}
	return out
}

func cloneMix(m Mix) Mix {
	m.Lanes = cloneLanes(m.Lanes)
	return m
}

func cloneMixes(in []Mix) []Mix {
	out := make([]Mix, len(in))
	for i, m := range in {
		out[i] = cloneMix(m)
	}
	return out
}

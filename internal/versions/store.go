package versions

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/blocklist"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

// Mode is what an entry asks for.
type Mode string

const (
	// ModePrefer: the song's other recordings (by the artists the entry
	// names, or sharing a songwriter with it) are replaced by PreferID.
	ModePrefer Mode = "prefer"
	// ModeNoCovers: recordings of the song by other artists (sharing a
	// songwriter with it) are dropped. The artists the entry names, and a
	// songwriter's own recordings, still play.
	ModeNoCovers Mode = "noCovers"
)

// Valid reports whether m is one of the two modes.
func (m Mode) Valid() bool { return m == ModePrefer || m == ModeNoCovers }

// Limits. The caps keep the file and every response bounded.
const (
	MaxEntries    = 1000
	MaxNameLen    = 200
	maxIDLen      = 64
	maxArtistIDs  = 8
	maxComposers  = 24
	entryIDLength = 16
)

var (
	// ErrInvalid: unknown mode, missing song, or a malformed id.
	ErrInvalid = errors.New("invalid versions entry")
	// ErrFull: the list holds MaxEntries entries.
	ErrFull = errors.New("the versions list is full")
	// ErrNotFound: no entry with that id.
	ErrNotFound = errors.New("no such versions entry")
)

// Entry is the preference for one song.
type Entry struct {
	ID string `json:"id"`
	// SongKey is the song's normalised title (SongKey); Title the one shown.
	SongKey string `json:"songKey"`
	Title   string `json:"title"`
	Mode    Mode   `json:"mode"`
	// PreferID is the recording to play (ModePrefer).
	PreferID string `json:"preferId,omitempty"`
	// ArtistIDs are the main artists the entry links to the song: the
	// artist of the track it was made on and of the preferred recording.
	// They link recordings when there are no songwriters to compare.
	ArtistIDs []string `json:"artistIds,omitempty"`
	// Composers are the song's songwriters, normalised (Names). Empty when
	// Deezer filed none: covers are then not recognised.
	Composers []string  `json:"composers,omitempty"`
	Enabled   bool      `json:"enabled"`
	AddedAt   time.Time `json:"addedAt"`
	// Subtitle is the line under the title (the preferred recording's
	// artist and version) and Image its cover. Both may be empty.
	Subtitle string `json:"subtitle,omitempty"`
	Image    string `json:"image,omitempty"`
}

// Store is the list of one Deezer user. Safe for concurrent use. A change
// that cannot be saved is undone and reported.
type Store struct {
	mu      sync.Mutex
	path    string // "" keeps the list in memory only
	entries []Entry
	version uint64
	now     func() time.Time
}

type fileState struct {
	Version int     `json:"version"`
	Entries []Entry `json:"entries"`
}

// FileName is the file a user's list is stored in, inside the config
// directory. ok is false when userID cannot be part of a file name.
func FileName(userID string) (name string, ok bool) {
	if !validID(userID) {
		return "", false
	}
	return "versions-" + userID + ".json", true
}

// Open loads the list stored at path. A missing file is an empty list; a file
// that cannot be read or parsed is an empty list too and err says why (the
// file is left alone until the next change). An empty path keeps the list in
// memory.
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
	for _, e := range st.Entries {
		e, ok := clean(e)
		if !ok || seen[e.ID] || len(s.entries) >= MaxEntries {
			continue
		}
		seen[e.ID] = true
		s.entries = append(s.entries, e)
	}
	return s, nil
}

// clean bounds an entry read from disk or built by the engine, and reports
// whether it is usable.
func clean(e Entry) (Entry, bool) {
	e.SongKey = SongKey(e.SongKey)
	if !validID(e.ID) || !e.Mode.Valid() || e.SongKey == "" {
		return e, false
	}
	if e.Mode == ModePrefer && !validID(e.PreferID) {
		return e, false
	}
	if e.Mode == ModeNoCovers {
		e.PreferID = ""
	}
	e.Title = cleanName(e.Title, e.SongKey)
	e.Subtitle = cleanName(e.Subtitle, "")
	e.Image = blocklist.CleanImage(e.Image)
	ids := e.ArtistIDs[:0:0]
	for _, id := range e.ArtistIDs {
		if validID(id) && id != "0" && len(ids) < maxArtistIDs && !contains(ids, id) {
			ids = append(ids, id)
		}
	}
	e.ArtistIDs = ids
	e.Composers = Names(e.Composers)
	if len(e.Composers) > maxComposers {
		e.Composers = e.Composers[:maxComposers]
	}
	return e, true
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// validID accepts Deezer ids and entry ids: digits, letters and "_",
// optionally a leading "-". Same rule as the HTTP layer.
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

// ValidID reports whether id can name an entry or a track.
func ValidID(id string) bool { return validID(id) }

func cleanName(name, fallback string) string {
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, name))
	if r := []rune(name); len(r) > MaxNameLen {
		name = string(r[:MaxNameLen])
	}
	if name == "" {
		return fallback
	}
	return name
}

func newID() string {
	b := make([]byte, entryIDLength/2)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// saveLocked writes the list atomically: a temp file in the same directory
// (0600), synced, then renamed over the target.
func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}
	b, err := json.MarshalIndent(fileState{Version: 1, Entries: s.entries}, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(s.path)+".tmp*")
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
	}
	return werr
}

func (s *Store) commit(next []Entry) error {
	prev := s.entries
	s.entries = next
	if err := s.saveLocked(); err != nil {
		s.entries = prev
		return err
	}
	s.version++
	return nil
}

func (s *Store) find(id string) int {
	for i, e := range s.entries {
		if e.ID == id {
			return i
		}
	}
	return -1
}

// List returns a copy of the entries, oldest first.
func (s *Store) List() []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Entry{}, s.entries...)
}

// Version changes with every change of the list.
func (s *Store) Version() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.version
}

// Put stores the preference for a song, switched on. An entry for the same
// song (same key, and an artist or a songwriter in common) is replaced: it
// keeps its id and added time. The id of e is ignored.
func (s *Store) Put(e Entry) (Entry, error) {
	e.ID = newID()
	e, ok := clean(e)
	if !ok {
		return Entry{}, ErrInvalid
	}
	e.Enabled = true
	s.mu.Lock()
	defer s.mu.Unlock()
	next := append([]Entry{}, s.entries...)
	i := -1
	for j, old := range next {
		if old.SongKey == e.SongKey && sameSong(old, e) {
			i = j
			break
		}
	}
	if i < 0 {
		if len(next) >= MaxEntries {
			return Entry{}, ErrFull
		}
		e.AddedAt = s.now().UTC()
		next = append(next, e)
		i = len(next) - 1
	} else {
		e.ID, e.AddedAt = next[i].ID, next[i].AddedAt
		next[i] = e
	}
	if err := s.commit(next); err != nil {
		return Entry{}, err
	}
	return next[i], nil
}

// sameSong reports that two entries of one key are about the same song.
func sameSong(a, b Entry) bool {
	if shares(a.Composers, b.Composers) {
		return true
	}
	for _, id := range a.ArtistIDs {
		if contains(b.ArtistIDs, id) {
			return true
		}
	}
	return a.PreferID != "" && (a.PreferID == b.PreferID)
}

// Remove deletes an entry: any version of the song plays again.
func (s *Store) Remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.find(id)
	if i < 0 {
		return ErrNotFound
	}
	next := append([]Entry{}, s.entries[:i]...)
	return s.commit(append(next, s.entries[i+1:]...))
}

// SetEnabled switches one entry on or off and returns it.
func (s *Store) SetEnabled(id string, on bool) (Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.find(id)
	if i < 0 {
		return Entry{}, ErrNotFound
	}
	if s.entries[i].Enabled == on {
		return s.entries[i], nil
	}
	next := append([]Entry{}, s.entries...)
	next[i].Enabled = on
	if err := s.commit(next); err != nil {
		return Entry{}, err
	}
	return next[i], nil
}

// For returns the entry about the track's song, switched on or not.
func (s *Store) For(t deezer.Track) (Entry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.entries {
		if e.About(t) {
			return e, true
		}
	}
	return Entry{}, false
}

// Rules returns the entries in force.
func (s *Store) Rules() Rules {
	s.mu.Lock()
	defer s.mu.Unlock()
	return RulesFor(s.entries...)
}

// Rules is a snapshot of the entries in force. The zero value does nothing.
type Rules []Entry

// RulesFor keeps the enabled entries among es.
func RulesFor(es ...Entry) Rules {
	var r Rules
	for _, e := range es {
		if e.Enabled {
			r = append(r, e)
		}
	}
	return r
}

// mainID is the id of the track's main artist, "" when unknown.
func mainID(t deezer.Track) string {
	if id := mainArtist(t).ID; id != "0" {
		return id
	}
	return ""
}

// About reports that t is a recording of the entry's song: the same key,
// and the preferred recording itself, a recording by an artist the entry
// names, or one sharing a songwriter with it. A generic title ("Intro") is
// linked by songwriters only.
func (e Entry) About(t deezer.Track) bool {
	if t.ID == "" || SongKey(t.Name) != e.SongKey {
		return false
	}
	if t.ID == e.PreferID || shares(Names(t.Composers), e.Composers) {
		return true
	}
	id := mainID(t)
	return id != "" && !Generic(e.SongKey) && contains(e.ArtistIDs, id)
}

// Action is what the rules do with a track.
type Action int

const (
	Keep Action = iota
	// Swap: replace the track by the entry's PreferID.
	Swap
	// Drop: leave the track out.
	Drop
)

// Decide says what to do with a recommended track, and by which entry.
func (r Rules) Decide(t deezer.Track) (Action, Entry) {
	for _, e := range r {
		if !e.About(t) {
			continue
		}
		switch e.Mode {
		case ModePrefer:
			if t.ID == e.PreferID {
				return Keep, e
			}
			return Swap, e
		case ModeNoCovers:
			if id := mainID(t); (id != "" && contains(e.ArtistIDs, id)) || WritesOwn(t) {
				return Keep, e
			}
			// About matched by songwriters here: another artist's recording.
			return Drop, e
		}
	}
	return Keep, Entry{}
}

// NewEntry builds the entry for src's song: with ModePrefer, pref is the
// recording to play (src itself for "prefer this version"). The artists of
// both are linked to the song, and their songwriters, when known, make the
// song's.
//
// With ModeNoCovers, pref is empty (or src) when src is an original: src's
// artist is kept. A pref other than src says src is a cover and pref the
// songwriters' own recording: pref's artist is kept and src's is not
// linked, so src itself is one of the covers the entry drops.
func NewEntry(mode Mode, src, pref deezer.Track) (Entry, error) {
	key := SongKey(src.Name)
	if !mode.Valid() || key == "" || src.ID == "" {
		return Entry{}, ErrInvalid
	}
	e := Entry{Mode: mode, SongKey: key, Title: BaseTitle(src.Name)}
	shown := src
	if mode == ModeNoCovers && pref.ID != "" && pref.ID != src.ID {
		if SongKey(pref.Name) != key {
			return Entry{}, ErrInvalid
		}
		e.Composers = Names(append(append([]string{}, pref.Composers...), src.Composers...))
		if id := mainID(pref); id != "" {
			e.ArtistIDs = []string{id}
		}
		e.Subtitle, e.Image = pref.ArtistLine(), pref.ArtworkURL
		return e, nil
	}
	if mode == ModePrefer {
		if pref.ID == "" || SongKey(pref.Name) != key {
			return Entry{}, ErrInvalid
		}
		e.PreferID, shown = pref.ID, pref
		e.Composers = append(e.Composers, pref.Composers...)
		if id := mainID(pref); id != "" {
			e.ArtistIDs = append(e.ArtistIDs, id)
		}
	}
	e.Composers = append(e.Composers, src.Composers...)
	if id := mainID(src); id != "" {
		e.ArtistIDs = append(e.ArtistIDs, id)
	}
	e.Composers = Names(e.Composers)
	e.Title = BaseTitle(shown.Name)
	e.Subtitle = shown.ArtistLine()
	if label := strings.TrimSpace(shown.Version); label != "" {
		e.Subtitle += " · " + strings.Trim(label, "()[] ")
	} else if _, l := split(shown.Name); l != "" {
		e.Subtitle += " · " + l
	}
	e.Image = shown.ArtworkURL
	return e, nil
}

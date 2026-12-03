// Package blocklist is OpenDeezer's own "not for me" list: tracks, artists and
// genres the listener does not want Flow and the mixes to send. It is local to
// this app and never written to the Deezer account (Deezer's own dislike/ban
// API is a different, account-wide thing).
//
// An entry can be switched off and on again without being lost: "enabled"
// means the block is in force. A genre that is only out of favour today is
// disabled later instead of removed.
//
// The package holds the list (Store, one JSON file per Deezer user, written
// atomically), the matching (Rules, Filter) and a bounded album-genre cache
// (GenreCache). Where the list applies is the engine's business.
package blocklist

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

// Kind says what an entry blocks.
type Kind string

const (
	KindTrack  Kind = "track"
	KindArtist Kind = "artist"
	KindGenre  Kind = "genre"
)

// Valid reports whether k is one of the three kinds.
func (k Kind) Valid() bool { return k == KindTrack || k == KindArtist || k == KindGenre }

// Limits. A list is small by nature; the caps keep the file and every
// response bounded whatever a client sends.
const (
	MaxEntries  = 2000
	MaxNameLen  = 200
	MaxImageLen = 512
	maxIDLen    = 64
)

var (
	// ErrInvalid: unknown kind, or a missing or malformed id.
	ErrInvalid = errors.New("invalid blocklist entry")
	// ErrFull: the list holds MaxEntries entries.
	ErrFull = errors.New("the blocklist is full")
	// ErrNotFound: no entry with that kind and id.
	ErrNotFound = errors.New("no such blocklist entry")
)

// Entry is one blocked track, artist or genre.
type Entry struct {
	Kind Kind   `json:"kind"`
	ID   string `json:"id"`
	// Name is what to show: the track title, the artist or the genre name.
	Name string `json:"name"`
	// Enabled: the block is in force. A disabled entry is kept and ignored.
	Enabled bool      `json:"enabled"`
	AddedAt time.Time `json:"addedAt"`
	// Subtitle is the line under the name: a track's artist. Image is the
	// artwork URL: the album cover of a track, the picture of an artist or of
	// a genre. Both may be empty (a list written before they existed, or a
	// lookup that found nothing); see Art.
	Subtitle string `json:"subtitle,omitempty"`
	Image    string `json:"image,omitempty"`
	// ArtDone: the artwork was stored or looked up once, so nothing is to be
	// filled in later even if Image is empty.
	ArtDone bool `json:"artDone,omitempty"`
}

// Art is the artwork of an entry. Image is kept only when it is an https URL
// on Deezer's image hosts (see CleanImage).
type Art struct {
	Subtitle string
	Image    string
}

// NeedsArt reports that the entry has no artwork yet and none was looked up.
func (e Entry) NeedsArt() bool { return e.Image == "" && !e.ArtDone }

// Store is the list of one Deezer user. All methods are safe for concurrent
// use. A change that cannot be saved is undone and reported.
type Store struct {
	mu      sync.Mutex
	path    string // "" keeps the list in memory only
	entries []Entry
	version uint64
	now     func() time.Time
}

// fileState is the on-disk form.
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
	return "blocklist-" + userID + ".json", true
}

// Open loads the list stored at path. A missing file is an empty list. A file
// that cannot be read or parsed is an empty list too and err says why; the
// file is left alone until the next change overwrites it. An empty path keeps
// the list in memory.
func Open(path string) (*Store, error) {
	// The version starts at the clock so that a client that remembers a
	// version from before a restart does not take the new list for the old.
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
		e.Name = cleanName(e.Name, e.ID)
		e.Subtitle = cleanName(e.Subtitle, "")
		e.Image = CleanImage(e.Image)
		if !e.Kind.Valid() || !validID(e.ID) || seen[key(e.Kind, e.ID)] || len(s.entries) >= MaxEntries {
			continue
		}
		seen[key(e.Kind, e.ID)] = true
		s.entries = append(s.entries, e)
	}
	return s, nil
}

func key(k Kind, id string) string { return string(k) + ":" + id }

// validID accepts Deezer ids: digits, optionally negative (user uploads), and
// the alphanumerics some catalogue ids use. Same rule as the HTTP layer.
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

// cleanName trims a display name, drops control characters and bounds its
// length. An empty name falls back to the id so a row always has a label.
func cleanName(name, id string) string {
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
		return id
	}
	return name
}

// CleanImage returns u when it is an https URL on Deezer's image hosts
// (*.dzcdn.net, *.deezer.com) of a reasonable length, and "" otherwise. An
// image URL ends up in an <img src>; nothing else is let through.
func CleanImage(u string) string {
	u = strings.TrimSpace(u)
	if u == "" || len(u) > MaxImageLen {
		return ""
	}
	p, err := url.Parse(u)
	if err != nil || p.Scheme != "https" || p.User != nil || p.Port() != "" {
		return ""
	}
	host := strings.ToLower(p.Hostname())
	for _, base := range []string{"dzcdn.net", "deezer.com"} {
		if host == base || strings.HasSuffix(host, "."+base) {
			return p.String()
		}
	}
	return ""
}

// withArt sets the artwork of an entry from a: a non-empty subtitle replaces
// the one held, and an image (once cleaned) replaces the one held and marks
// the artwork done.
func withArt(e Entry, a Art) Entry {
	if sub := cleanName(a.Subtitle, ""); sub != "" {
		e.Subtitle = sub
	}
	if img := CleanImage(a.Image); img != "" {
		e.Image = img
		e.ArtDone = true
	}
	return e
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
	}
	return werr
}

// commit saves next as the list, or leaves the list as it was on failure.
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

func (s *Store) find(k Kind, id string) int {
	for i, e := range s.entries {
		if e.Kind == k && e.ID == id {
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

// Add blocks something. Adding what is already listed switches it back on
// and, when name is not empty, refreshes its name; its added time is kept.
func (s *Store) Add(k Kind, id, name string) (Entry, error) {
	return s.AddWithArt(k, id, name, Art{})
}

// AddWithArt is Add with the entry's artwork, as far as the caller knows it.
// What art leaves empty is kept as it was (and may be filled in later, see
// SetArt).
func (s *Store) AddWithArt(k Kind, id, name string, art Art) (Entry, error) {
	if !k.Valid() || !validID(id) {
		return Entry{}, ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := append([]Entry{}, s.entries...)
	i := s.find(k, id)
	if i < 0 {
		if len(next) >= MaxEntries {
			return Entry{}, ErrFull
		}
		next = append(next, Entry{Kind: k, ID: id, Name: cleanName(name, id), Enabled: true, AddedAt: s.now().UTC()})
		i = len(next) - 1
	} else {
		next[i].Enabled = true
		if strings.TrimSpace(name) != "" {
			next[i].Name = cleanName(name, id)
		}
	}
	next[i] = withArt(next[i], art)
	if err := s.commit(next); err != nil {
		return Entry{}, err
	}
	return next[i], nil
}

// Remove deletes an entry.
func (s *Store) Remove(k Kind, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.find(k, id)
	if i < 0 {
		return ErrNotFound
	}
	next := append([]Entry{}, s.entries[:i]...)
	return s.commit(append(next, s.entries[i+1:]...))
}

// SetEnabled switches one entry on or off and returns it.
func (s *Store) SetEnabled(k Kind, id string, on bool) (Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.find(k, id)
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

// SetAllEnabled switches every entry of a kind on or off; an empty kind means
// every entry. It returns the entries it changed.
func (s *Store) SetAllEnabled(k Kind, on bool) ([]Entry, error) {
	if k != "" && !k.Valid() {
		return nil, ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := append([]Entry{}, s.entries...)
	var changed []Entry
	for i := range next {
		if (k == "" || next[i].Kind == k) && next[i].Enabled != on {
			next[i].Enabled = on
			changed = append(changed, next[i])
		}
	}
	if len(changed) == 0 {
		return nil, nil
	}
	if err := s.commit(next); err != nil {
		return nil, err
	}
	return changed, nil
}

// ArtFill is the answer of an artwork lookup for one entry. An empty Art is
// an answer too (nothing to show): the entry is not looked up again either
// way. A lookup that failed is not an answer and gets no ArtFill.
type ArtFill struct {
	Kind Kind
	ID   string
	Art  Art
}

// SetArt stores artwork that was looked up after the entries were added, in
// one write. An entry that was removed meanwhile, or that has an image by
// now, is left alone. It returns how many entries changed.
func (s *Store) SetArt(fills []ArtFill) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := append([]Entry{}, s.entries...)
	changed := 0
	for _, f := range fills {
		i := s.find(f.Kind, f.ID)
		if i < 0 || !next[i].NeedsArt() {
			continue
		}
		next[i] = withArt(next[i], f.Art)
		next[i].ArtDone = true
		changed++
	}
	if changed == 0 {
		return 0, nil
	}
	if err := s.commit(next); err != nil {
		return 0, err
	}
	return changed, nil
}

// MissingArt returns the entries that have no artwork yet and were never
// looked up, at most n of them (n < 1: all), oldest first.
func (s *Store) MissingArt(n int) []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Entry
	for _, e := range s.entries {
		if e.NeedsArt() {
			out = append(out, e)
			if n > 0 && len(out) == n {
				break
			}
		}
	}
	return out
}

// Rules returns what is blocked right now: the enabled entries.
func (s *Store) Rules() Rules {
	s.mu.Lock()
	defer s.mu.Unlock()
	return RulesFor(s.entries...)
}

// Rules is a snapshot of blocked ids, by kind. The zero value blocks nothing.
type Rules struct {
	Tracks, Artists, Genres map[string]struct{}
}

// RulesFor builds the rules of the enabled entries among es.
func RulesFor(es ...Entry) Rules {
	var r Rules
	put := func(m *map[string]struct{}, id string) {
		if *m == nil {
			*m = map[string]struct{}{}
		}
		(*m)[id] = struct{}{}
	}
	for _, e := range es {
		if !e.Enabled {
			continue
		}
		switch e.Kind {
		case KindTrack:
			put(&r.Tracks, e.ID)
		case KindArtist:
			put(&r.Artists, e.ID)
		case KindGenre:
			put(&r.Genres, e.ID)
		}
	}
	return r
}

// Empty reports that nothing is blocked.
func (r Rules) Empty() bool { return len(r.Tracks)+len(r.Artists)+len(r.Genres) == 0 }

// NeedsGenres reports that at least one genre is blocked, so a track's genres
// are worth looking up.
func (r Rules) NeedsGenres() bool { return len(r.Genres) > 0 }

// Has reports whether the id of that kind is blocked.
func (r Rules) Has(k Kind, id string) bool {
	var m map[string]struct{}
	switch k {
	case KindTrack:
		m = r.Tracks
	case KindArtist:
		m = r.Artists
	case KindGenre:
		m = r.Genres
	}
	_, ok := m[id]
	return ok
}

// BlocksIdentity reports whether the track is blocked by its own id or by any
// of its credited artists (the main one and the featured ones). It needs no
// lookup.
func (r Rules) BlocksIdentity(t deezer.Track) bool {
	if _, ok := r.Tracks[t.ID]; ok {
		return true
	}
	if len(r.Artists) == 0 {
		return false
	}
	for _, a := range t.CreditedArtists() {
		if _, ok := r.Artists[a.ID]; ok {
			return true
		}
	}
	return false
}

// Blocks reports whether the track is blocked. genres are the genres of its
// album; nil (unknown) means the track is not judged by genre.
func (r Rules) Blocks(t deezer.Track, genres []deezer.Genre) bool {
	if r.BlocksIdentity(t) {
		return true
	}
	for _, g := range genres {
		if _, ok := r.Genres[g.ID]; ok {
			return true
		}
	}
	return false
}

// Filter returns the tracks the rules let through, in order, and how many
// were dropped. genres maps an album id to its genres; an album that is not
// in the map is unknown and its tracks are not filtered by genre. keepID,
// when set, is a track that always passes (the seed of a mix the listener
// started on purpose).
func Filter(ts []deezer.Track, r Rules, genres map[string][]deezer.Genre, keepID string) (kept []deezer.Track, dropped int) {
	if r.Empty() {
		return ts, 0
	}
	kept = make([]deezer.Track, 0, len(ts))
	for _, t := range ts {
		if (keepID == "" || t.ID != keepID) && r.Blocks(t, genres[t.AlbumID]) {
			dropped++
			continue
		}
		kept = append(kept, t)
	}
	return kept, dropped
}

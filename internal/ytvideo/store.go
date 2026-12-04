package ytvideo

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Sources of an Entry.
const (
	SourceSearch = "search" // found by Find
	SourceLink   = "link"   // set by the owner (SetLink)
	SourceNone   = "none"   // searched, nothing matched
)

const (
	// NoMatchTTL: an episode without a match is searched again after this
	// long (a show may upload it later). Matches are kept until replaced.
	NoMatchTTL = 7 * 24 * time.Hour
	// MaxEntries bounds the file; the oldest checks go first.
	MaxEntries  = 2000
	fileVersion = 2
)

// ErrNotEmbeddable is returned by SetLink for a video its owner does not let
// other sites play.
var ErrNotEmbeddable = errors.New("this video cannot be played outside YouTube")

// ErrBadLink is returned by SetLink for text that names no YouTube video.
var ErrBadLink = errors.New("not a YouTube video link")

// Entry is what is remembered about one episode.
type Entry struct {
	VideoID     string    `json:"videoId,omitempty"`
	Title       string    `json:"title,omitempty"`
	Channel     string    `json:"channel,omitempty"`
	DurationSec int       `json:"durationSec,omitempty"`
	Confidence  float64   `json:"confidence"`
	Source      string    `json:"source"`
	UseAudio    bool      `json:"useAudio,omitempty"` // the owner chose Deezer's audio for this episode
	Checked     time.Time `json:"checked"`
}

// Searcher is what the Finder searches with: API (with a key) or Web
// (keyless), a stub in tests.
type Searcher interface {
	Search(ctx context.Context, q string) ([]Candidate, error)
	Videos(ctx context.Context, ids []string) ([]Candidate, error)
}

// EmbedChecker is implemented by a Searcher whose Search cannot tell whether
// a video may be embedded (Web). The Finder asks it about the best match
// before keeping it; an error means "could not say" and keeps the match (the
// player falls back to the audio if embedding is refused).
type EmbedChecker interface {
	Embeddable(ctx context.Context, videoID string) (bool, error)
}

// maxEmbedChecks bounds the embed checks of one Find.
const maxEmbedChecks = 3

// Finder finds and remembers the video of each episode. The zero value is not
// usable; see NewFinder.
type Finder struct {
	path string // "" keeps everything in memory
	now  func() time.Time

	mu      sync.Mutex
	entries map[string]Entry
	// search serialises searches, so one episode opened twice at once costs
	// one search of the quota.
	search sync.Mutex
	// saveMu keeps two writes of the file in order.
	saveMu sync.Mutex
}

// NewFinder loads the entries kept in path (a missing or unreadable file is
// an empty one). path "" keeps them in memory only.
func NewFinder(path string, now func() time.Time) *Finder {
	if now == nil {
		now = time.Now
	}
	f := &Finder{path: path, now: now, entries: map[string]Entry{}}
	if path != "" {
		if b, err := os.ReadFile(path); err == nil {
			var file struct {
				Version  int              `json:"version"`
				Episodes map[string]Entry `json:"episodes"`
			}
			if json.Unmarshal(b, &file) == nil && file.Episodes != nil {
				switch file.Version {
				case fileVersion:
					f.entries = file.Episodes
				case 1:
					// Version 1 searched in English only: its misses may
					// come from translated titles. Keep the matches and
					// the owner's choices, search the misses again.
					for k, e := range file.Episodes {
						if e.Source != SourceNone || e.UseAudio {
							f.entries[k] = e
						}
					}
				}
			}
		}
	}
	return f
}

// Get returns the remembered entry of an episode.
func (f *Finder) Get(id string) (Entry, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.entries[id]
	return e, ok
}

// fresh reports whether e answers without a search.
func (f *Finder) fresh(e Entry) bool {
	return e.Source != SourceNone || f.now().Sub(e.Checked) < NoMatchTTL
}

// Find returns the entry of an episode, searching YouTube when nothing fresh
// is remembered. episode is only called then. A failed search (no key, quota,
// network) is not remembered.
func (f *Finder) Find(ctx context.Context, id string, s Searcher, episode func() (Episode, error)) (Entry, error) {
	if e, ok := f.Get(id); ok && f.fresh(e) {
		return e, nil
	}
	f.search.Lock()
	defer f.search.Unlock()
	if e, ok := f.Get(id); ok && f.fresh(e) {
		return e, nil // found by the search we waited for
	}
	ep, err := episode()
	if err != nil {
		return Entry{}, err
	}
	cs, err := searchIn(ctx, s, Query(ep), ep.Lang)
	if errors.Is(err, ErrSignInRequired) {
		// YouTube hides this query from anonymous viewers ("Confirm your
		// age"; a word of the title can be enough). The show's name alone
		// lists its recent videos, which the scorer can still match.
		if show := strings.TrimSpace(ep.Show); show != "" && !strings.EqualFold(show, Query(ep)) {
			cs, err = searchIn(ctx, s, show, ep.Lang)
		}
		if errors.Is(err, ErrSignInRequired) {
			cs, err = nil, nil // nothing anonymous to match: a no-match like any other
		}
	}
	if err != nil {
		return Entry{}, err
	}
	old, _ := f.Get(id)
	e := Entry{Source: SourceNone, Checked: f.now(), UseAudio: old.UseAudio}
	if best, score, ok := bestEmbeddable(ctx, ep, cs, s); ok {
		e.VideoID, e.Title, e.Channel, e.DurationSec = best.VideoID, best.Title, best.Channel, best.DurationSec
		e.Confidence = round2(score)
		e.Source = SourceSearch
	}
	f.put(id, e)
	return e, nil
}

// LangSearcher is implemented by a Searcher that can ask for titles in the
// episode's language (Web).
type LangSearcher interface {
	SearchLang(ctx context.Context, q, lang string) ([]Candidate, error)
}

func searchIn(ctx context.Context, s Searcher, q, lang string) ([]Candidate, error) {
	if ls, ok := s.(LangSearcher); ok && lang != "" {
		return ls.SearchLang(ctx, q, lang)
	}
	return s.Search(ctx, q)
}

// bestEmbeddable is Best, skipping the candidates the searcher's
// EmbedChecker says cannot be embedded.
func bestEmbeddable(ctx context.Context, ep Episode, cs []Candidate, s Searcher) (Candidate, float64, bool) {
	ec, check := s.(EmbedChecker)
	cs = append([]Candidate(nil), cs...)
	for i := 0; ; i++ {
		best, score, ok := Best(ep, cs)
		if !ok || !check || i >= maxEmbedChecks {
			return best, score, ok // past the checks: the player's fallback decides
		}
		embeddable, err := ec.Embeddable(ctx, best.VideoID)
		if err != nil || embeddable {
			return best, score, true
		}
		for j := range cs {
			if cs[j].VideoID == best.VideoID {
				cs[j].Embeddable = false
			}
		}
	}
}

// SetLink makes the video of link the episode's, whatever the search found.
func (f *Finder) SetLink(ctx context.Context, id, link string, s Searcher) (Entry, error) {
	vid, ok := ParseLink(link)
	if !ok {
		return Entry{}, ErrBadLink
	}
	cs, err := s.Videos(ctx, []string{vid})
	if err != nil {
		return Entry{}, err
	}
	if len(cs) == 0 {
		return Entry{}, ErrBadLink
	}
	c := cs[0]
	if !c.Embeddable {
		return Entry{}, ErrNotEmbeddable
	}
	e := Entry{
		VideoID: c.VideoID, Title: c.Title, Channel: c.Channel, DurationSec: c.DurationSec,
		Confidence: 1, Source: SourceLink, Checked: f.now(),
	}
	f.put(id, e)
	return e, nil
}

// SetUseAudio records the owner's choice of Deezer's audio (on) or the
// video (off) for an episode. It reports false when nothing is remembered
// about the episode yet.
func (f *Finder) SetUseAudio(id string, on bool) (Entry, bool) {
	f.mu.Lock()
	e, ok := f.entries[id]
	f.mu.Unlock()
	if !ok {
		return Entry{}, false
	}
	e.UseAudio = on
	f.put(id, e)
	return e, true
}

// Forget drops what is remembered about an episode: the next Find searches.
func (f *Finder) Forget(id string) {
	f.mu.Lock()
	delete(f.entries, id)
	f.mu.Unlock()
	f.save()
}

func (f *Finder) put(id string, e Entry) {
	f.mu.Lock()
	f.entries[id] = e
	if len(f.entries) > MaxEntries {
		type aged struct {
			id string
			at time.Time
		}
		all := make([]aged, 0, len(f.entries))
		for k, v := range f.entries {
			all = append(all, aged{k, v.Checked})
		}
		sort.Slice(all, func(i, j int) bool { return all[i].at.Before(all[j].at) })
		for _, a := range all[:len(f.entries)-MaxEntries] {
			delete(f.entries, a.id)
		}
	}
	f.mu.Unlock()
	f.save()
}

// save writes the file atomically (temp file and rename). A failure only
// costs the cache.
func (f *Finder) save() {
	if f.path == "" {
		return
	}
	f.saveMu.Lock()
	defer f.saveMu.Unlock()
	f.mu.Lock()
	b, err := json.Marshal(struct {
		Version  int              `json:"version"`
		Episodes map[string]Entry `json:"episodes"`
	}{fileVersion, f.entries})
	f.mu.Unlock()
	if err != nil {
		return
	}
	dir := filepath.Dir(f.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(f.path)+".tmp*")
	if err != nil {
		return
	}
	name := tmp.Name()
	_, werr := tmp.Write(b)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Rename(name, f.path) != nil {
		_ = os.Remove(name)
	}
}

func round2(x float64) float64 { return float64(int(x*100+0.5)) / 100 }

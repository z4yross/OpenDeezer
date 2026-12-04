package ytvideo

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// MaxPositions bounds a positions file; the oldest go first.
const MaxPositions = 2000

// Position is where the owner stopped in an episode's video. It is the
// video's own: Deezer's audio position of the same episode is not touched.
type Position struct {
	VideoID string    `json:"videoId"`
	Sec     float64   `json:"sec"`
	Updated time.Time `json:"updated"`
}

// Positions keeps the video positions of one Deezer user in a file.
type Positions struct {
	path string
	now  func() time.Time

	mu      sync.Mutex
	entries map[string]Position
	saveMu  sync.Mutex
}

// LoadPositions reads path (missing or unreadable: empty). "" keeps them in
// memory only.
func LoadPositions(path string, now func() time.Time) *Positions {
	if now == nil {
		now = time.Now
	}
	p := &Positions{path: path, now: now, entries: map[string]Position{}}
	if path != "" {
		if b, err := os.ReadFile(path); err == nil {
			var file struct {
				Version  int                 `json:"version"`
				Episodes map[string]Position `json:"episodes"`
			}
			if json.Unmarshal(b, &file) == nil && file.Version == fileVersion && file.Episodes != nil {
				p.entries = file.Episodes
			}
		}
	}
	return p
}

// Get returns the position saved for an episode's video. ok is false when
// none is, or when it was saved for another video of the episode.
func (p *Positions) Get(episodeID, videoID string) (float64, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.entries[episodeID]
	if !ok || e.VideoID != videoID {
		return 0, false
	}
	return e.Sec, true
}

// Set saves a position (seconds, 0 or more).
func (p *Positions) Set(episodeID, videoID string, sec float64) {
	p.mu.Lock()
	p.entries[episodeID] = Position{VideoID: videoID, Sec: sec, Updated: p.now()}
	if len(p.entries) > MaxPositions {
		type aged struct {
			id string
			at time.Time
		}
		all := make([]aged, 0, len(p.entries))
		for k, v := range p.entries {
			all = append(all, aged{k, v.Updated})
		}
		sort.Slice(all, func(i, j int) bool { return all[i].at.Before(all[j].at) })
		for _, a := range all[:len(p.entries)-MaxPositions] {
			delete(p.entries, a.id)
		}
	}
	p.mu.Unlock()
	p.save()
}

// Clear drops the position of an episode (watched to the end).
func (p *Positions) Clear(episodeID string) {
	p.mu.Lock()
	_, had := p.entries[episodeID]
	delete(p.entries, episodeID)
	p.mu.Unlock()
	if had {
		p.save()
	}
}

func (p *Positions) save() {
	if p.path == "" {
		return
	}
	p.saveMu.Lock()
	defer p.saveMu.Unlock()
	p.mu.Lock()
	b, err := json.Marshal(struct {
		Version  int                 `json:"version"`
		Episodes map[string]Position `json:"episodes"`
	}{fileVersion, p.entries})
	p.mu.Unlock()
	if err != nil {
		return
	}
	dir := filepath.Dir(p.path)
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(p.path)+".tmp*")
	if err != nil {
		return
	}
	name := tmp.Name()
	_, werr := tmp.Write(b)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Rename(name, p.path) != nil {
		_ = os.Remove(name)
	}
}

package lrclib

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

const (
	// HitTTL is how long found lyrics are kept; MissTTL how long "LRCLIB has
	// none" is (lyrics get added there over time, so a miss is asked again).
	HitTTL  = 30 * 24 * time.Hour
	MissTTL = 3 * 24 * time.Hour
	// MaxEntries bounds the cache; the oldest entries go first. The cache is
	// trimmed on its first write and then every trimEvery writes, so it may
	// briefly hold up to trimEvery more.
	MaxEntries = 2000
	trimEvery  = 64
	// staleTmp is the age after which a leftover temp file (a write that
	// died before its rename) is removed.
	staleTmp = 10 * time.Minute
)

// entry is one cached answer, a file <dir>/<track id>.json.
type entry struct {
	At     time.Time          `json:"at"`
	Hit    bool               `json:"hit"`
	Plain  string             `json:"plain,omitempty"`
	Synced []deezer.LyricLine `json:"synced,omitempty"`
}

// Cache keeps LRCLIB answers on disk, per Deezer track id. A zero dir
// disables it (every lookup goes to the network).
type Cache struct {
	dir    string
	max    int
	now    func() time.Time
	mu     sync.Mutex
	writes int // since start, for trimming every trimEvery writes
}

// NewCache returns a cache in dir (created on first write).
func NewCache(dir string) *Cache {
	return &Cache{dir: dir, max: MaxEntries, now: time.Now}
}

func (c *Cache) path(trackID string) (string, bool) {
	if c == nil || c.dir == "" || !validID(trackID) {
		return "", false
	}
	return filepath.Join(c.dir, trackID+".json"), true
}

// Get returns the cached answer for trackID, if one is fresh.
func (c *Cache) Get(trackID string) (entry, bool) {
	p, ok := c.path(trackID)
	if !ok {
		return entry{}, false
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return entry{}, false
	}
	var e entry
	if json.Unmarshal(b, &e) != nil {
		return entry{}, false
	}
	ttl := MissTTL
	if e.Hit {
		ttl = HitTTL
	}
	age := c.now().Sub(e.At)
	if age < 0 || age >= ttl {
		_ = os.Remove(p)
		return entry{}, false
	}
	return e, true
}

// Put stores an answer and trims the cache to its bound. Failures are
// ignored: the cache only saves requests.
func (c *Cache) Put(trackID string, e entry) {
	p, ok := c.path(trackID)
	if !ok {
		return
	}
	e.At = c.now()
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if os.MkdirAll(c.dir, 0o700) != nil {
		return
	}
	tmp, err := os.CreateTemp(c.dir, trackID+".tmp*")
	if err != nil {
		return
	}
	_, werr := tmp.Write(b)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Rename(tmp.Name(), p) != nil {
		_ = os.Remove(tmp.Name())
		return
	}
	if c.writes%trimEvery == 0 {
		c.trim()
	}
	c.writes++
}

// trim removes leftover temp files and the oldest entries beyond the bound
// (by file time).
func (c *Cache) trim() {
	files, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	type aged struct {
		name string
		at   time.Time
	}
	var all []aged
	for _, f := range files {
		if f.IsDir() {
			continue
		}
		info, err := f.Info()
		if err != nil {
			continue
		}
		switch {
		case strings.Contains(f.Name(), ".tmp"):
			if c.now().Sub(info.ModTime()) > staleTmp {
				_ = os.Remove(filepath.Join(c.dir, f.Name()))
			}
		case filepath.Ext(f.Name()) == ".json":
			all = append(all, aged{f.Name(), info.ModTime()})
		}
	}
	if len(all) <= c.max {
		return
	}
	sort.Slice(all, func(i, j int) bool { return all[i].at.Before(all[j].at) })
	for _, a := range all[:len(all)-c.max] {
		_ = os.Remove(filepath.Join(c.dir, a.name))
	}
}

// validID reports whether id is a Deezer track id (digits, maybe a leading
// minus for a user upload), safe as a file name.
func validID(id string) bool {
	if id == "" || len(id) > 20 {
		return false
	}
	_, err := strconv.ParseInt(id, 10, 64)
	return err == nil
}

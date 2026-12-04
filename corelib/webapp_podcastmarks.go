//go:build webapp

package main

// Podcast marks (internal/podmarks): where this machine stands in podcast
// episodes. A recorder notes the engine's position in the episode it plays
// every few seconds; GET /api/podcasts/marks lists the marks and
// PUT/DELETE /api/podcasts/episodes/{id}/played mark an episode played or
// unplayed by hand. Nothing is written to the Deezer account: its own
// bookmarks stay readable through GET /api/podcasts/progress, and a client
// merges the two (docs/web-api.md, "Podcast marks").
//
// The recorder only reads the player (state, position, length); it never
// drives it. The marks are per Deezer user: <config dir>/podcast-marks-<user id>.json.

import (
	"path/filepath"
	"sync"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/audio"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/history"
	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/podmarks"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

// podMarksPeriod: how often the recorder looks at the player. The last
// seconds before a pause can be lost; the end of an episode is a whole
// minute wide (podmarks.ListenedTailMS).
const podMarksPeriod = 5 * time.Second

var (
	podMarksMu     sync.Mutex
	podMarksStores = map[string]*podmarks.Store{} // by file path (or dir, in memory)
	podMarksOnce   sync.Once

	// podMarksUserID names the marks' owner. A variable for tests.
	podMarksUserID = func(c *deezer.Client) string { return c.UserID() }
)

func podMarksStore(c *deezer.Client) *podmarks.Store {
	dir, _ := config.Dir()
	path, key := "", dir+"|memory"
	if name, ok := podmarks.FileName(podMarksUserID(c)); ok && dir != "" {
		path = filepath.Join(dir, name)
		key = path
	}
	podMarksMu.Lock()
	defer podMarksMu.Unlock()
	if st := podMarksStores[key]; st != nil {
		return st
	}
	st, err := podmarks.Open(path)
	if err != nil {
		// Paths only: nothing secret. The marks start empty and the file is
		// replaced by the next change.
		odlog.Warn("podcast marks: could not read %s: %v", filepath.Base(path), err)
	}
	podMarksStores[key] = st
	return st
}

func (e *webEngine) PodcastMarks() (any, error) {
	c, err := session()
	if err != nil {
		return nil, err
	}
	return map[string]any{"marks": podMarksStore(c).List()}, nil
}

func (e *webEngine) SetEpisodePlayed(episodeID string, played bool) error {
	c, err := session()
	if err != nil {
		return err
	}
	if !podmarks.ValidID(episodeID) {
		return webapi.BadRequestf("invalid id")
	}
	return podMarksStore(c).SetPlayed(episodeID, played)
}

// startPodMarks starts the recorder once per process.
func startPodMarks() {
	podMarksOnce.Do(func() {
		go func() {
			tick := time.NewTicker(podMarksPeriod)
			defer tick.Stop()
			for range tick.C {
				podMarksStep()
			}
		}()
	})
}

// podMarksStep notes where the engine is in the episode it plays; while
// nothing plays, it writes what is only in memory.
func podMarksStep() {
	c := curClient()
	if c == nil {
		return
	}
	st := podMarksStore(c)
	p := curPlayer()
	cur, kind := currentTrackSnapshot()
	if p == nil || p.State() != audio.Playing || kind != history.KindEpisode || cur.ID == "" {
		if err := st.Flush(); err != nil {
			odlog.Warn("podcast marks: %v", err)
		}
		return
	}
	dur := p.DurationMS()
	if dur <= 0 {
		dur = cur.DurationMS
	}
	if err := st.Record(cur.ID, p.PositionMS(), dur); err != nil && err != podmarks.ErrInvalid {
		odlog.Warn("podcast marks: %v", err)
	}
}

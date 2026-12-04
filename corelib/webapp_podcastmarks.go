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
// An episode that is started resumes where it was left (episodeResumeMS,
// called by DZPlayEpisode): the mark and Deezer's bookmark merged, a few
// seconds early; from the start when it was heard to the end.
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

const (
	// podMarksPeriod: how often the recorder looks at the player.
	podMarksPeriod = 5 * time.Second
	// podMarksEndMS: an episode last seen this close to its end and gone the
	// next time (finished, or the next item started) was heard to the end.
	// Wider than podMarksPeriod: the last sample can be that far from the end.
	podMarksEndMS = 2 * int64(podMarksPeriod/time.Millisecond)
	// podMarksStepMS: the most two samples of steady playback can be apart.
	// A bigger jump (a seek, another stream) waits for the next sample.
	podMarksStepMS = 4 * int64(podMarksPeriod/time.Millisecond)

	// Deezer's bookmarks, for resuming: kept this long, and waited for this
	// long when an episode starts (the stream is resolved meanwhile).
	podBookmarksTTL  = 2 * time.Minute
	podBookmarksWait = 2500 * time.Millisecond
)

var (
	podMarksMu     sync.Mutex
	podMarksStores = map[string]*podmarks.Store{} // by file path (or dir, in memory)
	podMarksOnce   sync.Once

	// podMarksUserID names the marks' owner. A variable for tests.
	podMarksUserID = func(c *deezer.Client) string { return c.UserID() }

	// podLast is the recorder's previous sample (recorder goroutine only).
	podLast podSample

	// Deezer's bookmarks of the account, cached for resuming.
	podBookmarksMu    sync.Mutex
	podBookmarksUser  string
	podBookmarksAt    time.Time
	podBookmarks      map[string]podmarks.Where
	podBookmarksFetch = func(c *deezer.Client) ([]deezer.EpisodeProgress, error) { return c.PodcastProgress() }
)

func init() {
	episodeResumeMS = podMarksResumeMS
	episodeHeard = podMarksHeard
}

// podMark is a mark as the API shows it: when it was written stays on disk.
type podMark struct {
	EpisodeID  string `json:"episodeId"`
	PositionMS int64  `json:"positionMs"`
	DurationMS int64  `json:"durationMs"`
	Played     bool   `json:"played"`
	Override   bool   `json:"override"`
}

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

// podMarksFlushAll writes what every user's marks hold only in memory. Called
// by the recorder when nothing plays or nobody is signed in, and with the
// resume session's flushes (background, shutdown, logout, account change).
func podMarksFlushAll() {
	podMarksMu.Lock()
	stores := make([]*podmarks.Store, 0, len(podMarksStores))
	for _, st := range podMarksStores {
		stores = append(stores, st)
	}
	podMarksMu.Unlock()
	for _, st := range stores {
		if err := st.Flush(); err != nil {
			odlog.Warn("podcast marks: %v", err)
		}
	}
}

func (e *webEngine) PodcastMarks() (any, error) {
	c, err := session()
	if err != nil {
		return nil, err
	}
	list := podMarksStore(c).List()
	out := make([]podMark, len(list))
	for i, m := range list {
		out[i] = podMark{EpisodeID: m.EpisodeID, PositionMS: m.PositionMS, DurationMS: m.DurationMS, Played: m.Played, Override: m.Override}
	}
	return map[string]any{"marks": out}, nil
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

// podSample is what the recorder saw: an episode, the play it belongs to
// (playSeq) and where the player was in it.
type podSample struct {
	id       string
	seq      uint64
	pos, dur int64
}

// podMarksStep notes where the engine is in the episode it plays.
//
// A sample is written only when the previous one saw the same episode, the
// same play, and a position a few seconds behind. A play swaps the stream
// before it names the new item (DZPlayEpisode, enginePlayResolved), so a lone
// sample can pair the old id with the new stream's position; it never does
// twice in a row. A seek waits one period for the same reason.
//
// An episode last seen near its end and gone the next time is marked heard:
// a short one can end between two samples. While nothing plays, what is only
// in memory is written.
func podMarksStep() {
	c := curClient()
	if c == nil {
		podLast = podSample{}
		podMarksFlushAll()
		return
	}
	st := podMarksStore(c)
	p := curPlayer()
	var now podNow
	now.seq = playSeq.Load()
	cur, kind := currentTrackSnapshot()
	if p != nil && kind == history.KindEpisode && cur.ID != "" {
		now.id = cur.ID
		switch p.State() {
		case audio.Playing:
			now.playing = true
			now.pos, now.dur = p.PositionMS(), p.DurationMS()
			if now.dur <= 0 {
				now.dur = cur.DurationMS
			}
		case audio.Paused:
			now.paused = true
		}
	}
	var writes []podSample
	podLast, writes = podStep(podLast, now)
	for _, w := range writes {
		if err := st.Record(w.id, w.pos, w.dur); err != nil && err != podmarks.ErrInvalid {
			odlog.Warn("podcast marks: %v", err)
		}
	}
	if !now.playing {
		if err := st.Flush(); err != nil {
			odlog.Warn("podcast marks: %v", err)
		}
	}
}

// podNow is what the recorder sees: the episode loaded (id, "" for none or a
// song), whether it plays or is paused, and where the player is in it.
type podNow struct {
	id              string
	seq             uint64
	playing, paused bool
	pos, dur        int64
}

// podStep is one recorder step, given the previous sample: the sample to
// keep and the positions to record (see podMarksStep).
func podStep(last podSample, now podNow) (podSample, []podSample) {
	var writes []podSample
	if last.id != "" && (!now.playing || now.id != last.id) {
		// Gone: it ended near its end (or the next item started), unless it is
		// only paused there.
		paused := now.paused && now.id == last.id
		if !paused && last.dur > 0 && last.dur-last.pos <= podMarksEndMS {
			writes = append(writes, podSample{id: last.id, pos: last.dur, dur: last.dur})
		}
	}
	if !now.playing {
		return podSample{}, writes
	}
	s := podSample{id: now.id, seq: now.seq, pos: now.pos, dur: now.dur}
	steady := last.id == s.id && last.seq == s.seq && s.pos >= last.pos && s.pos-last.pos <= podMarksStepMS
	if steady {
		writes = append(writes, s)
	}
	return s, writes
}

// podMarksResumeMS is episodeResumeMS: where episode id starts. The mark of
// this machine and Deezer's bookmark, merged (podmarks.Merge), a few seconds
// early; 0 when it was heard to the end or never started.
func podMarksResumeMS(c *deezer.Client, id string, durationMS int64) int64 {
	if c == nil || !podmarks.ValidID(id) {
		return 0
	}
	var local *podmarks.Where
	if m, ok := podMarksStore(c).Get(id); ok {
		local = &podmarks.Where{PositionMS: m.PositionMS, Played: m.Played, Override: m.Override}
		if durationMS <= 0 {
			durationMS = m.DurationMS
		}
	}
	// A mark set by hand, or one that says played, decides alone (the episode
	// starts from the beginning either way when it is played): Deezer is not
	// asked, and the start does not wait for it.
	var dz *podmarks.Where
	if local == nil || (!local.Override && !local.Played) {
		dz = podBookmark(c, id)
	}
	w, ok := podmarks.Merge(dz, local)
	if !ok {
		return 0
	}
	return podmarks.StartMS(w, durationMS)
}

// podMarksHeard is episodeHeard: whether a queued episode was heard to the
// end or marked played, the mark of this machine and Deezer's bookmark merged
// as for resuming. It never waits for Deezer: only bookmarks already read
// (podRememberBookmarks) count.
func podMarksHeard(t deezer.Track) bool {
	c := curClient()
	if c == nil || !podmarks.ValidID(t.ID) {
		return false
	}
	dur := t.DurationMS
	var local *podmarks.Where
	if m, ok := podMarksStore(c).Get(t.ID); ok {
		local = &podmarks.Where{PositionMS: m.PositionMS, Played: m.Played, Override: m.Override}
		if dur <= 0 {
			dur = m.DurationMS
		}
	}
	var dz *podmarks.Where
	user := podMarksUserID(c)
	podBookmarksMu.Lock()
	if podBookmarksUser == user {
		if w, ok := podBookmarks[t.ID]; ok {
			dz = &w
		}
	}
	podBookmarksMu.Unlock()
	w, ok := podmarks.Merge(dz, local)
	return ok && (w.Played || podmarks.Listened(w.PositionMS, dur))
}

// podBookmark is Deezer's bookmark of one episode, nil when there is none or
// Deezer did not answer within podBookmarksWait. The account's bookmarks are
// read at once and kept for podBookmarksTTL; a late answer still fills the
// cache for the next start.
func podBookmark(c *deezer.Client, id string) *podmarks.Where {
	user := podMarksUserID(c)
	podBookmarksMu.Lock()
	fresh := podBookmarksUser == user && podBookmarks != nil && time.Since(podBookmarksAt) < podBookmarksTTL
	podBookmarksMu.Unlock()
	if !fresh {
		done := make(chan struct{})
		fetch := podBookmarksFetch // the goroutine may outlive this call
		go func() {
			defer close(done)
			ps, err := fetch(c)
			if err != nil {
				return
			}
			podRememberBookmarks(user, ps)
		}()
		select {
		case <-done:
		case <-time.After(podBookmarksWait):
		}
	}
	podBookmarksMu.Lock()
	defer podBookmarksMu.Unlock()
	if podBookmarksUser != user {
		return nil
	}
	if w, ok := podBookmarks[id]; ok {
		return &w
	}
	return nil
}

// podRememberBookmarks keeps the account's bookmarks for resuming. GET
// /api/podcasts/progress hands them over too, so a start right after the
// Podcasts screen loaded asks Deezer nothing.
func podRememberBookmarks(user string, ps []deezer.EpisodeProgress) {
	m := make(map[string]podmarks.Where, len(ps))
	for _, p := range ps {
		m[p.Episode.ID] = podmarks.Where{PositionMS: p.PositionMS, Played: p.Played}
	}
	podBookmarksMu.Lock()
	podBookmarksUser, podBookmarksAt, podBookmarks = user, time.Now(), m
	podBookmarksMu.Unlock()
}

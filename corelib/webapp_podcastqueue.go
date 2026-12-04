//go:build webapp

package main

// A podcast episode played through the web API (POST /api/player/play with
// episodeId) replaces the queue with its show: every episode, oldest first,
// the cursor on the one played, so "next" is the next newer episode. Whatever
// was queued before goes, an endless Flow or mix included (its refill stops:
// the new queue has no source).
//
// The episode starts at once as a queue of one; the show's list is fetched
// afterwards and swapped in around it, unless something else was played or
// queued meanwhile. The auto-advance skips episodes already heard
// (episodeHeard, services.go).

import (
	"sort"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/audio"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/history"
	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

// podcastQueueMax bounds a show's queue. A longer show keeps a window around
// the episode played, mostly the newer ones (what "next" walks into).
const (
	podcastQueueMax   = 500
	podcastQueueOlder = 100 // of the window, episodes older than the one played
)

// The show lookups, variables so tests need no network.
var (
	podcastQueueMeta     = func(c *deezer.Client, id string) (deezer.Episode, error) { return c.EpisodeMeta(id) }
	podcastQueueEpisodes = func(c *deezer.Client, showID string) ([]deezer.Episode, error) { return c.PodcastEpisodes(showID) }
	// The stream of a row is resolved, then played: variables so tests need
	// no network nor audio device.
	podcastQueueResolve = engineResolve
	podcastQueuePlay    = engineStartPlan
	// podcastQueueLater runs the fill off the play path; tests run it in line.
	podcastQueueLater = func(fill func()) { go fill() }
)

// enginePlayEpisode plays episode id as the start of its show's queue. The
// stream is resolved first: when it cannot be, the queue stays as it was.
// When the queue's current row is that episode already (its show is the
// queue: the web UI stepped onto it, or loaded it for the episode's video),
// the row plays where it is and the queue stays.
//
// It reports false only when this play failed. A play overtaken by a newer
// one while its stream resolved does nothing and reports true: it was not
// an error, the newer play took its place.
func enginePlayEpisode(c *deezer.Client, p *audio.Player, id string, durationMS int64) bool {
	seq := playSeq.Add(1) // a user play supersedes any in-flight auto-advance resolve
	row, inQueue := currentEpisodeRow(id)
	if !inQueue {
		row = deezer.Track{ID: id, Episode: true}
	}
	if row.DurationMS <= 0 {
		row.DurationMS = durationMS
	}
	plan, startMS, err := podcastQueueResolve(c, row)
	if playSuperseded(seq) {
		return true // a newer play took over: nothing to start, nothing wrong
	}
	if err != nil {
		return false
	}
	if inQueue {
		return podcastQueuePlay(p, row, plan, startMS)
	}
	ver := podcastQueueLoad(row)
	if !podcastQueuePlay(p, row, plan, startMS) {
		return false
	}
	podcastQueueLater(func() { podcastQueueFill(c, id, ver) })
	return true
}

// engineQueueEpisode is POST /api/player/play with episodeId and queueOnly:
// the show of episode id becomes the queue, the cursor on it, and nothing
// plays (the web UI plays the episode as its YouTube video). The engine's
// own player is left as it is, but it counts as a play: an auto-advance of
// the old queue still resolving is dropped. Nothing changes when the queue's
// current row is that episode already.
func engineQueueEpisode(c *deezer.Client, id string, durationMS int64) {
	playSeq.Add(1)
	if _, ok := currentEpisodeRow(id); ok {
		return
	}
	ver := podcastQueueLoad(deezer.Track{ID: id, DurationMS: durationMS, Episode: true})
	podcastQueueLater(func() { podcastQueueFill(c, id, ver) })
}

// currentEpisodeRow returns the queue's current row when it is episode id.
func currentEpisodeRow(id string) (deezer.Track, bool) {
	queueMu.Lock()
	defer queueMu.Unlock()
	cur, ok := engineQ.Current()
	return cur, ok && cur.Episode && cur.ID == id
}

// podcastQueueLoad makes the episode row the whole queue (the show's list
// follows, podcastQueueFill) and returns the queue's version: any change to
// the list after this (a replace, an addition, a removal, a move) bumps it.
func podcastQueueLoad(row deezer.Track) uint64 {
	queueMu.Lock()
	engineQ.Set([]deezer.Track{row}, 0) // Set drops the endless source too
	ver := engineQ.Version()
	queueMu.Unlock()
	clearEnginePreload()
	notifyControlState()
	return ver
}

// engineQueueStep is POST /api/queue/step: the cursor moves (webapi.Step*)
// and nothing plays. StepNextUnheard goes past episodes already heard, as
// the auto-advance does.
func engineQueueStep(to string) (deezer.Track, int, bool) {
	queueMu.Lock()
	var (
		t     deezer.Track
		moved bool
	)
	switch to {
	case webapi.StepNext:
		moved = engineQ.Next()
	case webapi.StepPrev:
		moved = engineQ.Prev()
	case webapi.StepNextUnheard:
		_, moved = advancePastHeardLocked()
	}
	t, _ = engineQ.Current()
	index := engineQ.Index()
	queueMu.Unlock()
	if moved {
		clearEnginePreload()
		notifyControlState()
	}
	return t, index, moved
}

// podcastQueueFill looks the show of episode id up and puts its episodes in
// the queue around it, when the queue is still the one podcastQueueLoad set
// (version ver, untouched since: nothing played, added, removed or moved).
// Best effort: on any failure the queue stays the one episode.
func podcastQueueFill(c *deezer.Client, id string, ver uint64) {
	meta, err := podcastQueueMeta(c, id)
	if err != nil || meta.PodcastID == "" {
		odlog.Debug("podcast queue: no show for episode %s", id)
		return
	}
	// The now-playing row gets its title, show and artwork.
	if cur, kind := currentTrackSnapshot(); kind == history.KindEpisode && cur.ID == id && cur.Name == "" {
		setCurrentEpisode(meta.AsTrack())
	}
	eps, err := podcastQueueEpisodes(c, meta.PodcastID)
	if err != nil {
		odlog.Debug("podcast queue: episodes of show %s: %v", meta.PodcastID, err)
		return
	}
	ts, index := podcastQueue(eps, meta)
	if index < 0 {
		return
	}
	queueMu.Lock()
	cur, ok := engineQ.Current()
	if engineQ.Version() != ver || !ok || cur.ID != id {
		queueMu.Unlock()
		return // something else was played, queued or edited meanwhile
	}
	engineQ.Set(ts, index)
	queueMu.Unlock()
	clearEnginePreload()
	notifyControlState()
}

// podcastQueue orders a show's episodes oldest first (Deezer lists them
// newest first), bounded by podcastQueueMax around the episode played, and
// returns them as queue rows with the index of that episode (-1 when the list
// does not have it). The rows carry the show's name and the episode's art,
// falling back to the played episode's.
func podcastQueue(eps []deezer.Episode, played deezer.Episode) ([]deezer.Track, int) {
	list := make([]deezer.Episode, len(eps))
	for i, e := range eps {
		list[len(eps)-1-i] = e // newest first -> oldest first
	}
	// Release dates order them when every episode has one ("2023-12-26
	// 18:16:52" sorts as text); otherwise the list's own order stands.
	dated := true
	for _, e := range list {
		dated = dated && e.ReleaseDate != ""
	}
	if dated {
		sort.SliceStable(list, func(i, j int) bool { return list[i].ReleaseDate < list[j].ReleaseDate })
	}
	index := -1
	for i, e := range list {
		if e.ID == played.ID {
			index = i
			break
		}
	}
	if index < 0 {
		return nil, -1
	}
	if len(list) > podcastQueueMax {
		from := min(max(index-podcastQueueOlder, 0), len(list)-podcastQueueMax)
		list = list[from : from+podcastQueueMax]
		index -= from
	}
	ts := make([]deezer.Track, len(list))
	for i, e := range list {
		if e.PodcastName == "" {
			e.PodcastName = played.PodcastName
		}
		if e.ArtworkURL == "" {
			e.ArtworkURL = played.ArtworkURL
		}
		if e.DurationMS <= 0 && e.ID == played.ID {
			e.DurationMS = played.DurationMS
		}
		ts[i] = e.AsTrack()
	}
	return ts, index
}

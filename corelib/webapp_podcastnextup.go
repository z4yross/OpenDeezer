//go:build webapp

package main

// GET /api/podcasts/next-up: for each followed show, the episode to go on
// with (podmarks.NextUp): the one left half heard, the next one after the
// last heard, the newest when nothing was heard, or the newest while every
// episode was heard and a new one is awaited. Where an episode stands is the
// mark of this machine and Deezer's bookmark merged, as for resuming.

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/bridge"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/podmarks"
)

const (
	// nextUpEpisodesMax: how far back a show's list is read, newest first,
	// when Deezer's bookmarks name an episode of the show. It stops earlier,
	// at the page holding the newest episode touched.
	nextUpEpisodesMax = 500
	// nextUpEpisodesFirst: how far back the list of any other show is read:
	// one page. The marks of this machine do not name the show, so one heard
	// here further back than that is not seen (the pick is then the newest).
	nextUpEpisodesFirst = 100
	// nextUpParallel: shows looked up at once.
	nextUpParallel = 4
	// nextUpTTL: how long an answer is kept. A change of where an episode
	// stands on this machine, or of the shows followed, drops it at once.
	nextUpTTL = time.Minute
)

// The last answer, kept for nextUpTTL. Its key says what it was made from.
var (
	nextUpMu     sync.Mutex
	nextUpCached struct {
		key  nextUpKey
		at   time.Time
		list []podcastNextUp
	}
	// nextUpFollowEpoch counts follow and unfollow changes.
	nextUpFollowEpoch atomic.Uint64
	// nextUpNow is the clock, a variable for tests.
	nextUpNow = time.Now
)

type nextUpKey struct {
	user           string
	marks, follows uint64
}

// podcastNextUp is one entry of GET /api/podcasts/next-up.
type podcastNextUp struct {
	PodcastID  string         `json:"podcastId"`
	Episode    bridge.Episode `json:"episode"`
	State      string         `json:"state"` // resume | next | latest | waiting
	PositionMS int64          `json:"positionMs"`
}

// The lookups, variables so tests need no network.
var (
	nextUpFollowed = func(c *deezer.Client) ([]deezer.Podcast, error) { return c.FollowedPodcasts() }
	nextUpEpisodes = func(c *deezer.Client, id string, limit int, done func([]deezer.Episode) bool) ([]deezer.Episode, error) {
		return c.PodcastEpisodesUntil(id, limit, done)
	}
)

// PodcastNextUp answers from the last answer while it is fresh. Work stops
// when the client goes away (ctx).
func (e *webEngine) PodcastNextUp(ctx context.Context) (any, error) {
	c, err := session()
	if err != nil {
		return nil, err
	}
	user := podMarksUserID(c)
	key := nextUpKey{user: user, marks: podMarksStore(c).StandingVersion(), follows: nextUpFollowEpoch.Load()}
	nextUpMu.Lock()
	if nextUpCached.list != nil && nextUpCached.key == key && nextUpNow().Sub(nextUpCached.at) < nextUpTTL {
		list := nextUpCached.list
		nextUpMu.Unlock()
		return map[string]any{"nextUp": list}, nil
	}
	nextUpMu.Unlock()

	shows, err := nextUpFollowed(c)
	if err != nil {
		return nil, podcastErr(err)
	}
	// Deezer's bookmarks, read once for every show (kept for resuming too).
	// The shows they name are read deeper.
	deep := map[string]bool{}
	if ps, err := podBookmarksFetch(c); err == nil {
		podRememberBookmarks(user, ps)
		for _, p := range ps {
			deep[p.Episode.PodcastID] = true
		}
	} else {
		odlog.Debug("podcast next-up: no bookmarks: %v", err)
	}
	standing := podStandingOf(c, user)

	out := make([]*podcastNextUp, len(shows))
	var partial atomic.Bool // a show could not be read: answer, but do not keep it
	var wg sync.WaitGroup
	slots := make(chan struct{}, nextUpParallel)
	for i, show := range shows {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			if ctx.Err() != nil {
				return
			}
			limit := nextUpEpisodesFirst
			if deep[show.ID] {
				limit = nextUpEpisodesMax
			}
			n, failed := showNextUp(ctx, c, show, limit, standing)
			out[i] = n
			if failed {
				partial.Store(true)
			}
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err // the client is gone: nothing to answer, nothing to keep
	}
	list := make([]podcastNextUp, 0, len(out))
	for _, n := range out {
		if n != nil {
			list = append(list, *n)
		}
	}
	if !partial.Load() {
		nextUpMu.Lock()
		nextUpCached.key, nextUpCached.at, nextUpCached.list = key, nextUpNow(), list
		nextUpMu.Unlock()
	}
	return map[string]any{"nextUp": list}, nil
}

// nextUpForget drops the kept answer (a show followed or unfollowed).
func nextUpForget() { nextUpFollowEpoch.Add(1) }

// podStandingOf returns where the listener stands in an episode: the mark of
// this machine and the Deezer bookmark already read, merged.
func podStandingOf(c *deezer.Client, user string) func(deezer.Episode) podmarks.Standing {
	store := podMarksStore(c)
	podBookmarksMu.Lock()
	var dz map[string]podmarks.Where
	if podBookmarksUser == user {
		dz = podBookmarks
	}
	podBookmarksMu.Unlock()
	return func(e deezer.Episode) podmarks.Standing {
		s := podmarks.Standing{DurationMS: e.DurationMS}
		var local, remote *podmarks.Where
		if m, ok := store.Get(e.ID); ok {
			local = &podmarks.Where{PositionMS: m.PositionMS, Played: m.Played, Override: m.Override}
			if s.DurationMS <= 0 {
				s.DurationMS = m.DurationMS
			}
		}
		if w, ok := dz[e.ID]; ok {
			remote = &w
		}
		s.Where, s.Known = podmarks.Merge(remote, local)
		return s
	}
}

// showNextUp reads a show's episodes, newest first, at most limit, until the
// page holding the newest episode touched, and picks the one to go on with.
// Nil when the show has no episodes, they could not be read, or the client
// went away.
func showNextUp(ctx context.Context, c *deezer.Client, show deezer.Podcast, limit int, standing func(deezer.Episode) podmarks.Standing) (n *podcastNextUp, failed bool) {
	done := func(eps []deezer.Episode) bool {
		if ctx.Err() != nil {
			return true
		}
		for _, e := range eps {
			if s := standing(e); s.Heard() || s.Started() {
				return true
			}
		}
		return false
	}
	eps, err := nextUpEpisodes(c, show.ID, limit, done)
	if err != nil || ctx.Err() != nil {
		odlog.Debug("podcast next-up: episodes of show %s: %v", show.ID, err)
		return nil, err != nil
	}
	return pickNextUp(show, eps, standing), false
}

// pickNextUp is the choice of showNextUp for a list already read.
func pickNextUp(show deezer.Podcast, eps []deezer.Episode, standing func(deezer.Episode) podmarks.Standing) *podcastNextUp {
	list := make([]podmarks.Standing, len(eps))
	for i, e := range eps {
		list[i] = standing(e)
	}
	i, state := podmarks.NextUp(list)
	if i < 0 {
		return nil
	}
	e := eps[i]
	if e.PodcastName == "" {
		e.PodcastName = show.Name
	}
	if e.PodcastID == "" {
		e.PodcastID = show.ID
	}
	if e.ArtworkURL == "" {
		e.ArtworkURL = show.ArtworkURL
	}
	n := &podcastNextUp{PodcastID: show.ID, Episode: bridge.FromEpisode(e), State: state}
	if state == podmarks.NextResume {
		n.PositionMS = list[i].Where.PositionMS
	}
	return n
}

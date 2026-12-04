//go:build webapp

package main

// GET /api/podcasts/next-up: for each followed show, the episode to go on
// with (podmarks.NextUp): the one left half heard, the next one after the
// last heard, the newest when nothing was heard, or the newest while every
// episode was heard and a new one is awaited. Where an episode stands is the
// mark of this machine and Deezer's bookmark merged, as for resuming.

import (
	"sync"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/bridge"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/podmarks"
)

const (
	// nextUpEpisodesMax: how far back a show's list is read, newest first.
	// It stops earlier, at the page holding the newest episode touched.
	nextUpEpisodesMax = 500
	// nextUpParallel: shows looked up at once.
	nextUpParallel = 4
)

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
	nextUpEpisodes = func(c *deezer.Client, id string, done func([]deezer.Episode) bool) ([]deezer.Episode, error) {
		return c.PodcastEpisodesUntil(id, nextUpEpisodesMax, done)
	}
)

func (e *webEngine) PodcastNextUp() (any, error) {
	c, err := session()
	if err != nil {
		return nil, err
	}
	shows, err := nextUpFollowed(c)
	if err != nil {
		return nil, podcastErr(err)
	}
	// Deezer's bookmarks, read once for every show (kept for resuming too).
	user := podMarksUserID(c)
	if ps, err := podBookmarksFetch(c); err == nil {
		podRememberBookmarks(user, ps)
	} else {
		odlog.Debug("podcast next-up: no bookmarks: %v", err)
	}
	standing := podStandingOf(c, user)

	out := make([]*podcastNextUp, len(shows))
	var wg sync.WaitGroup
	slots := make(chan struct{}, nextUpParallel)
	for i, show := range shows {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			out[i] = showNextUp(c, show, standing)
		}()
	}
	wg.Wait()
	list := make([]podcastNextUp, 0, len(out))
	for _, n := range out {
		if n != nil {
			list = append(list, *n)
		}
	}
	return map[string]any{"nextUp": list}, nil
}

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

// showNextUp reads a show's episodes, newest first, until the page holding
// the newest episode touched, and picks the one to go on with. Nil when the
// show has no episodes or they could not be read.
func showNextUp(c *deezer.Client, show deezer.Podcast, standing func(deezer.Episode) podmarks.Standing) *podcastNextUp {
	touched := func(eps []deezer.Episode) bool {
		for _, e := range eps {
			if s := standing(e); s.Heard() || s.Started() {
				return true
			}
		}
		return false
	}
	eps, err := nextUpEpisodes(c, show.ID, touched)
	if err != nil {
		odlog.Debug("podcast next-up: episodes of show %s: %v", show.ID, err)
		return nil
	}
	return pickNextUp(show, eps, standing)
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

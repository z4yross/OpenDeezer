//go:build webapp

package main

// Podcast library for the web API: followed shows, follow/unfollow, the
// podcast chart, the latest episodes of followed shows and listening
// progress. These go straight to the Deezer client (internal/deezer
// podcast_library.go); the c-shared library exports nothing new.

import (
	"errors"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/bridge"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

// podcastLatestLimit is how many episodes GET /api/podcasts/latest returns.
const podcastLatestLimit = 20

// podcastProgress is one entry of GET /api/podcasts/progress.
type podcastProgress struct {
	Episode    bridge.Episode `json:"episode"`
	PositionMS int64          `json:"positionMs"`
	Played     bool           `json:"played"`
}

// podcastErr turns a failed Pipe call into a 502 that names the operation and
// the error class (fixed, client-authored text). The server's own reason goes
// to the log, redacted. Any other error stays unclassified (generic 500).
func podcastErr(err error) error {
	var pe *deezer.PipeError
	if !errors.As(err, &pe) {
		return err
	}
	odlog.Warn("web api: %s", webapi.Redact(pe.Error()))
	return webapi.Upstreamf("deezer pipe %s: %s error", pe.Op, pe.Class)
}

func podcastList(ps []deezer.Podcast, err error) (any, error) {
	if err != nil {
		return nil, podcastErr(err)
	}
	return map[string]any{"podcasts": bridge.FromPodcasts(ps)}, nil
}

// SearchPodcasts answers GET /api/search/podcasts: the shows and the episodes
// that match, searched at the same time.
func (e *webEngine) SearchPodcasts(q string) (any, error) {
	c, err := session()
	if err != nil {
		return nil, err
	}
	return podcastSearch(q, c.SearchPodcasts, c.SearchEpisodes)
}

// podcastSearch runs the show search and the episode search side by side.
// Either may fail and leave its list empty; only when both fail is the show
// search's error returned, so "nothing matches" is told from "Deezer did not
// answer".
func podcastSearch(q string, shows func(string) ([]deezer.Podcast, error), episodes func(string) ([]deezer.Episode, error)) (any, error) {
	var (
		es    []deezer.Episode
		esErr error
		done  = make(chan struct{})
	)
	go func() {
		defer close(done)
		es, esErr = episodes(q)
	}()
	ps, psErr := shows(q)
	<-done
	if psErr != nil && esErr != nil {
		return nil, podcastErr(psErr)
	}
	if psErr != nil {
		odlog.Warn("web api: podcast search: shows: %s", webapi.Redact(psErr.Error()))
	}
	if esErr != nil {
		odlog.Warn("web api: podcast search: episodes: %s", webapi.Redact(esErr.Error()))
	}
	return map[string]any{"podcasts": bridge.FromPodcasts(ps), "episodes": bridge.FromEpisodes(es)}, nil
}

func (e *webEngine) FollowedPodcasts() (any, error) {
	c, err := session()
	if err != nil {
		return nil, err
	}
	return podcastList(c.FollowedPodcasts())
}

func (e *webEngine) PopularPodcasts() (any, error) {
	c, err := session()
	if err != nil {
		return nil, err
	}
	return podcastList(c.PopularPodcasts())
}

func (e *webEngine) Podcast(id string) (any, error) {
	c, err := session()
	if err != nil {
		return nil, err
	}
	p, err := c.PodcastInfo(id)
	if err != nil {
		return nil, err
	}
	// available is false for a show Deezer has disabled: it keeps its page
	// but has no episodes in any API. Such a show may have moved to a new
	// feed under a new id: that show is named as "replacement" when found.
	out := map[string]any{"podcast": bridge.FromPodcast(p), "available": !p.Unavailable}
	if r := podcastReplacement(p, c.SearchPodcasts); r != nil {
		out["replacement"] = bridge.FromPodcast(*r)
	}
	return out, nil
}

func (e *webEngine) SetPodcastFollowed(podcastID string, followed bool) error {
	c, err := session()
	if err != nil {
		return err
	}
	if err := c.SetPodcastFollowed(podcastID, followed); err != nil {
		return podcastErr(err)
	}
	nextUpForget() // the followed shows changed (webapp_podcastnextup.go)
	return nil
}

func (e *webEngine) LatestPodcastEpisodes() (any, error) {
	c, err := session()
	if err != nil {
		return nil, err
	}
	es, err := c.LatestPodcastEpisodes(podcastLatestLimit)
	if err != nil {
		return nil, podcastErr(err)
	}
	return map[string]any{"episodes": bridge.FromEpisodes(es)}, nil
}

func (e *webEngine) PodcastProgress() (any, error) {
	c, err := session()
	if err != nil {
		return nil, err
	}
	ps, err := c.PodcastProgress()
	if err != nil {
		return nil, podcastErr(err)
	}
	podRememberBookmarks(podMarksUserID(c), ps) // for resuming (webapp_podcastmarks.go)
	out := make([]podcastProgress, len(ps))
	for i, p := range ps {
		out[i] = podcastProgress{Episode: bridge.FromEpisode(p.Episode), PositionMS: p.PositionMS, Played: p.Played}
	}
	return map[string]any{"progress": out}, nil
}

//go:build webapp

package main

// Podcast episodes as YouTube videos (/api/podcasts/video,
// /api/podcasts/episodes/{id}/video): the engine searches YouTube for the
// video of an episode and remembers the answer in
// <config dir>/youtube-videos.json. It searches without a key by default
// (ytvideo.Web: YouTube's own web search, anonymously), or with the owner's
// optional Data API key (config.LoadYouTubeAPIKey) when one is set. The web
// UI then embeds YouTube's own player; nothing is downloaded from YouTube.
// The key is used here only and never answered.

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezerlogin"
	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/ytvideo"
)

var _ webapi.PodcastVideo = (*webEngine)(nil)

// ytSearchMax bounds one search (two Data API calls, or the web search, its
// results page fallback and up to three oEmbed checks). When it runs out
// (context.DeadlineExceeded) the keyless search counts it as a failure and
// backs off; a request the UI dropped (context.Canceled) does not.
const ytSearchMax = 20 * time.Second

// youTubeSignInMax: how long the "Sign in to YouTube" window may stay open.
const youTubeSignInMax = 15 * time.Minute

// youTubeSignIn shows the desktop app's "Sign in to YouTube" window and
// blocks until it is gone: nil once signed in, deezerlogin.ErrClosed when the
// user closed it. Nil where there is no such window (set by desktop_youtube.go).
var youTubeSignIn func(ctx context.Context) error

var ytSign struct {
	mu   sync.Mutex
	open bool
	last string
}

var (
	ytOnce   sync.Once
	ytFinder *ytvideo.Finder

	// ytWeb is the keyless searcher. One for the process, so its pacing and
	// backoff hold across searches.
	ytWeb = &ytvideo.Web{}

	// Variables so tests need no network and no Deezer session.
	ytSearcher = ytSearcherDefault
	ytMeta     = func(id string) (deezer.Episode, error) {
		c, err := session()
		if err != nil {
			return deezer.Episode{}, err
		}
		return c.EpisodeMeta(id)
	}

	// ytMetas keeps the episodes read for the answers (title, show, artwork),
	// so a video that plays again costs no Deezer call.
	ytMetas struct {
		mu sync.Mutex
		m  map[string]deezer.Episode
	}
)

// ytSearcherDefault searches with the Data API when a key is set, keyless
// otherwise.
func ytSearcherDefault(key string) ytvideo.Searcher {
	if key == "" {
		return ytWeb
	}
	return &ytvideo.API{Key: key}
}

// ytUserID is the signed-in Deezer user, "" when nobody is (a variable for tests).
var ytUserID = func() string {
	if c := curClient(); c != nil {
		return c.UserID()
	}
	return ""
}

// ytPositions keeps the video positions of each Deezer user in
// <config dir>/youtube-positions-<user id>.json, so the profiles of a Family
// plan do not share them.
var ytPositions struct {
	mu sync.Mutex
	by map[string]*ytvideo.Positions
}

func videoPositions() *ytvideo.Positions {
	uid := ytUserID()
	if uid == "" {
		return nil
	}
	ytPositions.mu.Lock()
	defer ytPositions.mu.Unlock()
	if p := ytPositions.by[uid]; p != nil {
		return p
	}
	path := ""
	if dir, err := config.Dir(); err == nil {
		path = filepath.Join(dir, "youtube-positions-"+uid+".json")
	}
	if ytPositions.by == nil {
		ytPositions.by = map[string]*ytvideo.Positions{}
	}
	p := ytvideo.LoadPositions(path, nil)
	ytPositions.by[uid] = p
	return p
}

// SetEpisodeVideoPosition saves (sec >= 0) or clears (sec < 0) where the
// owner is in an episode's video.
func (e *webEngine) SetEpisodeVideoPosition(id, videoID string, sec float64) error {
	p := videoPositions()
	if p == nil {
		return webapi.ErrNotLoggedIn
	}
	if sec < 0 {
		p.Clear(id)
		return nil
	}
	p.Set(id, videoID, sec)
	return nil
}

// ytMetaMax bounds ytMetas.
const ytMetaMax = 256

// episodeMeta reads an episode once per run.
func episodeMeta(id string) (deezer.Episode, error) {
	ytMetas.mu.Lock()
	ep, ok := ytMetas.m[id]
	ytMetas.mu.Unlock()
	if ok {
		return ep, nil
	}
	ep, err := ytMeta(id)
	if err != nil {
		if errors.Is(err, webapi.ErrNotLoggedIn) {
			return deezer.Episode{}, err
		}
		return deezer.Episode{}, webapi.Upstreamf("deezer: the episode could not be read")
	}
	ytMetas.mu.Lock()
	if ytMetas.m == nil || len(ytMetas.m) >= ytMetaMax {
		ytMetas.m = map[string]deezer.Episode{}
	}
	ytMetas.m[id] = ep
	ytMetas.mu.Unlock()
	return ep, nil
}

func ytEpisode(id string) (ytvideo.Episode, error) {
	ep, err := episodeMeta(id)
	if err != nil {
		return ytvideo.Episode{}, err
	}
	return ytvideo.Episode{
		Title: ep.Title, Show: ep.PodcastName, DurationSec: int(ep.DurationMS / 1000),
		Lang: ytvideo.GuessLang(ep.Title, ep.PodcastName, ep.Description),
	}, nil
}

// withEpisode adds what the UI shows of the episode while its video plays.
// The answer goes without it when Deezer cannot say.
func withEpisode(v webapi.EpisodeVideo) webapi.EpisodeVideo {
	if v.VideoID == "" {
		return v
	}
	if p := videoPositions(); p != nil {
		if sec, ok := p.Get(v.EpisodeID, v.VideoID); ok {
			v.ResumeSec = sec
		}
	}
	if ep, err := episodeMeta(v.EpisodeID); err == nil {
		v.Episode = &webapi.VideoEpisode{Title: ep.Title, Show: ep.PodcastName, ArtworkURL: ep.ArtworkURL, DurationMS: ep.DurationMS}
	}
	return v
}

func podcastVideos() *ytvideo.Finder {
	ytOnce.Do(func() {
		path := ""
		if dir, err := config.Dir(); err == nil {
			path = filepath.Join(dir, "youtube-videos.json")
		}
		ytFinder = ytvideo.NewFinder(path, nil)
	})
	return ytFinder
}

func (e *webEngine) PodcastVideoStatus() webapi.PodcastVideoStatus {
	ytSign.mu.Lock()
	sign := webapi.YouTubeSignIn{Available: youTubeSignIn != nil, Open: ytSign.open, Last: ytSign.last}
	ytSign.mu.Unlock()
	hasKey := config.LoadYouTubeAPIKey() != ""
	search := "web"
	if hasKey {
		search = "api"
	}
	return webapi.PodcastVideoStatus{
		Configured: !config.LoadPodcastVideosOff(),
		HasKey:     hasKey,
		Search:     search,
		KeyFromEnv: config.YouTubeAPIKeyFromEnv(),
		SignIn:     sign,
	}
}

// StartYouTubeSignIn opens the sign-in window in the background. A second
// call while it is open does nothing.
func (e *webEngine) StartYouTubeSignIn() error {
	run := youTubeSignIn
	if run == nil {
		return webapi.ErrNoSignInWindow
	}
	ytSign.mu.Lock()
	defer ytSign.mu.Unlock()
	if ytSign.open {
		return nil
	}
	ytSign.open = true
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), youTubeSignInMax)
		defer cancel()
		err := run(ctx)
		last := "signed_in"
		switch {
		case errors.Is(err, deezerlogin.ErrClosed), errors.Is(err, context.DeadlineExceeded):
			last = "closed"
		case err != nil:
			last = "failed"
			odlog.Warn("youtube sign-in window: %v", err)
		}
		ytSign.mu.Lock()
		ytSign.open, ytSign.last = false, last
		ytSign.mu.Unlock()
	}()
	return nil
}

func (e *webEngine) SetYouTubeAPIKey(key string) error {
	if config.YouTubeAPIKeyFromEnv() {
		return webapi.BadRequestf("the key is set by OPENDEEZER_YOUTUBE_API_KEY")
	}
	return config.SaveYouTubeAPIKey(key)
}

func (e *webEngine) SetPodcastVideosEnabled(on bool) error {
	return config.SavePodcastVideosOff(!on)
}

func episodeVideo(id string, configured bool, en ytvideo.Entry) webapi.EpisodeVideo {
	v := webapi.EpisodeVideo{EpisodeID: id, Configured: configured, Source: en.Source, UseAudio: en.UseAudio}
	if v.Source == "" {
		v.Source = ytvideo.SourceNone
	}
	if configured && en.VideoID != "" {
		v.VideoID, v.Title, v.Channel = en.VideoID, en.Title, en.Channel
		v.DurationSec, v.Confidence = en.DurationSec, en.Confidence
		v.Confident = en.Confidence >= ytvideo.Confident
	}
	return v
}

// errVideosOff answers a change while the episode videos are turned off.
var errVideosOff = webapi.BadRequestf("episode videos are turned off")

// ytErr turns a failure of a YouTube search into fixed, client-safe text.
func ytErr(err error) error {
	switch {
	case errors.Is(err, ytvideo.ErrNoKey):
		return webapi.BadRequestf("no YouTube API key is set")
	case errors.Is(err, ytvideo.ErrRateLimited), errors.Is(err, ytvideo.ErrBackoff):
		return webapi.Upstreamf("youtube: searches are paused for a few minutes")
	case errors.Is(err, ytvideo.ErrLayout):
		return webapi.Upstreamf("youtube: the search answer could not be read")
	case errors.Is(err, ytvideo.ErrKeyInvalid):
		return webapi.Upstreamf("youtube: the API key was refused")
	case errors.Is(err, ytvideo.ErrQuota):
		return webapi.Upstreamf("youtube: the API quota is used up for today")
	case errors.Is(err, ytvideo.ErrBadLink):
		return webapi.BadRequestf("not a YouTube video link")
	case errors.Is(err, ytvideo.ErrNotEmbeddable):
		return webapi.BadRequestf("this video cannot be played outside YouTube")
	case errors.Is(err, ytvideo.ErrUpstream), errors.Is(err, context.DeadlineExceeded):
		return webapi.Upstreamf("youtube: no answer")
	}
	return err
}

func (e *webEngine) EpisodeVideo(ctx context.Context, id string) (webapi.EpisodeVideo, error) {
	if config.LoadPodcastVideosOff() {
		return episodeVideo(id, false, ytvideo.Entry{}), nil
	}
	key := config.LoadYouTubeAPIKey()
	ctx, cancel := context.WithTimeout(ctx, ytSearchMax)
	defer cancel()
	en, err := podcastVideos().Find(ctx, id, ytSearcher(key), func() (ytvideo.Episode, error) { return ytEpisode(id) })
	if err != nil {
		switch {
		case errors.Is(err, ytvideo.ErrKeyInvalid), errors.Is(err, ytvideo.ErrQuota),
			errors.Is(err, ytvideo.ErrLayout), errors.Is(err, ytvideo.ErrRateLimited):
			odlog.Warn("podcast video: %v", err) // fixed text (an unreadable answer adds its key names), never the key
		}
		return webapi.EpisodeVideo{}, ytErr(err)
	}
	return withEpisode(episodeVideo(id, true, en)), nil
}

func (e *webEngine) SetEpisodeVideo(ctx context.Context, id string, p webapi.EpisodeVideoPatch) (webapi.EpisodeVideo, error) {
	if config.LoadPodcastVideosOff() {
		return webapi.EpisodeVideo{}, errVideosOff
	}
	key := config.LoadYouTubeAPIKey()
	f := podcastVideos()
	var en ytvideo.Entry
	if p.Link != nil {
		ctx, cancel := context.WithTimeout(ctx, ytSearchMax)
		defer cancel()
		var err error
		if en, err = f.SetLink(ctx, id, *p.Link, ytSearcher(key)); err != nil {
			return webapi.EpisodeVideo{}, ytErr(err)
		}
	}
	if p.UseAudio != nil {
		var ok bool
		if en, ok = f.SetUseAudio(id, *p.UseAudio); !ok {
			return webapi.EpisodeVideo{}, &webapi.StatusError{Code: 404, Err: errors.New("no video is known for this episode")}
		}
	}
	return withEpisode(episodeVideo(id, true, en)), nil
}

func (e *webEngine) ForgetEpisodeVideo(id string) error {
	podcastVideos().Forget(id)
	return nil
}

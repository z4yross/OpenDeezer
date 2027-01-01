package webapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

// PodcastVideo plays a podcast episode as its YouTube video: the engine finds
// the video (with YouTube's own web search, anonymously, or with the owner's
// optional YouTube Data API key) and remembers it per episode; the web UI
// embeds YouTube's player. An engine that has it implements this interface
// next to Engine; without it every /api/podcasts/video and
// /api/podcasts/episodes/{id}/video route answers 501.
//
// The key is written here and never read back: no answer carries it. The web
// host serves these routes to the desktop UI only (local_only), so neither a
// joined device nor an integration token can make the engine search YouTube.
type PodcastVideo interface {
	// PodcastVideoStatus is the body of GET /api/podcasts/video.
	PodcastVideoStatus() PodcastVideoStatus
	// SetYouTubeAPIKey stores the optional key ("" removes it).
	SetYouTubeAPIKey(key string) error
	// SetPodcastVideosEnabled turns the episode videos on or off.
	SetPodcastVideosEnabled(on bool) error
	// EpisodeVideo finds (or remembers) the video of an episode.
	EpisodeVideo(ctx context.Context, episodeID string) (EpisodeVideo, error)
	// SetEpisodeVideo applies the owner's correction: another video (Link)
	// or Deezer's audio instead of the video (UseAudio).
	SetEpisodeVideo(ctx context.Context, episodeID string, p EpisodeVideoPatch) (EpisodeVideo, error)
	// ForgetEpisodeVideo drops what is remembered: the next GET searches again.
	ForgetEpisodeVideo(episodeID string) error
	// SetEpisodeVideoPosition saves where the owner is in the episode's video
	// (seconds), for the signed-in Deezer user; a negative value clears it.
	// It is the video's own position: Deezer's audio progress is not touched.
	SetEpisodeVideoPosition(episodeID, videoID string, sec float64) error
	// StartYouTubeSignIn opens the desktop app's "Sign in to YouTube" window
	// (it returns at once; PodcastVideoStatus follows it). An engine without
	// the window answers ErrNoSignInWindow.
	StartYouTubeSignIn() error
}

// ErrNoSignInWindow says this engine has no YouTube sign-in window (only the
// Windows desktop app has one).
var ErrNoSignInWindow = &StatusError{Code: http.StatusNotFound, Err: errors.New("there is no YouTube sign-in window here")}

// PodcastVideoStatus is the body of GET and PUT /api/podcasts/video.
type PodcastVideoStatus struct {
	// Configured: the episode videos are on (the default; no key needed).
	Configured bool `json:"configured"`
	// HasKey: an optional YouTube Data API key is set; searches use it.
	HasKey bool `json:"hasKey"`
	// Search is how episodes are searched: "web" (YouTube's own web search,
	// anonymously, no key) or "api" (the Data API with the key).
	Search string `json:"search"`
	// KeyFromEnv: the key comes from $OPENDEEZER_YOUTUBE_API_KEY, which PUT
	// cannot change.
	KeyFromEnv bool `json:"keyFromEnv"`
	// SignIn is the "Sign in to YouTube" window of the desktop app.
	SignIn YouTubeSignIn `json:"signIn"`
}

// YouTubeSignIn is the state of the "Sign in to YouTube" window. The engine
// never knows whether the profile is still signed in: Last only says how the
// last window ended.
type YouTubeSignIn struct {
	// Available: this app has the window (the Windows desktop app).
	Available bool `json:"available"`
	// Open: the window is showing.
	Open bool `json:"open"`
	// Last: "" (none yet), "signed_in", "closed" or "failed".
	Last string `json:"last"`
}

// PodcastVideoKey is the body of PUT /api/podcasts/video: either or both.
type PodcastVideoKey struct {
	// APIKey is the optional Data API key; "" removes it.
	APIKey *string `json:"apiKey"`
	// Enabled turns the episode videos on or off.
	Enabled *bool `json:"enabled"`
}

// EpisodeVideo is the body of the /api/podcasts/episodes/{id}/video routes.
type EpisodeVideo struct {
	EpisodeID  string `json:"episodeId"`
	Configured bool   `json:"configured"`
	// VideoID is "" when no video matches (or the feature is off).
	VideoID     string  `json:"videoId"`
	Title       string  `json:"title"`
	Channel     string  `json:"channel"`
	DurationSec int     `json:"durationSec"`
	Confidence  float64 `json:"confidence"`
	// Confident: the UI plays the video by default; otherwise it offers it.
	Confident bool `json:"confident"`
	// Source: "search", "link" (set by the owner) or "none".
	Source string `json:"source"`
	// UseAudio: the owner chose Deezer's audio for this episode.
	UseAudio bool `json:"useAudio"`
	// ResumeSec is where the owner stopped in this video, 0 when nowhere.
	ResumeSec float64 `json:"resumeSec"`
	// Episode is what the UI shows while the video plays; absent without a
	// video or when Deezer could not say.
	Episode *VideoEpisode `json:"episode,omitempty"`
}

// VideoEpisode is the episode of an EpisodeVideo.
type VideoEpisode struct {
	Title      string `json:"title"`
	Show       string `json:"show"`
	ArtworkURL string `json:"artworkUrl"`
	DurationMS int64  `json:"durationMs"`
}

// VideoPosition is the body of PUT /api/podcasts/episodes/{id}/video-position.
type VideoPosition struct {
	VideoID     string   `json:"videoId"`
	PositionSec *float64 `json:"positionSec"`
}

// EpisodeVideoPatch is the body of PUT /api/podcasts/episodes/{id}/video.
type EpisodeVideoPatch struct {
	// Link is a YouTube link or video id to use instead of the match.
	Link *string `json:"link"`
	// UseAudio switches between Deezer's audio (true) and the video (false).
	UseAudio *bool `json:"useAudio"`
}

const maxVideoLink = 512

func (h *Handler) podcastVideo() (PodcastVideo, error) {
	v, ok := h.eng.(PodcastVideo)
	if !ok {
		return nil, &StatusError{Code: http.StatusNotImplemented, Err: errors.New("podcast videos are not available")}
	}
	return v, nil
}

func (h *Handler) podcastVideoRoutes() {
	h.handle("GET /api/podcasts/video", func(*http.Request) (any, error) {
		v, err := h.podcastVideo()
		if err != nil {
			return nil, err
		}
		return v.PodcastVideoStatus(), nil
	})
	h.handle("PUT /api/podcasts/video", func(r *http.Request) (any, error) {
		v, err := h.podcastVideo()
		if err != nil {
			return nil, err
		}
		var p PodcastVideoKey
		if err := decode(r, &p); err != nil {
			return nil, err
		}
		if p.APIKey == nil && p.Enabled == nil {
			return nil, BadRequestf("apiKey or enabled is required")
		}
		if p.APIKey != nil {
			key := strings.TrimSpace(*p.APIKey)
			if len(key) > 200 || strings.ContainsAny(key, " \t\r\n") {
				return nil, BadRequestf("apiKey is not a YouTube API key")
			}
			if err := v.SetYouTubeAPIKey(key); err != nil {
				return nil, err
			}
		}
		if p.Enabled != nil {
			if err := v.SetPodcastVideosEnabled(*p.Enabled); err != nil {
				return nil, err
			}
		}
		return v.PodcastVideoStatus(), nil
	})
	h.handle("POST /api/podcasts/video/youtube-sign-in", func(*http.Request) (any, error) {
		v, err := h.podcastVideo()
		if err != nil {
			return nil, err
		}
		if err := v.StartYouTubeSignIn(); err != nil {
			return nil, err
		}
		return v.PodcastVideoStatus(), nil
	})
	h.handle("GET /api/podcasts/episodes/{id}/video", func(r *http.Request) (any, error) {
		v, err := h.podcastVideo()
		if err != nil {
			return nil, err
		}
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		return v.EpisodeVideo(r.Context(), id)
	})
	h.handle("PUT /api/podcasts/episodes/{id}/video", func(r *http.Request) (any, error) {
		v, err := h.podcastVideo()
		if err != nil {
			return nil, err
		}
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		var p EpisodeVideoPatch
		if err := decode(r, &p); err != nil {
			return nil, err
		}
		if p.Link == nil && p.UseAudio == nil {
			return nil, BadRequestf("link or useAudio is required")
		}
		if p.Link != nil && len(*p.Link) > maxVideoLink {
			return nil, BadRequestf("link is too long")
		}
		return v.SetEpisodeVideo(r.Context(), id, p)
	})
	h.handle("PUT /api/podcasts/episodes/{id}/video-position", func(r *http.Request) (any, error) {
		v, err := h.podcastVideo()
		if err != nil {
			return nil, err
		}
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		var p VideoPosition
		if err := decode(r, &p); err != nil {
			return nil, err
		}
		if p.PositionSec == nil || *p.PositionSec < 0 || *p.PositionSec > 7*24*3600 || !validVideoID(p.VideoID) {
			return nil, BadRequestf("videoId and positionSec (0 or more) are required")
		}
		return nil, v.SetEpisodeVideoPosition(id, p.VideoID, *p.PositionSec)
	})
	h.handle("DELETE /api/podcasts/episodes/{id}/video-position", func(r *http.Request) (any, error) {
		v, err := h.podcastVideo()
		if err != nil {
			return nil, err
		}
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		return nil, v.SetEpisodeVideoPosition(id, "", -1)
	})
	h.handle("DELETE /api/podcasts/episodes/{id}/video", func(r *http.Request) (any, error) {
		v, err := h.podcastVideo()
		if err != nil {
			return nil, err
		}
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		return nil, v.ForgetEpisodeVideo(id)
	})
}

// validVideoID: the shape of a YouTube video id.
func validVideoID(id string) bool {
	if len(id) != 11 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

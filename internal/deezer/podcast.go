package deezer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"

	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
)

// SearchPodcasts finds shows via the public REST /search/podcast endpoint.
// A show Deezer has disabled comes back with Unavailable set.
func (c *Client) SearchPodcasts(query string) ([]Podcast, error) {
	b, err := c.restGet("/search/podcast?q=" + url.QueryEscape(query) + "&limit=40")
	if err != nil {
		return nil, err
	}
	ps, _, err := restPodcasts(b)
	return ps, err
}

// searchEpisodesMax is how many episodes one episode search asks for.
const searchEpisodesMax = 40

// SearchEpisodes finds episodes by keyword. The public REST API has no
// episode search, so this asks the gw deezer.pageSearch method (what Deezer's
// own search page uses) and keeps its EPISODE section, in Deezer's order.
// Episodes Deezer marks unavailable are left out.
func (c *Client) SearchEpisodes(query string) ([]Episode, error) {
	if !c.LoggedIn() {
		return nil, fmt.Errorf("not logged in")
	}
	body := fmt.Sprintf(`{"query":%s,"start":0,"nb":%d,"suggest":false,"artist_suggest":false,"top_tracks":false}`,
		jsonEsc(query), searchEpisodesMax)
	b, err := c.gw("deezer.pageSearch", body)
	if err != nil {
		return nil, err
	}
	return parseGwSearchEpisodes(b)
}

// parseGwSearchEpisodes reads the EPISODE section of a deezer.pageSearch
// answer. A section that is missing, or an empty list in place of an object,
// is no episodes rather than an error.
func parseGwSearchEpisodes(b []byte) ([]Episode, error) {
	var env struct {
		Results struct {
			Episode json.RawMessage `json:"EPISODE"`
		} `json:"results"`
	}
	if err := json.Unmarshal(b, &env); err != nil {
		return nil, err
	}
	var sec struct {
		Data []struct {
			ID          flexID  `json:"EPISODE_ID"`
			Title       string  `json:"EPISODE_TITLE"`
			Description string  `json:"EPISODE_DESCRIPTION"`
			Duration    flexNum `json:"DURATION"`
			Published   string  `json:"EPISODE_PUBLISHED_TIMESTAMP"`
			ImageMD5    string  `json:"EPISODE_IMAGE_MD5"`
			ShowID      flexID  `json:"SHOW_ID"`
			ShowName    string  `json:"SHOW_NAME"`
			ShowArtMD5  string  `json:"SHOW_ART_MD5"`
			Available   gwFlag  `json:"AVAILABLE"`
		} `json:"data"`
	}
	// No section, null, or an empty section sent as [] instead of {"data":[]}.
	raw := bytes.TrimSpace(env.Results.Episode)
	if len(raw) == 0 || raw[0] == '[' || string(raw) == "null" {
		return []Episode{}, nil
	}
	if err := json.Unmarshal(raw, &sec); err != nil {
		return nil, fmt.Errorf("deezer gw deezer.pageSearch: episodes: %w", err)
	}
	out := make([]Episode, 0, len(sec.Data))
	for _, e := range sec.Data {
		if e.ID == "" || e.Available == gwNo {
			continue
		}
		art := e.ImageMD5
		if art == "" {
			art = e.ShowArtMD5
		}
		out = append(out, Episode{
			ID: string(e.ID), Title: e.Title, Description: e.Description,
			ArtworkURL: gwTalkCover(art), DurationMS: int64(float64(e.Duration) * 1000),
			ReleaseDate: e.Published, PodcastName: e.ShowName, PodcastID: string(e.ShowID),
		})
	}
	return out, nil
}

// gwFlag is a gw yes/no sent as a bool, a number or a numeric string
// (true, 1, "1"). Absent, null or anything else is unknown.
type gwFlag int

const (
	gwUnknown gwFlag = iota
	gwYes
	gwNo
)

func (f *gwFlag) UnmarshalJSON(b []byte) error {
	switch strings.Trim(strings.TrimSpace(string(b)), `"`) {
	case "true", "1":
		*f = gwYes
	case "false", "0":
		*f = gwNo
	default:
		*f = gwUnknown
	}
	return nil
}

// gwTalkCover builds a 250x250 podcast artwork URL from an md5 image hash.
func gwTalkCover(md5 string) string {
	if md5 == "" {
		return ""
	}
	return "https://e-cdns-images.dzcdn.net/images/talk/" + md5 + "/250x250-000000-80-0-0.jpg"
}

// PodcastEpisodes lists a show's episodes (public REST). It pages with
// index/limit (mirrors AlbumTracks) until a short page or absent "next",
// bounded by maxTracks. Without pagination only the first 100 episodes would
// be returned and the rest silently lost.
//
// When the public list is empty although it reports a non-zero total, the
// account's own view (Pipe) is asked instead, for the newest pipeEpisodesMax
// episodes. That is also empty for a show Deezer has disabled, the one case
// seen so far: such a show has no episodes in any API.
func (c *Client) PodcastEpisodes(podcastID string) ([]Episode, error) {
	return c.PodcastEpisodesUntil(podcastID, maxTracks, nil)
}

// PodcastEpisodesUntil is PodcastEpisodes reading at most limit episodes,
// newest first, and stopping after the page for which done (when not nil)
// reports true. done sees every episode read so far.
func (c *Client) PodcastEpisodesUntil(podcastID string, limit int, done func([]Episode) bool) ([]Episode, error) {
	var out []Episode
	total := 0
	for index := 0; index < limit; index += albumPageSize {
		b, err := c.restGet(fmt.Sprintf("/podcast/%s/episodes?limit=%d&index=%d", podcastID, albumPageSize, index))
		if err != nil {
			return nil, err
		}
		var r struct {
			Data []struct {
				ID            json.Number `json:"id"`
				Title         string      `json:"title"`
				Description   string      `json:"description"`
				ReleaseDate   string      `json:"release_date"`
				Duration      json.Number `json:"duration"`
				PictureMedium string      `json:"picture_medium"`
			} `json:"data"`
			Total int    `json:"total"`
			Next  string `json:"next"`
		}
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, err
		}
		if index == 0 {
			total = r.Total
		}
		for _, e := range r.Data {
			dur, _ := e.Duration.Int64()
			out = append(out, Episode{
				ID: e.ID.String(), Title: e.Title, Description: e.Description,
				ReleaseDate: e.ReleaseDate, DurationMS: dur * 1000, ArtworkURL: e.PictureMedium,
			})
		}
		if len(r.Data) < albumPageSize || r.Next == "" || (done != nil && done(out)) {
			break
		}
	}
	if len(out) > limit {
		out = out[:limit]
	}
	if len(out) == 0 && total > 0 && c.LoggedIn() {
		eps, err := c.podcastEpisodesPipe(podcastID)
		if err != nil {
			// "Podcast does not exist" is Pipe's answer for a disabled show.
			odlog.Debug("podcast %s: no episodes from the public API or from pipe", podcastID)
			return []Episode{}, nil
		}
		if len(eps) > limit {
			eps = eps[:limit]
		}
		return eps, nil
	}
	return out, nil
}

// EpisodeMeta fetches a single episode's metadata (title, podcast name, artwork)
// via the public REST /episode/{id} endpoint. Used to enrich now-playing after
// DZPlayEpisode (which only receives the id + duration from the caller).
func (c *Client) EpisodeMeta(id string) (Episode, error) {
	b, err := c.restGet("/episode/" + id)
	if err != nil {
		return Episode{}, err
	}
	var r struct {
		ID            json.Number `json:"id"`
		Title         string      `json:"title"`
		Description   string      `json:"description"`
		Duration      json.Number `json:"duration"`
		ReleaseDate   string      `json:"release_date"`
		PictureMedium string      `json:"picture_medium"`
		Podcast       struct {
			ID    json.Number `json:"id"`
			Title string      `json:"title"`
		} `json:"podcast"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return Episode{}, err
	}
	dur, _ := r.Duration.Int64()
	return Episode{
		ID: r.ID.String(), Title: r.Title, Description: r.Description,
		ReleaseDate: r.ReleaseDate, DurationMS: dur * 1000,
		ArtworkURL: r.PictureMedium, PodcastName: r.Podcast.Title,
		PodcastID: r.Podcast.ID.String(),
	}, nil
}

// PodcastEpisodeStream resolves an episode to a plain (unencrypted) MP3 stream
// via gw episode.getData. The player decodes it directly (no Blowfish).
func (c *Client) PodcastEpisodeStream(episodeID string) (*StreamPlan, error) {
	if !c.LoggedIn() {
		return nil, fmt.Errorf("not logged in")
	}
	b, err := c.gw("episode.getData", fmt.Sprintf(`{"episode_id":%s}`, jsonEsc(episodeID)))
	if err != nil {
		return nil, err
	}
	var r struct {
		Results map[string]json.RawMessage `json:"results"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}

	// Diagnostics: log every key + a value preview so the real stream-url field can
	// be identified from a single playback attempt ($OPENDEEZER_LOG=debug).
	keys := make([]string, 0, len(r.Results))
	for k := range r.Results {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	odlog.Debug("episode %s gw keys: %s", episodeID, strings.Join(keys, ","))
	for _, k := range keys {
		odlog.Debug("episode %s field %s = %s", episodeID, k, preview(r.Results[k]))
	}

	// Fast path: the direct (DRM-free) MP3 URL field name has varied across the
	// API; try the known ones first.
	for _, k := range []string{"EPISODE_DIRECT_STREAM_URL", "DIRECT_STREAM_URL", "EPISODE_STREAM_URL", "MEDIA_URL"} {
		if raw, ok := r.Results[k]; ok {
			var u string
			if json.Unmarshal(raw, &u) == nil && strings.HasPrefix(u, "http") {
				odlog.Info("episode %s: stream url from field %s", episodeID, k)
				return &StreamPlan{CDNURL: u, TrackID: episodeID, Format: "MP3", Encrypted: false}, nil
			}
		}
	}

	// Generic fallback: scan all fields for an http(s) value that looks like a
	// media stream (not artwork), so a renamed field still resolves. Prefer keys
	// mentioning STREAM/MEDIA/URL; skip picture/image/cover fields.
	if u, k := findStreamURL(r.Results); u != "" {
		odlog.Info("episode %s: stream url detected from field %s", episodeID, k)
		return &StreamPlan{CDNURL: u, TrackID: episodeID, Format: "MP3", Encrypted: false}, nil
	}

	return nil, fmt.Errorf("episode %s: no direct stream url (gw keys: %s)", episodeID, strings.Join(keys, ","))
}

// preview renders a raw JSON value as a short string for logging.
func preview(raw json.RawMessage) string {
	s := string(raw)
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// findStreamURL scans gw results for the best http(s) URL that looks like an
// audio stream (skipping artwork), returning the value and its field name.
func findStreamURL(results map[string]json.RawMessage) (string, string) {
	var bestURL, bestKey string
	bestScore := 0
	for k, raw := range results {
		var v string
		if json.Unmarshal(raw, &v) != nil || !strings.HasPrefix(v, "http") {
			continue
		}
		ku := strings.ToUpper(k)
		if strings.Contains(ku, "PICTURE") || strings.Contains(ku, "IMAGE") || strings.Contains(ku, "COVER") {
			continue
		}
		lv := strings.ToLower(v)
		if strings.HasSuffix(lv, ".jpg") || strings.HasSuffix(lv, ".jpeg") || strings.HasSuffix(lv, ".png") || strings.HasSuffix(lv, ".gif") {
			continue
		}
		score := 1
		switch {
		case strings.Contains(ku, "STREAM"):
			score = 3
		case strings.Contains(ku, "MEDIA") || strings.Contains(ku, "URL"):
			score = 2
		}
		if score > bestScore {
			bestScore, bestURL, bestKey = score, v, k
		}
	}
	return bestURL, bestKey
}

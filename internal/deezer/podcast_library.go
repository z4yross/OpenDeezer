package deezer

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"

	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
)

// The account's podcast library: followed shows, follow/unfollow, the latest
// episodes of followed shows and listening progress, plus the popular shows.
//
// Where each call goes, and how sure the shape is:
//   - PopularPodcasts: public REST GET /chart/0/podcasts. Shape checked
//     against the live API (no account needed).
//   - FollowedPodcasts: Pipe GetFavoritePodcasts first; when that fails,
//     public REST GET /user/{id}/podcasts, whose shape was checked against
//     the live API for a public profile (it answers "no data" for a profile
//     that is not public, hence second).
//   - SetPodcastFollowed, LatestPodcastEpisodes, PodcastProgress: Pipe only.
//     Operation names and response shapes come from the
//     music-assistant/deezer-python-gql queries and recorded fixtures; not
//     validated against a live account here.

const (
	podcastPageSize = 50
	podcastMaxShows = 1000
	// latestEpisodesMax bounds the per-episode metadata lookups of
	// LatestPodcastEpisodes (the Pipe list carries ids and dates only).
	latestEpisodesMax = 30
)

// Fragments are inlined: one request, one operation.
const (
	gqlPodcastFields = `id displayTitle description cover { urls(pictureRequest: {width: 500, height: 500}) }`

	gqlFavoritePodcasts = `query GetFavoritePodcasts($first: Int = 50, $after: String) {
  me { userFavorites { podcasts(first: $first, after: $after) {
    edges { cursor node { ` + gqlPodcastFields + ` } }
    pageInfo { hasNextPage endCursor }
  } } }
}`

	gqlAddPodcast = `mutation AddPodcastToFavorite($podcastId: String!) {
  addPodcastToFavorite(podcastId: $podcastId) { podcast { id } }
}`

	gqlRemovePodcast = `mutation RemovePodcastFromFavorite($podcastId: String!) {
  removePodcastFromFavorite(podcastId: $podcastId) { podcast { id } }
}`

	gqlLatestEpisodes = `query GetLatestPodcastEpisodes {
  me { rawLatestPodcastEpisodes { id publicationDate } }
}`

	gqlEpisodeBookmarks = `query GetPodcastEpisodeBookmarks($first: Int = 50, $after: String) {
  me { podcastEpisodeBookmarks(first: $first, after: $after) {
    edges { cursor node {
      episode { id title description duration publicationDate
        cover { urls(pictureRequest: {width: 500, height: 500}) }
        podcast { id displayTitle } }
      position isPlayed
    } }
    pageInfo { hasNextPage endCursor }
  } }
}`
)

// flexID decodes an id sent as a JSON string or number.
type flexID string

func (f *flexID) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "null" {
		return nil
	}
	*f = flexID(strings.Trim(s, `"`))
	return nil
}

// flexNum decodes a number sent as a JSON number or a numeric string; anything
// else is 0.
type flexNum float64

func (f *flexNum) UnmarshalJSON(b []byte) error {
	var n json.Number
	if json.Unmarshal([]byte(strings.Trim(strings.TrimSpace(string(b)), `"`)), &n) == nil {
		v, _ := n.Float64()
		*f = flexNum(v)
	}
	return nil
}

type gqlCover struct {
	URLs []string `json:"urls"`
}

func (c *gqlCover) first() string {
	if c == nil || len(c.URLs) == 0 {
		return ""
	}
	return c.URLs[0]
}

type gqlPodcast struct {
	ID           flexID    `json:"id"`
	DisplayTitle string    `json:"displayTitle"`
	Description  string    `json:"description"`
	Cover        *gqlCover `json:"cover"`
}

func (p gqlPodcast) toPodcast() Podcast {
	return Podcast{ID: string(p.ID), Name: p.DisplayTitle, Description: p.Description, ArtworkURL: p.Cover.first()}
}

type gqlPageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

// restPodcasts decodes a public REST podcast list ({"data":[...]}).
func restPodcasts(b []byte) ([]Podcast, string, error) {
	var r struct {
		Data []struct {
			ID            flexID `json:"id"`
			Title         string `json:"title"`
			Description   string `json:"description"`
			PictureMedium string `json:"picture_medium"`
			Picture       string `json:"picture"`
			NbEpisodes    int    `json:"nb_episodes"`
		} `json:"data"`
		Next string `json:"next"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, "", err
	}
	out := make([]Podcast, 0, len(r.Data))
	for _, p := range r.Data {
		if p.ID == "" {
			continue
		}
		art := p.PictureMedium
		if art == "" {
			art = p.Picture
		}
		out = append(out, Podcast{
			ID: string(p.ID), Name: p.Title, Description: p.Description,
			ArtworkURL: art, EpisodeCount: p.NbEpisodes,
		})
	}
	return out, r.Next, nil
}

// PopularPodcasts returns the podcast chart (public REST).
func (c *Client) PopularPodcasts() ([]Podcast, error) {
	b, err := c.restGet("/chart/0/podcasts?limit=50")
	if err != nil {
		return nil, err
	}
	ps, _, err := restPodcasts(b)
	return ps, err
}

// FollowedPodcasts lists the shows the account follows, most recent first as
// Deezer returns them.
func (c *Client) FollowedPodcasts() ([]Podcast, error) {
	if !c.LoggedIn() {
		return nil, fmt.Errorf("not logged in")
	}
	ps, err := c.followedPodcastsPipe()
	if err == nil {
		return ps, nil
	}
	rest, rerr := c.followedPodcastsREST()
	if rerr != nil {
		odlog.Warn("deezer rest user podcasts failed after the pipe call did")
		return nil, err // the Pipe error is the informative one
	}
	return rest, nil
}

func (c *Client) followedPodcastsPipe() ([]Podcast, error) {
	var out []Podcast
	after := ""
	for len(out) < podcastMaxShows {
		vars := map[string]any{"first": podcastPageSize}
		if after != "" {
			vars["after"] = after
		}
		var r struct {
			Me *struct {
				UserFavorites *struct {
					Podcasts *struct {
						Edges []struct {
							Node *gqlPodcast `json:"node"`
						} `json:"edges"`
						PageInfo gqlPageInfo `json:"pageInfo"`
					} `json:"podcasts"`
				} `json:"userFavorites"`
			} `json:"me"`
		}
		if err := c.pipe("GetFavoritePodcasts", gqlFavoritePodcasts, vars, &r); err != nil {
			if len(out) > 0 {
				return out, nil // keep what we have on a mid-list error
			}
			return nil, err
		}
		if r.Me == nil || r.Me.UserFavorites == nil || r.Me.UserFavorites.Podcasts == nil {
			if len(out) > 0 {
				return out, nil
			}
			return nil, pipeFail("GetFavoritePodcasts", "decode", "me.userFavorites.podcasts is missing", nil)
		}
		page := r.Me.UserFavorites.Podcasts
		for _, e := range page.Edges {
			if e.Node != nil && e.Node.ID != "" {
				out = append(out, e.Node.toPodcast())
			}
		}
		if !page.PageInfo.HasNextPage || page.PageInfo.EndCursor == "" || page.PageInfo.EndCursor == after {
			break
		}
		after = page.PageInfo.EndCursor
	}
	if out == nil {
		out = []Podcast{}
	}
	return out, nil
}

func (c *Client) followedPodcastsREST() ([]Podcast, error) {
	out := []Podcast{}
	for index := 0; index < podcastMaxShows; index += 100 {
		b, err := c.restGet(fmt.Sprintf("/user/%s/podcasts?limit=100&index=%d", c.uid(), index))
		if err != nil {
			return nil, err
		}
		page, next, err := restPodcasts(b)
		if err != nil {
			return nil, err
		}
		out = append(out, page...)
		if len(page) < 100 || next == "" {
			break
		}
	}
	return out, nil
}

// SetPodcastFollowed follows (on) or unfollows a show.
func (c *Client) SetPodcastFollowed(podcastID string, on bool) error {
	op, query, field := "AddPodcastToFavorite", gqlAddPodcast, "addPodcastToFavorite"
	if !on {
		op, query, field = "RemovePodcastFromFavorite", gqlRemovePodcast, "removePodcastFromFavorite"
	}
	var r map[string]json.RawMessage
	if err := c.pipe(op, query, map[string]any{"podcastId": podcastID}, &r); err != nil {
		return err
	}
	// The mutation answers with the podcast; null means it did nothing.
	if v, ok := r[field]; !ok || string(v) == "null" {
		return pipeFail(op, "decode", "the mutation returned nothing", nil)
	}
	return nil
}

// LatestPodcastEpisodes returns the newest episodes of the followed shows,
// newest first, at most limit (and latestEpisodesMax). The Pipe list holds ids
// and dates only, so each episode costs one public REST lookup; an episode
// whose lookup fails is returned with its id and date alone.
func (c *Client) LatestPodcastEpisodes(limit int) ([]Episode, error) {
	var r struct {
		Me *struct {
			Latest []struct {
				ID              flexID `json:"id"`
				PublicationDate string `json:"publicationDate"`
			} `json:"rawLatestPodcastEpisodes"`
		} `json:"me"`
	}
	if err := c.pipe("GetLatestPodcastEpisodes", gqlLatestEpisodes, nil, &r); err != nil {
		return nil, err
	}
	if r.Me == nil {
		return nil, pipeFail("GetLatestPodcastEpisodes", "decode", "me is missing", nil)
	}
	raw := r.Me.Latest
	sort.SliceStable(raw, func(i, j int) bool { return raw[i].PublicationDate > raw[j].PublicationDate })
	if limit <= 0 || limit > latestEpisodesMax {
		limit = latestEpisodesMax
	}
	out := make([]Episode, 0, limit)
	for _, e := range raw {
		if e.ID == "" {
			continue
		}
		if len(out) == limit {
			break
		}
		out = append(out, Episode{ID: string(e.ID), ReleaseDate: e.PublicationDate})
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i := range out {
		wg.Add(1)
		go func(ep *Episode) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if meta, err := c.EpisodeMeta(ep.ID); err == nil && meta.ID != "" {
				if meta.ReleaseDate == "" {
					meta.ReleaseDate = ep.ReleaseDate
				}
				*ep = meta
			}
		}(&out[i])
	}
	wg.Wait()
	return out, nil
}

// PodcastProgress returns the account's episode bookmarks: where it stopped in
// each episode it started, most recent first as Deezer returns them (first
// two pages).
func (c *Client) PodcastProgress() ([]EpisodeProgress, error) {
	out := []EpisodeProgress{}
	after := ""
	for page := 0; page < 2; page++ {
		vars := map[string]any{"first": podcastPageSize}
		if after != "" {
			vars["after"] = after
		}
		var r struct {
			Me *struct {
				Bookmarks *struct {
					Edges []struct {
						Node *struct {
							Episode *struct {
								ID              flexID    `json:"id"`
								Title           string    `json:"title"`
								Description     string    `json:"description"`
								Duration        flexNum   `json:"duration"` // seconds
								PublicationDate string    `json:"publicationDate"`
								Cover           *gqlCover `json:"cover"`
								Podcast         *struct {
									ID           flexID `json:"id"`
									DisplayTitle string `json:"displayTitle"`
								} `json:"podcast"`
							} `json:"episode"`
							Position flexNum `json:"position"` // seconds
							IsPlayed bool    `json:"isPlayed"`
						} `json:"node"`
					} `json:"edges"`
					PageInfo gqlPageInfo `json:"pageInfo"`
				} `json:"podcastEpisodeBookmarks"`
			} `json:"me"`
		}
		if err := c.pipe("GetPodcastEpisodeBookmarks", gqlEpisodeBookmarks, vars, &r); err != nil {
			if len(out) > 0 {
				return out, nil
			}
			return nil, err
		}
		if r.Me == nil || r.Me.Bookmarks == nil {
			if len(out) > 0 {
				return out, nil
			}
			return nil, pipeFail("GetPodcastEpisodeBookmarks", "decode", "me.podcastEpisodeBookmarks is missing", nil)
		}
		for _, e := range r.Me.Bookmarks.Edges {
			if e.Node == nil || e.Node.Episode == nil || e.Node.Episode.ID == "" {
				continue
			}
			ep := e.Node.Episode
			p := EpisodeProgress{
				Episode: Episode{
					ID: string(ep.ID), Title: ep.Title, Description: ep.Description,
					DurationMS: int64(float64(ep.Duration) * 1000), ReleaseDate: ep.PublicationDate,
					ArtworkURL: ep.Cover.first(),
				},
				PositionMS: int64(float64(e.Node.Position) * 1000),
				Played:     e.Node.IsPlayed,
			}
			if ep.Podcast != nil {
				p.Episode.PodcastID, p.Episode.PodcastName = string(ep.Podcast.ID), ep.Podcast.DisplayTitle
			}
			out = append(out, p)
		}
		pi := r.Me.Bookmarks.PageInfo
		if !pi.HasNextPage || pi.EndCursor == "" || pi.EndCursor == after {
			break
		}
		after = pi.EndCursor
	}
	return out, nil
}

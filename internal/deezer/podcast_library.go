package deezer

import (
	"encoding/json"
	"fmt"
	"net/url"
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
//   - LatestPodcastEpisodes, PodcastProgress: Pipe only. Queries checked
//     against a live account.
//   - SetPodcastFollowed: Pipe only. The mutations exist in the live schema
//     with these arguments; they were not run.
//
// A show Deezer has disabled stays in the account's lists: the public API
// answers "available": false and no episodes (with a non-zero total), gw says
// "show disabled" and Pipe "Podcast does not exist". Pipe resolves every list
// entry that points at such a show or at one of its episodes to null, next to
// a field error; those entries are skipped (see pipePartial).

const (
	podcastPageSize = 50
	podcastMaxShows = 1000
	// latestEpisodesMax bounds the per-episode metadata lookups of
	// LatestPodcastEpisodes (the Pipe list carries ids and dates only).
	latestEpisodesMax = 30
	// pipeEpisodesMax is the page size of the Pipe episode list. Pipe prices
	// this query at 26 per requested episode and refuses above 25000.
	pipeEpisodesMax = 900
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

	// podcast is non-null on PodcastEpisode: an episode whose show is gone
	// comes back as null, which is how unplayable episodes are told apart.
	gqlEpisodeFields = `id title description duration publicationDate
    cover { urls(pictureRequest: {width: 500, height: 500}) }
    podcast { id displayTitle }`

	gqlEpisodesByIds = `query GetPodcastEpisodesByIds($ids: [String!]!) {
  podcastEpisodesByIds(ids: $ids) { ` + gqlEpisodeFields + ` }
}`

	gqlPodcastEpisodes = `query GetPodcastEpisodes($podcastId: String!, $first: Int!) {
  podcast(podcastId: $podcastId) { episodes(first: $first) {
    edges { node { ` + gqlEpisodeFields + ` } }
  } }
}`

	gqlEpisodeBookmarks = `query GetPodcastEpisodeBookmarks($first: Int = 50, $after: String) {
  me { podcastEpisodeBookmarks(first: $first, after: $after) {
    edges { cursor node {
      episode { ` + gqlEpisodeFields + ` }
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

// gqlEpisode is a PodcastEpisode selected with gqlEpisodeFields.
type gqlEpisode struct {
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
}

func (e *gqlEpisode) toEpisode() Episode {
	ep := Episode{
		ID: string(e.ID), Title: e.Title, Description: e.Description,
		DurationMS: int64(float64(e.Duration) * 1000), ReleaseDate: e.PublicationDate,
		ArtworkURL: e.Cover.first(),
	}
	if e.Podcast != nil {
		ep.PodcastID, ep.PodcastName = string(e.Podcast.ID), e.Podcast.DisplayTitle
	}
	return ep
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
			Available     *bool  `json:"available"`
			Fans          int    `json:"fans"`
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
			Unavailable: p.Available != nil && !*p.Available,
			Fans:        p.Fans,
		})
	}
	return out, r.Next, nil
}

// PodcastInfo returns one show by id (public REST /podcast/{id}). The answer
// carries no episode count.
func (c *Client) PodcastInfo(podcastID string) (Podcast, error) {
	b, err := c.restGet("/podcast/" + url.PathEscape(podcastID))
	if err != nil {
		return Podcast{}, err
	}
	ps, _, err := restPodcasts([]byte(`{"data":[` + string(b) + `]}`))
	if err != nil {
		return Podcast{}, err
	}
	if len(ps) == 0 {
		return Podcast{}, fmt.Errorf("deezer rest /podcast/%s: no such podcast", podcastID)
	}
	return ps[0], nil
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
// Deezer returns them. Pipe cannot describe a followed show that Deezer has
// disabled; when it left some out, the public list (which still names them) is
// preferred, and the Pipe list is the answer only if that one fails.
func (c *Client) FollowedPodcasts() ([]Podcast, error) {
	if !c.LoggedIn() {
		return nil, fmt.Errorf("not logged in")
	}
	ps, missing, err := c.followedPodcastsPipe()
	if err == nil && missing == 0 {
		return ps, nil
	}
	rest, rerr := c.followedPodcastsREST()
	if rerr == nil {
		return rest, nil
	}
	if err == nil {
		return ps, nil
	}
	odlog.Warn("deezer rest user podcasts failed after the pipe call did")
	return nil, err // the Pipe error is the informative one
}

// followedPodcastsPipe also returns how many followed shows Pipe could not
// resolve (null nodes).
func (c *Client) followedPodcastsPipe() ([]Podcast, int, error) {
	var out []Podcast
	missing := 0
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
		if _, err := c.pipePartial("GetFavoritePodcasts", gqlFavoritePodcasts, vars, &r); err != nil {
			if len(out) > 0 {
				return out, missing, nil // keep what we have on a mid-list error
			}
			return nil, 0, err
		}
		if r.Me == nil || r.Me.UserFavorites == nil || r.Me.UserFavorites.Podcasts == nil {
			if len(out) > 0 {
				return out, missing, nil
			}
			return nil, 0, pipeFail("GetFavoritePodcasts", "decode", "me.userFavorites.podcasts is missing", nil)
		}
		page := r.Me.UserFavorites.Podcasts
		for _, e := range page.Edges {
			if e.Node == nil {
				missing++
			} else if e.Node.ID != "" {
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
	return out, missing, nil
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
// and dates only; one more Pipe call describes them all. An episode Deezer no
// longer serves (its show was disabled) comes back null and is left out: it
// has no metadata anywhere and cannot be played. If that call fails, each
// episode is looked up in the public API instead, and one that cannot be
// described is left out too.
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
	// Ask about more than limit: some of the newest may be unavailable.
	ids := make([]string, 0, latestEpisodesMax)
	dates := map[string]string{}
	for _, e := range raw {
		if e.ID == "" {
			continue
		}
		if len(ids) == latestEpisodesMax {
			break
		}
		ids = append(ids, string(e.ID))
		dates[string(e.ID)] = e.PublicationDate
	}
	out := make([]Episode, 0, limit)
	if len(ids) == 0 {
		return out, nil
	}
	found, err := c.episodesByIDs(ids)
	if err != nil {
		found = c.episodesByIDsREST(ids)
	}
	for _, id := range ids {
		ep, ok := found[id]
		if !ok || ep.Title == "" {
			continue
		}
		if ep.ReleaseDate == "" {
			ep.ReleaseDate = dates[id]
		}
		if out = append(out, ep); len(out) == limit {
			break
		}
	}
	return out, nil
}

// episodesByIDs describes episodes in one Pipe call, keyed by id. Episodes
// Pipe cannot resolve are absent from the map.
func (c *Client) episodesByIDs(ids []string) (map[string]Episode, error) {
	var r struct {
		Episodes []*gqlEpisode `json:"podcastEpisodesByIds"`
	}
	if _, err := c.pipePartial("GetPodcastEpisodesByIds", gqlEpisodesByIds, map[string]any{"ids": ids}, &r); err != nil {
		return nil, err
	}
	out := make(map[string]Episode, len(r.Episodes))
	for _, e := range r.Episodes {
		if e != nil && e.ID != "" {
			out[string(e.ID)] = e.toEpisode()
		}
	}
	return out, nil
}

// episodesByIDsREST is the public-API stand-in for episodesByIDs: one lookup
// per episode, failures left out.
func (c *Client) episodesByIDsREST(ids []string) map[string]Episode {
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		out = make(map[string]Episode, len(ids))
		sem = make(chan struct{}, 4)
	)
	for _, id := range ids {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if meta, err := c.EpisodeMeta(id); err == nil && meta.ID != "" {
				mu.Lock()
				out[id] = meta
				mu.Unlock()
			}
		}(id)
	}
	wg.Wait()
	return out
}

// podcastEpisodesPipe lists a show's episodes through Pipe, newest first, in
// one request of up to pipeEpisodesMax. Checked against a live account: the
// connection's cursors do not work ("Cannot find the specified cursor" for
// the endCursor it just returned, with either order), so there is no second
// page to ask for. A show Pipe does not know yields an empty list.
func (c *Client) podcastEpisodesPipe(podcastID string) ([]Episode, error) {
	var r struct {
		Podcast *struct {
			Episodes *struct {
				Edges []struct {
					Node *gqlEpisode `json:"node"`
				} `json:"edges"`
			} `json:"episodes"`
		} `json:"podcast"`
	}
	vars := map[string]any{"podcastId": podcastID, "first": pipeEpisodesMax}
	if _, err := c.pipePartial("GetPodcastEpisodes", gqlPodcastEpisodes, vars, &r); err != nil {
		return nil, err
	}
	out := []Episode{}
	if r.Podcast == nil || r.Podcast.Episodes == nil {
		return out, nil
	}
	for _, e := range r.Podcast.Episodes.Edges {
		if e.Node != nil && e.Node.ID != "" {
			out = append(out, e.Node.toEpisode())
		}
	}
	return out, nil
}

// PodcastProgress returns the account's episode bookmarks: where it stopped in
// each episode it started, most recent first as Deezer returns them (first
// two pages). Bookmarks of episodes Deezer no longer serves are left out.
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
							Episode  *gqlEpisode `json:"episode"`
							Position flexNum     `json:"position"` // seconds
							IsPlayed bool        `json:"isPlayed"`
						} `json:"node"`
					} `json:"edges"`
					PageInfo gqlPageInfo `json:"pageInfo"`
				} `json:"podcastEpisodeBookmarks"`
			} `json:"me"`
		}
		if _, err := c.pipePartial("GetPodcastEpisodeBookmarks", gqlEpisodeBookmarks, vars, &r); err != nil {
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
			out = append(out, EpisodeProgress{
				Episode:    e.Node.Episode.toEpisode(),
				PositionMS: int64(float64(e.Node.Position) * 1000),
				Played:     e.Node.IsPlayed,
			})
		}
		pi := r.Me.Bookmarks.PageInfo
		if !pi.HasNextPage || pi.EndCursor == "" || pi.EndCursor == after {
			break
		}
		after = pi.EndCursor
	}
	return out, nil
}

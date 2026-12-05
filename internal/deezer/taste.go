package deezer

import (
	"encoding/json"
	"fmt"
)

// Durable taste signals of the account, for the Comfy and Discover modes of
// the varied Flow (docs/flow-modes.md):
//   - FavoriteArtists, FavoriteAlbums: gw deezer.pageProfile, tabs "artists"
//     and "albums", paged like Playlists (the same call lists playlists).
//     The tab shapes follow the community conventions for gw; they were not
//     run against a live account when added.
//   - UserTopTracks: public REST /user/{id}/charts/tracks, the account's
//     long-term top tracks. Public profiles only: for a private one Deezer
//     answers an error or nothing, and callers go without.
//   - ArtistRelated: public REST /artist/{id}/related.

// tasteListMax bounds the favorite artists and albums read.
const tasteListMax = 2000

// FavoriteArtists lists the artists the account follows.
func (c *Client) FavoriteArtists() ([]Artist, error) {
	var out []Artist
	err := c.pageProfile("artists", func(raw json.RawMessage) int {
		var page []struct {
			ID   json.Number `json:"ART_ID"`
			Name string      `json:"ART_NAME"`
		}
		_ = json.Unmarshal(raw, &page)
		for _, a := range page {
			if id := a.ID.String(); id != "" && id != "0" {
				out = append(out, Artist{ID: id, Name: a.Name})
			}
		}
		return len(page)
	})
	return out, err
}

// FavoriteAlbums lists the albums the account saved.
func (c *Client) FavoriteAlbums() ([]Album, error) {
	var out []Album
	err := c.pageProfile("albums", func(raw json.RawMessage) int {
		var page []struct {
			ID       json.Number `json:"ALB_ID"`
			Title    string      `json:"ALB_TITLE"`
			ArtistID json.Number `json:"ART_ID"`
			Artist   string      `json:"ART_NAME"`
		}
		_ = json.Unmarshal(raw, &page)
		for _, a := range page {
			if id := a.ID.String(); id != "" && id != "0" {
				out = append(out, Album{ID: id, Name: a.Title, Artists: []Artist{{ID: a.ArtistID.String(), Name: a.Artist}}})
			}
		}
		return len(page)
	})
	return out, err
}

// pageProfile reads one tab of deezer.pageProfile page by page; each page's
// data array goes to read, which returns how many entries it had.
func (c *Client) pageProfile(tab string, read func(json.RawMessage) int) error {
	if !c.LoggedIn() {
		return fmt.Errorf("not logged in")
	}
	const page = 100
	for index := 0; index < tasteListMax; index += page {
		body := fmt.Sprintf(`{"user_id":%s,"tab":%q,"nb":%d,"index":%d}`, jsonEsc(c.uid()), tab, page, index)
		b, err := c.gw("deezer.pageProfile", body)
		if err != nil {
			if index > 0 {
				return nil // keep what was read
			}
			return err
		}
		var r struct {
			Results struct {
				Tab map[string]struct {
					Data json.RawMessage `json:"data"`
				} `json:"TAB"`
			} `json:"results"`
		}
		if err := json.Unmarshal(b, &r); err != nil {
			return err
		}
		data := r.Results.Tab[tab].Data
		if len(data) == 0 || read(data) < page {
			return nil
		}
	}
	return nil
}

// UserTopTracks lists the account's long-term top tracks (REST, public
// profiles only).
func (c *Client) UserTopTracks() ([]Track, error) {
	if c.uid() == "" {
		return nil, fmt.Errorf("not logged in")
	}
	b, err := c.restGet("/user/" + c.uid() + "/charts/tracks?limit=100")
	if err != nil {
		return nil, err
	}
	var r struct {
		Data []restTrackDTO `json:"data"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	out := make([]Track, 0, len(r.Data))
	for _, t := range r.Data {
		out = append(out, t.toTrack())
	}
	return out, nil
}

// ArtistRelated lists up to 20 artists Deezer relates to the artist.
func (c *Client) ArtistRelated(id string) ([]Artist, error) {
	b, err := c.restGet("/artist/" + id + "/related?limit=20")
	if err != nil {
		return nil, err
	}
	var r struct {
		Data []restArtistDTO `json:"data"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	out := make([]Artist, 0, len(r.Data))
	for _, a := range r.Data {
		if id := a.ID.String(); id != "" {
			out = append(out, Artist{ID: id, Name: a.Name})
		}
	}
	return out, nil
}

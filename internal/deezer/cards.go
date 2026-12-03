package deezer

import (
	"encoding/json"
	"fmt"
	"net/url"
)

// Card is how the public catalogue pictures one item: its name, a line under
// it (a track's artist; empty for an artist or a genre) and an image URL (the
// album cover, the artist picture, the genre picture). Empty fields are not
// known.
type Card struct {
	ID       string
	Name     string
	Subtitle string
	ImageURL string
}

type restGenreDTO struct {
	ID            json.Number `json:"id"`
	Name          string      `json:"name"`
	PictureMedium string      `json:"picture_medium"`
}

func (g restGenreDTO) toCard() Card {
	return Card{ID: g.ID.String(), Name: g.Name, ImageURL: g.PictureMedium}
}

// realGenre leaves out the "All" pseudo-genre (id 0) and the "no genre"
// markers the API uses.
func realGenre(id string) bool { return id != "" && id != "0" && id != "-1" }

// GenreCards lists Deezer's top-level genres with their pictures (public
// REST GET /genre, no auth). The "All" entry is left out.
func (c *Client) GenreCards() ([]Card, error) {
	b, err := c.restGet("/genre")
	if err != nil {
		return nil, err
	}
	var r struct {
		Data []restGenreDTO `json:"data"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	out := make([]Card, 0, len(r.Data))
	for _, g := range r.Data {
		if realGenre(g.ID.String()) {
			out = append(out, g.toCard())
		}
	}
	return out, nil
}

// GenreCard pictures one genre (public REST GET /genre/{id}).
func (c *Client) GenreCard(id string) (Card, error) {
	b, err := c.restGet("/genre/" + url.PathEscape(id))
	if err != nil {
		return Card{}, err
	}
	var g restGenreDTO
	if err := json.Unmarshal(b, &g); err != nil {
		return Card{}, err
	}
	if !realGenre(g.ID.String()) {
		return Card{}, fmt.Errorf("genre %s: not found", id)
	}
	return g.toCard(), nil
}

// ArtistCard pictures one artist (public REST GET /artist/{id}).
func (c *Client) ArtistCard(id string) (Card, error) {
	b, err := c.restGet("/artist/" + url.PathEscape(id))
	if err != nil {
		return Card{}, err
	}
	var a restArtistDTO
	if err := json.Unmarshal(b, &a); err != nil {
		return Card{}, err
	}
	if a.ID.String() == "" {
		return Card{}, fmt.Errorf("artist %s: not found", id)
	}
	return Card{ID: a.ID.String(), Name: a.Name, ImageURL: a.PictureMedium}, nil
}

// TrackCard pictures one track (public REST GET /track/{id}): its title, its
// artist as the subtitle and its album cover.
func (c *Client) TrackCard(id string) (Card, error) {
	b, err := c.restGet("/track/" + url.PathEscape(id))
	if err != nil {
		return Card{}, err
	}
	var t restTrackDTO
	if err := json.Unmarshal(b, &t); err != nil {
		return Card{}, err
	}
	if t.ID.String() == "" {
		return Card{}, fmt.Errorf("track %s: not found", id)
	}
	return Card{ID: t.ID.String(), Name: t.Title, Subtitle: t.Artist.Name, ImageURL: t.Album.CoverMedium}, nil
}

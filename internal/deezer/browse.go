package deezer

import (
	"encoding/json"
	"fmt"
	"net/url"
)

// ---- shared REST DTOs ----

type restAlbumDTO struct {
	ID          json.Number `json:"id"`
	Title       string      `json:"title"`
	Artist      restArtist  `json:"artist"`
	CoverMedium string      `json:"cover_medium"`
}

func (a restAlbumDTO) toAlbum() Album {
	return Album{
		ID:         a.ID.String(),
		Name:       a.Title,
		Artists:    []Artist{{ID: a.Artist.ID.String(), Name: a.Artist.Name}},
		ArtworkURL: a.CoverMedium,
	}
}

type restArtistDTO struct {
	ID            json.Number `json:"id"`
	Name          string      `json:"name"`
	PictureMedium string      `json:"picture_medium"`
	NbFan         int         `json:"nb_fan"`
}

func (a restArtistDTO) toArtistInfo() ArtistInfo {
	return ArtistInfo{
		ID:         a.ID.String(),
		Name:       a.Name,
		ArtworkURL: a.PictureMedium,
		NbFans:     a.NbFan,
	}
}

// Charts fetches the global top tracks/albums/artists/playlists from the public
// REST /chart endpoint (no auth). Pass genreID "0" for the global chart.
func (c *Client) Charts(genreID string) (*Chart, error) {
	if genreID == "" {
		genreID = "0"
	}
	b, err := c.restGet("/chart/" + genreID + "?limit=50")
	if err != nil {
		return nil, err
	}
	var r struct {
		Tracks    struct{ Data []restTrackDTO }  `json:"tracks"`
		Albums    struct{ Data []restAlbumDTO }  `json:"albums"`
		Artists   struct{ Data []restArtistDTO } `json:"artists"`
		Playlists struct {
			Data []struct {
				ID            json.Number           `json:"id"`
				Title         string                `json:"title"`
				User          struct{ Name string } `json:"user"`
				NbTracks      int                   `json:"nb_tracks"`
				PictureMedium string                `json:"picture_medium"`
			}
		} `json:"playlists"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	ch := &Chart{}
	for _, t := range r.Tracks.Data {
		ch.Tracks = append(ch.Tracks, t.toTrack())
	}
	for _, a := range r.Albums.Data {
		ch.Albums = append(ch.Albums, a.toAlbum())
	}
	for _, a := range r.Artists.Data {
		ch.Artists = append(ch.Artists, a.toArtistInfo())
	}
	for _, p := range r.Playlists.Data {
		ch.Playlists = append(ch.Playlists, Playlist{
			ID: p.ID.String(), Name: p.Title, Owner: p.User.Name,
			TrackCount: p.NbTracks, ArtworkURL: p.PictureMedium,
		})
	}
	return ch, nil
}

// ArtistTop lists an artist's most popular tracks (public REST).
func (c *Client) ArtistTop(id string) ([]Track, error) {
	b, err := c.restGet("/artist/" + id + "/top?limit=50")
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

// ArtistProfile fetches an artist's profile plus top tracks, albums and related
// artists in one call (all public REST). A failure on any sub-list is tolerated
// so a partial profile still renders.
func (c *Client) ArtistProfile(id string) (*ArtistPage, error) {
	b, err := c.restGet("/artist/" + id)
	if err != nil {
		return nil, err
	}
	var info restArtistDTO
	if err := json.Unmarshal(b, &info); err != nil {
		return nil, err
	}
	page := &ArtistPage{Artist: info.toArtistInfo()}

	page.Top, _ = c.ArtistTop(id)

	if ab, err := c.restGet("/artist/" + id + "/albums?limit=50"); err == nil {
		var r struct {
			Data []restAlbumDTO `json:"data"`
		}
		if json.Unmarshal(ab, &r) == nil {
			for _, a := range r.Data {
				page.Albums = append(page.Albums, a.toAlbum())
			}
		}
	}
	if rb, err := c.restGet("/artist/" + id + "/related?limit=20"); err == nil {
		var r struct {
			Data []restArtistDTO `json:"data"`
		}
		if json.Unmarshal(rb, &r) == nil {
			for _, a := range r.Data {
				page.Related = append(page.Related, a.toArtistInfo())
			}
		}
	}
	return page, nil
}

// Lyrics fetches a track's lyrics via gw song.getLyrics, returning both the
// plain text and, when Deezer provides them, time-synced lines.
func (c *Client) Lyrics(trackID string) (*Lyrics, error) {
	b, err := c.gw("song.getLyrics", fmt.Sprintf(`{"sng_id":%s}`, jsonEsc(trackID)))
	if err != nil {
		return nil, err
	}
	var r struct {
		Results struct {
			LyricsText string `json:"LYRICS_TEXT"`
			Sync       []struct {
				Milliseconds json.Number `json:"milliseconds"`
				Duration     json.Number `json:"duration"`
				Line         string      `json:"line"`
			} `json:"LYRICS_SYNC_JSON"`
		} `json:"results"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	lyr := &Lyrics{Plain: r.Results.LyricsText, Source: "deezer"}
	lyr.Synced = syncedLines(r.Results.Sync)
	return lyr, nil
}

// syncLine is one entry of Deezer's LYRICS_SYNC_JSON.
type syncLine = struct {
	Milliseconds json.Number `json:"milliseconds"`
	Duration     json.Number `json:"duration"`
	Line         string      `json:"line"`
}

// syncedLines turns Deezer's sync entries into timed lines. The blank
// separator entries (instrumental breaks) come without a time; left at 0 they
// would sort before every sung line and make the player think the break at
// the end is always the current line. A break starts when the line before it
// ends (its time plus its duration), and never before that line.
func syncedLines(sync []syncLine) []LyricLine {
	out := make([]LyricLine, 0, len(sync))
	var last int64
	for _, s := range sync {
		ms, err := s.Milliseconds.Int64()
		if err != nil || (ms == 0 && len(out) > 0) {
			ms = last
			if n := len(out); n > 0 {
				d, _ := sync[n-1].Duration.Int64()
				if d > 0 {
					ms = out[n-1].TimeMS + d
				}
			}
		}
		if ms < last {
			ms = last
		}
		last = ms
		out = append(out, LyricLine{TimeMS: ms, Text: s.Line})
	}
	return out
}

// AlbumGenres returns the genres of an album from the public REST API
// (GET /album/{id}, no auth). Deezer files genres per album, not per track, so
// this is the genre of every track on it. An album without genres yields an
// empty list and no error.
func (c *Client) AlbumGenres(albumID string) ([]Genre, error) {
	b, err := c.restGet("/album/" + url.PathEscape(albumID))
	if err != nil {
		return nil, err
	}
	var r struct {
		GenreID json.Number `json:"genre_id"`
		Genres  struct {
			Data []struct {
				ID   json.Number `json:"id"`
				Name string      `json:"name"`
			} `json:"data"`
		} `json:"genres"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	out := make([]Genre, 0, len(r.Genres.Data))
	for _, g := range r.Genres.Data {
		if id := g.ID.String(); id != "" && id != "0" && id != "-1" {
			out = append(out, Genre{ID: id, Name: g.Name})
		}
	}
	return out, nil
}

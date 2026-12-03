//go:build webapp

package main

import (
	"errors"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webhost"
)

// TrackInfo resolves the display metadata of a track (GET /api/track/{id}).
func (e *webEngine) TrackInfo(id string) (webhost.Track, error) {
	c := curClient()
	if c == nil {
		return webhost.Track{}, webapi.ErrNotLoggedIn
	}
	t, err := c.Track(id)
	if err != nil {
		return webhost.Track{}, err
	}
	if t.ID == "" {
		return webhost.Track{}, errors.New("track not found")
	}
	return webhost.Track{
		ID: t.ID, Title: t.Name, Artist: t.ArtistLine(), Album: t.AlbumName,
		CoverURL: t.ArtworkURL, DurationSec: int(t.DurationMS / 1000),
	}, nil
}

//go:build webapp

package main

// Album facts (GET /api/tracks/{id}/album-facts): release date, record label,
// genres from Deezer's public API and a line from Wikipedia, for the Flow
// poster. Both are public: internal/albumfacts uses its own HTTP client, so
// nothing of the session (the ARL above all) goes with these requests.

import (
	"context"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/albumfacts"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

var albumFactsClient = albumfacts.New()

var _ webapi.AlbumFacter = (*webEngine)(nil)

func (e *webEngine) AlbumFacts(ctx context.Context, trackID string) albumfacts.Facts {
	return albumFactsClient.ForTrack(ctx, trackID)
}

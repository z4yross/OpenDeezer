package webapi

import (
	"context"
	"net/http"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/albumfacts"
)

// AlbumFacter is what the engine knows about a track's album beyond its
// track list (release date, record label, genres, a line from Wikipedia):
// GET /api/tracks/{id}/album-facts. An engine that has it implements this
// interface next to Engine; without it the route answers empty facts.
//
// AlbumFacts never fails: what could not be read is left out of the answer.
type AlbumFacter interface {
	AlbumFacts(ctx context.Context, trackID string) albumfacts.Facts
}

func (h *Handler) albumFacts(r *http.Request) (any, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	empty := albumfacts.Facts{Genres: []string{}}
	af, ok := h.eng.(AlbumFacter)
	if !ok || !albumfacts.ValidID(id) {
		return empty, nil
	}
	f := af.AlbumFacts(r.Context(), id)
	if f.Genres == nil {
		f.Genres = []string{}
	}
	return f, nil
}

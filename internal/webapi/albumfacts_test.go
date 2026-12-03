package webapi

import (
	"context"
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/albumfacts"
)

type factsEngine struct {
	*fakeEngine
	asked []string
}

func (f *factsEngine) AlbumFacts(_ context.Context, trackID string) albumfacts.Facts {
	f.asked = append(f.asked, trackID)
	return albumfacts.Facts{AlbumID: "7", Label: "Def Jam", ReleaseDate: "1986-10-07", Tracks: 10, Genres: []string{"Metal"}, FunFact: "It was banned."}
}

func TestAlbumFactsRoute(t *testing.T) {
	e := &factsEngine{fakeEngine: &fakeEngine{}}
	h := New(e, Options{})
	code, body, raw := doWith(t, h, "GET", "/api/tracks/42/album-facts", "", nil)
	if code != 200 || body["label"] != "Def Jam" || body["releaseDate"] != "1986-10-07" || body["funFact"] != "It was banned." || body["tracks"] != float64(10) {
		t.Fatalf("%d %s", code, raw)
	}
	if len(e.asked) != 1 || e.asked[0] != "42" {
		t.Errorf("asked %v", e.asked)
	}
	// A non-numeric id is not sent out: empty facts.
	code, body, raw = doWith(t, h, "GET", "/api/tracks/abc/album-facts", "", nil)
	if code != 200 || body["albumId"] != nil || len(e.asked) != 1 {
		t.Errorf("%d %s", code, raw)
	}
	if code, _, _ := doWith(t, h, "GET", "/api/tracks/a.b/album-facts", "", nil); code != 400 {
		t.Errorf("invalid id: %d", code)
	}
}

func TestAlbumFactsWithoutSource(t *testing.T) {
	code, body, raw := do(t, &fakeEngine{}, "GET", "/api/tracks/42/album-facts", "")
	if code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	if g, ok := body["genres"].([]any); !ok || len(g) != 0 {
		t.Errorf("genres = %v (%s)", body["genres"], raw)
	}
}

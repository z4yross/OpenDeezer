package deezer

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Full gw song objects name the album and every credited artist; list methods
// that do not leave both empty.
func TestGwTrackAlbumAndCredits(t *testing.T) {
	body := []byte(`{"error":{},"results":{"data":[
		{"SNG_ID":"1","SNG_TITLE":"A","DURATION":"10","ART_ID":"27","ART_NAME":"Main",
		 "ALB_ID":"302127","ARTISTS":[{"ART_ID":"27","ART_NAME":"Main"},{"ART_ID":9,"ART_NAME":"Guest"},{"ART_ID":"0","ART_NAME":"x"}]},
		{"SNG_ID":"2","SNG_TITLE":"B","DURATION":"10","ART_ID":"5","ART_NAME":"Solo","ALB_ID":0}
	]}}`)
	got := parseGwTrackList(body)
	if len(got) != 2 {
		t.Fatalf("got %d tracks", len(got))
	}
	if got[0].AlbumID != "302127" || len(got[0].Credits) != 2 || got[0].Credits[1].ID != "9" || got[0].Credits[1].Name != "Guest" {
		t.Errorf("track 0: album %q credits %+v", got[0].AlbumID, got[0].Credits)
	}
	// The display credit is unchanged: the main artist only.
	if len(got[0].Artists) != 1 || got[0].ArtistLine() != "Main" {
		t.Errorf("track 0 artists = %+v", got[0].Artists)
	}
	if all := got[0].CreditedArtists(); len(all) != 2 || all[0].ID != "27" || all[1].ID != "9" {
		t.Errorf("credited artists = %+v", all)
	}
	if got[1].AlbumID != "" || got[1].Credits != nil {
		t.Errorf("track 1: album %q credits %+v, want none", got[1].AlbumID, got[1].Credits)
	}
	if all := got[1].CreditedArtists(); len(all) != 1 || all[0].ID != "5" {
		t.Errorf("track 1 credited artists = %+v", all)
	}
}

func TestAlbumGenres(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/album/302127":
			_, _ = w.Write([]byte(`{"id":302127,"title":"Discovery","genre_id":113,
				"genres":{"data":[{"id":113,"name":"Dance","type":"genre"},{"id":"106","name":"Electro"}]}}`))
		case "/album/7":
			_, _ = w.Write([]byte(`{"id":7,"title":"No genre","genre_id":-1,"genres":{"data":[]}}`))
		case "/album/8":
			_, _ = w.Write([]byte(`{"error":{"type":"Exception","message":"Quota limit exceeded","code":4}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()
	c := New("dummy_arl")
	c.restURLOverride = ts.URL

	gs, err := c.AlbumGenres("302127")
	if err != nil || len(gs) != 2 || gs[0] != (Genre{ID: "113", Name: "Dance"}) || gs[1].ID != "106" {
		t.Errorf("genres = %+v, %v", gs, err)
	}
	if gs, err := c.AlbumGenres("7"); err != nil || gs == nil || len(gs) != 0 {
		t.Errorf("an album without genres: %#v, %v; want an empty list and no error", gs, err)
	}
	for _, id := range []string{"8", "9"} {
		if _, err := c.AlbumGenres(id); err == nil {
			t.Errorf("album %s: want an error (quota, not found)", id)
		}
	}
}

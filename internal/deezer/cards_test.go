package deezer

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCards(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/genre":
			_, _ = w.Write([]byte(`{"data":[
				{"id":0,"name":"All","picture_medium":"https://cdn-images.dzcdn.net/images/misc//250x250-000000-80-0-0.jpg"},
				{"id":132,"name":"Pop","picture_medium":"https://cdn-images.dzcdn.net/images/misc/pop/250x250-000000-80-0-0.jpg"},
				{"id":"116","name":"Rap/Hip Hop","picture_medium":"https://cdn-images.dzcdn.net/images/misc/rap/250x250-000000-80-0-0.jpg"}]}`))
		case "/genre/116":
			_, _ = w.Write([]byte(`{"id":116,"name":"Rap/Hip Hop","picture_medium":"https://cdn-images.dzcdn.net/images/misc/rap/250x250.jpg"}`))
		case "/genre/0":
			_, _ = w.Write([]byte(`{"id":0,"name":"All"}`))
		case "/artist/27":
			_, _ = w.Write([]byte(`{"id":27,"name":"Daft Punk","picture_medium":"https://cdn-images.dzcdn.net/images/artist/dp/250x250.jpg"}`))
		case "/track/3135556":
			_, _ = w.Write([]byte(`{"id":3135556,"title":"Harder, Better, Faster, Stronger","artist":{"id":27,"name":"Daft Punk"},
				"album":{"title":"Discovery","cover_medium":"https://cdn-images.dzcdn.net/images/cover/disc/250x250.jpg"}}`))
		case "/track/8":
			_, _ = w.Write([]byte(`{"error":{"type":"DataException","message":"no data","code":800}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()
	c := New("dummy_arl")
	c.restURLOverride = ts.URL

	gs, err := c.GenreCards()
	if err != nil || len(gs) != 2 || gs[0].ID != "132" || gs[0].Name != "Pop" || gs[1].ID != "116" || gs[1].ImageURL == "" {
		t.Errorf("genres = %+v, %v (want Pop and Rap, without All)", gs, err)
	}
	if g, err := c.GenreCard("116"); err != nil || g.Name != "Rap/Hip Hop" || g.ImageURL == "" {
		t.Errorf("genre 116 = %+v, %v", g, err)
	}
	if _, err := c.GenreCard("0"); err == nil {
		t.Error("genre 0 (All) is not a genre")
	}
	if a, err := c.ArtistCard("27"); err != nil || a.Name != "Daft Punk" || a.Subtitle != "" || a.ImageURL != "https://cdn-images.dzcdn.net/images/artist/dp/250x250.jpg" {
		t.Errorf("artist 27 = %+v, %v", a, err)
	}
	tr, err := c.TrackCard("3135556")
	if err != nil || tr.Name != "Harder, Better, Faster, Stronger" || tr.Subtitle != "Daft Punk" || tr.ImageURL != "https://cdn-images.dzcdn.net/images/cover/disc/250x250.jpg" {
		t.Errorf("track = %+v, %v", tr, err)
	}
	for _, id := range []string{"8", "9"} {
		if _, err := c.TrackCard(id); err == nil {
			t.Errorf("track %s: want an error", id)
		}
	}
}

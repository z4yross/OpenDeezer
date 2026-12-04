package deezer

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// SearchPodcasts keeps the show's fan count, which search ranking uses.
func TestSearchPodcasts_KeepsFans(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":914122,"title":"Leyendas Legendarias","description":"d","picture_medium":"https://img/p.jpg","nb_episodes":5,"fans":26630},{"id":2,"title":"No fans"}]}`))
	}))
	defer ts.Close()
	c := New("dummy")
	c.restURLOverride = ts.URL

	got, err := c.SearchPodcasts("leyendas legendarias")
	if err != nil || len(got) != 2 {
		t.Fatalf("SearchPodcasts = %v, %v", got, err)
	}
	if got[0].ID != "914122" || got[0].Fans != 26630 || got[0].EpisodeCount != 5 {
		t.Fatalf("first show = %+v", got[0])
	}
	if got[1].Fans != 0 {
		t.Fatalf("second show fans = %d, want 0", got[1].Fans)
	}
}

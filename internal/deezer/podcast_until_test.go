package deezer

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// PodcastEpisodesUntil stops after the page its callback accepts, and never
// reads past its limit.
func TestPodcastEpisodesUntil_StopsEarly(t *testing.T) {
	var indexes []string
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		idx := r.URL.Query().Get("index")
		indexes = append(indexes, idx)
		w.Header().Set("Content-Type", "application/json")
		var start int
		_, _ = fmt.Sscan(idx, &start)
		_, _ = w.Write(podcastEpisodesPage(start, 100, ts.URL+"/podcast/99/episodes?index=more"))
	}))
	defer ts.Close()
	c := New("dummy")
	c.restURLOverride = ts.URL

	eps, err := c.PodcastEpisodesUntil("99", 1000, func(read []Episode) bool { return len(read) >= 200 })
	if err != nil || len(eps) != 200 || len(indexes) != 2 {
		t.Fatalf("stop: %d episodes, pages %v, %v", len(eps), indexes, err)
	}
	indexes = nil
	eps, err = c.PodcastEpisodesUntil("99", 300, nil)
	if err != nil || len(eps) != 300 || len(indexes) != 3 {
		t.Fatalf("limit: %d episodes, pages %v, %v", len(eps), indexes, err)
	}
}

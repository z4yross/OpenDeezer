package deezer

import (
	"encoding/json"
	"fmt"
	"io"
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

// SearchEpisodes reads the EPISODE section of deezer.pageSearch: Deezer's
// order is kept, an episode without its own image takes the show's, and an
// unavailable one is left out.
func TestSearchEpisodes(t *testing.T) {
	var asked map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch r.URL.Query().Get("method") {
		case "deezer.getUserData":
			fmt.Fprint(w, `{"error":[],"results":{"checkForm":"tok","USER":{"USER_ID":42,"BLOG_NAME":"Me","OPTIONS":{"license_token":"l"}}}}`)
		case "deezer.pageSearch":
			_ = json.Unmarshal(body, &asked)
			fmt.Fprint(w, `{"error":[],"results":{"SHOW":{"data":[]},"EPISODE":{"count":3,"total":3,"data":[
				{"EPISODE_ID":"827913222","AVAILABLE":true,"SHOW_ID":"914122","SHOW_NAME":"Leyendas Legendarias","SHOW_ART_MD5":"showmd5","EPISODE_TITLE":"E357: Caso OVNI","EPISODE_DESCRIPTION":"d","DURATION":"4129","EPISODE_PUBLISHED_TIMESTAMP":"2025-12-31 09:00:00","EPISODE_IMAGE_MD5":"epmd5","__TYPE__":"episode"},
				{"EPISODE_ID":2,"AVAILABLE":false,"SHOW_ID":"914122","SHOW_NAME":"Leyendas Legendarias","EPISODE_TITLE":"Gone","DURATION":"10"},
				{"EPISODE_ID":"3","SHOW_ID":7,"SHOW_NAME":"Other","SHOW_ART_MD5":"showmd5","EPISODE_TITLE":"No image","DURATION":61,"EPISODE_IMAGE_MD5":""}
			]}}}`)
		default:
			t.Errorf("unexpected call %s", r.URL.Query().Get("method"))
		}
	}))
	defer ts.Close()
	c := New("arl-value")
	c.gwURLTest = ts.URL
	if err := c.Login(); err != nil {
		t.Fatal(err)
	}

	got, err := c.SearchEpisodes(`ovni "valdés"`)
	if err != nil || len(got) != 2 {
		t.Fatalf("SearchEpisodes = %+v, %v", got, err)
	}
	if asked["query"] != `ovni "valdés"` || asked["nb"] != float64(searchEpisodesMax) {
		t.Fatalf("request body = %v", asked)
	}
	want := Episode{
		ID: "827913222", Title: "E357: Caso OVNI", Description: "d",
		ArtworkURL: "https://e-cdns-images.dzcdn.net/images/talk/epmd5/250x250-000000-80-0-0.jpg",
		DurationMS: 4129000, ReleaseDate: "2025-12-31 09:00:00",
		PodcastName: "Leyendas Legendarias", PodcastID: "914122",
	}
	if got[0] != want {
		t.Fatalf("first episode = %+v", got[0])
	}
	if got[1].ID != "3" || got[1].PodcastID != "7" || got[1].DurationMS != 61000 ||
		got[1].ArtworkURL != "https://e-cdns-images.dzcdn.net/images/talk/showmd5/250x250-000000-80-0-0.jpg" {
		t.Fatalf("second episode = %+v", got[1])
	}
}

// With no match Deezer may send the section as an empty list, or not at all.
func TestParseGwSearchEpisodes_Empty(t *testing.T) {
	for _, body := range []string{
		`{"error":[],"results":{"EPISODE":[]}}`,
		`{"error":[],"results":{"EPISODE":{"count":0,"total":0,"data":[]}}}`,
		`{"error":[],"results":{}}`,
	} {
		got, err := parseGwSearchEpisodes([]byte(body))
		if err != nil || got == nil || len(got) != 0 {
			t.Errorf("%s: got %v, %v", body, got, err)
		}
	}
}

// Without a session there is nothing to ask.
func TestSearchEpisodes_NotLoggedIn(t *testing.T) {
	if _, err := New("dummy").SearchEpisodes("x"); err == nil {
		t.Fatal("want an error")
	}
}

// A section of another shape is an error, not "no episodes".
func TestParseGwSearchEpisodes_BadShape(t *testing.T) {
	for _, body := range []string{
		`{"error":[],"results":{"EPISODE":"nope"}}`,
		`{"error":[],"results":{"EPISODE":{"data":{"0":{}}}}}`,
		`{"error":[],"results":{"EPISODE":{"data":[{"EPISODE_TITLE":5}]}}}`,
	} {
		if got, err := parseGwSearchEpisodes([]byte(body)); err == nil {
			t.Errorf("%s: want an error, got %v", body, got)
		}
	}
	if got, err := parseGwSearchEpisodes([]byte(`{"error":[],"results":{"EPISODE":null}}`)); err != nil || len(got) != 0 {
		t.Errorf("null section: got %v, %v", got, err)
	}
}

// AVAILABLE comes as a bool, a number or a numeric string; only a clear no
// leaves the episode out.
func TestParseGwSearchEpisodes_Available(t *testing.T) {
	body := `{"error":[],"results":{"EPISODE":{"data":[
		{"EPISODE_ID":"1","AVAILABLE":true},{"EPISODE_ID":"2","AVAILABLE":1},{"EPISODE_ID":"3","AVAILABLE":"1"},
		{"EPISODE_ID":"4"},{"EPISODE_ID":"5","AVAILABLE":null},
		{"EPISODE_ID":"6","AVAILABLE":false},{"EPISODE_ID":"7","AVAILABLE":0},{"EPISODE_ID":"8","AVAILABLE":"0"}
	]}}}`
	got, err := parseGwSearchEpisodes([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	ids := ""
	for _, e := range got {
		ids += e.ID
	}
	if ids != "12345" {
		t.Fatalf("kept %q, want 12345", ids)
	}
}

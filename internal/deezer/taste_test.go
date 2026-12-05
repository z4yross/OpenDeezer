package deezer

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// tasteServer answers deezer.pageProfile tabs (n entries in all, paged by
// index/nb) and two REST paths.
func tasteServer(t *testing.T, artists, albums int) (*Client, *[]string) {
	t.Helper()
	var asked []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/gw" {
			b, _ := io.ReadAll(r.Body)
			var req struct {
				Tab   string `json:"tab"`
				Nb    int    `json:"nb"`
				Index int    `json:"index"`
			}
			_ = json.Unmarshal(b, &req)
			asked = append(asked, fmt.Sprintf("%s:%s@%d", r.URL.Query().Get("method"), req.Tab, req.Index))
			total := map[string]int{"artists": artists, "albums": albums}[req.Tab]
			var rows []string
			for i := req.Index; i < total && i < req.Index+req.Nb; i++ {
				if req.Tab == "artists" {
					rows = append(rows, fmt.Sprintf(`{"ART_ID":"%d","ART_NAME":"A%d"}`, i+1, i+1))
				} else {
					rows = append(rows, fmt.Sprintf(`{"ALB_ID":%d,"ALB_TITLE":"Al%d","ART_ID":"%d","ART_NAME":"A"}`, i+1, i+1, 1000+i))
				}
			}
			fmt.Fprintf(w, `{"error":[],"results":{"TAB":{%q:{"data":[%s]}}}}`, req.Tab, strings.Join(rows, ","))
			return
		}
		asked = append(asked, r.URL.RequestURI())
		switch {
		case strings.HasPrefix(r.URL.Path, "/user/42/charts/tracks"):
			_, _ = io.WriteString(w, `{"data":[{"id":7,"title":"Top","duration":200,"artist":{"id":3,"name":"X"},"album":{"id":9,"title":"Al"}}]}`)
		case strings.HasPrefix(r.URL.Path, "/artist/3/related"):
			_, _ = io.WriteString(w, `{"data":[{"id":4,"name":"Near"},{"id":5,"name":"Nearer"}]}`)
		default:
			_, _ = io.WriteString(w, `{"error":{"type":"DataException","message":"no data","code":800}}`)
		}
	}))
	t.Cleanup(ts.Close)
	c := New("secret-arl")
	c.gwURLTest = ts.URL + "/gw"
	c.restURLOverride = ts.URL
	c.mu.Lock()
	c.apiToken, c.userID = "tok", "42"
	c.mu.Unlock()
	return c, &asked
}

func TestFavoriteArtistsAndAlbumsPage(t *testing.T) {
	c, asked := tasteServer(t, 150, 3)
	artists, err := c.FavoriteArtists()
	if err != nil || len(artists) != 150 || artists[0] != (Artist{ID: "1", Name: "A1"}) || artists[149].ID != "150" {
		t.Fatalf("artists: %d %v", len(artists), err)
	}
	albums, err := c.FavoriteAlbums()
	if err != nil || len(albums) != 3 || albums[0].ID != "1" || albums[0].Artists[0].ID != "1000" {
		t.Fatalf("albums: %+v %v", albums, err)
	}
	want := "deezer.pageProfile:artists@0 deezer.pageProfile:artists@100 deezer.pageProfile:albums@0"
	if got := strings.Join(*asked, " "); got != want {
		t.Fatalf("asked %q", got)
	}
}

func TestUserTopTracksAndRelated(t *testing.T) {
	c, _ := tasteServer(t, 0, 0)
	top, err := c.UserTopTracks()
	if err != nil || len(top) != 1 || top[0].ID != "7" || top[0].Artists[0].ID != "3" {
		t.Fatalf("top: %+v %v", top, err)
	}
	rel, err := c.ArtistRelated("3")
	if err != nil || len(rel) != 2 || rel[1] != (Artist{ID: "5", Name: "Nearer"}) {
		t.Fatalf("related: %+v %v", rel, err)
	}
	if _, err := c.ArtistRelated("99"); err == nil {
		t.Fatal("a REST error envelope must fail")
	}
}

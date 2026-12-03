package spotify

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

func TestPKCEAndAuthorizeURL(t *testing.T) {
	v := NewVerifier()
	if len(v) < 43 || len(v) > 128 {
		t.Fatalf("verifier length %d", len(v))
	}
	sum := sha256.Sum256([]byte(v))
	if Challenge(v) != base64.RawURLEncoding.EncodeToString(sum[:]) {
		t.Fatal("challenge is not S256 of the verifier")
	}
	u, err := url.Parse(AuthorizeURL("cid", "http://127.0.0.1:7655/api/spotify/callback", "st", v))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("client_id") != "cid" || q.Get("response_type") != "code" || q.Get("state") != "st" ||
		q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") != Challenge(v) ||
		q.Get("scope") != "user-top-read user-library-read" ||
		q.Get("redirect_uri") != "http://127.0.0.1:7655/api/spotify/callback" {
		t.Fatalf("query %v", q)
	}
	if q.Get("code_verifier") != "" || strings.Contains(u.String(), v) {
		t.Fatal("the verifier must never be in the authorize URL")
	}
}

// stubSpotify serves the token endpoint and the three library reads.
func stubSpotify(t *testing.T, withISRC bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			_ = r.ParseForm()
			if r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("code") != "the-code" ||
				r.Form.Get("code_verifier") != "the-verifier" || r.Form.Get("client_id") != "cid" ||
				r.Form.Get("client_secret") != "" {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":"invalid_grant"}`)
				return
			}
			fmt.Fprint(w, `{"access_token":"tok","expires_in":3600,"refresh_token":"never-kept"}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		ext := `,"external_ids":{"isrc":"usabc1234567"}`
		if !withISRC {
			ext = ""
		}
		switch {
		case r.URL.Path == "/v1/me/top/artists":
			if r.URL.Query().Get("time_range") == "long_term" {
				fmt.Fprint(w, `{"items":[{"name":"Metallica"},{"name":"Daft Punk"}]}`)
				return
			}
			fmt.Fprint(w, `{"items":[{"name":"Metallica"},{"name":"Nobody Known"}]}`)
		case r.URL.Path == "/v1/me/top/tracks":
			fmt.Fprintf(w, `{"items":[{"name":"One","artists":[{"name":"Metallica"}]%s}]}`, ext)
		case r.URL.Path == "/v1/me/tracks":
			fmt.Fprint(w, `{"items":[{"track":{"name":"Around the World","artists":[{"name":"Daft Punk"}]}}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	TokenURL, APIURL = srv.URL+"/token", srv.URL+"/v1"
	t.Cleanup(func() {
		TokenURL, APIURL = "https://accounts.spotify.com/api/token", "https://api.spotify.com/v1"
	})
	return srv
}

func TestExchangeAndReadTaste(t *testing.T) {
	for _, withISRC := range []bool{true, false} {
		t.Run(fmt.Sprintf("isrc=%v", withISRC), func(t *testing.T) {
			stubSpotify(t, withISRC)
			ctx := context.Background()
			if _, err := Exchange(ctx, nil, "cid", "wrong", "http://127.0.0.1:7655/api/spotify/callback", "the-verifier"); err == nil ||
				strings.Contains(err.Error(), "wrong") {
				t.Fatalf("bad code: %v", err)
			}
			tok, err := Exchange(ctx, nil, "cid", "the-code", "http://127.0.0.1:7655/api/spotify/callback", "the-verifier")
			if err != nil || tok.AccessToken != "tok" {
				t.Fatalf("exchange: %v %+v", err, tok)
			}
			taste, err := (&API{Token: tok}).ReadTaste(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(taste.Artists) != 3 || taste.Artists[0].Name != "Metallica" {
				t.Fatalf("artists %+v", taste.Artists)
			}
			if len(taste.Tracks) != 2 {
				t.Fatalf("tracks %+v", taste.Tracks)
			}
			wantISRC := ""
			if withISRC {
				wantISRC = "USABC1234567"
			}
			if taste.Tracks[0].ISRC != wantISRC {
				t.Fatalf("isrc %q, want %q", taste.Tracks[0].ISRC, wantISRC)
			}
		})
	}
}

func TestReadTasteUnauthorized(t *testing.T) {
	stubSpotify(t, true)
	if _, err := (&API{Token: Token{AccessToken: "bad"}}).ReadTaste(context.Background()); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("err = %v", err)
	}
}

// fakeDeezer is a Deezer catalogue in memory, counting the lookups.
type fakeDeezer struct {
	isrcCalls, searchCalls int
}

func (f *fakeDeezer) ByISRC(isrc string) (deezer.Track, error) {
	f.isrcCalls++
	if isrc == "USABC1234567" {
		return deezer.Track{ID: "100", Name: "One", AlbumID: "al-metal", Artists: []deezer.Artist{{ID: "27", Name: "Metallica"}}}, nil
	}
	return deezer.Track{}, errors.New("not found")
}

func (f *fakeDeezer) Search(artist, title string) ([]deezer.Track, error) {
	f.searchCalls++
	switch strings.ToLower(title) {
	case "one":
		return []deezer.Track{{ID: "100", Name: "One", AlbumID: "al-metal", Artists: []deezer.Artist{{ID: "27", Name: "Metallica"}}}}, nil
	case "around the world":
		return []deezer.Track{{ID: "200", Name: "Around the World", AlbumID: "al-elec", Artists: []deezer.Artist{{ID: "27x", Name: "Daft Punk"}}}}, nil
	}
	return nil, nil
}

func (f *fakeDeezer) SearchArtists(name string) ([]deezer.ArtistInfo, error) {
	switch strings.ToLower(name) {
	case "metallica":
		return []deezer.ArtistInfo{{ID: "999", Name: "Metallica Tribute"}, {ID: "27", Name: "Metallica"}}, nil
	case "daft punk":
		return []deezer.ArtistInfo{{ID: "27x", Name: "Daft Punk"}}, nil
	}
	return []deezer.ArtistInfo{{ID: "5", Name: "Somebody Else"}}, nil
}

func (f *fakeDeezer) ArtistTop(id string) ([]deezer.Track, error) {
	if id == "27" {
		return []deezer.Track{{ID: "100", AlbumID: "al-metal"}}, nil
	}
	return []deezer.Track{{ID: "200", AlbumID: "al-elec"}}, nil
}

func (f *fakeDeezer) AlbumGenres(id string) ([]deezer.Genre, error) {
	if id == "al-metal" {
		return []deezer.Genre{{ID: "464", Name: "Metal"}, {ID: "152", Name: "Rock"}}, nil
	}
	return []deezer.Genre{{ID: "106", Name: "Electro"}}, nil
}

func TestResolveWithAndWithoutISRC(t *testing.T) {
	taste := func(isrc string) Taste {
		return Taste{
			Artists: []Artist{{Name: "Metallica"}, {Name: "Daft Punk"}, {Name: "Nobody Known"}},
			Tracks: []Track{
				{Name: "One", Artists: []string{"Metallica"}, ISRC: isrc},
				{Name: "Around the World", Artists: []string{"Daft Punk"}},
			},
		}
	}
	for _, isrc := range []string{"USABC1234567", ""} {
		f := &fakeDeezer{}
		var last int
		res, err := Resolve(context.Background(), f, taste(isrc), func(done, total int) { last = done })
		if err != nil {
			t.Fatal(err)
		}
		if last != 5 {
			t.Fatalf("progress ended at %d", last)
		}
		if res.Artists != 2 || res.Tracks != 2 || res.Unmatched != 1 {
			t.Fatalf("isrc %q: result %+v", isrc, res)
		}
		if isrc != "" && (f.isrcCalls != 1 || f.searchCalls != 1) {
			t.Fatalf("with isrc: %d isrc, %d search", f.isrcCalls, f.searchCalls)
		}
		if isrc == "" && (f.isrcCalls != 0 || f.searchCalls != 2) {
			t.Fatalf("without isrc: %d isrc, %d search", f.isrcCalls, f.searchCalls)
		}
		labels := map[string]int{}
		for _, l := range res.Lanes {
			labels[l.Label] = len(l.Artists) + len(l.Tracks)
		}
		if labels["Metal"] != 2 || labels["Electro"] != 2 {
			t.Fatalf("lanes %+v", res.Lanes)
		}
		for _, l := range res.Lanes {
			for _, a := range l.Artists {
				if a.ID == "999" {
					t.Fatal("matched a tribute act by a loose name")
				}
			}
		}
	}
}

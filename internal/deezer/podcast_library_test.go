package deezer

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Fixture provenance:
//   - REST lists: field names copied from live api.deezer.com answers to
//     GET /chart/0/podcasts and GET /user/{id}/podcasts (checked without an
//     account; a user list adds "time_add" and "checksum"). High confidence.
//   - Pipe answers: shaped after tests/fixtures/*.json of
//     music-assistant/deezer-python-gql (recorded and sanitised by that
//     project). Medium confidence: not replayed against a live account here.

const restPodcastListFixture = `{"data":[
 {"id":642032,"title":"Silicon Carne","description":"Tech talk","available":true,"fans":2332,
  "link":"https://www.deezer.com/show/642032","picture":"https://cdn/p/642032",
  "picture_small":"https://cdn/p/s.jpg","picture_medium":"https://cdn/p/m.jpg",
  "picture_big":"https://cdn/p/b.jpg","picture_xl":"https://cdn/p/xl.jpg","time_add":1791528117,"type":"podcast"},
 {"id":"77","title":"String id","picture":"https://cdn/p/77","type":"podcast"},
 {"title":"no id"}
],"checksum":"5d5f","total":3}`

const pipeFavoritesPage1 = `{"data":{"me":{"__typename":"PrivateUser","userFavorites":{"podcasts":{
 "edges":[{"cursor":"c1","favoritedAt":"2025-07-01","node":{"__typename":"Podcast","id":"1234",
   "displayTitle":"Tech Weekly","cover":{"id":"cover:1234","urls":["https://cdn.example.com/cover/500.jpg"]},
   "description":"Weekly tech.","isExplicit":false,"isFavorite":true,"type":"EPISODIC"}}],
 "pageInfo":{"hasNextPage":true,"endCursor":"c1"}}}}}}`

const pipeFavoritesPage2 = `{"data":{"me":{"userFavorites":{"podcasts":{
 "edges":[{"cursor":"c2","node":{"id":5678,"displayTitle":"No Cover","cover":null,"description":null}},
          {"cursor":"c3","node":null}],
 "pageInfo":{"hasNextPage":false,"endCursor":"c3"}}}}}}`

const pipeBookmarksFixture = `{"data":{"me":{"__typename":"PrivateUser","podcastEpisodeBookmarks":{
 "edges":[{"cursor":"b1","node":{"episode":{"__typename":"PodcastEpisode","id":"100",
    "title":"Episode 100","description":"AI","duration":2400,
    "cover":{"id":"cover:100","urls":["https://cdn.example.com/ep/500.jpg"]},
    "publicationDate":"2025-07-10","podcast":{"__typename":"Podcast","id":"1234","displayTitle":"Tech Weekly"}},
   "position":1200,"isPlayed":false,"bookmarkedAt":"2025-07-11"}},
  {"cursor":"b2","node":{"episode":{"id":"101","title":"Done","duration":"60","cover":null,"podcast":null},
   "position":60,"isPlayed":true}},
  {"cursor":"b3","node":{"episode":null,"position":1,"isPlayed":false}}],
 "pageInfo":{"hasNextPage":false,"endCursor":"b3"}}}}}`

func testJWT(exp time.Time) string {
	seg := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	return seg(map[string]string{"alg": "none"}) + "." + seg(map[string]any{"exp": exp.Unix(), "userId": "42"}) + ".sig"
}

// pipeServer fakes auth.deezer.com, pipe.deezer.com and api.deezer.com. reply
// maps an operation (and call number) to a response body.
type pipeServer struct {
	t      *testing.T
	mu     sync.Mutex
	logins int
	ops    []string
	vars   []map[string]any
	reply  func(op string, n int, vars map[string]any) (status int, body string)
	rest   func(path string) string
	jwtTTL time.Duration
	authFn func(w http.ResponseWriter)
}

func newPipeClient(t *testing.T, ps *pipeServer) *Client {
	t.Helper()
	ps.t = t
	if ps.jwtTTL == 0 {
		ps.jwtTTL = 6 * time.Minute
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/login/arl", func(w http.ResponseWriter, r *http.Request) {
		ps.mu.Lock()
		ps.logins++
		ps.mu.Unlock()
		if ck, err := r.Cookie("arl"); err != nil || ck.Value != "secret-arl" || r.Method != http.MethodPost {
			t.Errorf("auth request: method %s cookie err %v", r.Method, err)
		}
		if r.URL.RawQuery != "jo=p&rto=c&i=c" {
			t.Errorf("auth query: %q", r.URL.RawQuery)
		}
		if ps.authFn != nil {
			ps.authFn(w)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintf(w, `{"jwt":%q}`, testJWT(time.Now().Add(ps.jwtTTL)))
	})
	mux.HandleFunc("/api", func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Cookie"), "arl") {
			t.Error("the ARL was sent to the pipe host")
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			t.Errorf("authorization header: %q", r.Header.Get("Authorization"))
		}
		var req struct {
			OperationName string         `json:"operationName"`
			Query         string         `json:"query"`
			Variables     map[string]any `json:"variables"`
		}
		b, _ := io.ReadAll(r.Body)
		if json.Unmarshal(b, &req) != nil || !strings.Contains(req.Query, req.OperationName) {
			t.Errorf("bad graphql request: %s", b)
		}
		ps.mu.Lock()
		n := 0
		for _, op := range ps.ops {
			if op == req.OperationName {
				n++
			}
		}
		ps.ops = append(ps.ops, req.OperationName)
		ps.vars = append(ps.vars, req.Variables)
		ps.mu.Unlock()
		status, body := ps.reply(req.OperationName, n, req.Variables)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if ps.rest == nil {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, ps.rest(r.URL.RequestURI()))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	c := New("secret-arl")
	c.restURLOverride = ts.URL
	c.pipeAuthURLTest = ts.URL + "/login/arl?jo=p&rto=c&i=c"
	c.pipeURLTest = ts.URL + "/api"
	c.mu.Lock()
	c.apiToken, c.userID = "tok", "42"
	c.mu.Unlock()
	return c
}

func TestPopularPodcastsREST(t *testing.T) {
	var asked string
	c := newPipeClient(t, &pipeServer{rest: func(path string) string {
		asked = path
		return restPodcastListFixture
	}})
	ps, err := c.PopularPodcasts()
	if err != nil {
		t.Fatal(err)
	}
	if asked != "/chart/0/podcasts?limit=50" {
		t.Fatalf("asked %q", asked)
	}
	if len(ps) != 2 || ps[0].ID != "642032" || ps[0].Name != "Silicon Carne" || ps[0].ArtworkURL != "https://cdn/p/m.jpg" ||
		ps[0].Description != "Tech talk" || ps[1].ID != "77" || ps[1].ArtworkURL != "https://cdn/p/77" {
		t.Fatalf("podcasts: %+v", ps)
	}
	// The REST error envelope is an error, not an empty chart.
	c = newPipeClient(t, &pipeServer{rest: func(string) string {
		return `{"error":{"type":"DataException","message":"no data","code":800}}`
	}})
	if _, err := c.PopularPodcasts(); err == nil {
		t.Fatal("a REST error envelope must fail")
	}
}

func TestFollowedPodcastsPipePagination(t *testing.T) {
	ps := &pipeServer{reply: func(op string, n int, _ map[string]any) (int, string) {
		if op != "GetFavoritePodcasts" {
			return 200, `{"errors":[{"message":"unexpected op"}]}`
		}
		if n == 0 {
			return 200, pipeFavoritesPage1
		}
		return 200, pipeFavoritesPage2
	}}
	c := newPipeClient(t, ps)
	got, err := c.FollowedPodcasts()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "1234" || got[0].Name != "Tech Weekly" || got[0].Description != "Weekly tech." ||
		got[0].ArtworkURL != "https://cdn.example.com/cover/500.jpg" || got[1].ID != "5678" || got[1].ArtworkURL != "" {
		t.Fatalf("followed: %+v", got)
	}
	if len(ps.ops) != 2 || ps.vars[0]["after"] != nil || ps.vars[1]["after"] != "c1" || ps.logins != 1 {
		t.Fatalf("calls: %v vars %v logins %d", ps.ops, ps.vars, ps.logins)
	}
	// Nothing followed is an empty list, not an error.
	c = newPipeClient(t, &pipeServer{reply: func(string, int, map[string]any) (int, string) {
		return 200, `{"data":{"me":{"userFavorites":{"podcasts":{"edges":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}}}`
	}})
	if got, err = c.FollowedPodcasts(); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty library: %v %v", got, err)
	}
}

func TestFollowedPodcastsFallsBackToREST(t *testing.T) {
	var asked []string
	ps := &pipeServer{
		reply: func(string, int, map[string]any) (int, string) {
			return 200, `{"errors":[{"message":"Cannot query field \"userFavorites\"","extensions":{"code":"GRAPHQL_VALIDATION_FAILED"}}]}`
		},
		rest: func(path string) string {
			asked = append(asked, path)
			return restPodcastListFixture
		},
	}
	c := newPipeClient(t, ps)
	got, err := c.FollowedPodcasts()
	if err != nil || len(got) != 2 || got[0].ID != "642032" {
		t.Fatalf("fallback: %+v %v", got, err)
	}
	if len(asked) != 1 || asked[0] != "/user/42/podcasts?limit=100&index=0" {
		t.Fatalf("REST calls: %v", asked)
	}
	// Both fail: the Pipe error (operation + class + server reason) is returned.
	ps.rest = func(string) string { return `{"error":{"type":"DataException","message":"no data","code":800}}` }
	_, err = c.FollowedPodcasts()
	class, ok := IsPipeError(err)
	if !ok || class != "graphql" || !strings.Contains(err.Error(), "GetFavoritePodcasts") ||
		!strings.Contains(err.Error(), "GRAPHQL_VALIDATION_FAILED") {
		t.Fatalf("error: %v (class %q)", err, class)
	}
}

func TestSetPodcastFollowed(t *testing.T) {
	ps := &pipeServer{reply: func(op string, _ int, vars map[string]any) (int, string) {
		switch op {
		case "AddPodcastToFavorite":
			return 200, `{"data":{"addPodcastToFavorite":{"podcast":{"__typename":"Podcast","id":"1234","displayTitle":"Tech Weekly"},"favoritedAt":"2025-07-10"}}}`
		case "RemovePodcastFromFavorite":
			if vars["podcastId"] == "0" {
				return 200, `{"data":{"removePodcastFromFavorite":null}}`
			}
			return 200, `{"data":{"removePodcastFromFavorite":{"podcast":{"id":"1234","displayTitle":"Tech Weekly"}}}}`
		}
		return 500, ``
	}}
	c := newPipeClient(t, ps)
	if err := c.SetPodcastFollowed("1234", true); err != nil {
		t.Fatal(err)
	}
	if err := c.SetPodcastFollowed("1234", false); err != nil {
		t.Fatal(err)
	}
	if strings.Join(ps.ops, ",") != "AddPodcastToFavorite,RemovePodcastFromFavorite" || ps.vars[0]["podcastId"] != "1234" {
		t.Fatalf("calls: %v %v", ps.ops, ps.vars)
	}
	if err := c.SetPodcastFollowed("0", false); err == nil {
		t.Fatal("a null mutation result must fail")
	}
}

func TestPodcastProgress(t *testing.T) {
	c := newPipeClient(t, &pipeServer{reply: func(string, int, map[string]any) (int, string) {
		return 200, pipeBookmarksFixture
	}})
	got, err := c.PodcastProgress()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("progress: %+v", got)
	}
	a, b := got[0], got[1]
	if a.Episode.ID != "100" || a.Episode.Title != "Episode 100" || a.Episode.DurationMS != 2_400_000 ||
		a.PositionMS != 1_200_000 || a.Played || a.Episode.PodcastID != "1234" || a.Episode.PodcastName != "Tech Weekly" ||
		a.Episode.ArtworkURL != "https://cdn.example.com/ep/500.jpg" || a.Episode.ReleaseDate != "2025-07-10" {
		t.Fatalf("first: %+v", a)
	}
	if b.Episode.ID != "101" || b.Episode.DurationMS != 60_000 || b.PositionMS != 60_000 || !b.Played || b.Episode.PodcastID != "" {
		t.Fatalf("second: %+v", b)
	}
}

func TestLatestPodcastEpisodes(t *testing.T) {
	ps := &pipeServer{
		reply: func(string, int, map[string]any) (int, string) {
			return 200, `{"data":{"me":{"rawLatestPodcastEpisodes":[
			  {"id":"1","publicationDate":"2025-07-01T10:00:00Z"},
			  {"id":"3","publicationDate":"2025-07-03T10:00:00Z"},
			  {"id":2,"publicationDate":"2025-07-02T10:00:00Z"},
			  {"id":null,"publicationDate":"2025-07-09T10:00:00Z"}]}}}`
		},
		rest: func(path string) string {
			if path == "/episode/2" { // one lookup fails: id and date survive
				return `{"error":{"type":"DataException","message":"no data","code":800}}`
			}
			id := strings.TrimPrefix(path, "/episode/")
			return `{"id":` + id + `,"title":"E` + id + `","duration":90,"release_date":"2025-07-0` + id + ` 10:00:00",
			  "picture_medium":"https://cdn/e.jpg","podcast":{"id":642032,"title":"Silicon Carne"}}`
		},
	}
	c := newPipeClient(t, ps)
	got, err := c.LatestPodcastEpisodes(2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "3" || got[0].Title != "E3" || got[0].DurationMS != 90_000 ||
		got[0].PodcastID != "642032" || got[0].PodcastName != "Silicon Carne" ||
		got[1].ID != "2" || got[1].Title != "" || got[1].ReleaseDate != "2025-07-02T10:00:00Z" {
		t.Fatalf("latest: %+v", got)
	}
}

func TestPipeTokenLifecycleAndErrors(t *testing.T) {
	ok := `{"data":{"me":{"userFavorites":{"podcasts":{"edges":[],"pageInfo":{"hasNextPage":false}}}}}}`
	// A JWT about to expire is renewed before the next call.
	ps := &pipeServer{jwtTTL: 10 * time.Second, reply: func(string, int, map[string]any) (int, string) { return 200, ok }}
	c := newPipeClient(t, ps)
	for i := 0; i < 2; i++ {
		if _, err := c.followedPodcastsPipe(); err != nil {
			t.Fatal(err)
		}
	}
	if ps.logins != 2 {
		t.Fatalf("an expiring token was reused: %d sign-ins", ps.logins)
	}
	// A rejected token is renewed once, then the call succeeds.
	ps = &pipeServer{reply: func(_ string, n int, _ map[string]any) (int, string) {
		if n == 0 {
			return 401, `{"errors":[{"message":"jwt expired"}]}`
		}
		return 200, ok
	}}
	c = newPipeClient(t, ps)
	if _, err := c.followedPodcastsPipe(); err != nil || ps.logins != 2 || len(ps.ops) != 2 {
		t.Fatalf("401 retry: err %v logins %d ops %v", err, ps.logins, ps.ops)
	}
	// Always rejected: an error after exactly one retry, no loop.
	ps = &pipeServer{reply: func(string, int, map[string]any) (int, string) { return 401, `nope` }}
	c = newPipeClient(t, ps)
	_, err := c.followedPodcastsPipe()
	if class, _ := IsPipeError(err); class != "http" || len(ps.ops) != 2 {
		t.Fatalf("401 twice: %v ops %v", err, ps.ops)
	}
	// Errors never carry the ARL or the token, whatever the server says.
	cases := map[string]*pipeServer{
		"auth":    {authFn: func(w http.ResponseWriter) { w.WriteHeader(403); _, _ = io.WriteString(w, "arl secret-arl rejected") }},
		"auth ":   {authFn: func(w http.ResponseWriter) { _, _ = io.WriteString(w, "<html>") }},
		"decode":  {reply: func(string, int, map[string]any) (int, string) { return 200, `<html>secret-arl</html>` }},
		"decode ": {reply: func(string, int, map[string]any) (int, string) { return 200, `{"data":null}` }},
		"http":    {reply: func(string, int, map[string]any) (int, string) { return 502, `bad gateway` }},
	}
	for want, ps := range cases {
		if ps.reply == nil {
			ps.reply = func(string, int, map[string]any) (int, string) { return 200, ok }
		}
		c := newPipeClient(t, ps)
		_, err := c.followedPodcastsPipe()
		class, isPipe := IsPipeError(err)
		if !isPipe || class != strings.TrimSpace(want) {
			t.Fatalf("%q: got %v (class %q)", want, err, class)
		}
		if strings.Contains(err.Error(), "secret-arl") || strings.Contains(err.Error(), "eyJ") {
			t.Fatalf("%q: the error leaks a credential: %v", want, err)
		}
	}
	// Not logged in: no request at all.
	c = New("secret-arl")
	if _, err := c.FollowedPodcasts(); err == nil {
		t.Fatal("FollowedPodcasts without a session must fail")
	}
	if err := c.SetPodcastFollowed("1", true); err == nil {
		t.Fatal("SetPodcastFollowed without a session must fail")
	}
}

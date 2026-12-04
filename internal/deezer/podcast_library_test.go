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

func TestPodcastInfoREST(t *testing.T) {
	var asked string
	c := newPipeClient(t, &pipeServer{rest: func(path string) string {
		asked = path
		return `{"id":2221842,"title":"One Show","description":"About it","available":true,"fans":12,
 "picture":"https://cdn/p/1","picture_medium":"https://cdn/p/1m.jpg","type":"podcast"}`
	}})
	p, err := c.PodcastInfo("2221842")
	if err != nil {
		t.Fatal(err)
	}
	if asked != "/podcast/2221842" {
		t.Fatalf("asked %q", asked)
	}
	if p.ID != "2221842" || p.Name != "One Show" || p.Description != "About it" || p.ArtworkURL != "https://cdn/p/1m.jpg" || p.EpisodeCount != 0 {
		t.Fatalf("podcast: %+v", p)
	}
	// An unknown id is an error, not an empty show.
	c = newPipeClient(t, &pipeServer{rest: func(string) string {
		return `{"error":{"type":"DataException","message":"no data","code":800}}`
	}})
	if _, err := c.PodcastInfo("1"); err == nil {
		t.Fatal("a REST error envelope must fail")
	}
	c = newPipeClient(t, &pipeServer{rest: func(string) string { return `{}` }})
	if _, err := c.PodcastInfo("1"); err == nil {
		t.Fatal("an answer without an id must fail")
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

const pipeLatestFixture = `{"data":{"me":{"rawLatestPodcastEpisodes":[
  {"id":"1","publicationDate":"2025-07-01T10:00:00Z"},
  {"id":"3","publicationDate":"2025-07-03T10:00:00Z"},
  {"id":2,"publicationDate":"2025-07-02T10:00:00Z"},
  {"id":null,"publicationDate":"2025-07-09T10:00:00Z"}]}}}`

func gqlEpisodeJSON(id string) string {
	return `{"id":"` + id + `","title":"E` + id + `","description":"d","duration":90,"publicationDate":"2025-07-0` + id + `T10:00:00.000Z",
	  "cover":{"urls":["https://cdn/e` + id + `.jpg"]},"podcast":{"id":"642032","displayTitle":"Silicon Carne"}}`
}

// The newest episodes are described by one Pipe call; an episode of a disabled
// show comes back null (with a field error) and is left out, and the next one
// takes its place.
func TestLatestPodcastEpisodes(t *testing.T) {
	ps := &pipeServer{
		reply: func(op string, _ int, vars map[string]any) (int, string) {
			if op == "GetLatestPodcastEpisodes" {
				return 200, pipeLatestFixture
			}
			if ids, _ := vars["ids"].([]any); len(ids) != 3 || ids[0] != "3" || ids[1] != "2" || ids[2] != "1" {
				t.Errorf("ids: %v", vars["ids"])
			}
			return 200, `{"errors":[{"message":"Podcast does not exist","type":"PodcastNotFoundError","path":["podcastEpisodesByIds",1,"podcast"]}],
			  "data":{"podcastEpisodesByIds":[` + gqlEpisodeJSON("3") + `,null,` + gqlEpisodeJSON("1") + `]}}`
		},
		rest: func(path string) string {
			t.Errorf("unexpected public lookup %s", path)
			return `{}`
		},
	}
	c := newPipeClient(t, ps)
	got, err := c.LatestPodcastEpisodes(2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "3" || got[0].Title != "E3" || got[0].DurationMS != 90_000 ||
		got[0].PodcastID != "642032" || got[0].PodcastName != "Silicon Carne" || got[0].ArtworkURL != "https://cdn/e3.jpg" ||
		got[0].ReleaseDate != "2025-07-03T10:00:00.000Z" || got[1].ID != "1" {
		t.Fatalf("latest: %+v", got)
	}
	if strings.Join(ps.ops, ",") != "GetLatestPodcastEpisodes,GetPodcastEpisodesByIds" {
		t.Fatalf("calls: %v", ps.ops)
	}
	if got, err = c.LatestPodcastEpisodes(1); err != nil || len(got) != 1 || got[0].ID != "3" {
		t.Fatalf("limit 1: %+v %v", got, err)
	}
}

// When the batch lookup fails, each episode is looked up in the public API;
// one that cannot be described is left out, never returned as a bare id.
func TestLatestPodcastEpisodesPublicFallback(t *testing.T) {
	ps := &pipeServer{
		reply: func(op string, _ int, _ map[string]any) (int, string) {
			if op == "GetLatestPodcastEpisodes" {
				return 200, pipeLatestFixture
			}
			return 200, `{"errors":[{"message":"Cannot query field"}]}`
		},
		rest: func(path string) string {
			if path == "/episode/2" {
				return `{"error":{"type":"DataException","message":"no data","code":800}}`
			}
			id := strings.TrimPrefix(path, "/episode/")
			return `{"id":` + id + `,"title":"E` + id + `","duration":90,"release_date":"2025-07-0` + id + ` 10:00:00",
			  "picture_medium":"https://cdn/e.jpg","podcast":{"id":642032,"title":"Silicon Carne"}}`
		},
	}
	c := newPipeClient(t, ps)
	got, err := c.LatestPodcastEpisodes(5)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "3" || got[0].PodcastName != "Silicon Carne" || got[1].ID != "1" {
		t.Fatalf("latest: %+v", got)
	}
	// No latest episodes: no lookup at all.
	ps = &pipeServer{reply: func(string, int, map[string]any) (int, string) {
		return 200, `{"data":{"me":{"rawLatestPodcastEpisodes":[]}}}`
	}}
	c = newPipeClient(t, ps)
	if got, err = c.LatestPodcastEpisodes(5); err != nil || got == nil || len(got) != 0 || len(ps.ops) != 1 {
		t.Fatalf("empty: %+v %v %v", got, err, ps.ops)
	}
}

// Seen on a live account: bookmarks of removed episodes come back as null
// nodes next to field errors. The rest of the list is the answer.
func TestPodcastProgressSkipsRemovedEpisodes(t *testing.T) {
	c := newPipeClient(t, &pipeServer{reply: func(string, int, map[string]any) (int, string) {
		return 200, `{"errors":[
		  {"message":"PodcastEpisode does not exist","type":"PodcastEpisodeNotFoundError","path":["me","podcastEpisodeBookmarks","edges",1,"node"],"extensions":{"type":"PodcastEpisodeNotFoundError"}},
		  {"message":"Podcast does not exist","type":"PodcastNotFoundError","path":["me","podcastEpisodeBookmarks","edges",2,"node","episode","podcast"]}],
		 "data":{"me":{"podcastEpisodeBookmarks":{"edges":[
		  {"cursor":"0","node":{"episode":` + gqlEpisodeJSON("3") + `,"position":31,"isPlayed":false}},
		  {"cursor":"1","node":null},
		  {"cursor":"2","node":null},
		  {"cursor":"3","node":{"episode":` + gqlEpisodeJSON("1") + `,"position":0,"isPlayed":true}}],
		  "pageInfo":{"hasNextPage":false,"endCursor":"3"}}}}}`
	}})
	got, err := c.PodcastProgress()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Episode.ID != "3" || got[0].PositionMS != 31_000 || got[0].Played ||
		got[0].Episode.PodcastName != "Silicon Carne" || got[1].Episode.ID != "1" || !got[1].Played {
		t.Fatalf("progress: %+v", got)
	}
	// An error that is not about one entry (no path) still fails, as does a
	// field error that left no data.
	for _, body := range []string{
		`{"errors":[{"message":"Cannot query field x"}],"data":{"me":{"podcastEpisodeBookmarks":{"edges":[]}}}}`,
		`{"errors":[{"message":"boom","path":["me"]}],"data":null}`,
	} {
		c = newPipeClient(t, &pipeServer{reply: func(string, int, map[string]any) (int, string) { return 200, body }})
		if _, err := c.PodcastProgress(); err == nil {
			t.Fatalf("must fail: %s", body)
		} else if class, _ := IsPipeError(err); class != "graphql" {
			t.Fatalf("class %q for %s", class, body)
		}
	}
	// A mutation never accepts a partial answer.
	c = newPipeClient(t, &pipeServer{reply: func(string, int, map[string]any) (int, string) {
		return 200, `{"errors":[{"message":"Podcast does not exist","path":["addPodcastToFavorite"]}],"data":{"addPodcastToFavorite":{"podcast":{"id":"1"}}}}`
	}})
	if err := c.SetPodcastFollowed("1", true); err == nil {
		t.Fatal("a mutation with errors must fail")
	}
}

// A followed show Deezer has disabled is a null node in Pipe. The public list
// still names it, so it wins; without it the Pipe list is the answer.
func TestFollowedPodcastsWithDisabledShow(t *testing.T) {
	partial := `{"errors":[{"message":"Podcast does not exist","path":["me","userFavorites","podcasts","edges",0,"node"]}],
	 "data":{"me":{"userFavorites":{"podcasts":{"edges":[{"cursor":"963292","node":null},
	  {"cursor":"1234","node":{"id":"1234","displayTitle":"Tech Weekly"}}],"pageInfo":{"hasNextPage":false,"endCursor":"1234"}}}}}}`
	restOK := true
	ps := &pipeServer{
		reply: func(string, int, map[string]any) (int, string) { return 200, partial },
		rest: func(string) string {
			if !restOK {
				return `{"error":{"type":"DataException","message":"no data","code":800}}`
			}
			return `{"data":[{"id":963292,"title":"Gone","available":false},{"id":1234,"title":"Tech Weekly","available":true}]}`
		},
	}
	c := newPipeClient(t, ps)
	got, err := c.FollowedPodcasts()
	if err != nil || len(got) != 2 || got[0].ID != "963292" || !got[0].Unavailable || got[1].Unavailable {
		t.Fatalf("public list expected: %+v %v", got, err)
	}
	restOK = false
	got, err = c.FollowedPodcasts()
	if err != nil || len(got) != 1 || got[0].ID != "1234" {
		t.Fatalf("pipe list expected: %+v %v", got, err)
	}
}

// The public episode list is the source; Pipe is asked only when that list is
// empty while reporting a non-zero total.
func TestPodcastEpisodesPipeFallback(t *testing.T) {
	ps := &pipeServer{
		reply: func(_ string, _ int, vars map[string]any) (int, string) {
			if vars["podcastId"] != "7" || vars["first"] != float64(pipeEpisodesMax) {
				t.Errorf("vars: %v", vars)
			}
			return 200, `{"data":{"podcast":{"episodes":{"edges":[{"node":` + gqlEpisodeJSON("3") + `},{"node":null},
			  {"node":` + gqlEpisodeJSON("2") + `},{"node":` + gqlEpisodeJSON("1") + `}]}}}}`
		},
		rest: func(string) string { return `{"data":[],"total":46,"next":"https://api/podcast/7/episodes?index=100"}` },
	}
	c := newPipeClient(t, ps)
	got, err := c.PodcastEpisodes("7")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].ID != "3" || got[2].ID != "1" || got[0].Title != "E3" || got[0].PodcastID != "642032" {
		t.Fatalf("episodes: %+v", got)
	}
	if strings.Join(ps.ops, ",") != "GetPodcastEpisodes" {
		t.Fatalf("calls: %v", ps.ops)
	}
	// A disabled show: Pipe does not know it either. Empty list, no error.
	ps = &pipeServer{
		reply: func(string, int, map[string]any) (int, string) {
			return 200, `{"errors":[{"message":"Podcast does not exist","type":"PodcastNotFoundError","path":["podcast"]}],"data":{"podcast":null}}`
		},
		rest: func(string) string { return `{"data":[],"total":46}` },
	}
	c = newPipeClient(t, ps)
	if got, err = c.PodcastEpisodes("963292"); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("disabled show: %+v %v", got, err)
	}
	// Pipe unreachable: still an empty list rather than an error.
	ps = &pipeServer{
		reply: func(string, int, map[string]any) (int, string) { return 502, `bad gateway` },
		rest:  func(string) string { return `{"data":[],"total":46}` },
	}
	c = newPipeClient(t, ps)
	if got, err = c.PodcastEpisodes("7"); err != nil || len(got) != 0 {
		t.Fatalf("pipe down: %+v %v", got, err)
	}
	// The public list has episodes, or is truly empty: Pipe is not asked.
	for _, body := range []string{
		`{"data":[{"id":5,"title":"E5","duration":60,"release_date":"2025-07-05 10:00:00"}],"total":1}`,
		`{"data":[],"total":0}`,
	} {
		ps = &pipeServer{
			reply: func(string, int, map[string]any) (int, string) { return 500, `` },
			rest:  func(string) string { return body },
		}
		c = newPipeClient(t, ps)
		if _, err = c.PodcastEpisodes("7"); err != nil || len(ps.ops) != 0 {
			t.Fatalf("pipe must not be asked: %v %v", err, ps.ops)
		}
	}
}

func TestPipeTokenLifecycleAndErrors(t *testing.T) {
	ok := `{"data":{"me":{"userFavorites":{"podcasts":{"edges":[],"pageInfo":{"hasNextPage":false}}}}}}`
	// A JWT about to expire is renewed before the next call.
	ps := &pipeServer{jwtTTL: 10 * time.Second, reply: func(string, int, map[string]any) (int, string) { return 200, ok }}
	c := newPipeClient(t, ps)
	for i := 0; i < 2; i++ {
		if _, _, err := c.followedPodcastsPipe(); err != nil {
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
	if _, _, err := c.followedPodcastsPipe(); err != nil || ps.logins != 2 || len(ps.ops) != 2 {
		t.Fatalf("401 retry: err %v logins %d ops %v", err, ps.logins, ps.ops)
	}
	// Always rejected: an error after exactly one retry, no loop.
	ps = &pipeServer{reply: func(string, int, map[string]any) (int, string) { return 401, `nope` }}
	c = newPipeClient(t, ps)
	_, _, err := c.followedPodcastsPipe()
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
		_, _, err := c.followedPodcastsPipe()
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

// Search keeps Deezer's "available" flag, so a disabled show can be told from
// the new feed that replaced it (corelib/webapp_podcastreplacement.go).
func TestSearchPodcastsAvailable(t *testing.T) {
	var asked string
	c := newPipeClient(t, &pipeServer{rest: func(path string) string {
		asked = path
		return `{"data":[{"id":4299157,"title":"Tipos Míticos","available":true,"picture_medium":"https://cdn/p/m.jpg"},
 {"id":963292,"title":"Tipos Míticos","available":false},{"id":5,"title":"No Flag"}],"total":3}`
	}})
	ps, err := c.SearchPodcasts("Tipos Míticos")
	if err != nil {
		t.Fatal(err)
	}
	if asked != "/search/podcast?q=Tipos+M%C3%ADticos&limit=40" {
		t.Fatalf("asked %q", asked)
	}
	if len(ps) != 3 || ps[0].ID != "4299157" || ps[0].Unavailable || ps[0].ArtworkURL != "https://cdn/p/m.jpg" ||
		ps[1].ID != "963292" || !ps[1].Unavailable || ps[2].Unavailable {
		t.Fatalf("podcasts: %+v", ps)
	}
}

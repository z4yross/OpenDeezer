package ytvideo

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// webStub serves the keyless endpoints from testdata. The fixtures are
// trimmed real answers of youtube.com (December 2026).
type webStub struct {
	innerTube, page, oEmbed func(w http.ResponseWriter, r *http.Request)
	calls                   atomic.Int32
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func serveFixture(t *testing.T, name string) func(http.ResponseWriter, *http.Request) {
	b := fixture(t, name)
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(b) }
}

func status(code int) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
}

func withWebStub(t *testing.T, s *webStub) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.calls.Add(1)
		if c := r.Header.Get("Cookie"); strings.Contains(c, "SID") || !strings.Contains(c, "SOCS=") {
			t.Errorf("cookie sent: %q", c)
		}
		if !strings.Contains(r.Header.Get("User-Agent"), "Mozilla/5.0") {
			t.Errorf("user agent: %q", r.Header.Get("User-Agent"))
		}
		var h func(http.ResponseWriter, *http.Request)
		switch r.URL.Path {
		case "/youtubei/v1/search":
			h = s.innerTube
		case "/results":
			h = s.page
		case "/oembed":
			h = s.oEmbed
		}
		if h == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		h(w, r)
	}))
	oldS, oldR, oldO, oldGap := WebSearchURL, WebResultsURL, OEmbedURL, webMinGap
	WebSearchURL, WebResultsURL, OEmbedURL, webMinGap = srv.URL+"/youtubei/v1/search?prettyPrint=false", srv.URL+"/results", srv.URL+"/oembed", 0
	t.Cleanup(func() {
		srv.Close()
		WebSearchURL, WebResultsURL, OEmbedURL, webMinGap = oldS, oldR, oldO, oldGap
	})
}

func checkFixtureCandidates(t *testing.T, cs []Candidate) {
	t.Helper()
	if len(cs) != 7 {
		t.Fatalf("%d candidates, want 7: %+v", len(cs), cs)
	}
	first := cs[0]
	if first.VideoID != "vif8NQcjVf0" || first.Channel != "Lex Fridman" || first.DurationSec != 2*3600+25*60+59 ||
		!strings.Contains(first.Title, "Jensen Huang") || !first.Embeddable || first.Live {
		t.Errorf("first = %+v", first)
	}
	lives := 0
	for _, c := range cs {
		if c.Live {
			lives++
			if c.VideoID != "GotlA1KKWoo" {
				t.Errorf("live = %+v", c)
			}
		}
	}
	if lives != 1 {
		t.Errorf("%d live candidates, want 1", lives)
	}
}

func TestWebSearchReadsInnerTube(t *testing.T) {
	var body map[string]any
	s := &webStub{innerTube: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("X-YouTube-Client-Name") != "1" {
			t.Errorf("request %s %v", r.Method, r.Header)
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body) // an empty body fails the checks below
		_, _ = w.Write(fixture(t, "search_innertube.json"))
	}}
	withWebStub(t, s)
	cs, err := (&Web{}).Search(context.Background(), "Lex Fridman Podcast Jensen Huang")
	if err != nil {
		t.Fatal(err)
	}
	checkFixtureCandidates(t, cs)
	if body["query"] != "Lex Fridman Podcast Jensen Huang" || field(field(body["context"], "client"), "clientName") != "WEB" {
		t.Errorf("body = %v", body)
	}

	// The scorer picks the full episode, not the clips or the live stream.
	ep := Episode{Title: "#494 – Jensen Huang: NVIDIA - The $4 Trillion Company & the AI Revolution", Show: "Lex Fridman Podcast", DurationSec: 8760}
	if best, score, ok := Best(ep, cs); !ok || best.VideoID != "vif8NQcjVf0" || score < Confident {
		t.Errorf("Best = %s %.2f %v", best.VideoID, score, ok)
	}
}

func TestWebSearchFallsBackToTheResultsPage(t *testing.T) {
	s := &webStub{innerTube: status(http.StatusBadRequest), page: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("search_query") != "q" || r.URL.Query().Get("sp") != searchVideosParam {
			t.Errorf("page query = %v", r.URL.Query())
		}
		_, _ = w.Write(fixture(t, "search_page.html"))
	}}
	withWebStub(t, s)
	cs, err := (&Web{}).Search(context.Background(), "q")
	if err != nil {
		t.Fatal(err)
	}
	checkFixtureCandidates(t, cs)
}

func TestWebSearchNoResultsIsEmptyNotAnError(t *testing.T) {
	withWebStub(t, &webStub{innerTube: serveFixture(t, "search_empty.json")})
	cs, err := (&Web{}).Search(context.Background(), "nothing")
	if err != nil || len(cs) != 0 {
		t.Fatalf("Search = %+v %v", cs, err)
	}
}

func TestWebSearchUnknownLayoutIsAnError(t *testing.T) {
	odd := func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"contents":{"twoColumnSearchResultsRenderer":{"primaryContents":{"lockupViewModel":{"contentId":"vif8NQcjVf0"}}}}}`))
	}
	for name, s := range map[string]*webStub{
		"new layout": {innerTube: odd, page: func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>no data</html>")) }},
		"not json":   {innerTube: func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) }, page: status(http.StatusFound)},
		"broken objects": {innerTube: func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"videoRenderer":[1,2],"x":{"videoRenderer":{"videoId":5}}}`))
		}, page: odd},
	} {
		t.Run(name, func(t *testing.T) {
			withWebStub(t, s)
			if _, err := (&Web{}).Search(context.Background(), "q"); !errors.Is(err, ErrLayout) && !errors.Is(err, ErrUpstream) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestWebSearchBacksOffAfterFailures(t *testing.T) {
	s := &webStub{innerTube: status(http.StatusInternalServerError), page: status(http.StatusInternalServerError)}
	withWebStub(t, s)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	w := &Web{now: func() time.Time { return now }}
	if _, err := w.Search(context.Background(), "q"); !errors.Is(err, ErrUpstream) {
		t.Fatalf("err = %v", err)
	}
	calls := s.calls.Load()
	if _, err := w.Search(context.Background(), "q"); !errors.Is(err, ErrBackoff) || s.calls.Load() != calls {
		t.Fatalf("searched during the backoff: %v", err)
	}
	now = now.Add(webBackoffMin + time.Second)
	_, _ = w.Search(context.Background(), "q") // fails again: 60 s now
	now = now.Add(webBackoffMin + time.Second)
	if _, err := w.Search(context.Background(), "q"); !errors.Is(err, ErrBackoff) {
		t.Fatalf("the second backoff did not double: %v", err)
	}

	// A 429 pauses for at least 10 minutes and skips the results page.
	s.innerTube = status(http.StatusTooManyRequests)
	now = now.Add(time.Hour)
	calls = s.calls.Load()
	if _, err := w.Search(context.Background(), "q"); !errors.Is(err, ErrRateLimited) || s.calls.Load() != calls+1 {
		t.Fatalf("429 err = %v (%d calls)", err, s.calls.Load()-calls)
	}
	now = now.Add(9 * time.Minute)
	if _, err := w.Search(context.Background(), "q"); !errors.Is(err, ErrBackoff) {
		t.Fatalf("searched 9 min after a 429: %v", err)
	}

	// A success clears it.
	s.innerTube = serveFixture(t, "search_innertube.json")
	now = now.Add(time.Hour)
	if _, err := w.Search(context.Background(), "q"); err != nil {
		t.Fatal(err)
	}
	if w.failures != 0 || !w.until.IsZero() {
		t.Errorf("backoff kept after a success: %d %v", w.failures, w.until)
	}
}

func TestWebSearchCallerCancelIsNoFailure(t *testing.T) {
	withWebStub(t, &webStub{innerTube: serveFixture(t, "search_innertube.json")})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := &Web{}
	if _, err := w.Search(ctx, "q"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if w.failures != 0 {
		t.Error("a cancelled search started a backoff")
	}
}

func TestWebSearchOtherNoticesAreNotNoResults(t *testing.T) {
	notice := func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"contents":{"twoColumnSearchResultsRenderer":{"primaryContents":{"sectionListRenderer":{"contents":[{"itemSectionRenderer":{"contents":[{"backgroundPromoRenderer":{"title":{"runs":[{"text":"Something went wrong"}]}}}]}}]}}}}}`))
	}
	withWebStub(t, &webStub{innerTube: notice, page: notice})
	if cs, err := (&Web{}).Search(context.Background(), "q"); !errors.Is(err, ErrLayout) {
		t.Fatalf("Search = %+v %v, want ErrLayout", cs, err)
	}
}

func TestWebSearchOwnDeadlineBacksOff(t *testing.T) {
	release := make(chan struct{})
	hang := func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}
	withWebStub(t, &webStub{innerTube: hang, page: hang})
	t.Cleanup(func() { close(release) }) // before the server closes
	w := &Web{}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := w.Search(ctx, "q"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if w.failures != 1 || w.until.IsZero() {
		t.Fatalf("a hanging YouTube started no backoff: %d %v", w.failures, w.until)
	}
	if _, err := w.Search(context.Background(), "q"); !errors.Is(err, ErrBackoff) {
		t.Fatalf("searched during the backoff: %v", err)
	}
}

func TestWebOEmbedRateLimitPausesSearches(t *testing.T) {
	withWebStub(t, &webStub{oEmbed: status(http.StatusTooManyRequests), innerTube: serveFixture(t, "search_innertube.json")})
	w := &Web{}
	if _, err := w.Embeddable(context.Background(), "dQw4w9WgXcQ"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v", err)
	}
	if _, err := w.Search(context.Background(), "q"); !errors.Is(err, ErrBackoff) {
		t.Fatalf("searched after an oEmbed 429: %v", err)
	}
}

func TestWebSearchBoundsTheBody(t *testing.T) {
	big := func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"x":"`))
		_, _ = w.Write([]byte(strings.Repeat("a", maxWebBody)))
		_, _ = w.Write([]byte(`"}`))
	}
	withWebStub(t, &webStub{innerTube: big, page: big})
	if _, err := (&Web{}).Search(context.Background(), "q"); !errors.Is(err, ErrLayout) {
		t.Fatalf("err = %v", err)
	}
}

func TestWebVideosAndEmbeddableUseOEmbed(t *testing.T) {
	withWebStub(t, &webStub{oEmbed: func(w http.ResponseWriter, r *http.Request) {
		u := r.URL.Query().Get("url")
		switch {
		case strings.HasSuffix(u, "v=dQw4w9WgXcQ"):
			_, _ = w.Write([]byte(`{"title":"Right one","author_name":"Chan","type":"video"}`))
		case strings.HasSuffix(u, "v=bbbbbbbbbbb"):
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}})
	web := &Web{}
	cs, err := web.Videos(context.Background(), []string{"dQw4w9WgXcQ"})
	if err != nil || len(cs) != 1 || cs[0].Title != "Right one" || cs[0].Channel != "Chan" || !cs[0].Embeddable {
		t.Fatalf("Videos = %+v %v", cs, err)
	}
	if cs, err := web.Videos(context.Background(), []string{"ccccccccccc"}); err != nil || len(cs) != 0 {
		t.Fatalf("unknown video = %+v %v", cs, err)
	}

	f := NewFinder("", nil)
	if _, err := f.SetLink(context.Background(), "1", "https://youtu.be/bbbbbbbbbbb", web); !errors.Is(err, ErrNotEmbeddable) {
		t.Errorf("blocked link err = %v", err)
	}
	if _, err := f.SetLink(context.Background(), "1", "https://youtu.be/ccccccccccc", web); !errors.Is(err, ErrBadLink) {
		t.Errorf("missing link err = %v", err)
	}
	if e, err := f.SetLink(context.Background(), "1", "https://youtu.be/dQw4w9WgXcQ", web); err != nil || e.Title != "Right one" {
		t.Errorf("SetLink = %+v %v", e, err)
	}
	if ok, err := web.Embeddable(context.Background(), "bbbbbbbbbbb"); err != nil || ok {
		t.Errorf("Embeddable(blocked) = %v %v", ok, err)
	}
}

// checkingSearch is a stubSearch whose results may not be embeddable.
type checkingSearch struct {
	stubSearch
	blocked map[string]bool
	err     error
	checks  []string
}

func (c *checkingSearch) Embeddable(_ context.Context, id string) (bool, error) {
	c.checks = append(c.checks, id)
	return !c.blocked[id], c.err
}

func TestFinderSkipsAMatchThatCannotBeEmbedded(t *testing.T) {
	ep := func() (Episode, error) { return Episode{Title: "Hello world", Show: "Show", DurationSec: 600}, nil }
	full := Candidate{VideoID: "aaaaaaaaaaa", Title: "Show: Hello world", Channel: "Show", DurationSec: 610, Embeddable: true}
	reupload := Candidate{VideoID: "bbbbbbbbbbb", Title: "Hello world (Show)", Channel: "Show fans", DurationSec: 600, Embeddable: true}

	s := &checkingSearch{stubSearch: stubSearch{cs: []Candidate{full, reupload}}, blocked: map[string]bool{"aaaaaaaaaaa": true}}
	e, err := NewFinder("", nil).Find(context.Background(), "1", s, ep)
	if err != nil || e.VideoID != reupload.VideoID || strings.Join(s.checks, ",") != "aaaaaaaaaaa,bbbbbbbbbbb" {
		t.Fatalf("Find = %+v %v (checks %v)", e, err, s.checks)
	}

	// oEmbed not answering keeps the match: the player's fallback decides.
	s = &checkingSearch{stubSearch: stubSearch{cs: []Candidate{full}}, err: ErrUpstream}
	if e, err := NewFinder("", nil).Find(context.Background(), "1", s, ep); err != nil || e.VideoID != full.VideoID {
		t.Fatalf("Find with oEmbed down = %+v %v", e, err)
	}

	// Every match blocked: no match.
	s = &checkingSearch{stubSearch: stubSearch{cs: []Candidate{full, reupload}}, blocked: map[string]bool{"aaaaaaaaaaa": true, "bbbbbbbbbbb": true}}
	if e, err := NewFinder("", nil).Find(context.Background(), "1", s, ep); err != nil || e.VideoID != "" || e.Source != SourceNone {
		t.Fatalf("Find all blocked = %+v %v", e, err)
	}
}

func TestParseClock(t *testing.T) {
	for in, want := range map[string]int{"2:25:59": 8759, "7:01": 421, "0:43": 43, "45": 45, "": 0, "LIVE": 0, "1:2:3:4": 0, "1::2": 0} {
		if got := parseClock(in); got != want {
			t.Errorf("parseClock(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestWebSearchReadsLockupViewModels(t *testing.T) {
	// Hand-built after the lockupViewModel layout YouTube serves some
	// clients; no anonymous search returned it when the fixtures were taken.
	withWebStub(t, &webStub{innerTube: serveFixture(t, "search_lockup.json")})
	cs, err := (&Web{}).Search(context.Background(), "q")
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 2 {
		t.Fatalf("%d candidates (the playlist must be left out): %+v", len(cs), cs)
	}
	if c := cs[0]; c.VideoID != "LBWPFr49dkQ" || c.Title != "Crezca Mijo  -  SOSPECHOSAMENTE LIGHT" || c.Channel != "Sospechosamente Light" ||
		c.DurationSec != 48*60+5 || c.Live || !c.Embeddable {
		t.Errorf("video = %+v", c)
	}
	if c := cs[1]; c.VideoID != "7QspjVfW9Ds" || !c.Live {
		t.Errorf("live = %+v", c)
	}
}

func TestWebSearchSignInWallIsAnAnswerNotAFailure(t *testing.T) {
	// The real answer to "Sospechosamente Light Osito hermoso" (hl=es):
	// "Confirma tu edad" with a sign-in button, no videos.
	s := &webStub{innerTube: serveFixture(t, "search_signin_es.json"), page: status(http.StatusInternalServerError)}
	withWebStub(t, s)
	w := &Web{}
	if _, err := w.SearchLang(context.Background(), "q", "es"); !errors.Is(err, ErrSignInRequired) {
		t.Fatalf("err = %v", err)
	}
	if s.calls.Load() != 1 || w.failures != 0 || !w.until.IsZero() {
		t.Errorf("a sign-in wall read the page (%d calls) or backed off (%d)", s.calls.Load(), w.failures)
	}
}

func TestWebSearchLangAsksForTitlesInIt(t *testing.T) {
	var hl, al string
	withWebStub(t, &webStub{innerTube: func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body) // an empty body leaves hl empty
		hl, _ = field(field(body["context"], "client"), "hl").(string)
		al = r.Header.Get("Accept-Language")
		_, _ = w.Write(fixture(t, "search_show_es.json"))
	}})
	cs, err := (&Web{}).SearchLang(context.Background(), "Sospechosamente Light", "es")
	if err != nil || len(cs) != 6 || hl != "es" || !strings.HasPrefix(al, "es-419") {
		t.Fatalf("SearchLang = %d %v (hl %q, Accept-Language %q)", len(cs), err, hl, al)
	}
	if cs[1].Title != "Crezca Mijo  -  SOSPECHOSAMENTE LIGHT" || cs[1].DurationSec != 48*60+5 {
		t.Errorf("second = %+v", cs[1])
	}
	// An unknown language searches in English.
	_, _ = (&Web{}).SearchLang(context.Background(), "q", "xx")
	if hl != "" || !strings.HasPrefix(al, "en-US") {
		t.Errorf("unknown language: hl %q, Accept-Language %q", hl, al)
	}
}

func TestWebNoResultsNoticeIsReadInTheLanguageAskedFor(t *testing.T) {
	es := []byte(`{"contents":{"x":[{"backgroundPromoRenderer":{"title":{"runs":[{"text":"No se han encontrado resultados"}]},"icon":{"iconType":"EMPTY_SEARCH"}}}]}}`)
	var tree any
	if err := json.Unmarshal(es, &tree); err != nil {
		t.Fatal(err)
	}
	if cs, err := parseSearch(tree, "es"); err != nil || len(cs) != 0 {
		t.Errorf("Spanish notice in Spanish = %v %v", cs, err)
	}
	if _, err := parseSearch(tree, ""); !errors.Is(err, ErrLayout) {
		t.Errorf("Spanish notice in English = %v", err)
	}
}

func TestWebOnlyASignInButtonMakesAWall(t *testing.T) {
	parse := func(js string) error {
		var tree any
		if err := json.Unmarshal([]byte(js), &tree); err != nil {
			t.Fatal(err)
		}
		_, err := parseSearch(tree, "")
		return err
	}
	promo := func(title, button string) string {
		return `{"contents":{"x":[{"backgroundPromoRenderer":{"title":{"runs":[{"text":"` + title + `"}]},"ctaButton":{"buttonRenderer":` + button + `}}}]}}`
	}
	retry := `{"text":{"runs":[{"text":"Retry"}]},"navigationEndpoint":{"commandMetadata":{"webCommandMetadata":{"url":"/results?search_query=q"}},"searchEndpoint":{"query":"q"}}}`
	elsewhere := `{"navigationEndpoint":{"commandMetadata":{"webCommandMetadata":{"url":"https://accounts.google.com.evil.example/ServiceLogin"}}}}`
	signInURL := `{"navigationEndpoint":{"commandMetadata":{"webCommandMetadata":{"url":"https://accounts.google.com/ServiceLogin?service=youtube"}}}}`
	signInEndpoint := `{"navigationEndpoint":{"signInEndpoint":{"hack":true}}}`
	noMetadata := `{"navigationEndpoint":{"browseEndpoint":{"browseId":"FEwhat_to_watch"}}}`

	if err := parse(promo("Something went wrong", retry)); !errors.Is(err, ErrLayout) {
		t.Errorf("notice with Retry = %v, want ErrLayout", err)
	}
	if err := parse(promo("Something went wrong", elsewhere)); !errors.Is(err, ErrLayout) {
		t.Errorf("notice with a look-alike host = %v, want ErrLayout", err)
	}
	if err := parse(promo("Something went wrong", noMetadata)); !errors.Is(err, ErrLayout) {
		t.Errorf("notice with a button without commandMetadata = %v, want ErrLayout", err)
	}
	if err := parse(promo("No results found", signInEndpoint)); err != nil {
		t.Errorf("no results with a button = %v, want no results", err)
	}
	for _, b := range []string{signInURL, signInEndpoint} {
		if err := parse(promo("Confirm your age", b)); !errors.Is(err, ErrSignInRequired) {
			t.Errorf("sign-in button %s = %v", b, err)
		}
	}
}

func TestWebLayoutErrorNamesKeysOnly(t *testing.T) {
	var tree any
	if err := json.Unmarshal([]byte(`{"responseContext":{"visitorData":"SECRET"},"SECRET key, odd Renderer":1,"contents":{"newResultsRenderer":{"items":[{"fancyCardViewModel":{"title":"SECRET TITLE"}},{"SECRET-ViewModel":{}}]}}}`), &tree); err != nil {
		t.Fatal(err)
	}
	_, err := parseSearch(tree, "")
	var le *LayoutError
	if !errors.As(err, &le) || !errors.Is(err, ErrLayout) {
		t.Fatalf("err = %v", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "keys: contents,responseContext") || !strings.Contains(msg, "fancyCardViewModel") ||
		!strings.Contains(msg, "newResultsRenderer") || strings.Contains(msg, "SECRET") {
		t.Errorf("hint = %q", msg)
	}
}

// langSearch records the queries and languages of a Finder.
type langSearch struct {
	stubSearch
	gated   map[string]bool
	queries []string
}

func (l *langSearch) SearchLang(_ context.Context, q, lang string) ([]Candidate, error) {
	l.queries = append(l.queries, q+"/"+lang)
	if l.gated[q] {
		return nil, ErrSignInRequired
	}
	return l.cs, nil
}

func TestFinderSearchesTheShowBehindASignInWall(t *testing.T) {
	ep := func() (Episode, error) {
		return Episode{Title: "Crezca mijo", Show: "Sospechosamente Light", DurationSec: 2880, Lang: "es"}, nil
	}
	match := Candidate{VideoID: "LBWPFr49dkQ", Title: "Crezca Mijo  -  SOSPECHOSAMENTE LIGHT", Channel: "Sospechosamente Light", DurationSec: 2885, Embeddable: true}
	s := &langSearch{stubSearch: stubSearch{cs: []Candidate{match}}, gated: map[string]bool{"Sospechosamente Light Crezca mijo": true}}
	e, err := NewFinder("", nil).Find(context.Background(), "1", s, ep)
	if err != nil || e.VideoID != match.VideoID || strings.Join(s.queries, ",") != "Sospechosamente Light Crezca mijo/es,Sospechosamente Light/es" {
		t.Fatalf("Find = %+v %v (queries %v)", e, err, s.queries)
	}

	// Both hidden: a no-match, remembered, not an error.
	s = &langSearch{gated: map[string]bool{"Sospechosamente Light Crezca mijo": true, "Sospechosamente Light": true}}
	f := NewFinder("", nil)
	if e, err := f.Find(context.Background(), "1", s, ep); err != nil || e.Source != SourceNone {
		t.Fatalf("Find behind two walls = %+v %v", e, err)
	}
	_, _ = f.Find(context.Background(), "1", s, ep)
	if len(s.queries) != 2 {
		t.Errorf("a remembered no-match searched again: %v", s.queries)
	}
}

func TestFinderSearchesTheMissesOfVersion1Again(t *testing.T) {
	path := filepath.Join(t.TempDir(), "yt.json")
	old := `{"version":1,"episodes":{
		"1":{"videoId":"aaaaaaaaaaa","confidence":0.9,"source":"search","checked":"2026-12-01T00:00:00Z"},
		"2":{"confidence":0,"source":"none","checked":"2026-12-01T00:00:00Z"},
		"3":{"confidence":0,"source":"none","useAudio":true,"checked":"2026-12-01T00:00:00Z"}}}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	f := NewFinder(path, nil)
	if _, ok := f.Get("1"); !ok {
		t.Error("a version 1 match was dropped")
	}
	if _, ok := f.Get("2"); ok {
		t.Error("a version 1 miss was kept")
	}
	if e, ok := f.Get("3"); !ok || !e.UseAudio {
		t.Error("the owner's audio choice was dropped")
	}
}

func TestGuessLang(t *testing.T) {
	for want, texts := range map[string][]string{
		"es": {"Osito hermoso", "Sospechosamente Light", "Hoy hablamos de los apodos que nos ponen y por qué los odiamos, con la mamá de Santiago."},
		"en": {"Jensen Huang: NVIDIA - The $4 Trillion Company & the AI Revolution", "Lex Fridman Podcast", "Jensen Huang is the co-founder and CEO of NVIDIA. This is a conversation about the future of computing and what it means for you."},
		"pt": {"Episódio 12", "Podcast", "Neste episódio a gente fala sobre como não perder a cabeça com o trabalho e você vai rir muito."},
		"fr": {"Épisode 4", "Le podcast", "Dans cet épisode, nous parlons de la musique et des souvenirs avec un invité très drôle."},
		"de": {"Folge 9", "Der Podcast", "In dieser Folge sprechen wir über die Arbeit und warum wir nicht mehr schlafen."},
		"":   {"Osito hermoso", "Show"},
	} {
		if got := GuessLang(texts...); got != want {
			t.Errorf("GuessLang(%q) = %q, want %q", texts[0], got, want)
		}
	}
}

// TestLiveWebSearch asks youtube.com itself, anonymously. It only runs with
// OPENDEEZER_YT_LIVE=1 (never in the default runs); OPENDEEZER_YT_QUERY and
// OPENDEEZER_YT_LANG change what it asks:
//
//	OPENDEEZER_YT_LIVE=1 go test -run TestLiveWebSearch -v ./internal/ytvideo
func TestLiveWebSearch(t *testing.T) {
	if os.Getenv("OPENDEEZER_YT_LIVE") != "1" {
		t.Skip("set OPENDEEZER_YT_LIVE=1 to search youtube.com")
	}
	q := os.Getenv("OPENDEEZER_YT_QUERY")
	if q == "" {
		q = "Lex Fridman Podcast Jensen Huang"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	w := &Web{}
	cs, err := w.SearchLang(ctx, q, os.Getenv("OPENDEEZER_YT_LANG"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) == 0 {
		t.Fatal("no results")
	}
	for _, c := range cs {
		t.Logf("%s %5ds live=%v %q / %q", c.VideoID, c.DurationSec, c.Live, c.Title, c.Channel)
	}
	ok, err := w.Embeddable(ctx, cs[0].VideoID)
	t.Logf("embeddable(%s) = %v %v", cs[0].VideoID, ok, err)
}

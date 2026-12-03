package albumfacts

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const albumJSON = `{"id":6575789,"title":"AM","label":"Domino Recording Co","release_date":"2013-09-09",
"record_type":"album","nb_tracks":12,"duration":2493,"fans":1000,"artist":{"name":"Arctic Monkeys"},
"genres":{"data":[{"name":"Alternative"},{"name":"Rock"}]}}`

type fake struct {
	srv   *httptest.Server
	calls atomic.Int32
	wiki  map[string]string // title path -> body
	agent atomic.Value
}

func newFake(t *testing.T) (*fake, *Client) {
	f := &fake{wiki: map[string]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		f.agent.Store(r.Header.Get("User-Agent"))
		if r.Header.Get("Cookie") != "" {
			t.Errorf("cookie sent to %s", r.URL.Path)
		}
		switch {
		case r.URL.Path == "/dz/track/42":
			_, _ = w.Write([]byte(`{"id":42,"album":{"id":6575789,"title":"AM"}}`))
		case r.URL.Path == "/dz/track/404":
			_, _ = w.Write([]byte(`{"error":{"type":"DataException","message":"no data","code":800}}`))
		case r.URL.Path == "/dz/album/6575789":
			_, _ = w.Write([]byte(albumJSON))
		case strings.HasPrefix(r.URL.Path, "/wiki/"):
			body, ok := f.wiki[strings.TrimPrefix(r.URL.EscapedPath(), "/wiki/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(body))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f, newClient(f.srv.Client(), f.srv.URL+"/dz", f.srv.URL+"/wiki")
}

func TestForTrackDeezerAndWikipedia(t *testing.T) {
	f, c := newFake(t)
	f.wiki["AM_%28Arctic_Monkeys_album%29"] = `{"type":"standard","description":"2013 studio album by Arctic Monkeys",
"extract":"AM is the fifth studio album by English rock band Arctic Monkeys. It was produced by James Ford. It debuted at number one in the U.K. Albums Chart.",
"content_urls":{"desktop":{"page":"https://en.wikipedia.org/wiki/AM_(Arctic_Monkeys_album)"}}}`
	got := c.ForTrack(context.Background(), "42")
	if got.AlbumID != "6575789" || got.Title != "AM" || got.Artist != "Arctic Monkeys" || got.Label != "Domino Recording Co" ||
		got.ReleaseDate != "2013-09-09" || got.Tracks != 12 || got.DurationSec != 2493 || got.RecordType != "album" {
		t.Fatalf("facts = %+v", got)
	}
	if strings.Join(got.Genres, ",") != "Alternative,Rock" {
		t.Errorf("genres = %v", got.Genres)
	}
	want := "It debuted at number one in the U.K. Albums Chart."
	if got.FunFact != want {
		t.Errorf("funFact = %q", got.FunFact)
	}
	if got.FunFactURL != "https://en.wikipedia.org/wiki/AM_(Arctic_Monkeys_album)" {
		t.Errorf("funFactUrl = %q", got.FunFactURL)
	}
	if ua, _ := f.agent.Load().(string); ua != UserAgent {
		t.Errorf("User-Agent = %q", ua)
	}
	// Cached: a second lookup does not call out.
	n := f.calls.Load()
	if again := c.ForTrack(context.Background(), "42"); again.FunFact != want {
		t.Errorf("cached = %+v", again)
	}
	if f.calls.Load() != n {
		t.Errorf("%d more calls on a cached lookup", f.calls.Load()-n)
	}
}

func TestWikipediaRejectsOtherPages(t *testing.T) {
	f, c := newFake(t)
	// The first two titles do not exist; the bare one is about something else.
	f.wiki["AM"] = `{"type":"standard","description":"Time before noon","extract":"AM is an abbreviation."}`
	got := c.ForTrack(context.Background(), "42")
	if got.FunFact != "" || got.FunFactURL != "" {
		t.Errorf("summary of an unrelated page: %+v", got)
	}
	if got.Label == "" {
		t.Error("deezer facts lost")
	}
}

func TestWikipediaDisambiguationAndOtherArtist(t *testing.T) {
	f, c := newFake(t)
	f.wiki["AM_%28album%29"] = `{"type":"disambiguation","description":"album","extract":"AM may refer to an album by Arctic Monkeys"}`
	f.wiki["AM"] = `{"type":"standard","description":"album by Wilco","extract":"AM is the debut album by Wilco."}`
	if got := c.ForTrack(context.Background(), "42"); got.FunFact != "" {
		t.Errorf("funFact = %q", got.FunFact)
	}
}

func TestUnknownTrackIsEmpty(t *testing.T) {
	_, c := newFake(t)
	got := c.ForTrack(context.Background(), "404")
	if got.AlbumID != "" || got.Genres == nil || len(got.Genres) != 0 {
		t.Errorf("facts = %+v", got)
	}
}

func TestSourceDownFailsSilent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	c := newClient(srv.Client(), srv.URL, srv.URL)
	got := c.ForTrack(context.Background(), "42")
	if got.AlbumID != "" || got.Genres == nil {
		t.Errorf("facts = %+v", got)
	}
}

func TestSlowSourceTimesOut(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-block:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(block)
	c := newClient(srv.Client(), srv.URL, srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_ = c.ForTrack(ctx, "42")
	if time.Since(start) > 2*time.Second {
		t.Errorf("took %v", time.Since(start))
	}
}

func TestCacheIsBounded(t *testing.T) {
	c := newClient(http.DefaultClient, "http://x", "http://x")
	for i := range keepTracks + 50 {
		put(c, c.tracks, string(rune('a'+i%26))+strings.Repeat("x", i), "1", okTTL, keepTracks)
	}
	if len(c.tracks) > keepTracks {
		t.Errorf("%d entries", len(c.tracks))
	}
	// Expired entries are not served.
	put(c, c.albums, "1", Facts{Title: "x"}, time.Minute, keepAlbums)
	c.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	if _, ok := get(c, c.albums, "1"); ok {
		t.Error("expired entry served")
	}
}

func TestBaseTitle(t *testing.T) {
	for in, want := range map[string]string{
		"Rumours (Super Deluxe)":                        "Rumours",
		"Abbey Road (Remastered 2019)":                  "Abbey Road",
		"OK Computer OKNOTOK 1997 2017":                 "OK Computer OKNOTOK 1997 2017",
		"Back in Black - 2003 Remaster":                 "Back in Black",
		"Nevermind (30th Anniversary) [Deluxe Edition]": "Nevermind",
		"(What's the Story) Morning Glory?":             "(What's the Story) Morning Glory?",
	} {
		if got := baseTitle(in); got != want {
			t.Errorf("baseTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSentences(t *testing.T) {
	got := sentences("Released in the U.S. on 3.5 formats. Produced by Mr. Rubin! Third one?  Last")
	want := []string{"Released in the U.S. on 3.5 formats.", "Produced by Mr. Rubin!", "Third one?", "Last"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("sentences = %q", got)
	}
}

func TestFunFact(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		// A remarkable sentence wins, even late.
		{"X is an album by Y. It has ten songs. It was recorded in a barn in two days.", "It was recorded in a barn in two days."},
		// The opening sentence is not picked for its keywords.
		{"X is the first album by Y. It came out on vinyl only in Japan.", "It came out on vinyl only in Japan."},
		// No keyword: the second sentence.
		{"X is an album by Y. It has ten songs on it.", "It has ten songs on it."},
		// One sentence: that one.
		{"X is an album by Y.", "X is an album by Y."},
		{"", ""},
	} {
		if got := funFact(tc.in); got != tc.want {
			t.Errorf("funFact(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	long := strings.Repeat("word ", 100)
	if got := funFact(long); len([]rune(got)) > maxFact+1 || !strings.HasSuffix(got, "…") {
		t.Errorf("long = %q", got)
	}
}

func TestFunFacts(t *testing.T) {
	in := "X is an album by Y. It is short. It was recorded in a barn in two days. Its cover shows a red horse. It sold a million copies in Japan."
	want := []string{"It was recorded in a barn in two days.", "It sold a million copies in Japan.", "Its cover shows a red horse."}
	got := funFacts(in)
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("funFacts = %q, want %q", got, want)
	}
	if got := funFacts("X is an album by Y."); len(got) != 1 || got[0] != "X is an album by Y." {
		t.Errorf("one sentence = %q", got)
	}
	if got := funFacts(""); got != nil {
		t.Errorf("empty = %q", got)
	}
}

func TestFold(t *testing.T) {
	if !aboutAlbum("Lemonade is the sixth studio album by Beyonce.", "Beyoncé") {
		t.Error("accent fold")
	}
}

func TestValidID(t *testing.T) {
	for id, want := range map[string]bool{"42": true, "-12": true, "": false, "a1": false, "1/2": false} {
		if ValidID(id) != want {
			t.Errorf("ValidID(%q) != %v", id, want)
		}
	}
}

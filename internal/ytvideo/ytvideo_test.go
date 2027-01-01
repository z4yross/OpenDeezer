package ytvideo

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestScoreRanksTheEpisodeAboveClipsAndOtherEpisodes(t *testing.T) {
	ep := Episode{Title: "#142 - Cómo funciona la memoria", Show: "Ciencia de Sofá", DurationSec: 3600}
	full := Candidate{VideoID: "aaaaaaaaaaa", Title: "Cómo funciona la memoria | Ciencia de Sofá #142", Channel: "Ciencia de Sofá", DurationSec: 3660, Embeddable: true}
	clip := Candidate{VideoID: "bbbbbbbbbbb", Title: "Cómo funciona la memoria (clip) #142", Channel: "Ciencia de Sofá Clips", DurationSec: 240, Embeddable: true}
	other := Candidate{VideoID: "ccccccccccc", Title: "#141 - Por qué soñamos", Channel: "Ciencia de Sofá", DurationSec: 3500, Embeddable: true}
	blocked := full
	blocked.VideoID, blocked.Embeddable = "ddddddddddd", false
	live := full
	live.VideoID, live.Live = "eeeeeeeeeee", true

	sFull, sClip, sOther := Score(ep, full), Score(ep, clip), Score(ep, other)
	if sFull < Confident {
		t.Errorf("full episode scored %.2f, want >= %.2f", sFull, Confident)
	}
	if sClip >= sFull || sClip >= Confident {
		t.Errorf("clip scored %.2f (full %.2f): a clip must not be confident", sClip, sFull)
	}
	if sOther >= MinConfidence {
		t.Errorf("another episode scored %.2f, want < %.2f", sOther, MinConfidence)
	}
	if Score(ep, blocked) != 0 || Score(ep, live) != 0 {
		t.Error("a video that cannot be embedded or is live must score 0")
	}
	best, score, ok := Best(ep, []Candidate{other, clip, blocked, full, live})
	if !ok || best.VideoID != full.VideoID || score != sFull {
		t.Errorf("Best = %s %.2f %v, want the full episode", best.VideoID, score, ok)
	}
	if _, _, ok := Best(ep, []Candidate{other}); ok {
		t.Error("Best accepted another episode")
	}
}

func TestScoreWithoutLengths(t *testing.T) {
	ep := Episode{Title: "The Future of Batteries", Show: "Tech Talk"}
	c := Candidate{VideoID: "aaaaaaaaaaa", Title: "The Future of Batteries", Channel: "Tech Talk Podcast", Embeddable: true}
	if s := Score(ep, c); s < MinConfidence {
		t.Errorf("exact title and show without lengths scored %.2f", s)
	}
	unrelated := Candidate{VideoID: "bbbbbbbbbbb", Title: "Cooking pasta at home", Channel: "Chef", Embeddable: true}
	if s := Score(ep, unrelated); s >= MinConfidence {
		t.Errorf("unrelated video scored %.2f", s)
	}
}

func TestQuery(t *testing.T) {
	if q := Query(Episode{Title: "Ep 3: Hello", Show: "Show"}); q != "Show Ep 3: Hello" {
		t.Errorf("Query = %q", q)
	}
	if q := Query(Episode{Title: "Show - Ep 3", Show: "show"}); q != "Show - Ep 3" {
		t.Errorf("Query repeated the show: %q", q)
	}
}

func TestParseLink(t *testing.T) {
	good := map[string]string{
		"dQw4w9WgXcQ": "dQw4w9WgXcQ",
		"https://www.youtube.com/watch?v=dQw4w9WgXcQ&t=1":    "dQw4w9WgXcQ",
		"youtube.com/watch?v=dQw4w9WgXcQ":                    "dQw4w9WgXcQ",
		"https://m.youtube.com/watch?v=dQw4w9WgXcQ":          "dQw4w9WgXcQ",
		"https://youtu.be/dQw4w9WgXcQ?si=x":                  "dQw4w9WgXcQ",
		"https://www.youtube.com/embed/dQw4w9WgXcQ":          "dQw4w9WgXcQ",
		"https://www.youtube.com/shorts/dQw4w9WgXcQ":         "dQw4w9WgXcQ",
		"https://www.youtube.com/live/dQw4w9WgXcQ":           "dQw4w9WgXcQ",
		"https://music.youtube.com/watch?v=dQw4w9WgXcQ":      "dQw4w9WgXcQ",
		"https://www.youtube-nocookie.com/embed/dQw4w9WgXcQ": "dQw4w9WgXcQ",
	}
	for in, want := range good {
		if got, ok := ParseLink(in); !ok || got != want {
			t.Errorf("ParseLink(%q) = %q %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "https://evil.example/watch?v=dQw4w9WgXcQ", "https://youtube.com/watch?v=short", "javascript:alert(1)", "https://user@youtube.com/watch?v=dQw4w9WgXcQ", "https://youtube.com/channel/dQw4w9WgXcQ"} {
		if got, ok := ParseLink(in); ok {
			t.Errorf("ParseLink(%q) accepted %q", in, got)
		}
	}
}

func TestParseISODuration(t *testing.T) {
	for in, want := range map[string]int{"PT1H2M3S": 3723, "PT45M": 2700, "PT59S": 59, "P1DT1S": 86401, "": 0, "1:00": 0} {
		if got := ParseISODuration(in); got != want {
			t.Errorf("ParseISODuration(%q) = %d, want %d", in, got, want)
		}
	}
}

type stubSearch struct {
	searches int
	cs       []Candidate
	err      error
}

func (s *stubSearch) Search(context.Context, string) ([]Candidate, error) {
	s.searches++
	return s.cs, s.err
}

func (s *stubSearch) Videos(_ context.Context, ids []string) ([]Candidate, error) {
	if s.err != nil {
		return nil, s.err
	}
	var out []Candidate
	for _, c := range s.cs {
		if c.VideoID == ids[0] {
			out = append(out, c)
		}
	}
	return out, nil
}

func TestFinderCachesAndPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "yt.json")
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	ep := func() (Episode, error) { return Episode{Title: "Hello world", Show: "Show", DurationSec: 600}, nil }
	match := Candidate{VideoID: "aaaaaaaaaaa", Title: "Show: Hello world", Channel: "Show", DurationSec: 610, Embeddable: true}
	s := &stubSearch{cs: []Candidate{match}}

	f := NewFinder(path, clock)
	e, err := f.Find(context.Background(), "1", s, ep)
	if err != nil || e.VideoID != match.VideoID || e.Source != SourceSearch {
		t.Fatalf("Find = %+v %v", e, err)
	}
	if _, err := f.Find(context.Background(), "1", s, ep); err != nil || s.searches != 1 {
		t.Fatalf("second Find searched again (%d searches)", s.searches)
	}

	// A new Finder reads the file: no search.
	f2 := NewFinder(path, clock)
	if e, err := f2.Find(context.Background(), "1", s, ep); err != nil || e.VideoID != match.VideoID || s.searches != 1 {
		t.Fatalf("persisted Find = %+v %v (%d searches)", e, err, s.searches)
	}

	// No match is remembered for NoMatchTTL.
	s.cs = nil
	if e, _ := f2.Find(context.Background(), "2", s, ep); e.VideoID != "" || e.Source != SourceNone {
		t.Fatalf("no match = %+v", e)
	}
	_, _ = f2.Find(context.Background(), "2", s, ep)
	if s.searches != 2 {
		t.Fatalf("a recent miss was searched again (%d)", s.searches)
	}
	now = now.Add(NoMatchTTL + time.Hour)
	_, _ = f2.Find(context.Background(), "2", s, ep)
	if s.searches != 3 {
		t.Fatalf("an old miss was not searched again (%d)", s.searches)
	}

	// Errors are not remembered.
	s.err = ErrQuota
	if _, err := f2.Find(context.Background(), "3", s, ep); !errors.Is(err, ErrQuota) {
		t.Fatalf("err = %v", err)
	}
	if _, ok := f2.Get("3"); ok {
		t.Error("a failed search was remembered")
	}
}

func TestFinderLinkAndAudioChoice(t *testing.T) {
	f := NewFinder("", nil)
	good := Candidate{VideoID: "dQw4w9WgXcQ", Title: "Right one", Channel: "C", Embeddable: true}
	blocked := Candidate{VideoID: "bbbbbbbbbbb", Title: "Blocked", Embeddable: false}
	s := &stubSearch{cs: []Candidate{good, blocked}}
	if _, err := f.SetLink(context.Background(), "9", "not a link", s); !errors.Is(err, ErrBadLink) {
		t.Errorf("bad link err = %v", err)
	}
	if _, err := f.SetLink(context.Background(), "9", "https://youtu.be/bbbbbbbbbbb", s); !errors.Is(err, ErrNotEmbeddable) {
		t.Errorf("blocked link err = %v", err)
	}
	e, err := f.SetLink(context.Background(), "9", "https://youtu.be/dQw4w9WgXcQ", s)
	if err != nil || e.VideoID != good.VideoID || e.Source != SourceLink || e.Confidence != 1 {
		t.Fatalf("SetLink = %+v %v", e, err)
	}
	if _, ok := f.SetUseAudio("nope", true); ok {
		t.Error("SetUseAudio on an unknown episode")
	}
	if e, ok := f.SetUseAudio("9", true); !ok || !e.UseAudio || e.VideoID != good.VideoID {
		t.Errorf("SetUseAudio = %+v %v", e, ok)
	}
	f.Forget("9")
	if _, ok := f.Get("9"); ok {
		t.Error("Forget kept the entry")
	}
}

func TestAPISearchAndErrorsNeverCarryTheKey(t *testing.T) {
	const key = "SECRET-KEY-123"
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Query().Get("key") != key {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"errors":[{"reason":"keyInvalid"}]}}`))
			return
		}
		switch r.URL.Path {
		case "/search":
			if r.URL.Query().Get("q") == "quota" {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":{"errors":[{"reason":"quotaExceeded"}]}}`))
				return
			}
			_, _ = w.Write([]byte(`{"items":[{"id":{"videoId":"aaaaaaaaaaa"}},{"id":{"videoId":"bad"}}]}`))
		case "/videos":
			_, _ = w.Write([]byte(`{"items":[{"id":"aaaaaaaaaaa","snippet":{"title":"T","channelTitle":"C","liveBroadcastContent":"none"},"contentDetails":{"duration":"PT1H"},"status":{"embeddable":true}}]}`))
		}
	}))
	defer srv.Close()
	old := APIURL
	APIURL = srv.URL
	defer func() { APIURL = old }()

	cs, err := (&API{Key: key}).Search(context.Background(), "hello")
	if err != nil || len(cs) != 1 || cs[0].DurationSec != 3600 || !cs[0].Embeddable || cs[0].Live {
		t.Fatalf("Search = %+v %v", cs, err)
	}
	if strings.Join(paths, ",") != "/search,/videos" {
		t.Errorf("paths = %v", paths)
	}
	if _, err := (&API{Key: key}).Search(context.Background(), "quota"); !errors.Is(err, ErrQuota) {
		t.Errorf("quota err = %v", err)
	}
	_, err = (&API{Key: "wrong-" + key}).Search(context.Background(), "x")
	if !errors.Is(err, ErrKeyInvalid) || strings.Contains(err.Error(), key) {
		t.Errorf("bad key err = %v", err)
	}
	if _, err := (&API{}).Search(context.Background(), "x"); !errors.Is(err, ErrNoKey) {
		t.Errorf("no key err = %v", err)
	}
	APIURL = "http://127.0.0.1:1" // nothing listens: the transport error names the URL
	_, err = (&API{Key: key}).Search(context.Background(), "x")
	if err == nil || strings.Contains(err.Error(), key) {
		t.Errorf("network err = %v", err)
	}
}

func TestPositionsPerVideoAndPersisted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pos.json")
	p := LoadPositions(path, nil)
	if _, ok := p.Get("1", "aaaaaaaaaaa"); ok {
		t.Fatal("empty store has a position")
	}
	p.Set("1", "aaaaaaaaaaa", 125.5)
	if sec, ok := LoadPositions(path, nil).Get("1", "aaaaaaaaaaa"); !ok || sec != 125.5 {
		t.Fatalf("persisted position = %v %v", sec, ok)
	}
	// Another video of the same episode does not resume there.
	if _, ok := p.Get("1", "bbbbbbbbbbb"); ok {
		t.Fatal("a position of another video was used")
	}
	p.Clear("1")
	if _, ok := LoadPositions(path, nil).Get("1", "aaaaaaaaaaa"); ok {
		t.Fatal("Clear kept the position")
	}
}

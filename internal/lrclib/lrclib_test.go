package lrclib

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

// ---- LRC parsing ----

func TestParseLRCMultiTimestampsAndBlankLines(t *testing.T) {
	src := "[ar:Queen]\n[ti:Song]\n\n[00:01.50]First\r\n[00:10.00][01:00.25]Chorus\n[00:05.5]\n[00:07.123] <00:07.20>word <00:07.50>by word\nno timestamp here\n"
	got := ParseLRC(src)
	want := []deezer.LyricLine{
		{TimeMS: 1500, Text: "First"},
		{TimeMS: 5500, Text: ""},
		{TimeMS: 7123, Text: "word by word"},
		{TimeMS: 10000, Text: "Chorus"},
		{TimeMS: 60250, Text: "Chorus"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseLRC =\n%+v\nwant\n%+v", got, want)
	}
}

func TestParseLRCOffsetTag(t *testing.T) {
	// A positive offset makes the lyrics appear sooner; a negative one later.
	got := ParseLRC("[offset:+500]\n[00:02.00]a\n[00:00.20]b")
	want := []deezer.LyricLine{{TimeMS: 0, Text: "b"}, {TimeMS: 1500, Text: "a"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("offset +500: %+v", got)
	}
	got = ParseLRC("[00:02.00]a\n[offset:-250]")
	if len(got) != 1 || got[0].TimeMS != 2250 {
		t.Fatalf("offset -250 (tag after the lines): %+v", got)
	}
}

func TestParseLRCColonFraction(t *testing.T) {
	got := ParseLRC("[02:03:45]x")
	if len(got) != 1 || got[0].TimeMS != 123450 {
		t.Fatalf("[02:03:45] = %+v", got)
	}
}

// ---- candidate selection ----

var queen = Track{ID: "1", Title: "Bohemian Rhapsody (Remastered 2011)", Artists: []string{"Queen"}, Album: "A Night at the Opera", DurationSec: 355}

func TestPickDurationTolerance(t *testing.T) {
	cands := []record{
		{ID: 1, TrackName: "Bohemian Rhapsody", ArtistName: "Queen", Duration: 358, SyncedLyrics: "[00:01.00]live"},
		{ID: 2, TrackName: "Bohemian Rhapsody", ArtistName: "Queen", Duration: 353.5, PlainLyrics: "studio"},
	}
	best, ok, _ := pick(cands, queen)
	if !ok || best.ID != 2 {
		t.Fatalf("pick = %+v %v; want the one within 2 s even if only plain", best, ok)
	}
	if _, ok, _ := pick(cands[:1], queen); ok {
		t.Fatal("a candidate 3 s off must never be accepted")
	}
	if _, ok, _ := pick(cands, Track{Title: queen.Title, Artists: queen.Artists}); ok {
		t.Fatal("unknown track length: nothing can be verified, nothing accepted")
	}
}

func TestPickPrefersSyncedThenExactThenClosest(t *testing.T) {
	tr := Track{Title: "Song", Artists: []string{"Band"}, DurationSec: 200}
	cands := []record{
		{ID: 1, TrackName: "Song", ArtistName: "Band", Duration: 200, PlainLyrics: "p"},
		{ID: 2, TrackName: "Song (Live)", ArtistName: "Band", Duration: 201, SyncedLyrics: "[00:01.00]s"},
		{ID: 3, TrackName: "Song", ArtistName: "Band", Duration: 201.5, SyncedLyrics: "[00:01.00]s"},
		{ID: 4, TrackName: "Song", ArtistName: "Band", Duration: 200.4, SyncedLyrics: "[00:01.00]s"},
	}
	if best, ok, _ := pick(cands, tr); !ok || best.ID != 4 {
		t.Fatalf("pick = %d, want 4", best.ID)
	}
}

func TestPickTitleAndArtistNormalize(t *testing.T) {
	tr := Track{Title: "Déjà Vu - Radio Edit", Artists: []string{"Beyoncé", "JAY-Z"}, DurationSec: 240}
	ok := record{TrackName: "Deja vu", ArtistName: "Beyonce feat. Jay Z", Duration: 241, SyncedLyrics: "[00:01.00]x"}
	if _, got, _ := pick([]record{ok}, tr); !got {
		t.Fatal("accents, case, edit suffix and featured artists should still match")
	}
	wrongTitle := ok
	wrongTitle.TrackName = "Crazy in Love"
	wrongArtist := ok
	wrongArtist.ArtistName = "Someone Else"
	if _, got, _ := pick([]record{wrongTitle, wrongArtist}, tr); got {
		t.Fatal("another title or another artist must not match")
	}
	if !titleMatches("Song (feat. X)", "Song") || titleMatches("Song", "Song 2") {
		t.Fatal("titleMatches")
	}
	if artistMatches("Queensryche", []string{"Queen"}) {
		t.Fatal("artist must match whole words")
	}
}

func TestPickInstrumental(t *testing.T) {
	tr := Track{Title: "Interlude", Artists: []string{"Band"}, DurationSec: 90}
	_, ok, instr := pick([]record{{TrackName: "Interlude", ArtistName: "Band", Duration: 90, Instrumental: true}}, tr)
	if ok || !instr {
		t.Fatalf("instrumental: ok=%v instrumental=%v", ok, instr)
	}
}

// ---- cache ----

func TestCacheTTL(t *testing.T) {
	c := NewCache(t.TempDir())
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	c.Put("10", entry{Hit: true, Plain: "x"})
	c.Put("11", entry{Hit: false})

	now = now.Add(MissTTL - time.Minute)
	if _, ok := c.Get("11"); !ok {
		t.Fatal("miss should still be fresh")
	}
	now = now.Add(2 * time.Minute)
	if _, ok := c.Get("11"); ok {
		t.Fatal("miss should be stale after MissTTL")
	}
	if e, ok := c.Get("10"); !ok || e.Plain != "x" {
		t.Fatal("hit should outlive a miss")
	}
	now = now.Add(HitTTL)
	if _, ok := c.Get("10"); ok {
		t.Fatal("hit should be stale after HitTTL")
	}
}

func TestCacheBoundAndIDs(t *testing.T) {
	dir := t.TempDir()
	c := NewCache(dir)
	c.max = 3
	base := time.Now().Add(-time.Hour)
	for i, id := range []string{"1", "2", "3", "4", "5"} {
		c.Put(id, entry{Hit: true, Plain: id})
		at := base.Add(time.Duration(i) * time.Minute)
		_ = os.Chtimes(filepath.Join(dir, id+".json"), at, at)
		c.trim()
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	if len(files) != 3 {
		t.Fatalf("%d files, want 3", len(files))
	}
	if _, ok := c.Get("1"); ok {
		t.Fatal("the oldest entry should be gone")
	}
	c.Put("../evil", entry{Hit: true})
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "evil.json")); err == nil {
		t.Fatal("a non-numeric id must not become a path")
	}
}

// ---- HTTP + fallback ----

type fakeLRCLIB struct {
	srv      *httptest.Server
	gets     atomic.Int32
	searches atomic.Int32
	agent    atomic.Value
	query    atomic.Value
}

func newFake(t *testing.T, get func(w http.ResponseWriter, r *http.Request), search []record) *fakeLRCLIB {
	f := &fakeLRCLIB{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.agent.Store(r.UserAgent())
		f.query.Store(r.URL.RawQuery)
		switch r.URL.Path {
		case "/api/get":
			f.gets.Add(1)
			get(w, r)
		case "/api/search":
			f.searches.Add(1)
			_ = json.NewEncoder(w).Encode(search)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func notFound(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"statusCode":404,"name":"TrackNotFound"}`))
}

type fakeDeezer struct {
	lyrics     *deezer.Lyrics
	err        error
	track      deezer.Track
	trackCalls int
}

func (d *fakeDeezer) Lyrics(string) (*deezer.Lyrics, error) {
	if d.lyrics == nil {
		return nil, d.err
	}
	cp := *d.lyrics
	return &cp, d.err
}

func (d *fakeDeezer) Track(string) (deezer.Track, error) {
	d.trackCalls++
	return d.track, nil
}

var dzTrack = deezer.Track{ID: "3135556", Name: "Harder, Better, Faster, Stronger", DurationMS: 224_000, AlbumName: "Discovery", Artists: []deezer.Artist{{Name: "Daft Punk"}}}

func syncedRecord() record {
	return record{TrackName: "Harder, Better, Faster, Stronger", ArtistName: "Daft Punk", Duration: 224, PlainLyrics: "Work it", SyncedLyrics: "[00:01.00]Work it\n[00:02.00][00:04.00]Make it"}
}

func TestResolveDeezerSyncedWins(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) { _ = json.NewEncoder(w).Encode(syncedRecord()) }, nil)
	lr := newClient(f.srv.Client(), f.srv.URL, NewCache(t.TempDir()))
	dz := &fakeDeezer{lyrics: &deezer.Lyrics{Plain: "dz", Synced: []deezer.LyricLine{{TimeMS: 1, Text: "dz"}}}, track: dzTrack}
	l, err := Resolve(context.Background(), dz, lr, dzTrack.ID, nil)
	if err != nil || l.Source != SourceDeezer || l.Synced[0].Text != "dz" {
		t.Fatalf("Resolve = %+v, %v", l, err)
	}
	if f.gets.Load() != 0 || dz.trackCalls != 0 {
		t.Fatal("Deezer had synced lyrics: LRCLIB must not be asked")
	}
}

func TestResolveDeezerPlainLRCLIBSyncedWins(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) { _ = json.NewEncoder(w).Encode(syncedRecord()) }, nil)
	lr := newClient(f.srv.Client(), f.srv.URL, NewCache(t.TempDir()))
	dz := &fakeDeezer{lyrics: &deezer.Lyrics{Plain: "dz plain"}, track: dzTrack}
	l, err := Resolve(context.Background(), dz, lr, dzTrack.ID, nil)
	if err != nil || l.Source != SourceLRCLIB || len(l.Synced) != 3 || l.Synced[2].TimeMS != 4000 {
		t.Fatalf("Resolve = %+v, %v", l, err)
	}
	if ua, _ := f.agent.Load().(string); !strings.HasPrefix(ua, "OpenDeezer/") || !strings.Contains(ua, "github.com") {
		t.Errorf("User-Agent = %q", ua)
	}
	q, _ := f.query.Load().(string)
	for _, want := range []string{"track_name=", "artist_name=Daft+Punk", "album_name=Discovery", "duration=224"} {
		if !strings.Contains(q, want) {
			t.Errorf("query %q lacks %q", q, want)
		}
	}
	// Cached: a second resolve does not call out.
	if l, _ := Resolve(context.Background(), dz, lr, dzTrack.ID, nil); l.Source != SourceLRCLIB || f.gets.Load() != 1 {
		t.Fatalf("second resolve: %+v, gets=%d", l, f.gets.Load())
	}
}

func TestResolveDeezerPlainBeatsLRCLIBPlain(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		rec := syncedRecord()
		rec.SyncedLyrics = ""
		_ = json.NewEncoder(w).Encode(rec)
	}, nil)
	lr := newClient(f.srv.Client(), f.srv.URL, nil)
	dz := &fakeDeezer{lyrics: &deezer.Lyrics{Plain: "dz plain"}, track: dzTrack}
	l, _ := Resolve(context.Background(), dz, lr, dzTrack.ID, &dzTrack)
	if l.Source != SourceDeezer || l.Plain != "dz plain" {
		t.Fatalf("Resolve = %+v", l)
	}
	if dz.trackCalls != 0 {
		t.Fatal("known metadata should save the Deezer track call")
	}
}

func TestResolveDeezerErrorFallsBackToSearch(t *testing.T) {
	far := syncedRecord()
	far.Duration = 230 // another cut: never used
	plain := syncedRecord()
	plain.SyncedLyrics = ""
	f := newFake(t, notFound, []record{far, plain})
	lr := newClient(f.srv.Client(), f.srv.URL, NewCache(t.TempDir()))
	dz := &fakeDeezer{err: errors.New("deezer gw song.getLyrics: DATA_ERROR"), track: dzTrack}
	l, err := Resolve(context.Background(), dz, lr, dzTrack.ID, nil)
	if err != nil || l.Source != SourceLRCLIB || l.Plain != "Work it" || l.IsSynced() {
		t.Fatalf("Resolve = %+v, %v", l, err)
	}
	if f.gets.Load() != 1 || f.searches.Load() != 1 {
		t.Fatalf("gets=%d searches=%d", f.gets.Load(), f.searches.Load())
	}
}

func TestResolveMissIsCachedAndKeepsDeezerError(t *testing.T) {
	f := newFake(t, notFound, nil)
	lr := newClient(f.srv.Client(), f.srv.URL, NewCache(t.TempDir()))
	dzErr := errors.New("no lyrics")
	dz := &fakeDeezer{err: dzErr, track: dzTrack}
	for range 2 {
		if l, err := Resolve(context.Background(), dz, lr, dzTrack.ID, nil); l != nil || !errors.Is(err, dzErr) {
			t.Fatalf("Resolve = %+v, %v", l, err)
		}
	}
	if f.gets.Load() != 1 || f.searches.Load() != 1 {
		t.Fatalf("a miss should be cached: gets=%d searches=%d", f.gets.Load(), f.searches.Load())
	}
}

func TestResolveInstrumentalIsNoLyrics(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(record{TrackName: dzTrack.Name, ArtistName: "Daft Punk", Duration: 224, Instrumental: true})
	}, []record{syncedRecord()})
	lr := newClient(f.srv.Client(), f.srv.URL, nil)
	dz := &fakeDeezer{lyrics: &deezer.Lyrics{}, track: dzTrack}
	l, _ := Resolve(context.Background(), dz, lr, dzTrack.ID, nil)
	if l.Source != SourceDeezer || l.IsSynced() {
		t.Fatalf("Resolve = %+v", l)
	}
	if f.searches.Load() != 0 {
		t.Fatal("an instrumental match is an answer: no search after it")
	}
}

func TestResolveServerErrorIsSilentAndNotCached(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) }, nil)
	cache := NewCache(t.TempDir())
	lr := newClient(f.srv.Client(), f.srv.URL, cache)
	dz := &fakeDeezer{lyrics: &deezer.Lyrics{Plain: "dz"}, track: dzTrack}
	l, err := Resolve(context.Background(), dz, lr, dzTrack.ID, nil)
	if err != nil || l.Source != SourceDeezer {
		t.Fatalf("Resolve = %+v, %v", l, err)
	}
	if _, ok := cache.Get(dzTrack.ID); ok {
		t.Fatal("a failure must not be cached")
	}
}

func TestResolveTimeout(t *testing.T) {
	block := make(chan struct{})
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-block:
		case <-r.Context().Done():
		}
	}, nil)
	defer close(block)
	lr := newClient(&http.Client{Timeout: 100 * time.Millisecond}, f.srv.URL, nil)
	dz := &fakeDeezer{lyrics: &deezer.Lyrics{Plain: "dz"}, track: dzTrack}
	start := time.Now()
	l, _ := Resolve(context.Background(), dz, lr, dzTrack.ID, nil)
	if l.Source != SourceDeezer || time.Since(start) > 2*time.Second {
		t.Fatalf("Resolve = %+v after %v", l, time.Since(start))
	}
}

func TestResolveDisabled(t *testing.T) {
	dz := &fakeDeezer{lyrics: &deezer.Lyrics{Plain: "dz"}, track: dzTrack}
	l, _ := Resolve(context.Background(), dz, nil, dzTrack.ID, nil)
	if l.Source != SourceDeezer || dz.trackCalls != 0 {
		t.Fatalf("Resolve = %+v", l)
	}
}

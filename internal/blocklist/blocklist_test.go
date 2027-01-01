package blocklist

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

func mustOpen(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	return s
}

func TestStoreAddToggleRemoveAndReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "blocklist-42.json")
	s := mustOpen(t, path)
	v0 := s.Version()
	if _, err := s.Add(KindGenre, "116", "  Rap/Hip Hop "); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(KindArtist, "27", "Daft Punk"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(KindTrack, "3135556", ""); err != nil {
		t.Fatal(err)
	}
	if s.Version() == v0 {
		t.Error("the version did not change")
	}
	es := s.List()
	if len(es) != 3 || es[0].Name != "Rap/Hip Hop" || !es[0].Enabled || es[0].AddedAt.IsZero() {
		t.Fatalf("entries = %+v", es)
	}
	if es[2].Name != "3135556" {
		t.Errorf("an entry without a name is labelled with its id, got %q", es[2].Name)
	}

	// Switched off: kept, not in the rules.
	if _, err := s.SetEnabled(KindGenre, "116", false); err != nil {
		t.Fatal(err)
	}
	if r := s.Rules(); r.NeedsGenres() || !r.Has(KindArtist, "27") || !r.Has(KindTrack, "3135556") {
		t.Errorf("rules after disabling the genre = %+v", r)
	}
	// Adding it again switches it back on and keeps its name and its date.
	added := es[0].AddedAt
	e, err := s.Add(KindGenre, "116", "")
	if err != nil || !e.Enabled || e.Name != "Rap/Hip Hop" || !e.AddedAt.Equal(added) || len(s.List()) != 3 {
		t.Errorf("re-add = %+v, %v", e, err)
	}

	// It survives a restart.
	again := mustOpen(t, path)
	if got := again.List(); len(got) != 3 || got[1].ID != "27" || !got[0].Enabled {
		t.Fatalf("reloaded entries = %+v", got)
	}
	if err := again.Remove(KindArtist, "27"); err != nil {
		t.Fatal(err)
	}
	if err := again.Remove(KindArtist, "27"); !errors.Is(err, ErrNotFound) {
		t.Errorf("removing twice: %v, want ErrNotFound", err)
	}
	if _, err := again.SetEnabled(KindArtist, "27", true); !errors.Is(err, ErrNotFound) {
		t.Errorf("switching a missing entry: %v, want ErrNotFound", err)
	}
	if got := mustOpen(t, path).List(); len(got) != 2 {
		t.Errorf("after remove and reload: %+v", got)
	}
	// No temp file is left behind.
	files, _ := os.ReadDir(filepath.Dir(path))
	if len(files) != 1 {
		t.Errorf("files in the directory: %v", files)
	}
}

func TestStoreSetAllEnabled(t *testing.T) {
	s := mustOpen(t, "")
	for i, k := range []Kind{KindGenre, KindGenre, KindArtist, KindTrack} {
		if _, err := s.Add(k, strconv.Itoa(i+1), "n"); err != nil {
			t.Fatal(err)
		}
	}
	changed, err := s.SetAllEnabled(KindGenre, false)
	if err != nil || len(changed) != 2 {
		t.Fatalf("all genres off: %v, %v", changed, err)
	}
	if r := s.Rules(); r.NeedsGenres() || len(r.Artists) != 1 || len(r.Tracks) != 1 {
		t.Errorf("rules = %+v", r)
	}
	v := s.Version()
	if changed, _ := s.SetAllEnabled(KindGenre, false); len(changed) != 0 || s.Version() != v {
		t.Error("nothing to change must not be a change")
	}
	if changed, _ := s.SetAllEnabled("", false); len(changed) != 2 || !s.Rules().Empty() {
		t.Errorf("everything off: changed %v, rules %+v", changed, s.Rules())
	}
	if changed, _ := s.SetAllEnabled(KindGenre, true); len(changed) != 2 || len(s.Rules().Genres) != 2 {
		t.Errorf("all genres on: %v", changed)
	}
	if _, err := s.SetAllEnabled("album", true); !errors.Is(err, ErrInvalid) {
		t.Errorf("unknown kind: %v", err)
	}
}

func TestStoreValidatesAndIsBounded(t *testing.T) {
	s := mustOpen(t, "")
	for _, bad := range []struct {
		k  Kind
		id string
	}{{"album", "1"}, {KindTrack, ""}, {KindTrack, "../x"}, {KindTrack, "1 2"}, {"", "1"}} {
		if _, err := s.Add(bad.k, bad.id, "x"); !errors.Is(err, ErrInvalid) {
			t.Errorf("Add(%q, %q): %v, want ErrInvalid", bad.k, bad.id, err)
		}
	}
	long := make([]rune, MaxNameLen+50)
	for i := range long {
		long[i] = 'é'
	}
	e, err := s.Add(KindArtist, "9", string(long)+"\n")
	if err != nil || len([]rune(e.Name)) != MaxNameLen {
		t.Errorf("long name: %d runes, %v", len([]rune(e.Name)), err)
	}
	for i := 0; len(s.List()) < MaxEntries; i++ {
		if _, err := s.Add(KindTrack, strconv.Itoa(1000+i), "t"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Add(KindTrack, "999999", "one too many"); !errors.Is(err, ErrFull) {
		t.Errorf("past the cap: %v, want ErrFull", err)
	}
	// What is already listed can still be switched back on when full.
	if _, err := s.Add(KindArtist, "9", ""); err != nil {
		t.Errorf("re-adding an existing entry on a full list: %v", err)
	}
}

func TestStoreFileNameAndBadFiles(t *testing.T) {
	if name, ok := FileName("123456"); !ok || name != "blocklist-123456.json" {
		t.Errorf("FileName = %q, %v", name, ok)
	}
	for _, bad := range []string{"", "../etc", "a/b", "a b"} {
		if _, ok := FileName(bad); ok {
			t.Errorf("FileName(%q) accepted", bad)
		}
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "blocklist-1.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err == nil || s == nil || len(s.List()) != 0 {
		t.Fatalf("a corrupt file: store %v, err %v; want an empty store and an error", s, err)
	}
	if _, err := s.Add(KindTrack, "1", "a"); err != nil {
		t.Fatal(err)
	}
	// Unknown kinds, bad ids and duplicates in a file are dropped on load.
	raw := `{"version":1,"entries":[
		{"kind":"track","id":"1","name":"a","enabled":true},
		{"kind":"track","id":"1","name":"dup","enabled":true},
		{"kind":"album","id":"2","name":"b","enabled":true},
		{"kind":"genre","id":"../3","name":"c","enabled":true},
		{"kind":"genre","id":"4","name":"","enabled":false}]}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	got := mustOpen(t, path).List()
	if len(got) != 2 || got[0].Name != "a" || got[1].ID != "4" || got[1].Name != "4" || got[1].Enabled {
		t.Errorf("loaded = %+v", got)
	}
}

// A change that cannot be written is undone.
func TestStoreSaveFailureRollsBack(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// The parent "directory" is a file: MkdirAll fails. Reading below a file
	// is "not found" on Windows, which Open takes for an empty list, and
	// ENOTDIR elsewhere, which it reports next to the empty store it still
	// returns. Nothing else is expected.
	s, err := Open(filepath.Join(blocker, "blocklist-1.json"))
	if err != nil && !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("open below a file: %v", err)
	}
	if s == nil {
		t.Fatal("Open returned no store")
	}
	v := s.Version()
	if _, err := s.Add(KindTrack, "1", "a"); err == nil {
		t.Fatal("the write should have failed")
	}
	if len(s.List()) != 0 || s.Version() != v || !s.Rules().Empty() {
		t.Errorf("a failed write left a change behind: %+v", s.List())
	}
}

func track(id, album string, artists ...string) deezer.Track {
	t := deezer.Track{ID: id, AlbumID: album}
	for i, a := range artists {
		if i == 0 {
			t.Artists = []deezer.Artist{{ID: a}}
		}
		t.Credits = append(t.Credits, deezer.Artist{ID: a})
	}
	return t
}

func ids(ts []deezer.Track) string {
	out := ""
	for _, t := range ts {
		out += t.ID + " "
	}
	return out
}

func TestFilterByTrackArtistAndGenre(t *testing.T) {
	rules := RulesFor(
		Entry{Kind: KindTrack, ID: "t2", Enabled: true},
		Entry{Kind: KindArtist, ID: "a9", Enabled: true},
		Entry{Kind: KindGenre, ID: "g1", Enabled: true},
		Entry{Kind: KindGenre, ID: "g7", Enabled: false}, // switched off
		Entry{Kind: KindArtist, ID: "a1", Enabled: false},
	)
	genres := map[string][]deezer.Genre{
		"alb1": {{ID: "g1"}, {ID: "g2"}},
		"alb2": {{ID: "g7"}},
		"alb3": {},
		// alb4 is unknown: its lookup failed.
	}
	batch := []deezer.Track{
		track("t1", "alb2", "a1"),                        // disabled artist, disabled genre: passes
		track("t2", "alb3", "a1"),                        // blocked track
		track("t3", "alb3", "a2", "a9"),                  // blocked featured artist
		track("t4", "alb1", "a2"),                        // blocked genre
		track("t5", "alb4", "a2"),                        // genre unknown: passes
		track("t6", "alb3", "a2"),                        // no genre at all: passes
		{ID: "t7", Artists: []deezer.Artist{{ID: "a9"}}}, // wire track, main artist blocked
		{ID: "t8"}, // nothing known: passes
	}
	kept, dropped := Filter(batch, rules, genres, "")
	if got := ids(kept); got != "t1 t5 t6 t8 " || dropped != 4 {
		t.Errorf("kept %q, dropped %d", got, dropped)
	}
	// The seed of a mix always passes.
	kept, dropped = Filter(batch, rules, genres, "t4")
	if got := ids(kept); got != "t1 t4 t5 t6 t8 " || dropped != 3 {
		t.Errorf("with a seed: kept %q, dropped %d", got, dropped)
	}
	// Without genres nothing is filtered by genre.
	kept, _ = Filter(batch, rules, nil, "")
	if got := ids(kept); got != "t1 t4 t5 t6 t8 " {
		t.Errorf("without genres: kept %q", got)
	}
	// No rules: the batch itself, untouched.
	kept, dropped = Filter(batch, Rules{}, genres, "")
	if len(kept) != len(batch) || dropped != 0 {
		t.Errorf("no rules: kept %d, dropped %d", len(kept), dropped)
	}
	// Everything blocked: an empty batch, not nil confusion.
	all, n := Filter(batch[1:4], rules, genres, "")
	if len(all) != 0 || n != 3 {
		t.Errorf("fully blocked batch: kept %v, dropped %d", all, n)
	}
}

func TestGenreCacheResolvesAndCaches(t *testing.T) {
	g := NewGenreCache(100, 4)
	var calls atomic.Int32
	fetch := func(id string) ([]deezer.Genre, error) {
		calls.Add(1)
		if id == "none" {
			return nil, nil
		}
		return []deezer.Genre{{ID: "g" + id, Name: "Genre " + id}}, nil
	}
	got := g.Resolve([]string{"1", "2", "", "1", "none"}, fetch, time.Second)
	if len(got) != 3 || got["1"][0].ID != "g1" || got["2"][0].Name != "Genre 2" {
		t.Fatalf("resolved = %v", got)
	}
	if got["none"] == nil || len(got["none"]) != 0 {
		t.Errorf("an album without genres is known and empty, got %#v", got["none"])
	}
	if calls.Load() != 3 {
		t.Errorf("%d lookups, want 3 (duplicates and empty ids are not looked up)", calls.Load())
	}
	// All cached now: no lookup, no fetch function needed.
	got = g.Resolve([]string{"1", "2", "none"}, nil, time.Second)
	if len(got) != 3 || calls.Load() != 3 {
		t.Errorf("second resolve: %v, %d lookups", got, calls.Load())
	}
	if _, ok := g.Get("3"); ok {
		t.Error("an album never asked for is unknown")
	}
}

// A failed lookup leaves the album unknown, does not poison the cache and is
// tried again next time.
func TestGenreCacheFailureIsNotCached(t *testing.T) {
	g := NewGenreCache(100, 2)
	fail := true
	var calls atomic.Int32
	fetch := func(id string) ([]deezer.Genre, error) {
		calls.Add(1)
		if fail && id == "bad" {
			return nil, errors.New("quota")
		}
		return []deezer.Genre{{ID: "g"}}, nil
	}
	got := g.Resolve([]string{"ok", "bad"}, fetch, time.Second)
	if _, known := got["bad"]; known || len(got["ok"]) != 1 {
		t.Fatalf("resolved = %v, want only %q", got, "ok")
	}
	if g.Len() != 1 {
		t.Errorf("cache holds %d albums, want 1", g.Len())
	}
	fail = false
	got = g.Resolve([]string{"ok", "bad"}, fetch, time.Second)
	if len(got["bad"]) != 1 || calls.Load() != 3 {
		t.Errorf("retry: %v after %d lookups, want the album known after 3", got, calls.Load())
	}
}

// Slow lookups do not hold a caller past its budget; they finish in the
// background, a few at a time, and serve the next call.
func TestGenreCacheBudgetAndConcurrency(t *testing.T) {
	const limit = 3
	g := NewGenreCache(100, limit)
	release := make(chan struct{})
	var running, peak atomic.Int32
	var mu sync.Mutex
	fetch := func(id string) ([]deezer.Genre, error) {
		n := running.Add(1)
		mu.Lock()
		if n > peak.Load() {
			peak.Store(n)
		}
		mu.Unlock()
		<-release
		running.Add(-1)
		return []deezer.Genre{{ID: "g" + id}}, nil
	}
	albums := make([]string, 20)
	for i := range albums {
		albums[i] = fmt.Sprint(i)
	}
	start := time.Now()
	got := g.Resolve(albums, fetch, 60*time.Millisecond)
	if len(got) != 0 {
		t.Errorf("nothing can be known yet, got %d albums", len(got))
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("Resolve took %v with a 60ms budget", d)
	}
	// A second caller for the same albums starts no second lookup.
	done := make(chan map[string][]deezer.Genre, 1)
	go func() { done <- g.Resolve(albums, fetch, 5*time.Second) }()
	time.Sleep(30 * time.Millisecond)
	close(release)
	got = <-done
	if len(got) != len(albums) {
		t.Errorf("after the lookups finished: %d albums known, want %d", len(got), len(albums))
	}
	if p := peak.Load(); p > limit || p < 1 {
		t.Errorf("%d lookups ran at once, limit %d", p, limit)
	}
}

func TestGenreCacheIsBounded(t *testing.T) {
	g := NewGenreCache(10, 4)
	fetch := func(id string) ([]deezer.Genre, error) { return []deezer.Genre{{ID: id}}, nil }
	for i := 0; i < 50; i++ {
		g.Resolve([]string{strconv.Itoa(i)}, fetch, time.Second)
		g.Get("0") // keep the first one in use
	}
	if g.Len() != 10 {
		t.Errorf("cache holds %d albums, want 10", g.Len())
	}
	if _, ok := g.Get("0"); !ok {
		t.Error("the album in use was evicted")
	}
	if _, ok := g.Get("1"); ok {
		t.Error("the least recently used album is still cached")
	}
}

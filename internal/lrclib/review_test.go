package lrclib

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

func TestTitleWithIsNotACredit(t *testing.T) {
	if titleMatches("Stay With Me", "Stay") {
		t.Fatal(`"Stay With Me" is a title, not "Stay" with a credit`)
	}
	if !titleMatches("Song (with X)", "Song") || !titleMatches("Song [with X]", "Song") {
		t.Fatal(`"(with X)" in brackets is a credit`)
	}
	if !titleMatches("Song feat. X", "Song") {
		t.Fatal(`a bare "feat." tail is still a credit`)
	}
}

func TestParseLRCHours(t *testing.T) {
	got := ParseLRC("[01:02:03.45]long\n[02:03:45]colon fraction\n[00:00:01.5]h")
	want := []deezer.LyricLine{
		{TimeMS: 1500, Text: "h"},
		{TimeMS: 123450, Text: "colon fraction"},
		{TimeMS: 3_723_450, Text: "long"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseLRC = %+v", got)
	}
}

func TestResolveCachedSkipsDeezerTrackCall(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) { _ = json.NewEncoder(w).Encode(syncedRecord()) }, nil)
	lr := newClient(f.srv.Client(), f.srv.URL, NewCache(t.TempDir()))
	dz := &fakeDeezer{lyrics: &deezer.Lyrics{Plain: "dz"}, track: dzTrack}
	for range 3 {
		if l, _ := Resolve(context.Background(), dz, lr, dzTrack.ID, nil); l.Source != SourceLRCLIB {
			t.Fatalf("Resolve = %+v", l)
		}
	}
	if dz.trackCalls != 1 || f.gets.Load() != 1 {
		t.Fatalf("cached answers must cost nothing: track calls=%d gets=%d", dz.trackCalls, f.gets.Load())
	}
}

func TestBackoffAfterFailure(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(syncedRecord())
	}, nil)
	lr := newClient(f.srv.Client(), f.srv.URL, nil)
	now := time.Now()
	lr.now = func() time.Time { return now }
	dz := &fakeDeezer{lyrics: &deezer.Lyrics{Plain: "dz"}, track: dzTrack}

	if l, _ := Resolve(context.Background(), dz, lr, dzTrack.ID, nil); l.Source != SourceDeezer {
		t.Fatalf("Resolve = %+v", l)
	}
	fail.Store(false)
	if l, _ := Resolve(context.Background(), dz, lr, dzTrack.ID, nil); l.Source != SourceDeezer {
		t.Fatalf("during the backoff LRCLIB must not be asked: %+v", l)
	}
	if f.gets.Load() != 1 || dz.trackCalls != 1 {
		t.Fatalf("gets=%d track calls=%d, want 1 and 1", f.gets.Load(), dz.trackCalls)
	}
	now = now.Add(backoff + time.Second)
	if l, _ := Resolve(context.Background(), dz, lr, dzTrack.ID, nil); l.Source != SourceLRCLIB {
		t.Fatalf("after the backoff LRCLIB is asked again: %+v", l)
	}
}

func TestNotFoundDoesNotBackOff(t *testing.T) {
	f := newFake(t, notFound, nil)
	lr := newClient(f.srv.Client(), f.srv.URL, nil)
	dz := &fakeDeezer{lyrics: &deezer.Lyrics{Plain: "dz"}, track: dzTrack}
	_, _ = Resolve(context.Background(), dz, lr, dzTrack.ID, nil)
	if lr.down() {
		t.Fatal("a 404 is an answer, not a failure")
	}
}

func TestOversizeAnswerIsACachedMiss(t *testing.T) {
	big := strings.Repeat("x", maxBody+10)
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"plainLyrics":"` + big + `"}`))
	}, nil)
	cache := NewCache(t.TempDir())
	lr := newClient(f.srv.Client(), f.srv.URL, cache)
	dz := &fakeDeezer{lyrics: &deezer.Lyrics{Plain: "dz"}, track: dzTrack}
	for range 2 {
		if l, _ := Resolve(context.Background(), dz, lr, dzTrack.ID, nil); l.Source != SourceDeezer {
			t.Fatalf("Resolve = %+v", l)
		}
	}
	if e, ok := cache.Get(dzTrack.ID); !ok || e.Hit {
		t.Fatalf("an oversize answer should be cached as a miss: %+v %v", e, ok)
	}
	if f.gets.Load() != 1 || f.searches.Load() != 0 || lr.down() {
		t.Fatalf("gets=%d searches=%d down=%v", f.gets.Load(), f.searches.Load(), lr.down())
	}
}

func TestCacheTrimsEveryNWritesAndCleansTemps(t *testing.T) {
	dir := t.TempDir()
	c := NewCache(dir)
	c.max = 2
	old := time.Now().Add(-time.Hour)
	stale := filepath.Join(dir, "7.tmp123")
	fresh := filepath.Join(dir, "8.tmp456")
	for _, p := range []string{stale, fresh} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Chtimes(stale, old, old)

	c.Put("1", entry{Hit: true}) // the first write trims
	if _, err := os.Stat(stale); err == nil {
		t.Fatal("a stale temp file should be removed")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("a recent temp file may be a write in progress: keep it")
	}
	for i := 2; i <= trimEvery; i++ {
		c.Put(strconv.Itoa(i), entry{Hit: true})
	}
	if files, _ := filepath.Glob(filepath.Join(dir, "*.json")); len(files) != trimEvery {
		t.Fatalf("%d entries; no trim expected before %d writes", len(files), trimEvery)
	}
	c.Put("999", entry{Hit: true})
	if files, _ := filepath.Glob(filepath.Join(dir, "*.json")); len(files) != c.max {
		t.Fatalf("%d entries after the periodic trim, want %d", len(files), c.max)
	}
}

//go:build webapp

package main

import (
	"errors"
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

func resetReplacementCache(t *testing.T) {
	t.Helper()
	replacementMu.Lock()
	replacementCache = map[string]replacementEntry{}
	replacementMu.Unlock()
	t.Cleanup(func() {
		replacementMu.Lock()
		replacementCache = map[string]replacementEntry{}
		replacementMu.Unlock()
	})
}

func TestFoldTitle(t *testing.T) {
	for in, want := range map[string]string{
		"Tipos Míticos":      "tipos miticos",
		"  TIPOS   MÍTICOS ": "tipos miticos",
		"Ñandú":              "nandu",
		"":                   "",
	} {
		if got := foldTitle(in); got != want {
			t.Errorf("foldTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

// The show Deezer disabled (963292) moved to a new feed (4299157) with the
// same title: that one is the replacement. The old show itself, unavailable
// shows and shows whose title only resembles it are passed over.
func TestMatchReplacement(t *testing.T) {
	old := deezer.Podcast{ID: "963292", Name: "Tipos Míticos", Unavailable: true}
	found := []deezer.Podcast{
		{ID: "963292", Name: "Tipos Míticos", Unavailable: true},
		{ID: "1", Name: "Tipos Míticos Unplugged"},
		{ID: "2", Name: "tipos miticos", Unavailable: true},
		{ID: "4299157", Name: "TIPOS MITICOS"},
		{ID: "3", Name: "Tipos Míticos"},
	}
	if r := matchReplacement(old, found); r == nil || r.ID != "4299157" {
		t.Fatalf("want 4299157, got %+v", r)
	}
	if r := matchReplacement(old, found[:3]); r != nil {
		t.Fatalf("no available show of that title: want nil, got %+v", r)
	}
}

func TestPodcastReplacement(t *testing.T) {
	resetReplacementCache(t)
	old := deezer.Podcast{ID: "963292", Name: "Tipos Míticos", Unavailable: true}
	calls := 0
	search := func(q string) ([]deezer.Podcast, error) {
		calls++
		if q != "Tipos Míticos" {
			t.Errorf("searched %q", q)
		}
		return []deezer.Podcast{{ID: "4299157", Name: "Tipos Míticos"}}, nil
	}

	// An available show is not looked up at all.
	if r := podcastReplacement(deezer.Podcast{ID: "4299157", Name: "Tipos Míticos"}, search); r != nil || calls != 0 {
		t.Fatalf("available show: %+v after %d searches", r, calls)
	}

	if r := podcastReplacement(old, search); r == nil || r.ID != "4299157" {
		t.Fatalf("want 4299157, got %+v", r)
	}
	if r := podcastReplacement(old, search); r == nil || r.ID != "4299157" || calls != 1 {
		t.Fatalf("second look must come from the cache: %+v after %d searches", r, calls)
	}

	// A failed search is not kept: the next look asks again.
	resetReplacementCache(t)
	fail := func(string) ([]deezer.Podcast, error) { calls++; return nil, errors.New("down") }
	calls = 0
	if r := podcastReplacement(old, fail); r != nil {
		t.Fatalf("failed search: %+v", r)
	}
	if r := podcastReplacement(old, search); r == nil || calls != 2 {
		t.Fatalf("after a failure the search runs again: %+v after %d searches", r, calls)
	}

	// No match is kept too.
	resetReplacementCache(t)
	none := func(string) ([]deezer.Podcast, error) { calls++; return nil, nil }
	calls = 0
	podcastReplacement(old, none)
	if r := podcastReplacement(old, search); r != nil || calls != 1 {
		t.Fatalf("a miss is cached: %+v after %d searches", r, calls)
	}
}

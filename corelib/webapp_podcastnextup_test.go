//go:build webapp

package main

import (
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/podmarks"
)

// Next-up picks per show from the merged marks and fills in what the show's
// list leaves out.
func TestPodcastNextUpPick(t *testing.T) {
	marks := map[string]podmarks.Standing{
		"3": {Known: true, Where: podmarks.Where{Played: true}},
		"5": {Known: true, Where: podmarks.Where{PositionMS: 60_000}, DurationMS: 3_600_000},
	}
	standing := func(e deezer.Episode) podmarks.Standing {
		s := marks[e.ID]
		if s.DurationMS == 0 {
			s.DurationMS = e.DurationMS
		}
		return s
	}
	show := deezer.Podcast{ID: "7", Name: "Show", ArtworkURL: "show.jpg"}
	n := pickNextUp(show, []deezer.Episode{{ID: "4"}, {ID: "3"}, {ID: "2"}}, standing)
	if n == nil || n.Episode.ID != "4" || n.State != podmarks.NextEpisode || n.Episode.PodcastName != "Show" || n.Episode.ArtworkURL != "show.jpg" || n.PodcastID != "7" {
		t.Fatalf("next: %+v", n)
	}
	n = pickNextUp(show, []deezer.Episode{{ID: "6"}, {ID: "5"}, {ID: "3"}}, standing)
	if n == nil || n.Episode.ID != "5" || n.State != podmarks.NextResume || n.PositionMS != 60_000 {
		t.Fatalf("resume: %+v", n)
	}
	n = pickNextUp(show, []deezer.Episode{{ID: "3"}, {ID: "1"}}, standing)
	if n == nil || n.Episode.ID != "3" || n.State != podmarks.NextWaiting {
		t.Fatalf("waiting: %+v", n)
	}
	if pickNextUp(show, nil, standing) != nil {
		t.Fatal("a show without episodes has no next-up")
	}
}

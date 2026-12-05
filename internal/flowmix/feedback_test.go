package flowmix

import (
	"path/filepath"
	"testing"
	"time"
)

func TestClassify(t *testing.T) {
	cases := []struct {
		played, dur int64
		want        Outcome
	}{
		{0, 200_000, Ignored},
		{1_999, 200_000, Ignored},
		{2_000, 200_000, Skipped},
		{29_999, 200_000, Skipped},
		{1_500, 1_500, Complete}, // a 1.5 s jingle played through
		{30_000, 200_000, Neutral},
		{159_999, 200_000, Neutral},
		{160_000, 200_000, Complete},
		{20_000, 20_000, Complete}, // a 20 s song played through
		{10_000, 0, Skipped},
		{239_000, 0, Neutral},
		{240_000, 0, Complete},
	}
	for _, c := range cases {
		if got := Classify(c.played, c.dur); got != c.want {
			t.Errorf("Classify(%d, %d) = %d, want %d", c.played, c.dur, got, c.want)
		}
	}
}

func TestFeedbackDecayAndCap(t *testing.T) {
	now := t0
	f, _ := OpenFeedback("")
	f.SetClock(func() time.Time { return now })
	// A double tap on Next is nothing at all.
	if o := f.Record(tr("tap", "a"), 800); o != Ignored || !f.LastPlayed("tap").IsZero() || f.ArtistAdjust("id:a") != 0 {
		t.Fatalf("a double tap counted: %v", o)
	}
	f.Record(tr("1", "a"), 5_000) // skip
	if s := f.TrackScore("1"); s != -1 {
		t.Fatalf("a fresh skip scores %v", s)
	}
	if adj := f.ArtistAdjust("id:a"); !near(adj, -FeedbackWeight/feedbackArtistScale) {
		t.Fatalf("artist adjust after one skip: %v", adj)
	}
	now = now.Add(FeedbackHalfLife)
	if s := f.TrackScore("1"); !near(s, -0.5) {
		t.Fatalf("after a half-life: %v", s)
	}
	// Many completes: the adjustment is capped.
	for i := 0; i < 50; i++ {
		f.Record(tr("x"+itoa(i), "b"), 200_000)
	}
	if adj := f.ArtistAdjust("id:b"); !near(adj, FeedbackWeight) {
		t.Fatalf("capped adjust: %v", adj)
	}
	// A neutral play changes no score but is a play.
	f.Record(tr("n", "c"), 60_000)
	if f.TrackScore("n") != 0 || f.ArtistAdjust("id:c") != 0 || !f.LastPlayed("n").Equal(now.Truncate(time.Second)) {
		t.Fatalf("neutral: score %v adjust %v played %v", f.TrackScore("n"), f.ArtistAdjust("id:c"), f.LastPlayed("n"))
	}
	var nilF *Feedback
	if nilF.TrackScore("1") != 0 || nilF.ArtistAdjust("id:a") != 0 || !nilF.LastPlayed("1").IsZero() {
		t.Fatal("a nil store knows something")
	}
}

func TestFeedbackPersistAndBound(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flowfeedback-1.json")
	f, err := OpenFeedback(path)
	if err != nil {
		t.Fatal(err)
	}
	now := t0
	f.SetClock(func() time.Time { return now })
	for i := 0; i < feedbackMaxTracks+10; i++ {
		now = now.Add(time.Second)
		f.Record(tr("t"+itoa(i), "a"+itoa(i%(feedbackMaxArtists+5))), 5_000)
	}
	if err := f.Flush(); err != nil {
		t.Fatal(err)
	}
	g, err := OpenFeedback(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(g.tracks) != feedbackMaxTracks || len(g.artists) > feedbackMaxArtists {
		t.Fatalf("bounds: %d tracks, %d artists", len(g.tracks), len(g.artists))
	}
	if _, ok := g.tracks["t0"]; ok {
		t.Fatal("the oldest track was kept")
	}
	if _, ok := g.tracks["t"+itoa(feedbackMaxTracks+9)]; !ok {
		t.Fatal("the newest track was dropped")
	}
}

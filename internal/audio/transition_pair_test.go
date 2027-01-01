package audio

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

func TestTransitionPairIdentity(t *testing.T) {
	cur := clickTrack(20*sampleRate, 22050, 0, 0)
	next := clickTrack(20*sampleRate, 22050, 0, 1)
	p := newTransitionPlayer(t, cur, next)
	pair, ok := p.TransitionPair()
	if !ok || !p.IsCurrent(pair) || !pair.Plannable() {
		t.Fatalf("pair ok=%v current=%v plannable=%v, want all true", ok, p.IsCurrent(pair), pair.Plannable())
	}
	if pair.OutgoingID() != "t" || pair.IncomingID() != "t" || pair.OutgoingDurationMS() != 20000 || pair.IncomingDurationMS() != 20000 {
		t.Errorf("ids %q/%q, durations %d/%d", pair.OutgoingID(), pair.IncomingID(), pair.OutgoingDurationMS(), pair.IncomingDurationMS())
	}
	plan := TransitionPlan{OutStartSample: 10 * sampleRate, LengthSamples: 4 * sampleRate, InRate: 1}
	if err := p.SetTransitionPlanFor(pair, plan); err != nil {
		t.Fatalf("SetTransitionPlanFor on the live pair: %v", err)
	}
	if !p.TransitionPending() {
		t.Fatal("no plan pending")
	}

	// The preload is replaced: the plan goes with it and the old pair can no
	// longer set one, even though a current and a next track exist again.
	p.swapPreload(trackSource(next))
	if p.IsCurrent(pair) || p.TransitionPending() {
		t.Fatalf("after a new preload: current=%v pending=%v, want both false", p.IsCurrent(pair), p.TransitionPending())
	}
	if err := p.SetTransitionPlanFor(pair, plan); !errors.Is(err, ErrNoTransitionPair) {
		t.Fatalf("SetTransitionPlanFor on a replaced pair = %v, want ErrNoTransitionPair", err)
	}
	if p.TransitionPending() {
		t.Fatal("a plan for a replaced pair was armed")
	}
	fresh, ok := p.TransitionPair()
	if !ok {
		t.Fatal("no pair after the new preload")
	}
	if err := p.SetTransitionPlanFor(fresh, plan); err != nil {
		t.Fatalf("SetTransitionPlanFor on the new pair: %v", err)
	}

	p.ClearPreload()
	if _, ok := p.TransitionPair(); ok {
		t.Fatal("a pair without a preloaded track")
	}
	if err := p.SetTransitionPlanFor(TransitionPair{}, plan); !errors.Is(err, ErrNoTransitionPair) {
		t.Fatalf("zero pair = %v, want ErrNoTransitionPair", err)
	}
}

func TestTransitionPairPlannable(t *testing.T) {
	music := newSource(&deezer.StreamPlan{Format: "MP3_128", TrackID: "1", Encrypted: true}, 1000)
	preview := newSource(&deezer.StreamPlan{Format: "MP3_128", TrackID: "2", Preview: true}, 1000)
	podcast := newSource(&deezer.StreamPlan{Format: "MP3", TrackID: "3"}, 1000)
	t.Cleanup(func() { music.kill(); preview.kill(); podcast.kill() })
	for name, pair := range map[string]TransitionPair{
		"preview next": {cur: music, next: preview}, "podcast current": {cur: podcast, next: music}, "empty": {},
	} {
		if pair.Plannable() {
			t.Errorf("%s: plannable", name)
		}
	}
	if !(TransitionPair{cur: music, next: music}).Plannable() {
		t.Error("two music tracks: not plannable")
	}
}

// The tail of a track that is still downloading is waited for, and the wait
// ends with the context.
func TestTransitionPairTailWaitsForDownload(t *testing.T) {
	cur := newSource(&deezer.StreamPlan{Format: "FLAC", TrackID: "1", Encrypted: true}, 2000)
	next := newSource(&deezer.StreamPlan{Format: "FLAC", TrackID: "2", Encrypted: true}, 2000)
	t.Cleanup(func() { cur.kill(); next.kill() })
	pair := TransitionPair{cur: cur, next: next}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := pair.OutgoingTail(ctx, nil, time.Second); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("tail of an unfinished download = %v, want the context's deadline", err)
	}
	data := synthFLAC(2, sampleRate, 2, 16, 4096)
	cur.sb.append(data)
	cur.sb.finish(nil)
	seg, err := pair.OutgoingTail(context.Background(), nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if seg.Frames() != sampleRate || seg.StartSample != sampleRate || !seg.Exact {
		t.Errorf("tail: %d frames from %d (exact %v), want the last second", seg.Frames(), seg.StartSample, seg.Exact)
	}
	if _, err := (TransitionPair{}).IncomingHead(context.Background(), nil, time.Second); !errors.Is(err, ErrNoTransitionPair) {
		t.Errorf("head of a zero pair = %v, want ErrNoTransitionPair", err)
	}
}

func TestSegmentCachePurge(t *testing.T) {
	c := NewSegmentCache(0, 0)
	for i, id := range []string{"a", "b"} {
		key := SegmentKey{TrackID: id}
		c.Put(key, &Segment{PCM: make([]float32, 100*(i+1)), Channels: 2, SampleRate: sampleRate})
		c.SetAnalysis(key, id)
	}
	c.DropPCM(SegmentKey{TrackID: "a"})
	if c.Len() != 2 || c.PCMBytes() != 800 {
		t.Fatalf("before: %d entries, %d bytes", c.Len(), c.PCMBytes())
	}
	c.Purge()
	if c.Len() != 0 || c.PCMBytes() != 0 {
		t.Fatalf("after Purge: %d entries, %d bytes", c.Len(), c.PCMBytes())
	}
	if _, _, ok := c.Get(SegmentKey{TrackID: "b"}); ok {
		t.Fatal("an entry survived Purge")
	}
	// The cache is usable afterwards.
	c.Put(SegmentKey{TrackID: "c"}, &Segment{PCM: make([]float32, 10), Channels: 2, SampleRate: sampleRate})
	if c.Len() != 1 || c.PCMBytes() != 40 {
		t.Fatalf("after a Put: %d entries, %d bytes", c.Len(), c.PCMBytes())
	}
}

// TransitionMixing is false for an armed plan and true once the overlap runs.
func TestTransitionMixing(t *testing.T) {
	cur := clickTrack(6*sampleRate, 22050, 0, 0)
	next := clickTrack(20*sampleRate, 22050, 0, 1)
	p := newTransitionPlayer(t, cur, next)
	if p.TransitionMixing() {
		t.Fatal("mixing without a plan")
	}
	setPlan(t, p, TransitionPlan{OutStartSample: 3 * sampleRate, LengthSamples: 2 * sampleRate, InRate: 1})
	pull(t, p, sampleRate)
	if !p.TransitionPending() || p.TransitionMixing() {
		t.Fatalf("armed: pending %v, mixing %v; want true, false", p.TransitionPending(), p.TransitionMixing())
	}
	pull(t, p, 3*sampleRate)
	if !p.TransitionMixing() {
		t.Fatal("not mixing one second into the overlap")
	}
}

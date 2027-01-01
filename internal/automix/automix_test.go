package automix

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/audio"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/beat"
)

const rate = 44100

// grid is a beat analysis that is reliable at both edges, with the given
// tempo and first beat.
func grid(bpm, phase float64) beat.Analysis {
	return beat.Analysis{
		SampleRate: rate, BPM: bpm, Period: 60 * rate / bpm, Phase: phase, FirstBeat: int(phase),
		Confidence: 1, Thirds: [3]float64{1, 1, 1}, EdgeTightness: [2]float64{1, 1},
		Salience: 1, Steadiness: 1, Agreement: 1, Tightness: 1, Strength: 1,
	}
}

const segFrames = 45 * rate

// tailOf is the last 45 s of a track of total frames; headOf the first 45 s.
func tailOf(total int64, a beat.Analysis) Edge {
	return Edge{Analysis: a, Start: total - segFrames, Frames: segFrames, Total: total, SampleRate: rate, Exact: true, AudibleTo: segFrames}
}

func headOf(a beat.Analysis) Edge {
	return Edge{Analysis: a, Frames: segFrames, Total: -1, SampleRate: rate, Exact: true, AudibleTo: segFrames}
}

func TestGridHelperIsReliable(t *testing.T) {
	a := grid(120, 100)
	if !a.ReliableAt(beat.EdgeHead) || !a.ReliableAt(beat.EdgeTail) {
		t.Fatal("the test grid must count as reliable at both edges")
	}
}

func TestPlanPlacesOverlapOnBeats(t *testing.T) {
	const total = 200 * rate
	tail := tailOf(total, grid(120, 1000)) // beats at Start+1000+k*22050
	head := headOf(grid(126, 5000))        // beats at 5000+k*21000
	plan, err := Plan(tail, head, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	// 10 s at 120 BPM is 20 beats; in steps of 8 that is 16 beats = 8 s.
	if want := int64(16 * 22050); plan.LengthSamples != want {
		t.Errorf("length %d, want %d", plan.LengthSamples, want)
	}
	// Latest beat that leaves room: the overlap must end within one beat of
	// the end of the track and not after it.
	end := plan.OutStartSample + plan.LengthSamples
	if end > total || total-end >= 22050 {
		t.Errorf("overlap ends at %d, track at %d", end, total)
	}
	if off := (plan.OutStartSample - tail.Start - 1000) % 22050; off != 0 {
		t.Errorf("start %d is %d frames off the outgoing grid", plan.OutStartSample, off)
	}
	if plan.InStartOffset != 5000 {
		t.Errorf("incoming offset %d, want its first beat (5000)", plan.InStartOffset)
	}
	if want := 120.0 / 126.0; math.Abs(plan.InRate-want) > 1e-9 {
		t.Errorf("rate %v, want %v", plan.InRate, want)
	}
	if plan.RateReturnSamples != 4*rate || !plan.BassSwap || plan.EqualPower {
		t.Errorf("unexpected plan shape %+v", plan)
	}
}

func TestPlanSameTempoNeedsNoRateReturn(t *testing.T) {
	plan, err := Plan(tailOf(200*rate, grid(100, 0)), headOf(grid(100, 300)), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if plan.InRate != 1 || plan.RateReturnSamples != 0 {
		t.Errorf("rate %v, return %d; want 1 and 0", plan.InRate, plan.RateReturnSamples)
	}
}

func TestPlanSkipsSilence(t *testing.T) {
	const total = 200 * rate
	tail := tailOf(total, grid(120, 0))
	tail.AudibleTo = segFrames - 3*rate // 3 s of silence at the end
	head := headOf(grid(120, 500))
	head.AudibleFrom = 2 * rate // 2 s of silence at the start
	plan, err := Plan(tail, head, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if end := plan.OutStartSample + plan.LengthSamples; end > total-3*rate || end <= total-3*rate-22050 {
		t.Errorf("overlap ends at %d, audible end is %d", end, total-3*rate)
	}
	if plan.InStartOffset < 2*rate || plan.InStartOffset >= 2*rate+22050 || (plan.InStartOffset-500)%22050 != 0 {
		t.Errorf("incoming offset %d: want the first beat after 2 s of silence", plan.InStartOffset)
	}
}

func TestPlanStaysInsideKnownDuration(t *testing.T) {
	const total = 200 * rate
	plan, err := Plan(tailOf(total, grid(120, 0)), headOf(grid(120, 0)), Limits{OutDurationMS: 198_000})
	if err != nil {
		t.Fatal(err)
	}
	if end := plan.OutStartSample + plan.LengthSamples; end > 198*rate {
		t.Errorf("overlap ends at %d, past the duration the player knows (%d)", end, 198*rate)
	}
}

func TestPlanRefusals(t *testing.T) {
	const total = 200 * rate
	good := func() (Edge, Edge) { return tailOf(total, grid(120, 0)), headOf(grid(124, 0)) }
	unreliable := grid(120, 0)
	unreliable.Confidence = 0.2
	badTailEdge := grid(120, 0)
	badTailEdge.Thirds[2] = 0
	badHeadEdge := grid(124, 0)
	badHeadEdge.Thirds[0] = 0
	cases := []struct {
		name string
		edit func(tail, head *Edge)
		lim  Limits
		want error
	}{
		{"tail position not exact", func(a, _ *Edge) { a.Exact = false }, Limits{}, ErrInexact},
		{"head position not exact", func(_, b *Edge) { b.Exact = false }, Limits{}, ErrInexact},
		{"tail not 44.1 kHz", func(a, _ *Edge) { a.SampleRate = 48000 }, Limits{}, ErrInexact},
		{"head not 44.1 kHz", func(_, b *Edge) { b.SampleRate = 48000 }, Limits{}, ErrInexact},
		{"head segment not from the start", func(_, b *Edge) { b.Start = 10 }, Limits{}, ErrInexact},
		{"no confident tempo", func(a, _ *Edge) { a.Analysis = unreliable }, Limits{}, ErrNotMixable},
		{"tail edge unreliable", func(a, _ *Edge) { a.Analysis = badTailEdge }, Limits{}, ErrNotMixable},
		{"head edge unreliable", func(_, b *Edge) { b.Analysis = badHeadEdge }, Limits{}, ErrNotMixable},
		{"tempos too far apart", func(_, b *Edge) { b.Analysis = grid(100, 0) }, Limits{}, ErrNotMixable},
		{"silent tail", func(a, _ *Edge) { a.AudibleTo = 0 }, Limits{}, ErrNotMixable},
		{"silent head", func(_, b *Edge) { b.AudibleTo = 0 }, Limits{}, ErrNotMixable},
		{"outgoing audio ends before the overlap fits", func(a, _ *Edge) { a.AudibleTo = 5 * rate }, Limits{}, ErrNoRoom},
		{"incoming audio too short for the overlap", func(_, b *Edge) { b.AudibleTo = 5 * rate }, Limits{}, ErrNoRoom},
		{"incoming track shorter than the overlap", nil, Limits{InDurationMS: 6000}, ErrNoRoom},
	}
	for _, tc := range cases {
		tail, head := good()
		if tc.edit != nil {
			tc.edit(&tail, &head)
		}
		if plan, err := Plan(tail, head, tc.lim); !errors.Is(err, tc.want) {
			t.Errorf("%s: Plan = %+v, %v; want %v", tc.name, plan, err, tc.want)
		}
	}
	tail, head := good()
	if _, err := Plan(tail, head, Limits{}); err != nil {
		t.Fatalf("the unedited pair must plan: %v", err)
	}
}

// TestPlanHalfTempo: a 70 BPM tail takes a 140 BPM head beat for beat at
// rate 1, every second incoming beat on an outgoing one.
func TestPlanHalfTempo(t *testing.T) {
	plan, err := Plan(tailOf(200*rate, grid(70, 0)), headOf(grid(140, 0)), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if plan.InRate != 1 {
		t.Errorf("rate %v, want 1", plan.InRate)
	}
}

func TestAudibleBounds(t *testing.T) {
	pcm := make([]float32, 2*rate*2) // 2 s stereo, silent
	for f := rate / 2; f < rate; f++ {
		pcm[2*f+1] = 0.5 // right channel only, 0.5 s .. 1.0 s
	}
	from, to := audibleBounds(pcm, 2, rate)
	win := int64(silenceWindow.Seconds() * rate)
	if from > rate/2 || from < rate/2-win || to < rate || to > rate+win {
		t.Errorf("bounds %d..%d, want about %d..%d", from, to, rate/2, rate)
	}
	if from, to := audibleBounds(make([]float32, 1000), 2, rate); from != 0 || to != 0 {
		t.Errorf("silent segment: bounds %d..%d, want 0..0", from, to)
	}
	if e := Analyze(nil); e.Frames != 0 || e.Exact {
		t.Errorf("Analyze(nil) = %+v", e)
	}
}

// beat.Analyze never returns a phase below zero (see
// TestPhaseStaysInsideTheFirstBeat there). Plan still must not turn one into
// a position before the start of a track.
func TestPlanNegativePhase(t *testing.T) {
	head := headOf(grid(120, -300)) // beats at -300, 21750, ...
	plan, err := Plan(tailOf(200*rate, grid(120, 0)), head, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if plan.InStartOffset != 21750 {
		t.Errorf("incoming offset %d, want the first beat inside the track (21750)", plan.InStartOffset)
	}
	// A tail grid whose phase is negative still starts on one of its beats.
	tail := tailOf(200*rate, grid(120, -300))
	plan, err = Plan(tail, headOf(grid(120, 0)), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if rel := plan.OutStartSample - tail.Start; rel < 0 || (rel+300)%22050 != 0 {
		t.Errorf("start %d frames into the tail segment: not on its grid", rel)
	}
	// With no beat of the grid inside the segment before the overlap there
	// is no room.
	short := tailOf(200*rate, grid(120, -300))
	short.AudibleTo = 8*rate + 100
	if plan, err := Plan(short, headOf(grid(120, 0)), Limits{}); !errors.Is(err, ErrNoRoom) {
		t.Errorf("Plan = %+v, %v; want ErrNoRoom", plan, err)
	}
}

// fakeSource records what Prepare asks of it.
type fakeSource struct {
	// afterTail, when set, runs once the tail has been decoded (and cached).
	afterTail  func()
	afterHead  func()
	plannable  bool
	calls      []string
	tailErr    error
	headBlocks bool
	headCtx    context.Context
}

func seg(start int64) *audio.Segment {
	return &audio.Segment{PCM: make([]float32, 8), Channels: 2, SampleRate: rate, StartSample: start, Exact: true, TotalSamples: 200 * rate}
}

func (f *fakeSource) Plannable() bool           { return f.plannable }
func (f *fakeSource) OutgoingDurationMS() int64 { return 200_000 }
func (f *fakeSource) IncomingDurationMS() int64 { return 180_000 }
func (f *fakeSource) OutgoingTailKey(d time.Duration) (audio.SegmentKey, bool) {
	return audio.SegmentKey{TrackID: "a", Pos: audio.SegmentTail, Dur: d}, true
}
func (f *fakeSource) IncomingHeadKey(d time.Duration) (audio.SegmentKey, bool) {
	return audio.SegmentKey{TrackID: "b", Pos: audio.SegmentHead, Dur: d}, true
}
func (f *fakeSource) OutgoingTail(ctx context.Context, c *audio.SegmentCache, d time.Duration) (*audio.Segment, error) {
	f.calls = append(f.calls, "tail")
	if f.tailErr != nil {
		return nil, f.tailErr
	}
	s := seg(200*rate - segFrames)
	if c != nil {
		k, _ := f.OutgoingTailKey(d)
		c.Put(k, s)
	}
	if f.afterTail != nil {
		f.afterTail()
	}
	return s, nil
}
func (f *fakeSource) IncomingHead(ctx context.Context, c *audio.SegmentCache, d time.Duration) (*audio.Segment, error) {
	f.calls = append(f.calls, "head")
	f.headCtx = ctx
	if f.headBlocks {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	s := seg(0)
	if c != nil {
		k, _ := f.IncomingHeadKey(d)
		c.Put(k, s)
	}
	if f.afterHead != nil {
		f.afterHead()
	}
	return s, nil
}

// fakeAnalysis replaces the beat analysis: the tail comes out at 120 BPM and
// the head at 124.
func fakeAnalysis(t *testing.T) *int {
	t.Helper()
	n := 0
	prev := analyze
	analyze = func(s *audio.Segment) Edge {
		n++
		if s.StartSample > 0 {
			return tailOf(200*rate, grid(120, 0))
		}
		return headOf(grid(124, 0))
	}
	t.Cleanup(func() { analyze = prev })
	return &n
}

func TestPrepareDecodesTailFirstAndCachesAnalyses(t *testing.T) {
	analyses := fakeAnalysis(t)
	src := &fakeSource{plannable: true}
	cache := audio.NewSegmentCache(0, 0)
	plan, err := Prepare(context.Background(), src, cache)
	if err != nil {
		t.Fatal(err)
	}
	if len(src.calls) != 2 || src.calls[0] != "tail" || src.calls[1] != "head" {
		t.Fatalf("decodes %v, want the tail and then the head", src.calls)
	}
	if _, ok := src.headCtx.Deadline(); !ok {
		t.Error("the head decode was given no deadline")
	}
	if *analyses != 2 || cache.PCMBytes() != 0 {
		t.Errorf("%d analyses, %d PCM bytes left in the cache; want 2 and 0", *analyses, cache.PCMBytes())
	}
	again, err := Prepare(context.Background(), src, cache)
	if err != nil || again != plan {
		t.Fatalf("second Prepare = %+v, %v", again, err)
	}
	if len(src.calls) != 2 || *analyses != 2 {
		t.Errorf("second Prepare decoded or analysed again (%v, %d analyses)", src.calls, *analyses)
	}
	// Without a cache every Prepare does the work.
	if _, err := Prepare(context.Background(), src, nil); err != nil || len(src.calls) != 4 || *analyses != 4 {
		t.Errorf("uncached Prepare: err %v, decodes %v, %d analyses", err, src.calls, *analyses)
	}
}

func TestPrepareRefusesWithoutDecoding(t *testing.T) {
	analyses := fakeAnalysis(t)
	src := &fakeSource{}
	if _, err := Prepare(context.Background(), src, nil); !errors.Is(err, audio.ErrTransitionPodcast) {
		t.Fatalf("Prepare = %v, want ErrTransitionPodcast", err)
	}
	if len(src.calls) != 0 || *analyses != 0 {
		t.Errorf("a podcast or preview pair was decoded (%v) or analysed (%d)", src.calls, *analyses)
	}
}

func TestPrepareStopsOnErrors(t *testing.T) {
	analyses := fakeAnalysis(t)
	src := &fakeSource{plannable: true, tailErr: audio.ErrSegmentSourceClosed}
	if _, err := Prepare(context.Background(), src, nil); !errors.Is(err, audio.ErrSegmentSourceClosed) {
		t.Fatalf("Prepare = %v, want the tail's error", err)
	}
	if len(src.calls) != 1 || *analyses != 0 {
		t.Errorf("after a failed tail: decodes %v, %d analyses", src.calls, *analyses)
	}

	// A cancelled context ends a Prepare that is parked in the head decode.
	src = &fakeSource{plannable: true, headBlocks: true}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := Prepare(ctx, src, nil); done <- err }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Prepare = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Prepare did not return after its context was cancelled")
	}
}

// A cancel that lands between a decode and its analysis must not leave the
// decoded PCM in the cache: nothing would ever come back for it.
func TestPrepareDropsPCMWhenCancelled(t *testing.T) {
	analyses := fakeAnalysis(t)
	cache := audio.NewSegmentCache(0, 0)
	ctx, cancel := context.WithCancel(context.Background())
	src := &fakeSource{plannable: true, afterTail: cancel}
	if _, err := Prepare(ctx, src, cache); !errors.Is(err, context.Canceled) {
		t.Fatalf("Prepare = %v, want context.Canceled", err)
	}
	if *analyses != 0 || len(src.calls) != 1 {
		t.Errorf("after the cancel: %d analyses, decodes %v", *analyses, src.calls)
	}
	if got := cache.PCMBytes(); got != 0 {
		t.Fatalf("%d bytes of PCM left in the cache after a cancelled Prepare", got)
	}

	// The same for a head decode that completes after its context ended.
	cache = audio.NewSegmentCache(0, 0)
	ctx, cancel = context.WithCancel(context.Background())
	src = &fakeSource{plannable: true}
	src.afterHead = cancel
	if _, err := Prepare(ctx, src, cache); !errors.Is(err, context.Canceled) {
		t.Fatalf("Prepare = %v, want context.Canceled", err)
	}
	if got := cache.PCMBytes(); got != 0 {
		t.Fatalf("%d bytes of PCM left in the cache after a cancel during the head", got)
	}
}

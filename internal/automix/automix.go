// Package automix turns the beat analysis of two tracks into a planned,
// beat-matched transition between them.
//
// It joins three pieces that know nothing of each other: the offline segment
// decoder (audio.Segment), the beat analysis (internal/beat) and the player's
// planned transitions (audio.TransitionPlan). Given the last seconds of the
// track that is playing and the first seconds of the one that follows,
// Analyze finds each one's tempo and beat grid and Plan places the overlap:
// it starts on a beat of the outgoing track, the incoming track comes in on
// one of its own beats at the rate that makes the two tempos meet, and the
// rate glides back to normal once the outgoing track is gone.
//
// Nothing here touches the player or decides when to run; Plan is a pure
// function and refuses (with one of the Err values) whenever the two edges do
// not give it something it can place to the sample. The caller then leaves
// the ordinary gapless transition in place.
package automix

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/audio"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/beat"
)

const (
	// SegmentDur is how much of each end is decoded and analysed.
	SegmentDur = audio.DefaultSegmentDur

	// planRate is the only sample rate plans are made for. The player's
	// timeline is counted in 44.1 kHz frames; a segment is in its stream's
	// native rate. For a 44.1 kHz stream (every Deezer music track) the two
	// are the same timeline, frame for frame. Other rates go through the
	// player's resampler, whose positions this package does not model.
	planRate = 44100

	// overlapTarget is the overlap aimed for; the actual one is a whole
	// number of bars' worth of beats (overlapBeatStep) no longer than it.
	overlapTarget   = 10 * time.Second
	overlapBeatStep = 8
	// rateReturn is how long the incoming track takes to glide back to its
	// own tempo after the overlap.
	rateReturn = 4 * time.Second

	// silenceLevel is the peak below which the start or end of a track counts
	// as silence (about -48 dBFS), measured over silenceWindow.
	silenceLevel  = 0.004
	silenceWindow = 50 * time.Millisecond
)

// Reasons Plan refuses a pair.
var (
	// ErrInexact means a segment's position in its track is not known to
	// the sample, or it is not a 44.1 kHz stream.
	ErrInexact = errors.New("automix: segment position not sample-exact")
	// ErrNotMixable means one of the edges has no reliable beat grid, or
	// the tempos are further apart than the rate limit.
	ErrNotMixable = errors.New("automix: tracks are not beat-matchable")
	// ErrNoRoom means the overlap does not fit in the analysed part of a
	// track.
	ErrNoRoom = errors.New("automix: no room for the overlap")
)

// Edge is the analysis of one end of one track: its beat grid and where the
// audible part begins and ends. It keeps no PCM, so it is cheap to cache.
type Edge struct {
	// Analysis is the beat analysis of the segment. Its positions are frames
	// from the start of the segment at SampleRate.
	Analysis beat.Analysis
	// Start is the segment's first frame in the track, Frames its length and
	// Total the track's length (-1 when the stream does not tell).
	Start, Frames, Total int64
	SampleRate           int
	// Exact reports whether Start is known to the sample.
	Exact bool
	// AudibleFrom and AudibleTo bound the part of the segment that is not
	// silence, in frames from the start of the segment (AudibleTo exclusive).
	// Both are 0 for a silent segment.
	AudibleFrom, AudibleTo int64
}

// Analyze runs the beat analysis on seg and measures its leading and trailing
// silence. It is CPU work on the caller's goroutine (about 50 ms for 45 s of
// stereo on a desktop core) and must not run on the audio thread.
func Analyze(seg *audio.Segment) Edge {
	if seg == nil || seg.Channels <= 0 || seg.SampleRate <= 0 {
		return Edge{}
	}
	e := Edge{
		Analysis:   beat.Analyze(seg.PCM, seg.Channels, seg.SampleRate, 0),
		Start:      seg.StartSample,
		Frames:     int64(seg.Frames()),
		Total:      seg.TotalSamples,
		SampleRate: seg.SampleRate,
		Exact:      seg.Exact,
	}
	// The beat list is not needed once the grid (Phase, Period) is known, and
	// an Edge may sit in a cache for a while.
	e.Analysis.Beats = nil
	e.AudibleFrom, e.AudibleTo = audibleBounds(seg.PCM, seg.Channels, seg.SampleRate)
	return e
}

// audibleBounds returns the first frame of the first window and the frame
// after the last window whose peak reaches silenceLevel.
func audibleBounds(pcm []float32, ch, rate int) (from, to int64) {
	frames := len(pcm) / ch
	win := int(int64(silenceWindow) * int64(rate) / int64(time.Second))
	if win < 1 {
		win = 1
	}
	loud := func(w int) bool {
		lo, hi := w*win*ch, (w+1)*win*ch
		if hi > frames*ch {
			hi = frames * ch
		}
		for _, v := range pcm[lo:hi] {
			if v >= silenceLevel || v <= -silenceLevel {
				return true
			}
		}
		return false
	}
	wins := (frames + win - 1) / win
	first := 0
	for first < wins && !loud(first) {
		first++
	}
	if first == wins {
		return 0, 0
	}
	last := wins - 1
	for last > first && !loud(last) {
		last--
	}
	to = int64(last+1) * int64(win)
	if to > int64(frames) {
		to = int64(frames)
	}
	return int64(first) * int64(win), to
}

// Limits are what Plan needs to know about the two tracks besides their
// edges. Zero values mean "unknown".
type Limits struct {
	// OutDurationMS and InDurationMS are the durations the player was given
	// for the two tracks. The player refuses a plan that runs past them, so
	// the overlap is kept inside the outgoing one.
	OutDurationMS, InDurationMS int64
}

// Plan places a beat-matched transition from the track whose tail is tail to
// the track whose head is head. The returned positions are frames of each
// track at 44.1 kHz, which is what audio.TransitionPlan counts in.
//
// The overlap starts on a beat of the outgoing track and ends where that
// track's audible part ends. The incoming track enters on its first beat at
// or after its leading silence, at the rate beat.MixableAt gives for the two
// edges that meet.
func Plan(tail, head Edge, lim Limits) (audio.TransitionPlan, error) {
	if !tail.Exact || !head.Exact || tail.SampleRate != planRate || head.SampleRate != planRate ||
		head.Start != 0 || tail.Start < 0 {
		return audio.TransitionPlan{}, ErrInexact
	}
	rate, _, ok := beat.MixableAt(tail.Analysis, beat.EdgeTail, head.Analysis, beat.EdgeHead, audio.MaxRateDeviation)
	pa, pb := tail.Analysis.Period, head.Analysis.Period
	if !ok || !(pa > 0) || !(pb > 0) || tail.AudibleTo <= tail.AudibleFrom || head.AudibleTo <= head.AudibleFrom {
		return audio.TransitionPlan{}, ErrNotMixable
	}

	// Overlap: as many beats of the outgoing track as fit in overlapTarget,
	// in steps of overlapBeatStep, and at least one step.
	beats := math.Floor(overlapTarget.Seconds()*planRate/pa/overlapBeatStep) * overlapBeatStep
	if beats < overlapBeatStep {
		beats = overlapBeatStep
	}
	length := int64(math.Round(beats * pa))

	// The overlap has to end by the time the outgoing track's audio does, and
	// inside the duration the player knows the track by.
	end := tail.Start + tail.AudibleTo
	if lim.OutDurationMS > 0 {
		if d := lim.OutDurationMS * planRate / 1000; d < end {
			end = d
		}
	}
	// Latest beat of the outgoing grid that still leaves room for the overlap.
	k := math.Floor((float64(end-length-tail.Start) - tail.Analysis.Phase) / pa)
	outRel := int64(math.Round(tail.Analysis.Phase + k*pa))
	if outRel < 0 || outRel < tail.AudibleFrom {
		return audio.TransitionPlan{}, ErrNoRoom
	}

	// First beat of the incoming grid at or after its leading silence. The
	// grid may sit a little ahead of the onset it marks, so a beat within the
	// analysis' own edge tolerance of the first sound still counts.
	slack := beat.EdgeTolerance * planRate
	j := math.Ceil((float64(head.AudibleFrom) - slack - head.Analysis.Phase) / pb)
	if j < 0 {
		j = 0
	}
	in := int64(math.Round(head.Analysis.Phase + j*pb))
	// beat.Analyze keeps Phase in [0, Period), so the grid has no beat before
	// the segment. Should an analysis ever carry one, take the first beat
	// that is inside the track.
	for in < 0 {
		j++
		in = int64(math.Round(head.Analysis.Phase + j*pb))
	}
	// What the overlap plays of the incoming track must lie in the part of it
	// that was analysed, where the grid is known to hold.
	inEnd := in + int64(math.Ceil(float64(length)*rate)) + 1
	if inEnd > head.AudibleTo || (lim.InDurationMS > 0 && inEnd >= lim.InDurationMS*planRate/1000) {
		return audio.TransitionPlan{}, ErrNoRoom
	}

	plan := audio.TransitionPlan{
		OutStartSample: tail.Start + outRel,
		LengthSamples:  length,
		InStartOffset:  in,
		InRate:         rate,
		BassSwap:       true,
	}
	if rate != 1 {
		plan.RateReturnSamples = int64(rateReturn.Seconds() * planRate)
	}
	return plan, nil
}

// Source is the pair of tracks Prepare analyses. audio.TransitionPair is the
// real one.
type Source interface {
	Plannable() bool
	OutgoingDurationMS() int64
	IncomingDurationMS() int64
	OutgoingTailKey(dur time.Duration) (audio.SegmentKey, bool)
	IncomingHeadKey(dur time.Duration) (audio.SegmentKey, bool)
	OutgoingTail(ctx context.Context, cache *audio.SegmentCache, dur time.Duration) (*audio.Segment, error)
	IncomingHead(ctx context.Context, cache *audio.SegmentCache, dur time.Duration) (*audio.Segment, error)
}

var _ Source = audio.TransitionPair{}

// HeadTimeout bounds the decode of the incoming track's head. That decode can
// park on a slow download while it holds the decoder's only slot, and would
// then keep the next tail decode waiting.
const HeadTimeout = 20 * time.Second

// analyze is Analyze, replaceable in tests.
var analyze = Analyze

// Prepare decodes and analyses both ends of the transition and places it.
// The tail of the current track goes first: it is the one playback is about
// to reach, and the decoder runs one decode at a time. The head decode gets
// HeadTimeout.
//
// Each edge's analysis is stored in cache next to its segment and the PCM is
// dropped once analysed, so preparing the same pair again (after a seek, a
// pause) costs two lookups. cache may be nil.
//
// It blocks for as long as the current track takes to finish downloading, and
// returns ctx.Err() soon after ctx is cancelled. It must not be called on the
// audio thread.
func Prepare(ctx context.Context, src Source, cache *audio.SegmentCache) (audio.TransitionPlan, error) {
	if !src.Plannable() {
		return audio.TransitionPlan{}, audio.ErrTransitionPodcast
	}
	tail, err := edge(ctx, cache, src.OutgoingTailKey, src.OutgoingTail)
	if err != nil {
		return audio.TransitionPlan{}, err
	}
	hctx, cancel := context.WithTimeout(ctx, HeadTimeout)
	head, err := edge(hctx, cache, src.IncomingHeadKey, src.IncomingHead)
	cancel()
	if err != nil {
		return audio.TransitionPlan{}, err
	}
	if err := ctx.Err(); err != nil {
		return audio.TransitionPlan{}, err
	}
	return Plan(tail, head, Limits{OutDurationMS: src.OutgoingDurationMS(), InDurationMS: src.IncomingDurationMS()})
}

// edge returns the analysis of one end of a track: the one cached under the
// segment's key, or a fresh decode and analysis.
func edge(ctx context.Context, cache *audio.SegmentCache,
	keyOf func(time.Duration) (audio.SegmentKey, bool),
	decode func(context.Context, *audio.SegmentCache, time.Duration) (*audio.Segment, error)) (Edge, error) {
	key, keyed := keyOf(SegmentDur)
	keyed = keyed && cache != nil
	if keyed {
		if _, v, ok := cache.Get(key); ok {
			if e, ok := v.(Edge); ok {
				return e, nil
			}
		}
	}
	seg, err := decode(ctx, cache, SegmentDur)
	if keyed {
		// The decode left the segment's PCM (about 16 MB) in the cache. It is
		// only wanted for the analysis below, so it goes on every way out of
		// here, also when the caller was cancelled in between.
		defer cache.DropPCM(key)
	}
	if err != nil {
		return Edge{}, err
	}
	if err := ctx.Err(); err != nil {
		return Edge{}, err
	}
	e := analyze(seg)
	if keyed {
		cache.SetAnalysis(key, e)
	}
	return e, nil
}

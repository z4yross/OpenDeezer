// Package beat estimates the tempo and beat grid of a short stretch of audio.
//
// It is the analysis half of beat-matched transitions: given 30-60 s of PCM
// from the tail of one track or the head of the next, it reports a tempo, the
// position of the beats and a confidence, and it is built to say "I don't
// know" (low confidence) on material without a steady pulse rather than to
// guess. Nothing in the player depends on it yet.
//
// The method is the textbook one (Ellis, "Beat Tracking by Dynamic
// Programming", 2007, and the comb-filter family around it):
//
//  1. Downmix to mono and decimate to about 11 kHz.
//  2. Onset-strength envelope: short-window STFT, magnitudes summed into
//     mel-spaced bands, log compressed, positive difference over ~12 ms,
//     averaged over bands (spectral flux), one value every ~2.9 ms.
//  3. Tempo: autocorrelation of the envelope, scored by a comb over the
//     multiples of each candidate beat period within ~4.4 s and weighted by a
//     log-normal prior around 120 BPM. A caller-supplied BPM then settles
//     half/double ambiguity: of the estimate, its half and its double, the one
//     nearest the hint wins if the audio supports it. Without a hint, a pulse
//     whose half-period points are as strong as its beats (a bare metronome)
//     is read at the faster level, since nothing marks every other tick as
//     the beat.
//  4. Beat grid: a constant-tempo comb is fitted to the envelope, searching
//     period and phase around the autocorrelation estimate. This refines the
//     tempo far below the lag resolution and gives the phase.
//  5. Confidence: how salient the comb is in the autocorrelation, how much of
//     the onset energy is phase-locked to the grid over the whole segment,
//     whether each third of the segment agrees with the global period and
//     phase when fitted on its own, whether the strong onsets actually sit on
//     the beats, and whether there are onsets at all.
//
// Confidence describes the segment on average. A transition uses one end of
// it, so the thirds are also reported one by one and ReliableAt checks the
// end that matters: the grid fitted on that third alone must meet the global
// grid at the edge, and that third's strong onsets must sit on the grid.
//
// The grid is constant-tempo by design. Music that drifts (live drummers,
// rubato) is supposed to come out with low confidence, because a transition
// cannot be beat-matched against a single rate there anyway.
package beat

import (
	"math"
	"sort"
)

const (
	// MinBPM and MaxBPM bound the tempo Analyze will report. Music outside
	// the range is not refused: it comes out at the octave that falls inside
	// (a 240 BPM pulse as 120, a 40 BPM one as 80), at full confidence, since
	// that is a pulse the audio really has.
	MinBPM = 55.0
	MaxBPM = 215.0

	// ReliableConfidence is the confidence from which a result is meant to be
	// acted on. Below it the tempo is a guess and Mixable refuses.
	ReliableConfidence = 0.5

	// DefaultMaxRate is the playback-rate change Mixable allows when the
	// caller passes no limit: 6 %, about one semitone if pitch follows rate.
	DefaultMaxRate = 0.06

	// MinSeconds is the shortest segment Analyze will look at. The tempo
	// search needs several bars; shorter input comes back with confidence 0.
	MinSeconds = 10.0

	// MaxSeconds is the longest segment Analyze will look at. Anything past
	// it is ignored, so handing over a whole track costs no more memory than
	// handing over MaxSeconds of it (about 30 MB at 44.1 kHz stereo).
	MaxSeconds = 90.0

	// EdgeTolerance is how far, in seconds, the grid may sit from the beats
	// at an edge of the segment for ReliableAt to accept that edge.
	EdgeTolerance = 0.025

	priorCenterBPM = 120.0
	priorOctaves   = 1.0  // sigma of the default log-normal prior
	hintSupport    = 0.6  // comb a hinted octave needs, relative to the best
	minPriorBPM    = 30.0 // caller priors outside this range are ignored
	maxPriorBPM    = 300.0
	combTeeth      = 4    // beat multiples summed in the tempo comb
	evenPulseRatio = 0.97 // off-beat/beat comb ratio that means "no accent"
	fineSigma      = 1.5  // envelope smoothing for the final fit (frames)
	coarseSigma    = 4.0  // envelope smoothing for the period search
	searchSpan     = 0.04 // comb fit searches the period +-4 %
)

// onsetLatencySeconds converts envelope time to audio time. A frame is
// stamped with its window centre, but log compression makes the flux jump as
// soon as an attack enters the leading edge of the window (early), while the
// flux lag and smoothing push the peak the other way (late). The net effect
// measured on synthetic material is that beats come out 1-4 ms early for
// clicks and within +-1 ms for drum hits; this splits the difference.
const onsetLatencySeconds = 0.0015

// Analysis is the result of analysing one segment.
type Analysis struct {
	// SampleRate is the rate of the input, and the unit of every position.
	SampleRate int
	// BPM is the tempo in beats per minute, 0 if nothing could be estimated.
	BPM float64
	// Period is the beat length in samples (per channel) at SampleRate.
	Period float64
	// FirstBeat is the first beat, in samples from the start of the segment.
	// It is always in [0, Period).
	FirstBeat int
	// Beats are all beat positions in samples from the start of the segment,
	// on a constant-tempo grid: Phase + k*Period, rounded.
	Beats []int
	// Confidence is in [0,1]. At or above ReliableConfidence the grid is
	// meant to be usable; below it the segment has no steady pulse that this
	// analysis could lock to, and BPM is only a guess.
	Confidence float64

	// Phase is FirstBeat before rounding.
	Phase float64
	// The parts Confidence is made of, each in [0,1] after Scores' mapping;
	// kept raw here for diagnostics and for tuning against real music.
	Salience   float64 // comb strength in the envelope autocorrelation
	Steadiness float64 // share of onset energy phase-locked to the grid
	Agreement  float64 // share of segment thirds agreeing with the global fit
	Tightness  float64 // onset strength on the beats relative to the strongest onsets
	Strength   float64 // mean onset strength on the beats (log10 units)

	// Thirds is the agreement of each third of the segment with the global
	// grid when fitted on its own, in [0,1]; Agreement is their mean.
	Thirds [3]float64
	// EdgeError is, per Edge, how far the grid fitted on the third next to
	// that edge sits from the global grid at the edge itself, in seconds.
	EdgeError [2]float64
	// EdgeTightness is Tightness measured for the global grid on the third
	// next to each Edge only.
	EdgeTightness [2]float64
}

// Edge names an end of the analysed segment.
type Edge int

const (
	// EdgeHead is the start of the segment: what matters when the segment
	// is the head of the incoming track.
	EdgeHead Edge = iota
	// EdgeTail is the end of the segment: what matters when the segment is
	// the tail of the outgoing track.
	EdgeTail
)

// Seconds converts a sample position of this analysis to seconds.
func (a Analysis) Seconds(samples float64) float64 {
	if a.SampleRate <= 0 {
		return 0
	}
	return samples / float64(a.SampleRate)
}

// Reliable reports whether the analysis as a whole is confident enough to act
// on. It is a statement about the segment on average: one third of it may
// still disagree with the grid. A transition happens at one end of the
// segment, so callers placing beats there should ask ReliableAt instead.
func (a Analysis) Reliable() bool { return a.BPM > 0 && a.Confidence >= ReliableConfidence }

// ReliableAt reports whether the grid can be trusted at one end of the
// segment. On top of Reliable it requires the third of the segment next to
// that edge to agree fully with the global grid when fitted alone, that local
// fit to land within EdgeTolerance of the global grid at the edge itself, and
// the strong onsets of that third to sit on the global grid. A tempo change,
// a shifted beat or a drift near the edge fails it even when the rest of the
// segment is steady. When it holds, the global grid (Period, Beats) is within
// EdgeTolerance at that edge, so no separate local grid is needed.
func (a Analysis) ReliableAt(edge Edge) bool {
	if !a.Reliable() || edge < EdgeHead || edge > EdgeTail {
		return false
	}
	third := 0
	if edge == EdgeTail {
		third = 2
	}
	return a.Thirds[third] >= 1 &&
		a.EdgeError[edge] <= EdgeTolerance &&
		a.EdgeTightness[edge] >= edgeTightnessMin
}

// Analyze estimates tempo and beats of interleaved float32 PCM in [-1,1].
// channels is the interleaving (1 or 2, more are averaged too). priorBPM is an
// optional hint, 0 for none: it only decides between the estimated tempo,
// its half and its double. It can therefore move the result by an octave but
// nowhere else; a hint the audio contradicts is ignored, as is one outside
// 30-300 BPM.
//
// Only the first MaxSeconds of pcm are analysed; Beats stop there. To analyse
// the end of a longer buffer, pass its last MaxSeconds or less.
//
// Analyze never fails: input that is too short (under MinSeconds), silent or
// malformed returns an Analysis with Confidence 0. That includes float input
// that is not in [-1,1], such as int16-scale values: use AnalyzeInt16 there.
func Analyze(pcm []float32, channels, sampleRate int, priorBPM float64) Analysis {
	return analyze(pcm, channels, sampleRate, priorBPM, 1)
}

// AnalyzeInt16 is Analyze for interleaved signed 16-bit PCM, the format the
// player produces.
func AnalyzeInt16(pcm []int16, channels, sampleRate int, priorBPM float64) Analysis {
	return analyze(pcm, channels, sampleRate, priorBPM, 1.0/32768)
}

func analyze[T sample](pcm []T, channels, sampleRate int, priorBPM float64, scale float32) Analysis {
	res := Analysis{SampleRate: sampleRate}
	if channels < 1 || sampleRate < 4000 || len(pcm) < channels {
		return res
	}
	frames := len(pcm) / channels
	if float64(frames) < MinSeconds*float64(sampleRate) {
		return res
	}
	if limit := int(MaxSeconds * float64(sampleRate)); frames > limit {
		frames = limit
		pcm = pcm[:frames*channels]
	}
	factor := int(math.Round(float64(sampleRate) / targetRate))
	if factor < 1 {
		factor = 1
	}
	full, bad := downmix(pcm, channels, scale)
	if bad > frames/100 {
		// Not PCM in [-1,1]: int16-scale floats, or a corrupt buffer.
		return res
	}
	mono := decimate(full, factor)
	env := onsetEnvelope(mono, float64(sampleRate)/float64(factor))
	g, ok := fitGrid(env, priorBPM)
	if !ok {
		return res
	}
	// Envelope frames -> input samples.
	toSamples := float64(env.hop * factor)
	period := g.period * toSamples
	phase := g.phase*toSamples + onsetLatencySeconds*float64(sampleRate)
	phase = math.Mod(phase, period)
	if phase < 0 {
		phase += period
	}
	// Rounding must not push the first beat out of [0, Period).
	if math.Round(phase) >= period {
		phase = 0
	}
	res.BPM = 60 * float64(sampleRate) / period
	res.Period = period
	res.Phase = phase
	res.FirstBeat = int(math.Round(phase))
	for t := phase; ; t += period {
		b := int(math.Round(t))
		if b >= frames {
			break
		}
		res.Beats = append(res.Beats, b)
	}
	res.Salience, res.Steadiness, res.Agreement = g.salience, g.steadiness, g.agreement
	res.Tightness, res.Strength = g.tightness, g.strength
	res.Confidence = confidence(g)
	res.Thirds = g.thirds
	res.EdgeTightness = g.edgeTight
	for i, e := range g.edgeErr {
		res.EdgeError[i] = e * toSamples / float64(sampleRate)
	}
	return res
}

// grid is a beat grid in envelope frames plus the raw confidence parts.
type grid struct {
	period, phase                   float64
	salience, steadiness, agreement float64
	tightness, strength             float64
	thirds                          [3]float64
	edgeErr                         [2]float64 // frames
	edgeTight                       [2]float64
}

// ramp maps x linearly from [lo,hi] onto [0,1], clamped.
func ramp(x, lo, hi float64) float64 {
	switch {
	case !(x > lo): // also NaN
		return 0
	case x >= hi:
		return 1
	}
	return (x - lo) / (hi - lo)
}

// Thresholds of the confidence mapping. Each pair is (value scoring 0, value
// scoring 1). They were set on synthetic signals and a small sample of real
// recordings; see the package tests for what they do and do not guarantee.
const (
	salienceLo, salienceHi     = 0.05, 0.25
	steadinessLo, steadinessHi = 0.05, 0.25
	strengthLo, strengthHi     = 0.01, 0.04
	tightnessLo, tightnessHi   = 0.35, 0.65
	edgeTightnessMin           = 0.5
)

func confidence(g grid) float64 {
	return ramp(g.salience, salienceLo, salienceHi) *
		ramp(g.steadiness, steadinessLo, steadinessHi) *
		ramp(g.strength, strengthLo, strengthHi) *
		ramp(g.tightness, tightnessLo, tightnessHi) *
		g.agreement
}

// fitGrid runs tempo estimation and the comb fit on an onset envelope.
func fitGrid(env envelope, priorBPM float64) (grid, bool) {
	var g grid
	n := len(env.flux)
	fps := env.fps()
	lagMin := int(math.Floor(60 * fps / MaxBPM))
	lagMax := int(math.Ceil(60 * fps / MinBPM))
	maxLag := combTeeth*lagMax + combTeeth
	if lagMin < 2 || n < 2*maxLag {
		return g, false
	}
	fine := smooth(env.flux, fineSigma)
	coarse := smooth(env.flux, coarseSigma)
	acf := autocorr(fine, maxLag)
	if acf[0] == 0 { // flat envelope: silence or a perfectly steady tone
		return g, false
	}

	hinted := priorBPM >= minPriorBPM && priorBPM <= maxPriorBPM
	// comb is the mean autocorrelation on the multiples of a beat period
	// that fit in the comb horizon; off is the same on the points half-way
	// between them. Every candidate is judged over the same stretch of time,
	// so a fast tempo has to earn its extra teeth: they are the off-beats of
	// the tempo an octave below. Lags are fractional; tooth k may still sit
	// a little off k*lag, hence the small search around it.
	at := func(pos float64, k int) float64 {
		peak := lerp(acf, pos)
		for d := 1; d <= 1+k/8; d++ {
			peak = math.Max(peak, math.Max(lerp(acf, pos-float64(d)), lerp(acf, pos+float64(d))))
		}
		return peak
	}
	horizon := float64(combTeeth * lagMax)
	comb := func(lag float64) (on, off float64) {
		teeth := int(horizon / lag)
		for k := 1; k <= teeth; k++ {
			on += at(float64(k)*lag, k)
			off += at((float64(k)-0.5)*lag, k)
		}
		return on / float64(teeth), off / float64(teeth)
	}
	bestLag, bestScore, bestComb := 0.0, math.Inf(-1), 0.0
	for lag := float64(lagMin); lag <= float64(lagMax); lag += 0.25 {
		on, _ := comb(lag)
		oct := math.Log2(60 * fps / lag / priorCenterBPM)
		score := on * math.Exp(-0.5*oct*oct/(priorOctaves*priorOctaves))
		if score > bestScore {
			bestLag, bestScore, bestComb = lag, score, on
		}
	}
	if bestLag == 0 || bestComb <= 0 {
		return g, false
	}
	if hinted {
		// The caller's BPM chooses between this tempo, its half and its
		// double, whichever is nearest, provided the audio supports that
		// level about as well. It is deliberately not allowed to drag the
		// estimate anywhere else: the field this is meant for is often an
		// octave off and sometimes simply wrong.
		pick, dist := bestLag, math.Abs(math.Log2(60*fps/bestLag/priorBPM))
		for _, lag := range [...]float64{bestLag / 2, bestLag * 2} {
			if lag < float64(lagMin) || lag > float64(lagMax) {
				continue
			}
			d := math.Abs(math.Log2(60 * fps / lag / priorBPM))
			if on, _ := comb(lag); d < dist && on >= hintSupport*bestComb {
				pick, dist = lag, d
			}
		}
		bestLag = pick
		bestComb, _ = comb(bestLag)
	} else {
		// An even pulse: the off-beats correlate as well as the beats, so
		// the prior picked the slower of two equally good levels. Take the
		// faster one.
		for bestLag/2 >= float64(lagMin) {
			on, off := comb(bestLag)
			if off < evenPulseRatio*on {
				break
			}
			bestLag /= 2
			bestComb, _ = comb(bestLag)
		}
	}
	g.salience = bestComb

	// The fit may not leave the tempo range, so the period it returns never
	// needs clamping afterwards (which would leave the phase fitted to a
	// different period).
	pLo, pHi := 60*fps/MaxBPM, 60*fps/MinBPM
	p0 := bestLag
	g.period, g.phase = combFit(coarse, fine, math.Max(pLo, p0*(1-searchSpan)), math.Min(pHi, p0*(1+searchSpan)), pLo, pHi)

	g.steadiness = steadiness(fine, g.period)
	g.strength = beatStrength(env.flux, g.period, g.phase, 2)
	g.tightness = tightness(env.flux, g.period, g.phase)

	// Agreement: fit each third alone and see if it lands on the same grid.
	// gridNear is the beat of a grid (phase, period) nearest to position t.
	gridNear := func(phase, period, t float64) float64 {
		return phase + math.Round((t-phase)/period)*period
	}
	agree := 0.0
	for i := 0; i < 3; i++ {
		lo, hi := i*n/3, (i+1)*n/3
		p, ph := combFit(coarse[lo:hi], fine[lo:hi], math.Max(pLo, g.period*(1-searchSpan)), math.Min(pHi, g.period*(1+searchSpan)), pLo, pHi)
		ph += float64(lo) // local grid in whole-segment frames
		// offsetAt is how far apart the local and global grids are at t.
		offsetAt := func(t float64) float64 {
			off := math.Abs(gridNear(ph, p, t)-gridNear(g.phase, g.period, t)) / g.period
			off -= math.Floor(off)
			if off > 0.5 {
				off = 1 - off
			}
			return off * g.period
		}
		dev := math.Abs(p/g.period - 1)
		g.thirds[i] = (1 - ramp(dev, 0.004, 0.02)) * (1 - ramp(offsetAt(float64(lo+hi)/2)/g.period, 0.08, 0.25))
		agree += g.thirds[i]
		// The outer thirds are where a transition happens: measure them at
		// the segment edge, not at their middle.
		edge, at := -1, 0.0
		switch i {
		case 0:
			edge, at = int(EdgeHead), 0
		case 2:
			edge, at = int(EdgeTail), float64(n-1)
		}
		if edge >= 0 {
			g.edgeErr[edge] = offsetAt(at)
			local := g.phase - float64(lo)
			local -= math.Floor(local/g.period) * g.period
			g.edgeTight[edge] = tightness(env.flux[lo:hi], g.period, local)
		}
	}
	g.agreement = agree / 3
	return g, true
}

// lerp samples x at fractional index t (0 outside the slice).
func lerp(x []float64, t float64) float64 {
	i := int(t)
	if t < 0 || i+1 >= len(x) {
		return 0
	}
	f := t - float64(i)
	return x[i]*(1-f) + x[i+1]*f
}

// combMean is the mean of x on the grid phase + k*period.
func combMean(x []float64, period, phase float64) float64 {
	sum, n := 0.0, 0
	for t := phase; t < float64(len(x)-1); t += period {
		sum += lerp(x, t)
		n++
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

// combFit finds the constant-tempo grid (period and phase, in frames) with
// period in [pMin,pMax] that collects the most onset strength. The search is
// done on the heavily smoothed envelope first, so the objective is wide enough
// for a 0.1 % period step, and polished on the lightly smoothed one.
func combFit(coarse, fine []float64, pMin, pMax, lo, hi float64) (period, phase float64) {
	best := math.Inf(-1)
	period, phase = pMin, 0
	for p := pMin; p <= pMax; p *= 1.001 {
		for ph := 0.0; ph < p; ph++ {
			if s := combMean(coarse, p, ph); s > best {
				best, period, phase = s, p, ph
			}
		}
	}
	// Polish: alternate small period and phase searches on the fine envelope.
	// The phase is expressed at the middle of the segment while the period
	// moves, so changing the period pivots the grid instead of sweeping it.
	mid := float64(len(fine)) / 2
	p0, ph0 := period, phase
	best = combMean(fine, p0, ph0)
	for dp := -0.0015; dp <= 0.0015001; dp += 0.0001 {
		p := p0 * (1 + dp)
		if p < lo || p > hi {
			continue
		}
		anchor := ph0 + math.Round((mid-ph0)/p0)*p0
		for d := -4.0; d <= 4.0001; d += 0.1 {
			a := anchor + d
			ph := a - math.Floor(a/p)*p
			if s := combMean(fine, p, ph); s > best {
				best, period, phase = s, p, ph
			}
		}
	}
	return period, phase
}

// steadiness measures how much of the onset energy is phase-locked to the
// tempo over the whole segment: the magnitude of the envelope's Fourier
// component at the beat rate or one of its first subdivisions (2, 3, 4 per
// beat), relative to the total. Onsets that keep landing on the same
// subdivision add up; onsets that wander against the grid cancel.
func steadiness(env []float64, period float64) float64 {
	tmp := append([]float64(nil), env...)
	sort.Float64s(tmp)
	floor := tmp[len(tmp)/2]
	var total float64
	var re, im [4]float64
	for t, v := range env {
		v -= floor
		if v <= 0 {
			continue
		}
		total += v
		a := 2 * math.Pi * float64(t) / period
		for m := range re {
			s, c := math.Sincos(a * float64(m+1))
			re[m] += v * c
			im[m] += v * s
		}
	}
	if total <= 0 {
		return 0
	}
	best := 0.0
	for m := range re {
		best = math.Max(best, math.Hypot(re[m], im[m])/total)
	}
	return best
}

// tightness compares the onset strength found on the beats (within ~15 ms)
// with the strength of the segment's strongest onsets, as many of them as
// there are beats. On a grid that really follows the music the beats are
// among the strongest onsets and the ratio is near 1; when the pulse drifts
// around the grid the beats mostly miss and it drops.
func tightness(flux []float64, period, phase float64) float64 {
	const reach = 5
	var peaks []float64
	for i := reach; i < len(flux)-reach; i++ {
		v := flux[i]
		if v <= 0 {
			continue
		}
		isPeak := true
		for d := 1; d <= reach && isPeak; d++ {
			isPeak = v > flux[i-d] && v >= flux[i+d]
		}
		if isPeak {
			peaks = append(peaks, v)
		}
	}
	beats := int((float64(len(flux)) - phase) / period)
	if len(peaks) == 0 || beats < 1 {
		return 0
	}
	sort.Sort(sort.Reverse(sort.Float64Slice(peaks)))
	if len(peaks) > beats {
		peaks = peaks[:beats]
	}
	top := 0.0
	for _, v := range peaks {
		top += v
	}
	top /= float64(beats)
	if top <= 0 {
		return 0
	}
	return math.Min(1, beatStrength(flux, period, phase, reach)/top)
}

// beatStrength is the mean raw flux peak found within reach frames of each
// beat.
func beatStrength(flux []float64, period, phase float64, reach int) float64 {
	sum, n := 0.0, 0
	for t := phase; t < float64(len(flux)); t += period {
		c := int(math.Round(t))
		peak := 0.0
		for i := c - reach; i <= c+reach; i++ {
			if i >= 0 && i < len(flux) && flux[i] > peak {
				peak = flux[i]
			}
		}
		sum += peak
		n++
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

// Relation returns the playback-rate factor to apply to b so that its tempo
// lines up with a, and the beat relation that rate achieves: multiple is 1
// when the tempos meet beat for beat, 2 when b ends up at twice a's tempo
// (two beats of b per beat of a) and 0.5 for the opposite. Of the three
// relations it picks the one needing the smallest rate change. It returns
// (1, 0) when either analysis has no tempo.
func Relation(a, b Analysis) (rate, multiple float64) {
	if !(a.BPM > 0) || !(b.BPM > 0) {
		return 1, 0
	}
	rate, multiple = 1, 0
	best := math.Inf(1)
	for _, m := range [...]float64{1, 0.5, 2} {
		r := a.BPM * m / b.BPM
		if d := math.Abs(math.Log(r)); d < best {
			best, rate, multiple = d, r, m
		}
	}
	return rate, multiple
}

// Mixable reports whether the head of b can be beat-matched onto the tail of
// a: a is the analysis of the end of the outgoing track, b of the start of
// the incoming one. It is MixableAt(a, EdgeTail, b, EdgeHead, maxRate).
func Mixable(a, b Analysis, maxRate float64) (rate, multiple float64, ok bool) {
	return MixableAt(a, EdgeTail, b, EdgeHead, maxRate)
}

// MixableAt reports whether b can be beat-matched to a where edge aEdge of a
// meets edge bEdge of b.
//
// rate is the playback-rate factor to apply to b so its tempo matches a
// (1.03 means play b 3 % faster). multiple is the beat relation that rate
// achieves, as in Relation: 1, or 2 or 0.5 when the tempos meet an octave
// apart, so a 70 BPM track matches a 140 BPM one.
//
// maxRate is the largest acceptable rate change as a fraction of 1: 0.06
// accepts rates from 0.94 to 1.06. Zero or less means DefaultMaxRate. It is
// not a ratio: a value of 1 or more, or NaN, is rejected and ok is false.
//
// ok is false when the tempos are further apart than maxRate, and when either
// analysis is not ReliableAt its edge: an unreliable grid must not be matched
// against. rate and multiple are still the best candidate in those cases.
// With no tempo on either side the result is (1, 0, false).
func MixableAt(a Analysis, aEdge Edge, b Analysis, bEdge Edge, maxRate float64) (rate, multiple float64, ok bool) {
	rate, multiple = Relation(a, b)
	if multiple == 0 {
		return 1, 0, false
	}
	if math.IsNaN(maxRate) || maxRate >= 1 {
		return rate, multiple, false
	}
	if maxRate <= 0 {
		maxRate = DefaultMaxRate
	}
	if !a.ReliableAt(aEdge) || !b.ReliableAt(bEdge) {
		return rate, multiple, false
	}
	return rate, multiple, math.Abs(rate-1) <= maxRate+1e-12
}

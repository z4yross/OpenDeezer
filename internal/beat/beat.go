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
// The grid is constant-tempo by design. Music that drifts (live drummers,
// rubato) is supposed to come out with low confidence, because a transition
// cannot be beat-matched against a single rate there anyway.
package beat

import (
	"math"
	"sort"
)

const (
	// MinBPM and MaxBPM bound the tempo Analyze will report.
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
}

// Seconds converts a sample position of this analysis to seconds.
func (a Analysis) Seconds(samples float64) float64 {
	if a.SampleRate <= 0 {
		return 0
	}
	return samples / float64(a.SampleRate)
}

// Reliable reports whether the analysis is confident enough to act on.
func (a Analysis) Reliable() bool { return a.BPM > 0 && a.Confidence >= ReliableConfidence }

// Analyze estimates tempo and beats of interleaved float32 PCM in [-1,1].
// channels is the interleaving (1 or 2, more are averaged too). priorBPM is an
// optional hint, 0 for none: it only decides between the estimated tempo,
// its half and its double. It can therefore move the result by an octave but
// nowhere else; a hint the audio contradicts is ignored, as is one outside
// 30-300 BPM.
//
// Analyze never fails: input that is too short, silent or malformed returns
// an Analysis with Confidence 0.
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
	factor := int(math.Round(float64(sampleRate) / targetRate))
	if factor < 1 {
		factor = 1
	}
	mono := decimate(downmix(pcm, channels, scale), factor)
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
	return res
}

// grid is a beat grid in envelope frames plus the raw confidence parts.
type grid struct {
	period, phase                   float64
	salience, steadiness, agreement float64
	tightness, strength             float64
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

	p0 := bestLag
	g.period, g.phase = combFit(coarse, fine, p0*(1-searchSpan), p0*(1+searchSpan))
	if bpm := 60 * fps / g.period; bpm < MinBPM || bpm > MaxBPM {
		g.period = math.Min(math.Max(g.period, 60*fps/MaxBPM), 60*fps/MinBPM)
	}

	g.steadiness = steadiness(fine, g.period)
	g.strength = beatStrength(env.flux, g.period, g.phase, 2)
	g.tightness = tightness(env.flux, g.period, g.phase)

	// Agreement: fit each third alone and see if it lands on the same grid.
	agree := 0.0
	for i := 0; i < 3; i++ {
		lo, hi := i*n/3, (i+1)*n/3
		p, ph := combFit(coarse[lo:hi], fine[lo:hi], g.period*(1-searchSpan), g.period*(1+searchSpan))
		mid := float64(lo+hi) / 2
		local := float64(lo) + ph + math.Round((mid-float64(lo)-ph)/p)*p
		global := g.phase + math.Round((mid-g.phase)/g.period)*g.period
		off := math.Abs(local-global) / g.period
		off -= math.Floor(off)
		if off > 0.5 {
			off = 1 - off
		}
		dev := math.Abs(p/g.period - 1)
		agree += (1 - ramp(dev, 0.004, 0.02)) * (1 - ramp(off, 0.08, 0.25))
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
func combFit(coarse, fine []float64, pMin, pMax float64) (period, phase float64) {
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
	best = math.Inf(-1)
	p0, ph0 := period, phase
	for dp := -0.0015; dp <= 0.0015001; dp += 0.0001 {
		p := p0 * (1 + dp)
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

// Mixable reports whether b can be beat-matched to a, and the playback-rate
// factor to apply to b to do it (1.03 means play b 3 % faster). Tempos are
// compared at 1x, 0.5x and 2x, so a 70 BPM track matches a 140 BPM one.
//
// maxRate is the largest acceptable rate change as a fraction: 0.06 accepts
// rates within 6 % of 1. A value of 1 or more is read as the upper rate bound
// itself (1.06 means the same as 0.06), and 0 or less means DefaultMaxRate.
//
// ok is false when the tempos are further apart than that, and also when
// either analysis is below ReliableConfidence: an unreliable grid must not be
// matched against. rate is still the best candidate in that case.
func Mixable(a, b Analysis, maxRate float64) (rate float64, ok bool) {
	rate, multiple := Relation(a, b)
	if multiple == 0 {
		return 1, false
	}
	switch {
	case !(maxRate > 0):
		maxRate = DefaultMaxRate
	case maxRate >= 1:
		maxRate--
	}
	if !a.Reliable() || !b.Reliable() {
		return rate, false
	}
	return rate, math.Abs(rate-1) <= maxRate+1e-12
}

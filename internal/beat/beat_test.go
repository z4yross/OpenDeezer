package beat

import (
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
)

// phaseErrorMs is the signed distance, in milliseconds, from the reported
// beat grid to the true one (positive = reported late). It is taken modulo
// the shorter of the two periods, so a half- or double-time answer is still
// judged on whether its beats fall on true beats.
func phaseErrorMs(a Analysis, truePhase, truePeriod float64) float64 {
	p := math.Min(a.Period, truePeriod)
	d := math.Mod(a.Phase-truePhase, p)
	if d > p/2 {
		d -= p
	} else if d < -p/2 {
		d += p
	}
	return d / float64(a.SampleRate) * 1000
}

// within reports whether got is within tol (relative) of want.
func within(got, want, tol float64) bool { return math.Abs(got/want-1) <= tol }

// thin keeps every step-th element when the race detector is on, and all of
// them otherwise. The analysis is single-threaded arithmetic, and the
// detector (plus CI's coverage instrumentation) makes it about a hundred
// times slower, so the instrumented run only takes a spread of each table.
// A plain `go test` runs everything.
func thin[T any](xs []T, step int) []T {
	if !raceBuild {
		return xs
	}
	var out []T
	for i := 0; i < len(xs); i += step {
		out = append(out, xs[i])
	}
	return out
}

// aux is the length, in seconds, of the signals used by the tests that check
// plumbing rather than accuracy: sec normally, 12 under the race detector.
func aux(sec float64) float64 {
	if raceBuild {
		return 12
	}
	return sec
}

// parallel runs the calling subtest in parallel, except under the race
// detector: there the cases are slow enough that fanning them out would take
// every core of a CI runner for minutes and starve the timing-sensitive
// tests of other packages running alongside.
func parallel(t *testing.T) {
	if !raceBuild {
		t.Parallel()
	}
}

const (
	bpmTolerance   = 0.01 // 1 %
	phaseTolerance = 20.0 // ms
	segmentSeconds = 45.0
)

// syntheticTempos spans the range the task cares about and includes values
// that are not round numbers of envelope frames or of BPM.
var syntheticTempos = []float64{70, 77.3, 85, 92, 100, 103.7, 110, 120, 128, 133.3, 140, 150, 160, 174, 180}

type syntheticCase struct {
	name  string
	bpm   float64
	phase float64 // samples
	pcm   func() []float32
	// exact says the tempo must come out at the true octave. Bare clicks
	// have no other plausible reading. Drum loops carry a backbeat and
	// eighth-note hats, so outside 80-160 BPM the half or double tempo is an
	// equally valid pulse and only octave equivalence is required there.
	exact bool
}

func syntheticCases() []syntheticCase {
	var cases []syntheticCase
	for i, bpm := range syntheticTempos {
		period := 60 * testRate / bpm
		// A different phase for every case, spread over the whole beat.
		frac := math.Mod(0.137+0.618*float64(i), 1)
		mid := bpm >= 80 && bpm <= 160
		seed := int64(100 + i)
		add := func(kind string, f float64, exact bool, pcm func(phase float64) []float32) {
			ph := math.Mod(frac+f, 1) * period
			cases = append(cases, syntheticCase{fmt.Sprintf("%s %.1f", kind, bpm), bpm, ph, func() []float32 { return pcm(ph) }, exact})
		}
		add("click", 0, true, func(ph float64) []float32 { return clickTrack(segmentSeconds, bpm, ph) })
		add("drums", 0.21, mid, func(ph float64) []float32 { return drumLoop(segmentSeconds, bpm, ph, 0.5, 0, seed) })
		add("swing", 0.43, mid, func(ph float64) []float32 { return drumLoop(segmentSeconds, bpm, ph, 2.0/3, 0, seed+1000) })
		add("noisy", 0.67, mid, func(ph float64) []float32 { return drumLoop(segmentSeconds, bpm, ph, 0.58, 0.15, seed+2000) })
	}
	return cases
}

// TestSyntheticAccuracy is the headline measurement on signals with a known
// answer. Every case must be confident, land within 1 % of the true tempo or
// of its half/double, and put its beats within 20 ms of the true ones; cases
// marked exact must get the octave right too. The table is logged (-v).
func TestSyntheticAccuracy(t *testing.T) {
	cases := thin(syntheticCases(), 19) // 19 steps through all four kinds
	type result struct {
		row           string
		exact, octave bool
		phaseErr      float64
	}
	results := make([]result, len(cases))
	// The cases run in parallel; the group returns once all have finished.
	t.Run("cases", func(t *testing.T) {
		for i, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				parallel(t)
				a := Analyze(c.pcm(), 1, testRate, 0)
				if a.BPM <= 0 {
					t.Fatalf("no tempo")
				}
				isExact := within(a.BPM, c.bpm, bpmTolerance)
				isOctave := isExact || within(a.BPM, 2*c.bpm, bpmTolerance) || within(a.BPM, c.bpm/2, bpmTolerance)
				perr := phaseErrorMs(a, c.phase, 60*testRate/c.bpm)
				note := ""
				switch {
				case isExact:
				case isOctave:
					note = " octave"
				default:
					note = " WRONG"
				}
				results[i] = result{
					row: fmt.Sprintf("| %-12s | %8.2f | %8.3f | %+8.3f | %+8.2f | %.2f |%s\n",
						c.name, c.bpm, a.BPM, (a.BPM/c.bpm-1)*100, perr, a.Confidence, note),
					exact: isExact, octave: isOctave && !isExact, phaseErr: math.Abs(perr),
				}
				if !isOctave {
					t.Fatalf("tempo %.3f is not %.2f or an octave of it", a.BPM, c.bpm)
				}
				if c.exact && !isExact {
					t.Errorf("tempo %.3f, want %.2f at the true octave", a.BPM, c.bpm)
				}
				if math.Abs(perr) > phaseTolerance {
					t.Errorf("beats are %.1f ms off", perr)
				}
				if a.Confidence < 0.8 {
					t.Errorf("confidence %.2f on a steady pulse", a.Confidence)
				}
			})
		}
	})
	var sb strings.Builder
	fmt.Fprintf(&sb, "\n| %-12s | %8s | %8s | %8s | %8s | %4s |\n", "case", "expected", "got", "err %", "phase ms", "conf")
	exact, octave := 0, 0
	maxPhase := 0.0
	for _, r := range results {
		sb.WriteString(r.row)
		if r.exact {
			exact++
		}
		if r.octave {
			octave++
		}
		maxPhase = math.Max(maxPhase, r.phaseErr)
	}
	t.Log(sb.String())
	t.Logf("%d cases: %d exact, %d octave-equivalent, %d wrong; worst phase error %.2f ms",
		len(cases), exact, octave, len(cases)-exact-octave, maxPhase)
}

// TestAbstains checks the other half of the contract: no steady pulse, no
// confidence. The limit is well under ReliableConfidence so a near miss
// fails too.
func TestAbstains(t *testing.T) {
	cases := []struct {
		name string
		pcm  func() []float32
	}{
		{"white noise 1", func() []float32 { return whiteNoise(segmentSeconds, 11) }},
		{"white noise 2", func() []float32 { return whiteNoise(segmentSeconds, 12) }},
		{"white noise 3", func() []float32 { return whiteNoise(segmentSeconds, 13) }},
		{"pad 1", func() []float32 { return pad(segmentSeconds, 21) }},
		{"pad 2", func() []float32 { return pad(segmentSeconds, 22) }},
		{"accelerando 90-130", func() []float32 { return rubatoAccel(segmentSeconds, 90, 130) }},
		{"ritardando 140-100", func() []float32 { return rubatoAccel(segmentSeconds, 140, 100) }},
		{"jitter 20% a", func() []float32 { return rubatoJitter(segmentSeconds, 110, 0.2, 31) }},
		{"jitter 20% b", func() []float32 { return rubatoJitter(segmentSeconds, 84, 0.2, 32) }},
		{"jitter 12%", func() []float32 { return rubatoJitter(segmentSeconds, 126, 0.12, 33) }},
		{"wobble 8%/9s", func() []float32 { return rubatoWobble(segmentSeconds, 120, 0.08, 9) }},
		{"wobble 6%/14s", func() []float32 { return rubatoWobble(segmentSeconds, 96, 0.06, 14) }},
	}
	cases = thin(cases, 7) // one noise, one jitter
	rows := make([]string, len(cases))
	t.Run("cases", func(t *testing.T) {
		for i, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				parallel(t)
				a := Analyze(c.pcm(), 1, testRate, 0)
				rows[i] = fmt.Sprintf("| %-20s | %8.2f | %.2f |\n", c.name, a.BPM, a.Confidence)
				if a.Confidence >= 0.3 {
					t.Errorf("confidence %.2f (tempo %.1f), want it to abstain", a.Confidence, a.BPM)
				}
				if a.Reliable() {
					t.Errorf("reported as reliable")
				}
			})
		}
	})
	t.Logf("\n| %-20s | %8s | %4s |\n%s", "case", "got", "conf", strings.Join(rows, ""))
}

func TestDegenerateInput(t *testing.T) {
	silence := make([]float32, int(aux(30))*testRate)
	short := clickTrack(MinSeconds-1, 120, 0)
	nan := clickTrack(aux(20), 120, 0)
	for i := range nan {
		if i%7 == 0 {
			nan[i] = float32(math.NaN())
		}
		if i%11 == 0 {
			nan[i] = float32(math.Inf(1))
		}
	}
	dc := make([]float32, int(aux(30))*testRate)
	for i := range dc {
		dc[i] = 0.5
	}
	cases := []struct {
		name           string
		pcm            []float32
		channels, rate int
	}{
		{"nil", nil, 2, testRate},
		{"silence", silence, 1, testRate},
		{"dc", dc, 1, testRate},
		{"too short", short, 1, testRate},
		{"zero channels", silence, 0, testRate},
		{"negative channels", silence, -2, testRate},
		{"zero rate", silence, 1, 0},
		{"odd length stereo", silence[:len(silence)-1], 2, testRate},
	}
	for _, c := range cases {
		a := Analyze(c.pcm, c.channels, c.rate, 0)
		if a.Confidence != 0 || a.Reliable() {
			t.Errorf("%s: confidence %.2f, want 0", c.name, a.Confidence)
		}
		if a.SampleRate != c.rate {
			t.Errorf("%s: SampleRate %d, want %d", c.name, a.SampleRate, c.rate)
		}
	}
	// Garbage samples must not panic or produce NaN.
	a := Analyze(nan, 1, testRate, math.NaN())
	if math.IsNaN(a.BPM) || math.IsNaN(a.Confidence) || a.Confidence < 0 || a.Confidence > 1 {
		t.Errorf("NaN input: got BPM %v confidence %v", a.BPM, a.Confidence)
	}
}

// TestInputRange: float input must be in [-1,1]. A few overshoots are
// clamped and tolerated; a buffer that is mostly out of range (int16-scale
// floats are the likely mistake) is refused instead of analysed.
func TestInputRange(t *testing.T) {
	out, bad := downmix([]float32{0.5, -9, 9, float32(math.NaN()), float32(math.Inf(-1)), 3.5}, 1, 1)
	if want := []float32{0.5, -sampleLimit, sampleLimit, 0, -sampleLimit, 3.5}; !reflect.DeepEqual(out, want) || bad != 4 {
		t.Errorf("downmix = %v with %d bad, want %v with 4", out, bad, want)
	}
	pcm := drumLoop(aux(30), 120, 4000, 0.5, 0, 8)
	ref := Analyze(pcm, 1, testRate, 0)
	if !ref.Reliable() {
		t.Fatalf("reference confidence %.2f", ref.Confidence)
	}
	spiky := append([]float32(nil), pcm...)
	for i := 0; i < len(spiky); i += 400 { // 0.25 % of the samples
		spiky[i] = 50
	}
	if a := Analyze(spiky, 1, testRate, 0); a.BPM == 0 {
		t.Error("a few out-of-range samples must not stop the analysis")
	}
	scaled := make([]float32, len(pcm))
	for i, v := range pcm {
		scaled[i] = v * 32768
	}
	if a := Analyze(scaled, 1, testRate, 0); a.Confidence != 0 || a.BPM != 0 {
		t.Errorf("int16-scale floats: %.2f BPM, confidence %.2f; want a refusal", a.BPM, a.Confidence)
	}
	if a := AnalyzeInt16(toInt16(pcm), 1, testRate, 0); !a.Reliable() || !within(a.BPM, ref.BPM, 1e-3) {
		t.Errorf("the same audio as int16: %.2f BPM, confidence %.2f", a.BPM, a.Confidence)
	}
}

// TestMaxSeconds: input past MaxSeconds is ignored, so the result is the
// same as for the first MaxSeconds alone and no beat is reported beyond it.
func TestMaxSeconds(t *testing.T) {
	if raceBuild {
		t.Skip("two 90 s analyses are too slow under the race detector")
	}
	long := drumLoop(MaxSeconds+40, 110, 2500, 0.5, 0.05, 12)
	limit := int(MaxSeconds * testRate)
	// Make the part past the limit different, so reading it would show.
	for i := limit; i < len(long); i++ {
		long[i] = 0
	}
	a, b := Analyze(long, 1, testRate, 0), Analyze(long[:limit], 1, testRate, 0)
	if !reflect.DeepEqual(a, b) {
		t.Errorf("long input: %.3f BPM conf %.2f, first %v s alone: %.3f BPM conf %.2f", a.BPM, a.Confidence, MaxSeconds, b.BPM, b.Confidence)
	}
	if !a.Reliable() || len(a.Beats) == 0 || a.Beats[len(a.Beats)-1] >= limit {
		t.Errorf("confidence %.2f, last beat %v, limit %d", a.Confidence, a.Beats[max(0, len(a.Beats)-1):], limit)
	}
}

// TestBeatGrid checks the shape of the result the player will consume.
func TestBeatGrid(t *testing.T) {
	const bpm = 123.4
	period := 60 * testRate / bpm
	phase := 0.8 * period
	pcm := drumLoop(aux(segmentSeconds), bpm, phase, 0.5, 0.05, 7)
	a := Analyze(pcm, 1, testRate, 0)
	if !a.Reliable() {
		t.Fatalf("confidence %.2f", a.Confidence)
	}
	if !within(a.Period, period, bpmTolerance) || !within(a.BPM*a.Period, 60*testRate, 1e-9) {
		t.Errorf("Period %.2f / BPM %.3f inconsistent with %.2f samples per beat", a.Period, a.BPM, period)
	}
	if a.FirstBeat < 0 || float64(a.FirstBeat) >= a.Period {
		t.Errorf("FirstBeat %d outside [0, %.1f)", a.FirstBeat, a.Period)
	}
	if len(a.Beats) == 0 || a.Beats[0] != a.FirstBeat {
		t.Fatalf("Beats[0] != FirstBeat (%v...)", a.Beats[:min(3, len(a.Beats))])
	}
	want := int(math.Floor((float64(len(pcm))-a.Phase)/a.Period)) + 1
	if d := len(a.Beats) - want; d < -1 || d > 0 {
		t.Errorf("%d beats, want about %d", len(a.Beats), want)
	}
	for i, b := range a.Beats {
		if b < 0 || b >= len(pcm) {
			t.Fatalf("beat %d at %d is outside the segment", i, b)
		}
		if i > 0 {
			if gap := float64(b - a.Beats[i-1]); math.Abs(gap-a.Period) > 1 {
				t.Fatalf("beat %d: gap %.0f, period %.2f", i, gap, a.Period)
			}
		}
		// Every reported beat, not just the first, must sit on a real kick.
		k := math.Round((float64(b) - phase) / period)
		if off := math.Abs(float64(b)-(phase+k*period)) / testRate * 1000; off > phaseTolerance {
			t.Fatalf("beat %d is %.1f ms from the nearest kick", i, off)
		}
	}
	if got := a.Seconds(float64(testRate)); got != 1 {
		t.Errorf("Seconds(rate) = %v", got)
	}
}

// TestInputFormats: the same audio as mono float, stereo float and stereo
// s16 must give the same grid.
func TestInputFormats(t *testing.T) {
	mono := drumLoop(aux(30), 118, 9000, 0.5, 0.02, 3)
	ref := Analyze(mono, 1, testRate, 0)
	if !ref.Reliable() {
		t.Fatalf("reference confidence %.2f", ref.Confidence)
	}
	st := Analyze(stereo(mono), 2, testRate, 0)
	if st.BPM != ref.BPM || st.FirstBeat != ref.FirstBeat || len(st.Beats) != len(ref.Beats) {
		t.Errorf("stereo differs: %.4f/%d vs %.4f/%d", st.BPM, st.FirstBeat, ref.BPM, ref.FirstBeat)
	}
	i16 := AnalyzeInt16(toInt16(stereo(mono)), 2, testRate, 0)
	if !within(i16.BPM, ref.BPM, 1e-3) || math.Abs(float64(i16.FirstBeat-ref.FirstBeat)) > testRate/1000 {
		t.Errorf("int16 differs: %.4f/%d vs %.4f/%d", i16.BPM, i16.FirstBeat, ref.BPM, ref.FirstBeat)
	}
	if !i16.Reliable() {
		t.Errorf("int16 confidence %.2f", i16.Confidence)
	}
	// Out-of-phase stereo cancels to silence in the downmix; that must be an
	// abstention, not a crash.
	anti := stereo(mono)
	for i := 1; i < len(anti); i += 2 {
		anti[i] = -anti[i]
	}
	if a := Analyze(anti, 2, testRate, 0); a.Confidence != 0 {
		t.Errorf("cancelled stereo: confidence %.2f", a.Confidence)
	}
}

// TestSampleRates runs a click track at rates other than 44.1 kHz. Positions
// are in the input's own samples, so the expected phase scales with the rate.
func TestSampleRates(t *testing.T) {
	for _, rate := range thin([]int{48000, 8000, 22050, 32000, 96000}, 5) {
		const bpm = 132.0
		seconds := aux(30)
		period := 60 * float64(rate) / bpm
		phase := 0.3 * period
		buf := make([]float32, int(seconds*float64(rate)))
		for t0 := phase; t0 < float64(len(buf)); t0 += period {
			at := int(math.Round(t0))
			for i := 0; i < rate*6/1000 && at+i < len(buf); i++ {
				x := float64(i) / float64(rate)
				buf[at+i] += float32(0.8 * math.Exp(-x*600) * math.Sin(2*math.Pi*1000*x))
			}
		}
		a := Analyze(buf, 1, rate, 0)
		if a.SampleRate != rate || !within(a.BPM, bpm, bpmTolerance) || !a.Reliable() {
			t.Errorf("%d Hz: BPM %.3f confidence %.2f", rate, a.BPM, a.Confidence)
			continue
		}
		if perr := phaseErrorMs(a, phase, period); math.Abs(perr) > phaseTolerance {
			t.Errorf("%d Hz: beats %.1f ms off", rate, perr)
		}
	}
}

// TestPrior: the caller's BPM picks the octave, and loses against audio that
// contradicts it.
func TestPrior(t *testing.T) {
	loop := func(bpm float64) []float32 { return drumLoop(aux(30), bpm, 5000, 0.5, 0, 5) }
	cases := []struct {
		name  string
		pcm   []float32
		prior float64
		want  float64
	}{
		{"fast loop, true prior", loop(174), 174, 174},
		{"fast loop, half-time prior", loop(174), 87, 87},
		{"fast loop, rough prior", loop(174), 170, 174},
		{"slow loop, true prior", loop(70), 70, 70},
		{"slow loop, double-time prior", loop(70), 140, 140},
		{"click, half-time prior", clickTrack(aux(30), 120, 0), 60, 60},
		{"click, unrelated prior", clickTrack(aux(30), 128, 0), 100, 128},
		{"loop, unrelated prior", loop(128), 100, 128},
		{"prior below range", loop(120), 5, 120},
		{"prior above range", loop(120), 5000, 120},
	}
	for _, c := range thin(cases, 4) {
		a := Analyze(c.pcm, 1, testRate, c.prior)
		ok := within(a.BPM, c.want, bpmTolerance)
		if strings.Contains(c.name, "range") {
			ok = ok || within(a.BPM, c.want*2, bpmTolerance) || within(a.BPM, c.want/2, bpmTolerance)
		}
		if !ok || !a.Reliable() {
			t.Errorf("%s: prior %.0f gave %.2f (confidence %.2f), want %.0f", c.name, c.prior, a.BPM, a.Confidence, c.want)
		}
	}
}

func TestDeterministic(t *testing.T) {
	pcm := drumLoop(aux(20), 97, 1234, 0.6, 0.1, 9)
	a, b := Analyze(pcm, 1, testRate, 0), Analyze(pcm, 1, testRate, 0)
	if !reflect.DeepEqual(a, b) {
		t.Errorf("two runs differ:\n%+v\n%+v", a, b)
	}
}

// steadyAnalysis is a hand-built analysis that is reliable at both edges.
func steadyAnalysis(bpm, conf float64) Analysis {
	return Analysis{
		SampleRate: testRate, BPM: bpm, Confidence: conf,
		Thirds: [3]float64{1, 1, 1}, EdgeTightness: [2]float64{1, 1},
	}
}

func TestMixable(t *testing.T) {
	an := steadyAnalysis
	cases := []struct {
		name     string
		a, b     Analysis
		maxRate  float64
		wantRate float64
		wantMult float64
		wantOK   bool
	}{
		{"same tempo", an(120, 1), an(120, 1), 0.06, 1, 1, true},
		{"b slower", an(126, 1), an(120, 1), 0.06, 1.05, 1, true},
		{"b faster", an(120, 1), an(126, 1), 0.06, 120.0 / 126, 1, true},
		{"too far", an(120, 1), an(100, 1), 0.06, 1.2, 1, false},
		{"at the limit", an(106, 1), an(100, 1), 0.06, 1.06, 1, true},
		{"just over the limit", an(106.2, 1), an(100, 1), 0.06, 1.062, 1, false},
		{"b at double time", an(70, 1), an(141, 1), 0.06, 140.0 / 141, 2, true},
		{"b at half time", an(174, 1), an(86, 1), 0.06, 87.0 / 86, 0.5, true},
		{"three against two is not mixable", an(120, 1), an(180, 1), 0.06, 240.0 / 180, 2, false},
		{"zero limit means default", an(125, 1), an(120, 1), 0, 125.0 / 120, 1, true},
		{"negative limit means default", an(125, 1), an(120, 1), -1, 125.0 / 120, 1, true},
		{"default limit exceeded", an(130, 1), an(120, 1), 0, 130.0 / 120, 1, false},
		{"tiny limit", an(120.5, 1), an(120, 1), 0.001, 120.5 / 120, 1, false},
		{"limit just under 1", an(200, 1), an(110, 1), 0.999, 100.0 / 110, 0.5, true},
		{"limit of exactly 1 is rejected", an(120, 1), an(120, 1), 1, 1, 1, false},
		{"limit given as a ratio is rejected", an(125, 1), an(120, 1), 1.06, 125.0 / 120, 1, false},
		{"NaN limit is rejected", an(120, 1), an(120, 1), math.NaN(), 1, 1, false},
		{"infinite limit is rejected", an(120, 1), an(120, 1), math.Inf(1), 1, 1, false},
		{"a unreliable", an(120, 0.2), an(120, 1), 0.06, 1, 1, false},
		{"b unreliable", an(120, 1), an(120, 0.49), 0.06, 1, 1, false},
		{"threshold confidence", an(120, ReliableConfidence), an(120, ReliableConfidence), 0.06, 1, 1, true},
	}
	for _, c := range cases {
		rate, mult, ok := Mixable(c.a, c.b, c.maxRate)
		if ok != c.wantOK || math.Abs(rate-c.wantRate) > 1e-9 || mult != c.wantMult {
			t.Errorf("%s: Mixable = %.4f, x%v, %v; want %.4f, x%v, %v", c.name, rate, mult, ok, c.wantRate, c.wantMult, c.wantOK)
		}
		if r2, m2 := Relation(c.a, c.b); r2 != rate || m2 != mult {
			t.Errorf("%s: Relation = %.4f x%v, Mixable said %.4f x%v", c.name, r2, m2, rate, mult)
		}
		// Applying the rate must actually line the tempos up.
		if got := c.b.BPM * rate; !within(got, c.a.BPM*mult, 1e-9) {
			t.Errorf("%s: b at rate %.4f is %.3f BPM, want %.3f", c.name, rate, got, c.a.BPM*mult)
		}
	}
	for _, c := range []struct{ a, b Analysis }{{an(0, 1), an(120, 1)}, {an(120, 1), an(0, 1)}, {Analysis{}, Analysis{}}, {an(math.NaN(), 1), an(120, 1)}} {
		if rate, mult, ok := Mixable(c.a, c.b, 0.06); ok || rate != 1 || mult != 0 {
			t.Errorf("Mixable(%v BPM, %v BPM) = %v, x%v, %v; want 1, x0, false", c.a.BPM, c.b.BPM, rate, mult, ok)
		}
	}
}

// TestMixableEdges: Mixable looks at the tail of a and the head of b, and
// MixableAt at whichever edges it is told.
func TestMixableEdges(t *testing.T) {
	good := steadyAnalysis(120, 1)
	badTail, badHead := good, good
	badTail.EdgeError[EdgeTail] = 2 * EdgeTolerance
	badHead.Thirds[0] = 0.5
	loose := good
	loose.EdgeTightness[EdgeHead] = 0.1
	if !good.ReliableAt(EdgeHead) || !good.ReliableAt(EdgeTail) || good.ReliableAt(Edge(7)) || good.ReliableAt(Edge(-1)) {
		t.Fatal("ReliableAt on a steady analysis")
	}
	if badTail.ReliableAt(EdgeTail) || !badTail.ReliableAt(EdgeHead) || !badTail.Reliable() {
		t.Error("a bad tail must only fail the tail edge")
	}
	if badHead.ReliableAt(EdgeHead) || !badHead.ReliableAt(EdgeTail) || loose.ReliableAt(EdgeHead) {
		t.Error("a bad head must only fail the head edge")
	}
	check := func(name string, ok, want bool) {
		if ok != want {
			t.Errorf("%s: ok = %v, want %v", name, ok, want)
		}
	}
	_, _, ok := Mixable(badTail, good, 0.06)
	check("outgoing track with a bad tail", ok, false)
	_, _, ok = Mixable(good, badTail, 0.06)
	check("incoming track with a bad tail", ok, true)
	_, _, ok = Mixable(good, badHead, 0.06)
	check("incoming track with a bad head", ok, false)
	_, _, ok = Mixable(badHead, good, 0.06)
	check("outgoing track with a bad head", ok, true)
	_, _, ok = MixableAt(badTail, EdgeHead, badHead, EdgeTail, 0.06)
	check("MixableAt on the good edges", ok, true)
	_, _, ok = MixableAt(badTail, EdgeTail, badHead, EdgeTail, 0.06)
	check("MixableAt on a bad edge", ok, false)
}

// worstBeatError is the largest distance, in ms, from a reported beat inside
// [from, to) seconds to the nearest true click.
func worstBeatError(a Analysis, clicks []float64, from, to float64) float64 {
	worst := 0.0
	for _, b := range a.Beats {
		sec := float64(b) / testRate
		if sec < from || sec >= to {
			continue
		}
		near := math.Inf(1)
		for _, c := range clicks {
			near = math.Min(near, math.Abs(float64(b)-c))
		}
		worst = math.Max(worst, near/testRate*1000)
	}
	return worst
}

// TestEdgeReliability: a segment that is steady on average but goes wrong
// near one end must not be reported reliable at that end, because that is
// where a transition places its beats. Wherever an edge is reported reliable,
// the beats next to it are checked against the true clicks.
func TestEdgeReliability(t *testing.T) {
	const seconds = segmentSeconds
	steady := func(float64) (float64, float64) { return 120, 0 }
	lastThird := func(bpm, shift float64) func(float64) (float64, float64) {
		return func(sec float64) (float64, float64) {
			if sec >= 2*seconds/3 {
				return bpm, shift
			}
			return 120, 0
		}
	}
	firstThird := func(bpm, shift float64) func(float64) (float64, float64) {
		return func(sec float64) (float64, float64) {
			if sec < seconds/3 {
				return bpm, shift
			}
			return 120, 0
		}
	}
	drift := func(by float64) func(float64) (float64, float64) {
		return func(sec float64) (float64, float64) { return 120 * (1 + by*sec/seconds), 0 }
	}
	type want int
	const (
		good   want = iota // reliable at this edge
		bad                // must not be reliable at this edge
		either             // whatever it says must be true
	)
	cases := []struct {
		name       string
		tempo      func(float64) (float64, float64)
		head, tail want
		oneBad     bool // at least one edge must be refused
	}{
		{"steady", steady, good, good, false},
		{"126 BPM in the last third", lastThird(126, 0), good, bad, true},
		{"126 BPM in the first third", firstThird(126, 0), bad, good, true},
		{"half-beat shift in the last third", lastThird(120, 0.5), good, bad, true},
		{"quarter-beat shift in the last third", lastThird(120, 0.25), good, bad, true},
		{"half-beat shift in the first third", firstThird(120, 0.5), bad, good, true},
		{"quarter-beat shift in the first third", firstThird(120, 0.25), bad, good, true},
		{"1 % drift", drift(0.01), either, either, true},
		{"1.5 % drift", drift(0.015), either, either, true},
		{"0.1 % drift", drift(0.001), good, good, false},
	}
	for _, c := range thin(cases, 3) {
		pcm, clicks := variedClicks(seconds, c.tempo)
		a := Analyze(pcm, 1, testRate, 0)
		head, tail := a.ReliableAt(EdgeHead), a.ReliableAt(EdgeTail)
		t.Logf("%-38s %.2f BPM conf %.2f thirds %.2f edge error %.0f/%.0f ms tightness %.2f/%.2f head %v tail %v",
			c.name, a.BPM, a.Confidence, a.Thirds, a.EdgeError[EdgeHead]*1000, a.EdgeError[EdgeTail]*1000,
			a.EdgeTightness[EdgeHead], a.EdgeTightness[EdgeTail], head, tail)
		for _, e := range []struct {
			name     string
			got      bool
			want     want
			from, to float64
		}{{"head", head, c.head, 0, 8}, {"tail", tail, c.tail, seconds - 8, seconds}} {
			if e.want == good && !e.got {
				t.Errorf("%s: %s should be reliable", c.name, e.name)
			}
			if e.want == bad && e.got {
				t.Errorf("%s: %s reported reliable", c.name, e.name)
			}
			// The claim itself: a reliable edge has its beats on the clicks.
			if e.got {
				if worst := worstBeatError(a, clicks, e.from, e.to); worst > 1000*EdgeTolerance+10 {
					t.Errorf("%s: %s reported reliable but a beat there is %.0f ms off", c.name, e.name, worst)
				}
			}
		}
		if c.oneBad {
			if head && tail {
				t.Errorf("%s: reliable at both edges", c.name)
			}
			if _, _, ok := Mixable(a, a, 0.06); ok {
				t.Errorf("%s: mixable with itself although an edge is unreliable", c.name)
			}
		}
	}
}

// TestMixableEndToEnd analyses generated segments and checks the rate
// Mixable proposes against the tempos they were generated at.
func TestMixableEndToEnd(t *testing.T) {
	a := Analyze(drumLoop(aux(30), 124, 3000, 0.5, 0.05, 41), 1, testRate, 0)
	b := Analyze(drumLoop(aux(30), 128, 7000, 0.5, 0.05, 42), 1, testRate, 0)
	c := Analyze(drumLoop(aux(30), 100, 7000, 0.5, 0.05, 43), 1, testRate, 0)
	n := Analyze(whiteNoise(aux(30), 44), 1, testRate, 0)
	if rate, mult, ok := Mixable(a, b, 0.06); !ok || mult != 1 || !within(rate, 124.0/128, 0.002) {
		t.Errorf("124 <- 128: rate %.4f x%v ok %v", rate, mult, ok)
	}
	if _, _, ok := Mixable(a, c, 0.06); ok {
		t.Error("124 <- 100 reported mixable at 6 %")
	}
	if _, _, ok := Mixable(a, n, 0.06); ok {
		t.Error("noise reported mixable")
	}
}

func TestFFTMatchesDFT(t *testing.T) {
	const n = 64
	rng := newRand(1)
	re, im := make([]float64, n), make([]float64, n)
	for i := range re {
		re[i], im[i] = rng.Float64()-0.5, rng.Float64()-0.5
	}
	wantRe, wantIm := make([]float64, n), make([]float64, n)
	for k := 0; k < n; k++ {
		for j := 0; j < n; j++ {
			s, c := math.Sincos(-2 * math.Pi * float64(k*j) / n)
			wantRe[k] += re[j]*c - im[j]*s
			wantIm[k] += re[j]*s + im[j]*c
		}
	}
	newFFT(n).transform(re, im)
	for k := 0; k < n; k++ {
		if math.Abs(re[k]-wantRe[k]) > 1e-9 || math.Abs(im[k]-wantIm[k]) > 1e-9 {
			t.Fatalf("bin %d: got %v%+vi, want %v%+vi", k, re[k], im[k], wantRe[k], wantIm[k])
		}
	}
}

func TestAutocorr(t *testing.T) {
	// A pulse every 25 samples: lag 25 and 50 correlate fully, lag 12 not.
	x := make([]float64, 1000)
	for i := 0; i < len(x); i += 25 {
		x[i] = 1
	}
	acf := autocorr(x, 60)
	if math.Abs(acf[0]-1) > 1e-9 || math.Abs(acf[25]-1) > 0.03 || math.Abs(acf[50]-1) > 0.03 {
		t.Errorf("acf[0,25,50] = %.3f %.3f %.3f, want ~1", acf[0], acf[25], acf[50])
	}
	if acf[12] > 0 {
		t.Errorf("acf[12] = %.3f, want negative", acf[12])
	}
	for _, v := range autocorr(make([]float64, 100), 10) {
		if v != 0 {
			t.Fatal("autocorrelation of a flat signal must be zero")
		}
	}
}

// TestDecimateKeepsTiming: an impulse must stay where it was after
// decimation, since beat positions are mapped back by plain multiplication.
func TestDecimateKeepsTiming(t *testing.T) {
	x := make([]float32, 4000)
	x[2000] = 1
	y := decimate(x, 4)
	peak := 0
	for i, v := range y {
		if v > y[peak] {
			peak = i
		}
	}
	if peak != 500 {
		t.Errorf("impulse at 2000 came out at %d*4", peak)
	}
	if len(decimate(x, 1)) != len(x) {
		t.Error("factor 1 must be a no-op")
	}
}

// BenchmarkAnalyze45s analyses 45 s of 44.1 kHz stereo, the size of segment
// the player is expected to hand over.
func BenchmarkAnalyze45s(b *testing.B) {
	pcm := stereo(drumLoop(segmentSeconds, 126, 4000, 0.5, 0.1, 1))
	b.SetBytes(int64(len(pcm) * 4))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if a := Analyze(pcm, 2, testRate, 0); !a.Reliable() {
			b.Fatalf("confidence %.2f", a.Confidence)
		}
	}
	b.ReportMetric(segmentSeconds/(b.Elapsed().Seconds()/float64(b.N)), "x_realtime")
}

func BenchmarkAnalyzeInt16_45s(b *testing.B) {
	pcm := toInt16(stereo(drumLoop(segmentSeconds, 126, 4000, 0.5, 0.1, 1)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		AnalyzeInt16(pcm, 2, testRate, 0)
	}
	b.ReportMetric(segmentSeconds/(b.Elapsed().Seconds()/float64(b.N)), "x_realtime")
}

// TestPhaseStaysInsideTheFirstBeat: Phase and FirstBeat are in [0, Period)
// also when a beat sits on the very first sample or just before the end of
// the first period, where the raw fit (onset a little ahead of the click,
// plus the latency correction) can land on either side of zero. Callers place
// positions from Phase and must never get one before the segment.
func TestPhaseStaysInsideTheFirstBeat(t *testing.T) {
	const bpm = 120.0
	period := 60 * testRate / bpm
	for _, phase := range []float64{0, 1, 40, period - 40, period - 1} {
		a := Analyze(clickTrack(20, bpm, phase), 1, testRate, 0)
		if !a.Reliable() {
			t.Fatalf("phase %.0f: not reliable (confidence %.2f)", phase, a.Confidence)
		}
		if a.Phase < 0 || a.Phase >= a.Period || a.FirstBeat < 0 || float64(a.FirstBeat) >= a.Period {
			t.Errorf("phase %.0f: Phase %.2f, FirstBeat %d, Period %.2f: outside [0, Period)", phase, a.Phase, a.FirstBeat, a.Period)
		}
		for _, b := range a.Beats {
			if b < 0 {
				t.Errorf("phase %.0f: beat at %d", phase, b)
			}
		}
	}
}

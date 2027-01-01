package audio

import (
	"bytes"
	"io"
	"math"
	"testing"
)

// counterPCM renders frames whose samples spell their own index: left is
// idx%counterMod-10000, right is base+idx/counterMod. Played back untouched,
// every frame says exactly which source frame it is.
const counterMod = 20011

func counterPCM(frames int, base int16) []byte {
	b := make([]byte, frames*frameBytes)
	s := pcm16(b)
	for i := 0; i < frames; i++ {
		s[2*i] = int16(i%counterMod - 10000)
		s[2*i+1] = base + int16(i/counterMod)
	}
	return b
}

// counterIdx decodes the source frame index of frame f in b.
func counterIdx(b []byte, f int, base int16) int64 {
	s := pcm16(b[f*frameBytes : (f+1)*frameBytes])
	return int64(s[1]-base)*counterMod + int64(s[0]) + 10000
}

func readAll(t *testing.T, r io.Reader, chunk int) []byte {
	t.Helper()
	var out []byte
	buf := make([]byte, chunk)
	for {
		n, err := r.Read(buf)
		out = append(out, buf[:n]...)
		if err != nil {
			return out
		}
		if n == 0 {
			t.Fatal("read made no progress")
		}
	}
}

// TestRateStagePassthrough: with no schedule the stage returns the decoder's
// bytes untouched, before and after a seek.
func TestRateStagePassthrough(t *testing.T) {
	src := counterPCM(50000, 0)
	rs := newRateStream(&memPCM{buf: src})
	if got := readAll(t, rs, 4099); !bytes.Equal(got, src) {
		t.Fatal("pass-through altered the PCM")
	}
	if _, err := rs.Seek(1234*frameBytes, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, rs, 777); !bytes.Equal(got, src[1234*frameBytes:]) {
		t.Fatal("pass-through after seek altered the PCM")
	}
}

// TestRateSchedShape checks the schedule arithmetic: the episode ends on a
// whole source frame, the position never goes backwards, the per-frame step
// stays inside the rate range and changes by tiny amounts only (no jump at
// the hold/ramp joint or at the end).
func TestRateSchedShape(t *testing.T) {
	cases := []struct {
		rate       float64
		hold, ramp int64
	}{
		{1.06, 5000, 8000}, {0.94, 5000, 8000}, {1.03, 44100, 0}, {0.97, 0, 30000},
		{1.0123, 12345, 6789}, {0.952381, 176400, 88200}, {1.06, 1, 1},
	}
	for _, c := range cases {
		sc, err := newRateSched(777, c.rate, c.hold, c.ramp)
		if err != nil {
			t.Fatal(err)
		}
		if end := sc.pos(sc.total); end&(rateOne-1) != 0 || end>>rateFracBits != sc.endSrc {
			t.Fatalf("%+v: episode ends at %d/2^32, not on a whole frame", c, end)
		}
		one := float64(rateOne)
		lo := int64(one * (1 - MaxRateDeviation - 1e-4))
		hi := int64(one * (1 + MaxRateDeviation + 1e-4))
		// Largest honest change of the step between neighbouring frames: the
		// ramp's slope, plus rounding.
		maxJerk := int64(4)
		if c.ramp > 0 {
			maxJerk += int64(math.Abs(1-c.rate)*float64(rateOne)) / c.ramp
		}
		prev, prevStep := sc.pos(0), int64(-1)
		for k := int64(1); k <= sc.total; k++ {
			p := sc.pos(k)
			step := p - prev
			if step < lo || step > hi {
				t.Fatalf("%+v: step %d at frame %d outside the rate range", c, step, k)
			}
			if prevStep >= 0 && k != c.hold+1 && abs64(step-prevStep) > maxJerk {
				t.Fatalf("%+v: step jumps by %d at frame %d (max %d)", c, step-prevStep, k, maxJerk)
			}
			prev, prevStep = p, step
		}
		// The last step of a ramp is 1.0, give or take the end correction
		// (at most half a frame spread over the whole episode).
		if c.ramp > 1 {
			if d := abs64(prevStep - rateOne); d > maxJerk+rateOne/2/sc.total+2 {
				t.Fatalf("%+v: ramp ends %d/2^32 away from rate 1.0", c, d)
			}
		}
		if got := sc.srcFrame(sc.total + 100); got != 777+sc.endSrc+100 {
			t.Fatalf("%+v: srcFrame after the episode = %d", c, got)
		}
	}
	for _, bad := range []float64{0.93, 1.07, math.NaN(), 0, -1} {
		if _, err := newRateSched(0, bad, 100, 100); err == nil {
			t.Fatalf("rate %v accepted", bad)
		}
	}
	if sc, _ := newRateSched(5, 1.0, 100, 100); sc.total != 0 || sc.srcFrame(40) != 45 {
		t.Fatal("unity rate must be a plain offset")
	}
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// TestRateStageMappingExact plays a self-describing signal through an
// episode. Inside it every output frame must sit where the schedule says
// (within a frame: the signal is a ramp, so its value is its position); after
// it the output is the source, bit for bit, from the frame srcFrame predicts.
func TestRateStageMappingExact(t *testing.T) {
	const frames = 200000
	src := counterPCM(frames, 0)
	for _, c := range []struct {
		start      int64
		rate       float64
		hold, ramp int64
	}{
		{12345, 1.05, 20000, 30000}, {3, 0.94, 15000, 15000}, {50000, 1.06, 30000, 0},
		{2000000 % frames, 0.97, 0, 40000}, {900, 1.0, 5000, 5000},
	} {
		sc, err := newRateSched(c.start, c.rate, c.hold, c.ramp)
		if err != nil {
			t.Fatal(err)
		}
		rs := newRateStream(&memPCM{buf: src})
		if err := rs.arm(sc); err != nil {
			t.Fatal(err)
		}
		out := readAll(t, rs, 4096)
		n := int64(len(out) / frameBytes)
		if n <= sc.total+1000 {
			t.Fatalf("%+v: only %d frames out", c, n)
		}
		o := pcm16(out)
		for k := int64(0); k < sc.total; k++ {
			x := float64(c.start) + float64(sc.pos(k))/float64(rateOne)
			saw := math.Mod(x, counterMod)
			if saw < 40 || saw > counterMod-40 {
				continue // the sawtooth's own jump rings in any interpolator
			}
			if d := math.Abs(float64(o[2*k]) - (saw - 10000)); d > 1 {
				t.Fatalf("%+v: output frame %d is %.2f frames off its scheduled position", c, k, d)
			}
		}
		// After the episode: exact source frames, in order, to the end.
		want := src[sc.srcFrame(sc.total)*frameBytes:]
		if got := out[sc.total*frameBytes:]; !bytes.Equal(got, want) {
			t.Fatalf("%+v: output after the episode is not the source from frame %d (got %d bytes, want %d)",
				c, sc.srcFrame(sc.total), len(got), len(want))
		}
		if idx := counterIdx(out, int(sc.total)+500, 0); idx != sc.srcFrame(sc.total+500) {
			t.Fatalf("%+v: frame after the episode decodes to %d, mapping says %d", c, idx, sc.srcFrame(sc.total+500))
		}
	}
}

// TestRateStageNoDiscontinuity runs a low sine through a full episode at both
// ends of the rate range and bounds the second difference of the output: the
// start, the hold/ramp joint, the ramp and the hand-back to the pass-through
// must all be as smooth as the sine itself. A step of a dozen LSBs anywhere
// would trip it.
func TestRateStageNoDiscontinuity(t *testing.T) {
	const freq, amp = 200.0, 0.5
	src := sineS16(freq, 120000, amp)
	for _, rate := range []float64{1.06, 0.94, 1.02} {
		sc, err := newRateSched(10000, rate, 20000, 30000)
		if err != nil {
			t.Fatal(err)
		}
		rs := newRateStream(&memPCM{buf: src})
		if err := rs.arm(sc); err != nil {
			t.Fatal(err)
		}
		out := pcm16(readAll(t, rs, 4096))
		w := 2 * math.Pi * freq / sampleRate * (1 + MaxRateDeviation)
		bound := amp*32767*w*w + 4 // the sine's own curvature + s16 rounding
		frames := len(out) / 2
		if int64(frames) < sc.total+5000 {
			t.Fatalf("short output: %d frames", frames)
		}
		worst := 0.0
		for i := 2; i < frames; i++ {
			d2 := math.Abs(float64(out[2*i]) - 2*float64(out[2*(i-1)]) + float64(out[2*(i-2)]))
			if d2 > worst {
				worst = d2
			}
			if d2 > bound {
				t.Fatalf("rate %.2f: discontinuity at output frame %d (second difference %.1f > %.1f)", rate, i, d2, bound)
			}
		}
		t.Logf("rate %.2f: largest second difference %.1f LSB (bound %.1f)", rate, worst, bound)
	}
}

// ---- quality measurement ----

// sweepPhase is the phase of a logarithmic sine sweep f0..f1 over n frames at
// (fractional) frame x.
func sweepPhase(x, n, f0, f1 float64) float64 {
	k := math.Log(f1 / f0)
	return 2 * math.Pi * f0 * n / (sampleRate * k) * (math.Exp(k*x/n) - 1)
}

type interpFn func(src []int16, idx int64, frac float64) float64

func at(src []int16, i int64) float64 {
	if i < 0 || int(i) >= len(src) {
		return 0
	}
	return float64(src[i])
}

func interpLinear(src []int16, idx int64, frac float64) float64 {
	return at(src, idx)*(1-frac) + at(src, idx+1)*frac
}

// interpHermite is the 4-point, 3rd-order Hermite (Catmull-Rom) interpolator.
func interpHermite(src []int16, idx int64, frac float64) float64 {
	y0, y1, y2, y3 := at(src, idx-1), at(src, idx), at(src, idx+1), at(src, idx+2)
	c1 := 0.5 * (y2 - y0)
	c2 := y0 - 2.5*y1 + 2*y2 - 0.5*y3
	c3 := 0.5*(y3-y0) + 1.5*(y1-y2)
	return ((c3*frac+c2)*frac+c1)*frac + y1
}

// snrDB compares got to the ideal signal, skipping the edges.
func snrDB(got, ideal []float64) float64 {
	var sig, noise float64
	for i := 200; i < len(got)-200; i++ {
		sig += ideal[i] * ideal[i]
		d := got[i] - ideal[i]
		noise += d * d
	}
	if noise == 0 {
		return 200
	}
	return 10 * math.Log10(sig/noise)
}

// measure resamples the mono signal gen at the schedule's positions with the
// stage (fn == nil) or a reference interpolator, and returns the SNR against
// the ideal signal evaluated at those positions.
func measure(t *testing.T, gen func(x float64) float64, srcFrames int, rate float64, fn interpFn) float64 {
	t.Helper()
	const amp = 0.5 * 32767
	mono := make([]int16, srcFrames)
	pcm := make([]byte, srcFrames*frameBytes)
	ps := pcm16(pcm)
	for i := range mono {
		mono[i] = int16(math.Round(amp * gen(float64(i))))
		ps[2*i], ps[2*i+1] = mono[i], mono[i]
	}
	const start = 100
	hold := int64(float64(srcFrames-400) / rate)
	sc, err := newRateSched(start, rate, hold, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]float64, hold)
	ideal := make([]float64, hold)
	var out []int16
	if fn == nil {
		rs := newRateStream(&memPCM{buf: pcm})
		if err := rs.arm(sc); err != nil {
			t.Fatal(err)
		}
		out = pcm16(readAll(t, rs, 4096))
	}
	for k := int64(0); k < hold; k++ {
		p := sc.pos(k)
		x := float64(start) + float64(p)/float64(rateOne)
		ideal[k] = amp * gen(x)
		if fn == nil {
			got[k] = float64(out[2*k])
		} else {
			got[k] = math.Round(fn(mono, start+p>>rateFracBits, float64(uint32(p))/float64(rateOne)))
		}
	}
	return snrDB(got, ideal)
}

// TestRateStageQuality is the measurement behind the choice of resampler. It
// runs a logarithmic sine sweep and single tones through the stage at both
// ends of the rate range and reports the signal-to-error ratio (distortion,
// imaging and aliasing together, against the ideal resampled signal) next to
// linear and 4-point Hermite interpolation of the same input.
//
// Numbers from this test (16-bit in and out, so ~95 dB is the ceiling):
//
//	             sweep 20Hz-16kHz   1 kHz   5 kHz   10 kHz   15 kHz   18 kHz
//	linear            21.7 dB       54.6    26.8    15.0     8.5      5.7
//	Hermite           27.5 dB       86.3    45.0    24.1     12.3     7.6
//	sinc 32 taps      88.8 dB       88.4    88.8    88.7     88.2     87.5
//
// The input and the output are both rounded to 16 bits, which puts the
// ceiling near 89 dB: the sinc sits on it across the band, while linear and
// Hermite are fine for bass and fall apart from the midrange up. The cost is
// in BenchmarkRateStage, and is paid only during a transition.
func TestRateStageQuality(t *testing.T) {
	const n = 4 * sampleRate
	sweep := func(x float64) float64 { return math.Sin(sweepPhase(x, n, 20, 16000)) }
	tone := func(f float64) func(float64) float64 {
		return func(x float64) float64 { return math.Sin(2 * math.Pi * f * x / sampleRate) }
	}
	for _, rate := range []float64{1.06, 0.94} {
		lin, her, sinc := measure(t, sweep, n, rate, interpLinear), measure(t, sweep, n, rate, interpHermite), measure(t, sweep, n, rate, nil)
		t.Logf("rate %.2f sweep 20Hz-16kHz: linear %.1f dB, hermite %.1f dB, sinc %.1f dB", rate, lin, her, sinc)
		if sinc < 80 {
			t.Errorf("rate %.2f: sweep SNR %.1f dB, want >= 80", rate, sinc)
		}
		if sinc < her+30 {
			t.Errorf("rate %.2f: sinc (%.1f dB) should beat Hermite (%.1f dB) by a wide margin", rate, sinc, her)
		}
		for _, f := range []float64{100, 1000, 5000, 10000, 15000, 18000} {
			lin, her, sinc := measure(t, tone(f), sampleRate, rate, interpLinear), measure(t, tone(f), sampleRate, rate, interpHermite), measure(t, tone(f), sampleRate, rate, nil)
			t.Logf("rate %.2f tone %5.0f Hz: linear %.1f dB, hermite %.1f dB, sinc %.1f dB", rate, f, lin, her, sinc)
			if sinc < 80 {
				t.Errorf("rate %.2f: %.0f Hz SNR %.1f dB, want >= 80", rate, f, sinc)
			}
		}
	}
}

// BenchmarkRateStage measures the rate stage per second of audio: each
// iteration resamples one second of stereo output at rate 1.04.
func BenchmarkRateStage(b *testing.B) {
	src := sineS16(440, 3*sampleRate, 0.5)
	sc, err := newRateSched(1000, 1.04, 2*sampleRate, 0)
	if err != nil {
		b.Fatal(err)
	}
	m := &memPCM{buf: src}
	rs := newRateStream(m)
	out := make([]byte, sampleRate*frameBytes)
	b.SetBytes(int64(len(out)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := rs.arm(sc); err != nil {
			b.Fatal(err)
		}
		for n := 0; n < len(out); {
			m, err := rs.Read(out[n:])
			if err != nil {
				b.Fatal(err)
			}
			n += m
		}
	}
}

// BenchmarkRateStageRamp is the same second of audio inside the glide back to
// 1.0 (the ramp position costs a 128-bit division per frame).
func BenchmarkRateStageRamp(b *testing.B) {
	src := sineS16(440, 3*sampleRate, 0.5)
	sc, err := newRateSched(1000, 1.04, 0, 2*sampleRate)
	if err != nil {
		b.Fatal(err)
	}
	rs := newRateStream(&memPCM{buf: src})
	out := make([]byte, sampleRate*frameBytes)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := rs.arm(sc); err != nil {
			b.Fatal(err)
		}
		for n := 0; n < len(out); {
			m, err := rs.Read(out[n:])
			if err != nil {
				b.Fatal(err)
			}
			n += m
		}
	}
}

// BenchmarkRateStageIdle is the stage with no schedule: the cost every
// ordinary track pays (one branch per decoder read).
func BenchmarkRateStageIdle(b *testing.B) {
	src := sineS16(440, sampleRate, 0.5)
	m := &memPCM{buf: src}
	rs := newRateStream(m)
	buf := make([]byte, decodeChunk)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.pos = 0
		for {
			if _, err := rs.Read(buf); err != nil {
				break
			}
		}
	}
}

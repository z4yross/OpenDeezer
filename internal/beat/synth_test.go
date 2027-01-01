package beat

import (
	"math"
	"math/rand"
)

// Test signal generators. Everything is built from a fixed seed so the same
// samples come out on every OS and Go version.

const testRate = 44100

// newRand returns a deterministic generator for one test signal.
func newRand(seed int64) *rand.Rand { return rand.New(rand.NewSource(seed)) }

// addClick writes a 6 ms decaying 1 kHz burst starting at sample at.
func addClick(buf []float32, at int, amp float64) {
	n := testRate * 6 / 1000
	for i := 0; i < n && at+i < len(buf); i++ {
		if at+i < 0 {
			continue
		}
		t := float64(i) / testRate
		buf[at+i] += float32(amp * math.Exp(-t*600) * math.Sin(2*math.Pi*1000*t))
	}
}

// addKick writes a 180 ms kick drum: a sine sweeping 150 -> 50 Hz with a 2 ms
// attack and an exponential tail.
func addKick(buf []float32, at int, amp float64) {
	n := testRate * 180 / 1000
	phase := 0.0
	for i := 0; i < n && at+i < len(buf); i++ {
		t := float64(i) / testRate
		freq := 50 + 100*math.Exp(-t*40)
		phase += 2 * math.Pi * freq / testRate
		env := math.Exp(-t*22) * math.Min(1, t/0.002)
		if at+i >= 0 {
			buf[at+i] += float32(amp * env * math.Sin(phase))
		}
	}
}

// addBurst writes a decaying noise burst; bright bursts are differentiated
// white noise (hi-hat), dull ones are plain white noise (snare body).
func addBurst(buf []float32, at int, ms int, amp float64, bright bool, rng *rand.Rand) {
	n := testRate * ms / 1000
	prev := 0.0
	for i := 0; i < n && at+i < len(buf); i++ {
		w := rng.Float64()*2 - 1
		v := w
		if bright {
			v = (w - prev) * 0.7
		}
		prev = w
		t := float64(i) / float64(n)
		if at+i >= 0 {
			buf[at+i] += float32(amp * v * math.Exp(-t*5))
		}
	}
}

// addNoise adds white noise of the given peak amplitude to the whole buffer.
func addNoise(buf []float32, amp float64, rng *rand.Rand) {
	for i := range buf {
		buf[i] += float32(amp * (rng.Float64()*2 - 1))
	}
}

// clickTrack is a bare metronome: one click per beat, first at phase samples.
func clickTrack(seconds, bpm, phase float64) []float32 {
	buf := make([]float32, int(seconds*testRate))
	period := 60 * testRate / bpm
	for t := phase; t < float64(len(buf)); t += period {
		addClick(buf, int(math.Round(t)), 0.8)
	}
	return buf
}

// drumLoop is a four-on-the-floor pattern: kick on every beat, a snare-like
// burst on beats 2 and 4, and hi-hats on the eighth notes. swing is where the
// off-beat hat sits inside the beat: 0.5 is straight, 2/3 is triplet swing.
// noise is the amplitude of a white-noise bed under the whole thing.
func drumLoop(seconds, bpm, phase, swing, noise float64, seed int64) []float32 {
	rng := newRand(seed)
	buf := make([]float32, int(seconds*testRate))
	period := 60 * testRate / bpm
	beat := 0
	for t := phase - period; t < float64(len(buf)); t += period {
		at := int(math.Round(t))
		addKick(buf, at, 0.7)
		if beat%2 == 0 { // the loop starts one beat early, so even = backbeat
			addBurst(buf, at, 90, 0.35, false, rng)
		}
		addBurst(buf, at, 30, 0.12, true, rng)
		addBurst(buf, int(math.Round(t+swing*period)), 30, 0.18, true, rng)
		beat++
	}
	if noise > 0 {
		addNoise(buf, noise, rng)
	}
	return buf
}

// whiteNoise is steady noise with no pulse at all.
func whiteNoise(seconds float64, seed int64) []float32 {
	buf := make([]float32, int(seconds*testRate))
	addNoise(buf, 0.5, newRand(seed))
	return buf
}

// pad is a sustained chord: detuned partials under a slow swell, the kind of
// intro or outro that has harmony and movement but nothing to tap along to.
func pad(seconds float64, seed int64) []float32 {
	rng := newRand(seed)
	buf := make([]float32, int(seconds*testRate))
	type partial struct{ freq, amp, ph float64 }
	var ps []partial
	for _, root := range []float64{110, 138.59, 164.81, 220} {
		for h := 1; h <= 4; h++ {
			for _, detune := range []float64{-0.0011, 0.0013} {
				ps = append(ps, partial{
					freq: root * float64(h) * (1 + detune),
					amp:  0.02 / float64(h),
					ph:   rng.Float64() * 2 * math.Pi,
				})
			}
		}
	}
	for i := range buf {
		t := float64(i) / testRate
		swell := 0.6 + 0.4*math.Sin(2*math.Pi*0.07*t)
		fade := math.Min(1, t/3)
		s := 0.0
		for _, p := range ps {
			s += p.amp * math.Sin(2*math.Pi*p.freq*t+p.ph)
		}
		buf[i] = float32(s * swell * fade)
	}
	return buf
}

// clicksAt renders a click at each of the given times (in samples).
func clicksAt(seconds float64, times []float64) []float32 {
	buf := make([]float32, int(seconds*testRate))
	for _, t := range times {
		addClick(buf, int(math.Round(t)), 0.8)
	}
	return buf
}

// rubatoAccel is a click track speeding up steadily from one tempo to another.
func rubatoAccel(seconds, fromBPM, toBPM float64) []float32 {
	var times []float64
	total := seconds * testRate
	for t := 2000.0; t < total; {
		times = append(times, t)
		bpm := fromBPM + (toBPM-fromBPM)*t/total
		t += 60 * testRate / bpm
	}
	return clicksAt(seconds, times)
}

// rubatoJitter is a click track whose every interval is stretched or squeezed
// at random by up to +-spread, like a free-time solo.
func rubatoJitter(seconds, bpm, spread float64, seed int64) []float32 {
	rng := newRand(seed)
	var times []float64
	for t := 2000.0; t < seconds*testRate; {
		times = append(times, t)
		t += 60 * testRate / bpm * (1 + spread*(rng.Float64()*2-1))
	}
	return clicksAt(seconds, times)
}

// rubatoWobble is a click track whose tempo breathes sinusoidally by +-depth
// every cycle seconds.
func rubatoWobble(seconds, bpm, depth, cycle float64) []float32 {
	var times []float64
	for t := 2000.0; t < seconds*testRate; {
		times = append(times, t)
		cur := bpm * (1 + depth*math.Sin(2*math.Pi*t/testRate/cycle))
		t += 60 * testRate / cur
	}
	return clicksAt(seconds, times)
}

// stereo duplicates a mono buffer into interleaved stereo.
func stereo(mono []float32) []float32 {
	out := make([]float32, 2*len(mono))
	for i, v := range mono {
		out[2*i], out[2*i+1] = v, v
	}
	return out
}

// toInt16 converts float PCM in [-1,1] to s16 with clipping.
func toInt16(x []float32) []int16 {
	out := make([]int16, len(x))
	for i, v := range x {
		s := math.Round(float64(v) * 32767)
		out[i] = int16(math.Max(-32768, math.Min(32767, s)))
	}
	return out
}

// variedClicks is a click track whose tempo and placement are given by a
// function of time: at sec seconds it returns the tempo in force and a shift,
// in beats, applied to the click. It also returns the click times (samples).
func variedClicks(seconds float64, at func(sec float64) (bpm, shift float64)) ([]float32, []float64) {
	var times []float64
	for t := 2000.0; t < seconds*testRate; {
		bpm, shift := at(t / testRate)
		times = append(times, t+shift*60*testRate/bpm)
		t += 60 * testRate / bpm
	}
	return clicksAt(seconds, times), times
}

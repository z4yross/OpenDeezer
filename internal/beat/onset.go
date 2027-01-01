package beat

import "math"

const (
	// targetRate is the rate the analysis runs at. Beat tracking needs no
	// treble, and working at ~11 kHz makes the STFT four times cheaper.
	targetRate = 11025.0
	// windowSeconds is the STFT window; short, because the envelope is used to
	// place beats in time and a long window smears onsets.
	windowSeconds = 0.023
	// hopDiv is window/hop. Eight gives a ~2.9 ms envelope step at 11 kHz.
	hopDiv = 8
	// fluxLag is how many frames back the spectral difference looks (~12 ms).
	// One frame at this hop would only see a sliver of a soft attack.
	fluxLag = 4
	// numBands is the number of mel-spaced bands the flux is summed over.
	numBands = 24
	// logGain scales band magnitude (relative to the segment mean) before
	// log compression.
	logGain = 10.0
)

// sample is the PCM element types Analyze accepts.
type sample interface{ ~float32 | ~int16 }

// sampleLimit is the largest magnitude a downmixed sample may have. Float
// PCM legitimately overshoots 1 a little (inter-sample peaks, hot masters);
// several times full scale means the buffer is not PCM in [-1,1].
const sampleLimit = 4

// downmix averages interleaved channels into mono, scaling by scale. Samples
// beyond sampleLimit are clamped to it and NaN becomes 0, so one corrupt
// sample cannot poison the envelope; bad counts how many frames needed that.
func downmix[T sample](pcm []T, channels int, scale float32) (out []float32, bad int) {
	frames := len(pcm) / channels
	out = make([]float32, frames)
	inv := scale / float32(channels)
	for i := range out {
		var s float32
		base := i * channels
		for c := 0; c < channels; c++ {
			s += float32(pcm[base+c])
		}
		s *= inv
		switch {
		case s > sampleLimit:
			s, bad = sampleLimit, bad+1
		case s < -sampleLimit:
			s, bad = -sampleLimit, bad+1
		case math.IsNaN(float64(s)):
			s, bad = 0, bad+1
		}
		out[i] = s
	}
	return out, bad
}

// decimate low-pass filters x and keeps every factor-th sample. The FIR is
// symmetric and applied centred, so output sample n sits exactly at input
// sample n*factor (no group delay to compensate).
func decimate(x []float32, factor int) []float32 {
	if factor <= 1 {
		return x
	}
	taps := 8*factor + 1
	half := taps / 2
	h := make([]float32, taps)
	cutoff := 0.45 / float64(factor) // cycles per input sample
	sum := 0.0
	for i := range h {
		m := float64(i - half)
		v := 2 * cutoff
		if m != 0 {
			v = math.Sin(2*math.Pi*cutoff*m) / (math.Pi * m)
		}
		v *= 0.54 + 0.46*math.Cos(math.Pi*m/float64(half)) // Hamming
		h[i] = float32(v)
		sum += v
	}
	for i := range h {
		h[i] = float32(float64(h[i]) / sum)
	}
	n := (len(x) + factor - 1) / factor
	out := make([]float32, n)
	for i := range out {
		c := i * factor
		lo, hi := c-half, c+half
		var acc float32
		if lo >= 0 && hi < len(x) {
			seg := x[lo : hi+1]
			for k, v := range seg {
				acc += v * h[k]
			}
		} else {
			for k := 0; k < taps; k++ {
				j := lo + k
				if j >= 0 && j < len(x) {
					acc += x[j] * h[k]
				}
			}
		}
		out[i] = acc
	}
	return out
}

// bandEdges returns numBands+1 FFT bin indices splitting [lowHz, nyquist)
// into mel-spaced bands, each at least one bin wide.
func bandEdges(win int, rate float64) []int {
	mel := func(f float64) float64 { return 2595 * math.Log10(1+f/700) }
	inv := func(m float64) float64 { return 700 * (math.Pow(10, m/2595) - 1) }
	lo, hi := mel(40), mel(rate/2)
	bins := win / 2
	edges := make([]int, 0, numBands+1)
	prev := 0
	for i := 0; i <= numBands; i++ {
		f := inv(lo + (hi-lo)*float64(i)/numBands)
		b := int(math.Round(f / rate * float64(win)))
		if b <= prev {
			b = prev + 1
		}
		if b > bins {
			b = bins
		}
		edges = append(edges, b)
		prev = b
	}
	// Drop trailing empty bands (only possible for tiny windows).
	for len(edges) > 2 && edges[len(edges)-1] == edges[len(edges)-2] {
		edges = edges[:len(edges)-1]
	}
	return edges
}

// envelope is an onset-strength curve sampled every hop samples of the
// decimated signal. Frame f is centred on decimated sample f*hop.
type envelope struct {
	flux []float64 // raw spectral flux, mean positive log10-magnitude rise per band
	hop  int       // decimated samples per frame
	rate float64   // decimated sample rate
}

// fps is the envelope frame rate in frames per second.
func (e envelope) fps() float64 { return e.rate / float64(e.hop) }

// onsetEnvelope computes the log-compressed spectral flux of a mono signal.
func onsetEnvelope(x []float32, rate float64) envelope {
	win := nextPow2(int(windowSeconds * rate))
	if lower := win / 2; float64(win)-windowSeconds*rate > windowSeconds*rate-float64(lower) && lower >= 32 {
		win = lower
	}
	hop := win / hopDiv
	env := envelope{hop: hop, rate: rate}
	nFrames := len(x)/hop + 1
	if nFrames <= fluxLag+hopDiv {
		return env
	}
	edges := bandEdges(win, rate)
	nb := len(edges) - 1
	hann := make([]float64, win)
	for i := range hann {
		hann[i] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(win))
	}
	f := newFFT(win)
	re := make([]float64, win)
	im := make([]float64, win)
	mags := make([]float32, nFrames*nb)
	total := 0.0
	for fr := 0; fr < nFrames; fr++ {
		start := fr*hop - win/2
		for i := 0; i < win; i++ {
			j := start + i
			v := 0.0
			if j >= 0 && j < len(x) {
				v = float64(x[j]) * hann[i]
			}
			re[i] = v
			im[i] = 0
		}
		f.transform(re, im)
		row := mags[fr*nb : (fr+1)*nb]
		for b := 0; b < nb; b++ {
			s := 0.0
			for k := edges[b]; k < edges[b+1]; k++ {
				s += math.Sqrt(re[k]*re[k] + im[k]*im[k])
			}
			row[b] = float32(s)
			total += s
		}
	}
	env.flux = make([]float64, nFrames)
	ref := total / float64(nFrames*nb)
	if ref <= 1e-9 { // digital silence
		return env
	}
	gain := float32(logGain / ref)
	for i, m := range mags {
		mags[i] = float32(math.Log10(float64(1 + gain*m)))
	}
	// Frames whose window hangs off either end see the zero padding as a
	// sudden start or stop; leave them at zero instead of reporting an onset.
	first := fluxLag + hopDiv/2 + 1
	last := nFrames - hopDiv/2 - 1
	for fr := first; fr < last; fr++ {
		cur := mags[fr*nb : (fr+1)*nb]
		old := mags[(fr-fluxLag)*nb : (fr-fluxLag+1)*nb]
		var s float32
		for b, v := range cur {
			if d := v - old[b]; d > 0 {
				s += d
			}
		}
		env.flux[fr] = float64(s) / float64(nb)
	}
	return env
}

// smooth convolves x with a unit-area Gaussian of the given sigma (frames).
func smooth(x []float64, sigma float64) []float64 {
	r := int(math.Ceil(3 * sigma))
	k := make([]float64, 2*r+1)
	sum := 0.0
	for i := range k {
		d := float64(i - r)
		k[i] = math.Exp(-0.5 * d * d / (sigma * sigma))
		sum += k[i]
	}
	for i := range k {
		k[i] /= sum
	}
	out := make([]float64, len(x))
	for i := range x {
		acc := 0.0
		for j, w := range k {
			if t := i + j - r; t >= 0 && t < len(x) {
				acc += x[t] * w
			}
		}
		out[i] = acc
	}
	return out
}

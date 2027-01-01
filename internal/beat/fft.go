package beat

import "math"

// fft is an in-place iterative radix-2 complex FFT with precomputed twiddle
// factors and bit-reversal table. Sizes are powers of two.
type fft struct {
	n   int
	cos []float64
	sin []float64
	rev []int
}

func newFFT(n int) *fft {
	if n < 2 || n&(n-1) != 0 {
		panic("beat: fft size must be a power of two")
	}
	f := &fft{n: n, cos: make([]float64, n/2), sin: make([]float64, n/2), rev: make([]int, n)}
	for i := range f.cos {
		a := 2 * math.Pi * float64(i) / float64(n)
		f.cos[i] = math.Cos(a)
		f.sin[i] = math.Sin(a)
	}
	bits := 0
	for 1<<bits < n {
		bits++
	}
	for i := range f.rev {
		r := 0
		for b := 0; b < bits; b++ {
			if i&(1<<b) != 0 {
				r |= 1 << (bits - 1 - b)
			}
		}
		f.rev[i] = r
	}
	return f
}

// transform computes the forward DFT of re+i*im in place.
func (f *fft) transform(re, im []float64) {
	n := f.n
	for i, r := range f.rev {
		if i < r {
			re[i], re[r] = re[r], re[i]
			im[i], im[r] = im[r], im[i]
		}
	}
	for size := 2; size <= n; size <<= 1 {
		half := size >> 1
		step := n / size
		for start := 0; start < n; start += size {
			k := 0
			for j := start; j < start+half; j++ {
				wr, wi := f.cos[k], -f.sin[k]
				xr, xi := re[j+half], im[j+half]
				tr := xr*wr - xi*wi
				ti := xr*wi + xi*wr
				re[j+half] = re[j] - tr
				im[j+half] = im[j] - ti
				re[j] += tr
				im[j] += ti
				k += step
			}
		}
	}
}

// nextPow2 returns the smallest power of two >= n (and >= 2).
func nextPow2(n int) int {
	p := 2
	for p < n {
		p <<= 1
	}
	return p
}

// autocorr returns the autocorrelation of x (mean removed) for lags
// 0..maxLag, with the unbiased 1/(N-lag) normalisation and scaled so that
// lag 0 is 1. A signal with no variance yields all zeros.
func autocorr(x []float64, maxLag int) []float64 {
	n := len(x)
	out := make([]float64, maxLag+1)
	if n == 0 {
		return out
	}
	if maxLag >= n {
		maxLag = n - 1
	}
	mean := 0.0
	for _, v := range x {
		mean += v
	}
	mean /= float64(n)
	size := nextPow2(n + maxLag + 1)
	re := make([]float64, size)
	im := make([]float64, size)
	for i, v := range x {
		re[i] = v - mean
	}
	f := newFFT(size)
	f.transform(re, im)
	for i := range re {
		re[i] = re[i]*re[i] + im[i]*im[i]
		im[i] = 0
	}
	// The power spectrum is real and even, so a forward transform equals the
	// inverse up to the 1/size factor, which the lag-0 normalisation absorbs.
	f.transform(re, im)
	if re[0] <= 0 {
		return out
	}
	zero := re[0] / float64(n)
	for l := 0; l <= maxLag; l++ {
		out[l] = re[l] / float64(n-l) / zero
	}
	return out
}

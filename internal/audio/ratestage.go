// ratestage.go — a per-source playback-rate stage on the decode side (before
// the PCM ring), used by beat-matched transitions (transition.go) to play the
// incoming track a few percent faster or slower and then glide back to 1.0.
//
// The rate is not a knob turned in real time. A source carries several
// seconds of decoded PCM in its ring, so a rate change made "now" on the
// decode goroutine would be heard seconds later, at a moment nobody can name.
// Instead the whole episode is a fixed schedule on the source's own sample
// counter (rateSched): output frame k of the episode sits at source position
// pos(k), an exact fixed-point function. The decode goroutine resamples along
// it; the player maps positions through the very same function, so the two
// cannot drift apart. Outside an episode the stage is a plain pass-through of
// the decoder's bytes.
//
// The schedule is built so the episode ends on a whole source frame (the
// fraction left over is spread across the episode, a rate change of well
// under 1 ppm). After the last resampled frame the stage therefore hands back
// to the pass-through with no step in the waveform, and from then on output
// frames and source frames are 1:1 again with a constant offset.
//
// Resampler: a 32-tap Kaiser-windowed sinc, 512 phases with linear
// interpolation between phases, cut off at Nyquist so it is a true
// interpolator (a whole-frame position returns the input sample untouched).
// TestRateStageQuality measures it against linear and 4-point Hermite on a
// sine sweep; see the numbers there for why the cheaper kernels were not used.

package audio

import (
	"fmt"
	"io"
	"math"
	"math/bits"
	"sync"
)

const (
	rateFracBits = 32
	rateOne      = int64(1) << rateFracBits

	// MaxRateDeviation is the largest playback-rate offset a schedule accepts.
	MaxRateDeviation = 0.06

	// rateMaxFrames bounds the hold and ramp lengths (10 minutes each), which
	// keeps the fixed-point position arithmetic far from overflow.
	rateMaxFrames = 10 * 60 * sampleRate

	sincTaps   = 32
	sincHalf   = sincTaps / 2
	sincPhases = 512
	sincBeta   = 9.0

	// rateExactSeekFrames: an episode starting this early in the track is
	// reached by decoding from the first frame and dropping what comes before,
	// which is sample-exact for every decoder (an MP3 that is still downloading
	// otherwise seeks by estimate, see mp3seek.go).
	rateExactSeekFrames = 30 * sampleRate
)

// rateSched is one immutable rate episode: hold frames at a constant rate,
// then ramp frames gliding linearly to 1.0. All counts are output frames.
type rateSched struct {
	start  int64 // source frame under output frame 0
	inc    int64 // Q32 source frames per output frame during the hold
	hold   int64
	ramp   int64
	total  int64 // hold + ramp
	adj    int64 // Q32 correction spread over the episode so it ends on a whole frame
	endSrc int64 // source frames covered by the whole episode
}

// newRateSched builds the schedule for an episode that starts at source frame
// start, plays hold output frames at rate and returns to 1.0 over ramp output
// frames.
func newRateSched(start int64, rate float64, hold, ramp int64) (*rateSched, error) {
	if math.IsNaN(rate) || rate < 1-MaxRateDeviation-1e-9 || rate > 1+MaxRateDeviation+1e-9 {
		return nil, fmt.Errorf("rate %.4f outside 1±%.2f", rate, MaxRateDeviation)
	}
	if start < 0 || hold < 0 || ramp < 0 || hold > rateMaxFrames || ramp > rateMaxFrames {
		return nil, fmt.Errorf("rate schedule out of range (start %d, hold %d, ramp %d)", start, hold, ramp)
	}
	sc := &rateSched{start: start, inc: int64(math.Round(rate * float64(rateOne))), hold: hold, ramp: ramp, total: hold + ramp}
	if sc.inc == rateOne {
		// Unity rate: nothing to resample, only the start offset matters.
		sc.hold, sc.ramp, sc.total = 0, 0, 0
		return sc, nil
	}
	if sc.total == 0 {
		return sc, nil
	}
	raw := sc.base(sc.total)
	frac := raw & (rateOne - 1)
	if frac < rateOne/2 {
		sc.adj = -frac
	} else {
		sc.adj = rateOne - frac
	}
	sc.endSrc = (raw + sc.adj) >> rateFracBits
	return sc, nil
}

// base is the uncorrected Q32 source position of output frame k.
func (sc *rateSched) base(k int64) int64 {
	b := k * sc.inc
	if k > sc.hold {
		// Ramp frame i (0-based) advances by inc + (1-inc)*(i+1)/ramp, so j ramp
		// frames add (1-inc)*j*(j+1)/(2*ramp) on top of the constant rate.
		j := uint64(k - sc.hold)
		d := rateOne - sc.inc
		neg := d < 0
		if neg {
			d = -d
		}
		hi, lo := bits.Mul64(uint64(d)*j, j+1)
		q, _ := bits.Div64(hi, lo, 2*uint64(sc.ramp))
		if neg {
			b -= int64(q)
		} else {
			b += int64(q)
		}
	}
	return b
}

// pos is the exact Q32 source position, relative to start, of output frame k
// (0 <= k <= total). pos(total) is a whole number of frames.
func (sc *rateSched) pos(k int64) int64 {
	return sc.base(k) + sc.adj*k/sc.total
}

// srcFrame maps output frame k of the episode (and beyond it) to the source
// frame it plays.
func (sc *rateSched) srcFrame(k int64) int64 {
	if k >= sc.total {
		return sc.start + sc.endSrc + (k - sc.total)
	}
	if k < 0 {
		k = 0
	}
	return sc.start + sc.pos(k)>>rateFracBits
}

// sincTable holds sincPhases+1 rows of sincTaps coefficients; row p is the
// kernel for a fractional position of p/sincPhases. Each row is normalized to
// unity gain.
var (
	sincOnce  sync.Once
	sincTable []float32
)

func besselI0(x float64) float64 {
	sum, term := 1.0, 1.0
	for k := 1; k < 64; k++ {
		term *= (x / 2 / float64(k)) * (x / 2 / float64(k))
		sum += term
		if term < 1e-14*sum {
			break
		}
	}
	return sum
}

func buildSincTable() {
	t := make([]float32, (sincPhases+1)*sincTaps)
	i0b := besselI0(sincBeta)
	var row [sincTaps]float64
	for p := 0; p <= sincPhases; p++ {
		frac := float64(p) / sincPhases
		sum := 0.0
		for j := 0; j < sincTaps; j++ {
			d := float64(j-(sincHalf-1)) - frac
			s := 1.0
			if d != 0 {
				s = math.Sin(math.Pi*d) / (math.Pi * d)
			}
			w := 0.0
			if r := d / sincHalf; r > -1 && r < 1 {
				w = besselI0(sincBeta*math.Sqrt(1-r*r)) / i0b
			}
			row[j] = s * w
			sum += row[j]
		}
		for j := 0; j < sincTaps; j++ {
			t[p*sincTaps+j] = float32(row[j] / sum)
		}
	}
	// Whole-frame positions are exact copies of the input sample.
	for j := 0; j < sincTaps; j++ {
		t[j], t[sincPhases*sincTaps+j] = 0, 0
	}
	t[sincHalf-1] = 1
	t[sincPhases*sincTaps+sincHalf] = 1
	sincTable = t
}

// rateStream wraps a decoder. With no schedule it forwards Read and Seek
// untouched; arm() starts an episode at the schedule's source frame.
type rateStream struct {
	src pcmStream

	sc     *rateSched // nil outside an episode
	k      int64      // output frames produced in the episode
	in     []byte     // buffered source PCM (whole frames, maybe a partial one at the tail)
	inBase int64      // source frame of in[0], relative to sc.start (negative: history)
	srcEOF bool
	rbuf   []byte
	pend   []byte // source PCM read ahead during the episode, played out after it
}

func newRateStream(src pcmStream) *rateStream { return &rateStream{src: src} }

func (rs *rateStream) Read(p []byte) (int, error) {
	if rs.sc != nil {
		if n, err := rs.readEpisode(p); n > 0 || err != nil {
			return n, err
		}
	}
	if len(rs.pend) > 0 {
		n := copy(p, rs.pend)
		rs.pend = rs.pend[n:]
		return n, nil
	}
	if rs.srcEOF {
		return 0, io.EOF
	}
	return rs.src.Read(p)
}

// Seek leaves any episode and seeks the decoder (rate 1.0 from there).
func (rs *rateStream) Seek(off int64, whence int) (int64, error) {
	rs.clear()
	return rs.src.Seek(off, whence)
}

// seekEstimated reports whether the decoder's last seek landed by estimate
// (an MP3 still downloading), i.e. the stream position is not sample-exact.
func (rs *rateStream) seekEstimated() bool {
	e, ok := rs.src.(interface{ seekEstimated() bool })
	return ok && e.seekEstimated()
}

func (rs *rateStream) clear() {
	rs.sc, rs.pend, rs.in, rs.srcEOF, rs.k = nil, nil, rs.in[:0], false, 0
}

// arm positions the decoder at the schedule's start and begins the episode.
// A few frames before the start are kept as history for the interpolator.
func (rs *rateStream) arm(sc *rateSched) error {
	rs.clear()
	from := sc.start - sincHalf
	if from < 0 {
		from = 0
	}
	seekTo := from
	if sc.start <= rateExactSeekFrames {
		seekTo = 0
	}
	if _, err := rs.src.Seek(seekTo*frameBytes, io.SeekStart); err != nil {
		return err
	}
	if err := rs.discard((from - seekTo) * frameBytes); err != nil {
		return err
	}
	if sc.total > 0 {
		sincOnce.Do(buildSincTable)
	}
	rs.inBase = from - sc.start
	rs.sc = sc
	return nil
}

func (rs *rateStream) discard(n int64) error {
	if rs.rbuf == nil {
		rs.rbuf = make([]byte, decodeChunk)
	}
	for n > 0 {
		b := rs.rbuf
		if int64(len(b)) > n {
			b = b[:n]
		}
		m, err := rs.src.Read(b)
		n -= int64(m)
		if err != nil && n > 0 {
			return err
		}
	}
	return nil
}

// fill pulls one chunk from the decoder into the look-ahead buffer.
func (rs *rateStream) fill() {
	if rs.rbuf == nil {
		rs.rbuf = make([]byte, decodeChunk)
	}
	n, err := rs.src.Read(rs.rbuf)
	if n > 0 {
		rs.in = append(rs.in, rs.rbuf[:n]...)
	}
	if err != nil {
		rs.srcEOF = true
	}
}

// readEpisode resamples along the schedule. It returns 0, nil once the
// episode is over (the caller then continues with the pass-through).
func (rs *rateStream) readEpisode(p []byte) (int, error) {
	sc := rs.sc
	n := 0
	for n+frameBytes <= len(p) {
		if rs.k >= sc.total {
			rs.finishEpisode()
			break
		}
		pos := sc.pos(rs.k)
		idx := pos >> rateFracBits
		frac := uint32(pos)
		lo := idx - (sincHalf - 1) // first source frame under the kernel
		if lo-rs.inBase > 8192 {
			// Drop consumed history in big steps, not once per frame.
			drop := int(lo-rs.inBase) * frameBytes
			if drop > len(rs.in) {
				drop = len(rs.in) &^ (frameBytes - 1)
			}
			rs.in = append(rs.in[:0], rs.in[drop:]...)
			rs.inBase += int64(drop / frameBytes)
		}
		for !rs.srcEOF && (idx+sincHalf+1-rs.inBase)*frameBytes > int64(len(rs.in)) {
			rs.fill()
		}
		have := int64(len(rs.in) / frameBytes)
		if idx-rs.inBase >= have {
			// The position is past the last source frame: the track ended.
			if n > 0 {
				return n, nil
			}
			return 0, io.EOF
		}
		ph := frac >> (rateFracBits - 9) // sincPhases == 1<<9
		mu := float32(frac&(1<<(rateFracBits-9)-1)) * (1.0 / (1 << (rateFracBits - 9)))
		c0 := sincTable[int(ph)*sincTaps : int(ph)*sincTaps+sincTaps]
		c1 := sincTable[int(ph+1)*sincTaps : int(ph+1)*sincTaps+sincTaps]
		var l, r float32
		rel := lo - rs.inBase
		if rel >= 0 && rel+sincTaps <= have {
			s := pcm16(rs.in[rel*frameBytes : (rel+sincTaps)*frameBytes])
			for j := 0; j < sincTaps; j++ {
				c := c0[j] + mu*(c1[j]-c0[j])
				l += c * float32(s[2*j])
				r += c * float32(s[2*j+1])
			}
		} else {
			// Kernel hangs over the start or the end of the track: missing
			// frames count as silence.
			for j := 0; j < sincTaps; j++ {
				f := rel + int64(j)
				if f < 0 || f >= have {
					continue
				}
				s := pcm16(rs.in[f*frameBytes : (f+1)*frameBytes])
				c := c0[j] + mu*(c1[j]-c0[j])
				l += c * float32(s[0])
				r += c * float32(s[1])
			}
		}
		o := pcm16(p[n : n+frameBytes])
		o[0], o[1] = roundS16(l), roundS16(r)
		n += frameBytes
		rs.k++
	}
	return n, nil
}

// finishEpisode hands back to the pass-through: the next frame to play is the
// whole source frame the schedule ends on, and whatever was read ahead of it
// is queued so the decoder's byte stream continues without a gap.
func (rs *rateStream) finishEpisode() {
	off := (rs.sc.endSrc - rs.inBase) * frameBytes
	if off < 0 {
		off = 0
	}
	for !rs.srcEOF && off > int64(len(rs.in)) {
		rs.fill()
	}
	if off > int64(len(rs.in)) {
		off = int64(len(rs.in))
	}
	rs.pend = append([]byte(nil), rs.in[off:]...)
	rs.in = rs.in[:0]
	rs.sc = nil
}

func roundS16(v float32) int16 {
	if v >= 0 {
		v += 0.5
		if v > 32767 {
			return 32767
		}
	} else {
		v -= 0.5
		if v < -32768 {
			return -32768
		}
	}
	return int16(v)
}

package audio

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/mewkiz/flac"
	"github.com/mewkiz/flac/frame"
	"github.com/mewkiz/flac/meta"
)

// The MP3 fixtures in testdata are synthetic audio, nothing recorded:
//
//   - lowrate-*.mp3 predate this file (see mp3seek_test.go).
//   - synth-vbr-44100-stereo.mp3 is two seconds of a sine sweep, decaying
//     low thumps every half second and faint noise, different per channel,
//     encoded as a LAME VBR stream with an ID3v2 tag and a Xing header:
//
//     ffmpeg -f lavfi -i "aevalsrc='0.35*sin(2*PI*(220+60*t)*t)
//     +0.5*exp(-40*mod(t,0.5))*sin(2*PI*55*t)+0.05*(random(0)-0.5)
//     |0.35*sin(2*PI*330*t)+0.5*exp(-40*mod(t+0.25,0.5))*sin(2*PI*82*t)
//     +0.05*(random(1)-0.5)':s=44100:d=2" -map_metadata -1
//     -fflags +bitexact -flags +bitexact -c:a libmp3lame -q:a 6 out.mp3
//
// FLAC streams are generated in the test with mewkiz/flac's encoder.

func readFixture(tb testing.TB, name string) []byte {
	tb.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		tb.Fatal(err)
	}
	return data
}

// loopMP3 repeats the audio frames of an MP3 n times behind its ID3v2 tag,
// to get a long stream out of a small fixture. Each copy starts with a frame
// that uses no bit reservoir (the Xing/Info frame), so the result is a valid
// stream.
func loopMP3(data []byte, n int) []byte {
	tag := 0
	if bytes.HasPrefix(data, []byte("ID3")) {
		tag = 10 + (int(data[6])<<21 | int(data[7])<<14 | int(data[8])<<7 | int(data[9]))
	}
	return slices.Concat(data[:tag], bytes.Repeat(data[tag:], n))
}

// synthFLAC encodes secs seconds of a deterministic test signal (a sine per
// channel plus noise bursts) as FLAC. The encoder picks a predictor per
// subframe, so frames vary in size like real ones.
func synthFLAC(secs float64, rate, nch, bps, blockSize int) []byte {
	return synthFLACGain(secs, rate, nch, bps, blockSize, func(float64) float64 { return 1 })
}

// synthFLACGain is synthFLAC with the signal scaled by gain(t); stretches of
// zero gain encode to almost nothing, which makes the bitrate uneven.
func synthFLACGain(secs float64, rate, nch, bps, blockSize int, gain func(t float64) float64) []byte {
	total := int(secs * float64(rate))
	info := &meta.StreamInfo{
		BlockSizeMin:  uint16(blockSize),
		BlockSizeMax:  uint16(blockSize),
		SampleRate:    uint32(rate),
		NChannels:     uint8(nch),
		BitsPerSample: uint8(bps),
		NSamples:      uint64(total),
	}
	var buf bytes.Buffer
	enc, err := flac.NewEncoder(&buf, info)
	if err != nil {
		panic(err)
	}
	chans := frame.ChannelsLR
	if nch == 1 {
		chans = frame.ChannelsMono
	}
	amp := float64(int64(1) << (bps - 2))
	seed := uint32(1)
	for start, num := 0, 0; start < total; start, num = start+blockSize, num+1 {
		n := min(blockSize, total-start)
		subs := make([]*frame.Subframe, nch)
		for c := range subs {
			s := make([]int32, n)
			for i := range s {
				t := float64(start+i) / float64(rate)
				seed = seed*1664525 + 1013904223
				noise := float64(int32(seed)>>16) / 32768
				burst := math.Exp(-30 * math.Mod(t+0.13*float64(c), 0.5))
				v := 0.5*math.Sin(2*math.Pi*float64(220+110*c)*t) + 0.4*burst*noise
				s[i] = int32(v * amp * gain(t))
			}
			subs[c] = &frame.Subframe{SubHeader: frame.SubHeader{Pred: frame.PredVerbatim}, Samples: s, NSamples: n}
		}
		f := &frame.Frame{
			Header: frame.Header{
				HasFixedBlockSize: true,
				BlockSize:         uint16(n),
				SampleRate:        uint32(rate),
				Channels:          chans,
				BitsPerSample:     uint8(bps),
				Num:               uint64(num),
			},
			Subframes: subs,
		}
		if err := enc.WriteFrame(f); err != nil {
			panic(err)
		}
	}
	if err := enc.Close(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

// segBuffer returns a finished streamBuffer holding data; spill selects the
// disk-spilled kind plain (podcast, preview) streams use.
func segBuffer(tb testing.TB, data []byte, spill bool) *streamBuffer {
	tb.Helper()
	sb := newStreamBuffer()
	if spill {
		if err := sb.enableDiskSpill(); err != nil {
			tb.Fatal(err)
		}
	}
	tb.Cleanup(sb.close)
	for len(data) > 0 {
		n := min(len(data), 24*1024)
		sb.append(data[:n])
		data = data[n:]
	}
	sb.finish(nil)
	return sb
}

func s16ToFloat(b []byte) []float32 {
	out := make([]float32, len(b)/2)
	for i := range out {
		out[i] = float32(int16(uint16(b[2*i])|uint16(b[2*i+1])<<8)) / 32768
	}
	return out
}

// segStream is a test stream with the PCM playback decodes from it.
type segStream struct {
	name   string
	format string
	data   []byte
	ref    []float32 // interleaved, nch values per sample frame
	nch    int
	rate   int
}

func (s segStream) total() int64 { return int64(len(s.ref) / s.nch) }

// mp3Case decodes data the way playback does (newMP3Stream from byte 0).
func mp3Case(tb testing.TB, name string, data []byte) segStream {
	tb.Helper()
	ms, err := newMP3Stream(segBuffer(tb, data, false))
	if err != nil {
		tb.Fatal(err)
	}
	pcm, err := io.ReadAll(ms)
	if err != nil {
		tb.Fatal(err)
	}
	return segStream{name: name, format: "MP3_128", data: data, ref: s16ToFloat(pcm), nch: 2, rate: ms.SampleRate()}
}

// flacCase decodes data with mewkiz/flac from the start. For 16-bit stereo
// it also checks that this is what playback's flacStream yields, so the
// reference is on playback's timeline.
func flacCase(tb testing.TB, name string, data []byte) segStream {
	tb.Helper()
	st, err := flac.New(bytes.NewReader(data))
	if err != nil {
		tb.Fatal(err)
	}
	nch, bps := int(st.Info.NChannels), int(st.Info.BitsPerSample)
	scale := 1 / float32(int64(1)<<(bps-1))
	var ref []float32
	for {
		f, err := st.ParseNext()
		if err != nil {
			break
		}
		for i := 0; i < int(f.BlockSize); i++ {
			for _, sf := range f.Subframes {
				ref = append(ref, float32(sf.Samples[i])*scale)
			}
		}
	}
	if nch == 2 && bps == 16 {
		fs, err := newFLACStream(segBuffer(tb, data, false))
		if err != nil {
			tb.Fatal(err)
		}
		pcm, _ := io.ReadAll(fs)
		// flacStream clamps to 16 bits; makeFLAC's sawtooth overshoots them.
		clamped := make([]float32, len(ref))
		for i, v := range ref {
			clamped[i] = max(-1, min(v, 32767.0/32768))
		}
		samePCM(tb, "flacStream vs reference", s16ToFloat(pcm), clamped)
	}
	return segStream{name: name, format: "FLAC", data: data, ref: ref, nch: nch, rate: int(st.Info.SampleRate)}
}

var (
	segStreamsOnce sync.Once
	segStreamsAll  []segStream
)

// segStreams returns the shared test streams; their reference decodes are
// computed once (go-mp3 is slow under the race detector) and are read-only.
func segStreams(tb testing.TB) []segStream {
	tb.Helper()
	segStreamsOnce.Do(func() { segStreamsAll = buildSegStreams(tb) })
	if segStreamsAll == nil {
		tb.Fatal("building the test streams failed in an earlier test")
	}
	return segStreamsAll
}

func buildSegStreams(tb testing.TB) []segStream {
	tb.Helper()
	vbr := readFixture(tb, "synth-vbr-44100-stereo.mp3")
	return []segStream{
		mp3Case(tb, "mp3-vbr-stereo", vbr),
		mp3Case(tb, "mp3-vbr-stereo-looped", loopMP3(vbr, 3)),
		mp3Case(tb, "mp3-cbr-mono", readFixture(tb, "lowrate-32k-44100-mono.mp3")),
		mp3Case(tb, "mp3-mpeg2-mono", readFixture(tb, "lowrate-16k-22050-mono.mp3")),
		flacCase(tb, "flac-16-stereo", synthFLAC(5.3, 44100, 2, 16, 4096)),
		flacCase(tb, "flac-24-mono-48k", synthFLAC(2.1, 48000, 1, 24, 1152)),
		flacCase(tb, "flac-sawtooth", makeFLAC(40, 4096)),
	}
}

func samePCM(tb testing.TB, what string, got, want []float32) {
	tb.Helper()
	if len(got) != len(want) {
		tb.Fatalf("%s: got %d samples, want %d", what, len(got), len(want))
	}
	for i := range got {
		if got[i] != want[i] {
			tb.Fatalf("%s: sample %d differs: got %v, want %v", what, i, got[i], want[i])
		}
	}
}

// checkHead asserts seg is the first dur of s, sample for sample.
func checkHead(tb testing.TB, s segStream, seg *Segment, dur time.Duration) {
	tb.Helper()
	want := min(segFrames(dur, s.rate), s.total())
	if seg.StartSample != 0 || !seg.Exact || seg.Channels != s.nch || seg.SampleRate != s.rate {
		tb.Fatalf("head: start=%d exact=%v ch=%d rate=%d, want 0 true %d %d",
			seg.StartSample, seg.Exact, seg.Channels, seg.SampleRate, s.nch, s.rate)
	}
	samePCM(tb, "head", seg.PCM, s.ref[:want*int64(s.nch)])
}

// checkTail asserts seg is the last dur of s, sample for sample, and says so.
func checkTail(tb testing.TB, s segStream, seg *Segment, dur time.Duration) {
	tb.Helper()
	start := max(0, s.total()-segFrames(dur, s.rate))
	if seg.StartSample != start || !seg.Exact || seg.TotalSamples != s.total() ||
		seg.Channels != s.nch || seg.SampleRate != s.rate {
		tb.Fatalf("tail: start=%d exact=%v total=%d ch=%d rate=%d, want %d true %d %d %d",
			seg.StartSample, seg.Exact, seg.TotalSamples, seg.Channels, seg.SampleRate,
			start, s.total(), s.nch, s.rate)
	}
	samePCM(tb, "tail", seg.PCM, s.ref[start*int64(s.nch):])
	if seg.Frames() != int(s.total()-start) {
		tb.Fatalf("tail: Frames() = %d, want %d", seg.Frames(), s.total()-start)
	}
}

// Head and tail segments are bit-identical to the same span of a decode from
// the start, at the exact position reported, for every format and for both
// kinds of streamBuffer.
func TestDecodeSegmentMatchesFullDecode(t *testing.T) {
	withSpillWindow(t, 32*1024) // most of each stream is only in the spill file
	ctx := context.Background()
	for _, s := range segStreams(t) {
		for _, spill := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/spill=%v", s.name, spill), func(t *testing.T) {
				sb := segBuffer(t, s.data, spill)
				// Longer than the track (the whole of it comes back) only
				// for the short streams: go-mp3 is slow under the race
				// detector.
				durs := []time.Duration{120 * time.Millisecond, 900 * time.Millisecond}
				if spill {
					durs = durs[1:]
				} else if s.total() < int64(3*s.rate) || s.format == "FLAC" {
					durs = append(durs, time.Hour)
				}
				for _, dur := range durs {
					seg, err := decodeSegment(ctx, sb, s.format, SegmentHead, dur)
					if err != nil {
						t.Fatalf("head %v: %v", dur, err)
					}
					checkHead(t, s, seg, min(dur, MaxSegmentDur))
					seg, err = decodeSegment(ctx, sb, s.format, SegmentTail, dur)
					if err != nil {
						t.Fatalf("tail %v: %v", dur, err)
					}
					checkTail(t, s, seg, min(dur, MaxSegmentDur))
				}
			})
		}
	}
}

func walkAll(tb testing.TB, data []byte) (recs []mp3FrameRec, rate int) {
	tb.Helper()
	rate, err := walkMP3Frames(bufio.NewReader(bytes.NewReader(data)), func(f mp3FrameRec) { recs = append(recs, f) })
	if err != nil {
		tb.Fatal(err)
	}
	return recs, rate
}

// The frame walk must count exactly the frames go-mp3 decodes, or tail
// positions would be off by whole frames.
func TestWalkMP3FramesCountsWhatPlaybackDecodes(t *testing.T) {
	for _, s := range segStreams(t)[:4] {
		recs, rate := walkAll(t, s.data)
		if len(recs) == 0 {
			t.Fatalf("%s: no frames walked", s.name)
		}
		last := recs[len(recs)-1]
		if got := last.start + int64(last.samples); got != s.total() || rate != s.rate {
			t.Fatalf("%s: walk: %d samples at %d Hz, playback decodes %d at %d Hz", s.name, got, rate, s.total(), s.rate)
		}
	}
	// Streams with something other than frames around the audio.
	id3v1 := slices.Concat([]byte("TAG"), make([]byte, 125))
	for _, name := range []string{"synth-vbr-44100-stereo.mp3", "lowrate-32k-44100-mono.mp3"} {
		data := readFixture(t, name)
		variants := map[string][]byte{
			"id3v1-trailer":  slices.Concat(data, id3v1),
			"truncated":      data[:len(data)-37],
			"leading-zeroes": slices.Concat(make([]byte, 700), data),
		}
		for vname, v := range variants {
			t.Run(name+"/"+vname, func(t *testing.T) {
				s := mp3Case(t, name, v)
				recs, rate := walkAll(t, v)
				if len(recs) == 0 {
					t.Fatal("no frames walked")
				}
				last := recs[len(recs)-1]
				if got := last.start + int64(last.samples); got != s.total() || rate != s.rate {
					t.Fatalf("walk: %d samples at %d Hz, playback decodes %d at %d Hz", got, rate, s.total(), s.rate)
				}
			})
		}
	}
}

// Every start frame decodeMP3Tail may pick gives the same samples as a decode
// from the start, including the ones that begin mid-reservoir.
func TestMP3TailStartFramesAreExact(t *testing.T) {
	ctx := context.Background()
	for _, s := range segStreams(t)[:4] {
		t.Run(s.name, func(t *testing.T) {
			sb := segBuffer(t, s.data, false)
			recs, _ := walkAll(t, s.data)
			rec := func(i int64) mp3FrameRec { return recs[i] }
			warm := 0 // starts that needed the reservoir warm-up and worked
			// A handful of targets spread over the stream, the last frame
			// included.
			step := max(1, int64(len(recs)-1)/5)
			for k := int64(len(recs) - 1); k > 0; k -= step {
				target := recs[k].start + 17
				want := min(int64(2*1152), s.total()-target)
				ok := 0
				for _, j := range mp3TailStarts(rec, 0, k) {
					if k-j > mp3TailWarmMax+mp3TailSettle+4 {
						continue // the decode-from-the-start fallback: slow, and trivially exact
					}
					pcm, reached, err := mp3TailFrom(ctx, sb, recs[j].off, target-recs[j].start, want)
					if err != nil {
						if reached {
							t.Fatalf("frame %d from %d: failed inside the segment: %v", k, j, err)
						}
						continue
					}
					samePCM(t, fmt.Sprintf("frame %d from %d", k, j), pcm, s.ref[target*2:(target+want)*2])
					ok++
					if j != 0 && recs[j].mainBegin != 0 {
						warm++
					}
				}
				if ok == 0 {
					t.Fatalf("frame %d: no start frame worked", k)
				}
			}
			t.Logf("%d frames, %d mid-reservoir starts verified", len(recs), warm)
		})
	}
}

// A FLAC whose STREAMINFO does not record the length is measured from its
// last frames; one behind an ID3v2 tag is found past the tag.
func TestDecodeSegmentFLACVariants(t *testing.T) {
	ctx := context.Background()
	base := synthFLAC(5.3, 44100, 2, 16, 4096)
	s := flacCase(t, "flac", base)

	noTotal := bytes.Clone(base)
	// STREAMINFO starts at byte 8; its 36-bit sample count is the low nibble
	// of byte 13 and bytes 14-17.
	noTotal[8+13] &= 0xF0
	copy(noTotal[8+14:8+18], []byte{0, 0, 0, 0})

	tagged := slices.Concat([]byte{'I', 'D', '3', 4, 0, 0, 0, 0, 0x02, 0x10}, make([]byte, 2<<7|0x10), base)

	for name, data := range map[string][]byte{"no-total": noTotal, "id3v2": tagged} {
		t.Run(name, func(t *testing.T) {
			sb := segBuffer(t, data, false)
			for _, dur := range []time.Duration{300 * time.Millisecond, 2 * time.Second} {
				seg, err := decodeSegment(ctx, sb, "FLAC", SegmentTail, dur)
				if err != nil {
					t.Fatal(err)
				}
				checkTail(t, s, seg, dur)
				seg, err = decodeSegment(ctx, sb, "FLAC", SegmentHead, dur)
				if err != nil {
					t.Fatal(err)
				}
				checkHead(t, s, seg, dur)
			}
		})
	}
}

// The byte offset guessed from the average bitrate is far off when one part
// of the track costs almost nothing to encode. The tail must come out exact
// whether the guess lands long before the target or past it.
func TestDecodeSegmentFLACUnevenBitrate(t *testing.T) {
	gains := map[string]func(float64) float64{
		"silent-end":   func(t float64) float64 { return b2f(t < 2) },
		"silent-start": func(t float64) float64 { return b2f(t >= 6) },
	}
	for name, gain := range gains {
		t.Run(name, func(t *testing.T) {
			s := flacCase(t, name, synthFLACGain(8, 44100, 2, 16, 4096, gain))
			sb := segBuffer(t, s.data, false)
			for _, dur := range []time.Duration{time.Second, 2500 * time.Millisecond} {
				seg, err := decodeSegment(context.Background(), sb, "FLAC", SegmentTail, dur)
				if err != nil {
					t.Fatal(err)
				}
				checkTail(t, s, seg, dur)
			}
		})
	}
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// A fixed-blocksize FLAC whose STREAMINFO gives a block size range cannot be
// placed by frame number alone: the position is reported, flagged inexact.
func TestDecodeSegmentFLACFlagsUnknownBlockSize(t *testing.T) {
	data := synthFLAC(3, 44100, 2, 16, 4096)
	data[8], data[9] = 0x04, 0x00 // min block size 1024, max stays 4096
	seg, err := decodeSegment(context.Background(), segBuffer(t, data, false), "FLAC", SegmentTail, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if seg.Exact {
		t.Fatal("tail of a stream with an ambiguous block size must not be reported exact")
	}
}

// The head can be decoded while the stream is still arriving; the tail is
// refused until the download is complete.
func TestDecodeSegmentWhileDownloading(t *testing.T) {
	for _, s := range []segStream{segStreams(t)[1], segStreams(t)[4]} {
		t.Run(s.name, func(t *testing.T) {
			ctx := context.Background()
			half := len(s.data) / 2
			sb := newStreamBuffer()
			t.Cleanup(sb.close)
			sb.append(s.data[:half])

			if _, err := decodeSegment(ctx, sb, s.format, SegmentTail, time.Second); !errors.Is(err, ErrSegmentNotReady) {
				t.Fatalf("tail while downloading: err = %v, want ErrSegmentNotReady", err)
			}
			// A head that fits in what has arrived needs nothing more.
			seg, err := decodeSegment(ctx, sb, s.format, SegmentHead, 400*time.Millisecond)
			if err != nil {
				t.Fatal(err)
			}
			checkHead(t, s, seg, 400*time.Millisecond)

			// A head that reaches past it waits for the rest.
			type result struct {
				seg *Segment
				err error
			}
			done := make(chan result, 1)
			go func() {
				seg, err := decodeSegment(ctx, sb, s.format, SegmentHead, time.Hour)
				done <- result{seg, err}
			}()
			for rest := s.data[half:]; len(rest) > 0; {
				n := min(len(rest), 4096)
				sb.append(rest[:n])
				rest = rest[n:]
				runtime.Gosched()
			}
			sb.finish(nil)
			r := <-done
			if r.err != nil {
				t.Fatal(r.err)
			}
			checkHead(t, s, r.seg, MaxSegmentDur)

			seg, err = decodeSegment(ctx, sb, s.format, SegmentTail, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			checkTail(t, s, seg, time.Second)
		})
	}
}

// A decode parked on a download that never delivers returns when its context
// ends or the source is torn down, and a failed download is reported.
func TestDecodeSegmentStalledDownload(t *testing.T) {
	for _, s := range []segStream{segStreams(t)[1], segStreams(t)[4]} {
		t.Run(s.name, func(t *testing.T) {
			half := s.data[:len(s.data)/2]

			sb := newStreamBuffer()
			sb.append(half)
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
			defer cancel()
			if _, err := decodeSegment(ctx, sb, s.format, SegmentHead, time.Hour); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("stalled head: err = %v, want deadline exceeded", err)
			}

			errc := make(chan error, 1)
			go func() {
				_, err := decodeSegment(context.Background(), sb, s.format, SegmentHead, time.Hour)
				errc <- err
			}()
			sb.close()
			if err := <-errc; !errors.Is(err, ErrSegmentSourceClosed) {
				t.Fatalf("closed source: err = %v, want ErrSegmentSourceClosed", err)
			}
			if _, err := decodeSegment(context.Background(), sb, s.format, SegmentTail, time.Second); !errors.Is(err, ErrSegmentSourceClosed) {
				t.Fatalf("tail of closed source: err = %v, want ErrSegmentSourceClosed", err)
			}

			boom := errors.New("boom")
			failed := newStreamBuffer()
			failed.append(half)
			failed.finish(boom)
			for _, pos := range []SegmentPos{SegmentHead, SegmentTail} {
				if _, err := decodeSegment(context.Background(), failed, s.format, pos, time.Hour); !errors.Is(err, boom) {
					t.Fatalf("%v of failed download: err = %v, want the download error", pos, err)
				}
			}
		})
	}
}

// countdownCtx reports cancellation from its nth Err call on, which cancels
// a decode at a fixed point in its work instead of at a wall-clock time.
type countdownCtx struct {
	context.Context
	left atomic.Int64
}

func (c *countdownCtx) Err() error {
	if c.left.Add(-1) < 0 {
		return context.Canceled
	}
	return nil
}

func TestDecodeSegmentCancels(t *testing.T) {
	for _, s := range []segStream{segStreams(t)[1], segStreams(t)[4]} {
		sb := segBuffer(t, s.data, false)
		for _, pos := range []SegmentPos{SegmentHead, SegmentTail} {
			for _, n := range []int64{0, 1, 3, 30} {
				t.Run(fmt.Sprintf("%s/%v/after-%d", s.name, pos, n), func(t *testing.T) {
					ctx := &countdownCtx{Context: context.Background()}
					ctx.left.Store(n)
					seg, err := decodeSegment(ctx, sb, s.format, pos, time.Hour)
					if !errors.Is(err, context.Canceled) || seg != nil {
						t.Fatalf("err = %v (segment %v), want context.Canceled and no segment", err, seg != nil)
					}
				})
			}
		}
	}
}

// Segment decodes run next to the playback pipeline of the same source
// (download appending, the decode goroutine reading, the ring being drained)
// without changing a byte of what playback gets. Run with -race.
func TestDecodeSegmentAlongsidePlayback(t *testing.T) {
	withSpillWindow(t, 32*1024)
	streams := segStreams(t)
	for _, s := range []segStream{streams[1], streams[4]} {
		for _, spill := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/spill=%v", s.name, spill), func(t *testing.T) {
				src := newSource(&deezer.StreamPlan{TrackID: "42", Format: s.format, Encrypted: !spill}, 1000)
				t.Cleanup(src.kill)
				cache := NewSegmentCache(0, 0)
				ctx := context.Background()
				const dur = 700 * time.Millisecond

				var wg sync.WaitGroup
				fail := make(chan error, 16)
				wg.Add(1)
				go func() { // the download
					defer wg.Done()
					for rest := s.data; len(rest) > 0; {
						n := min(len(rest), 8192)
						src.sb.append(rest[:n])
						rest = rest[n:]
						runtime.Gosched()
					}
					src.sb.finish(nil)
				}()
				go src.decode() // parks at the end of the stream until kill

				var played []byte
				wg.Add(1)
				go func() { // the audio callback
					defer wg.Done()
					buf := make([]byte, 4096)
					for {
						n := src.ring.read(buf)
						played = append(played, buf[:n]...)
						if n == 0 {
							if src.eof.Load() && src.ring.buffered() == 0 {
								return
							}
							time.Sleep(200 * time.Microsecond)
						}
					}
				}()
				var heads, tails [3]*Segment
				for i := range heads {
					wg.Add(2)
					go func() {
						defer wg.Done()
						seg, _, _, err := src.CachedSegment(ctx, cache, SegmentHead, dur)
						if err != nil {
							fail <- fmt.Errorf("head: %w", err)
						}
						heads[i] = seg
					}()
					go func() {
						defer wg.Done()
						if err := src.WaitDownloaded(ctx); err != nil {
							fail <- fmt.Errorf("wait: %w", err)
							return
						}
						seg, _, _, err := src.CachedSegment(ctx, cache, SegmentTail, dur)
						if err != nil {
							fail <- fmt.Errorf("tail: %w", err)
						}
						tails[i] = seg
					}()
				}
				wg.Wait()
				close(fail)
				for err := range fail {
					t.Fatal(err)
				}
				for i := range heads {
					checkHead(t, s, heads[i], dur)
					checkTail(t, s, tails[i], dur)
				}
				if s.nch == 2 {
					samePCM(t, "playback", s16ToFloat(played), s.ref)
				}
				if cache.Len() != 2 {
					t.Fatalf("cache holds %d segments, want the head and the tail", cache.Len())
				}
			})
		}
	}
}

func TestSegmentCache(t *testing.T) {
	key := func(id string) SegmentKey {
		return SegmentKey{TrackID: id, Format: "MP3_320", Pos: SegmentHead, Dur: DefaultSegmentDur}
	}
	seg := func(n int) *Segment { return &Segment{PCM: make([]float32, n), Channels: 2, SampleRate: 44100} }

	t.Run("evicts least recently used by count", func(t *testing.T) {
		c := NewSegmentCache(2, 0)
		c.Put(key("a"), seg(10))
		c.Put(key("b"), seg(10))
		if _, _, ok := c.Get(key("a")); !ok { // a is now the fresher one
			t.Fatal("a missing")
		}
		c.Put(key("c"), seg(10))
		if _, _, ok := c.Get(key("b")); ok {
			t.Fatal("b should have been evicted")
		}
		if _, _, ok := c.Get(key("a")); !ok || c.Len() != 2 {
			t.Fatalf("a evicted or wrong size (len %d)", c.Len())
		}
	})

	t.Run("bounds pcm bytes", func(t *testing.T) {
		c := NewSegmentCache(10, 1000) // 250 float32
		c.Put(key("a"), seg(100))
		c.Put(key("b"), seg(100))
		c.Put(key("c"), seg(100))
		if c.Len() != 2 || c.PCMBytes() != 800 {
			t.Fatalf("len %d bytes %d, want 2 and 800", c.Len(), c.PCMBytes())
		}
		c.Put(key("huge"), seg(1000)) // over the bound on its own: kept, alone
		if _, _, ok := c.Get(key("huge")); !ok || c.Len() != 1 {
			t.Fatalf("oversized segment not kept alone (len %d)", c.Len())
		}
	})

	t.Run("analysis and DropPCM", func(t *testing.T) {
		c := NewSegmentCache(0, 0)
		if c.SetAnalysis(key("a"), "x") {
			t.Fatal("SetAnalysis on a missing entry reported true")
		}
		orig := seg(64)
		orig.StartSample, orig.Exact, orig.TotalSamples = 1234, true, 9999
		c.Put(key("a"), orig)
		if !c.SetAnalysis(key("a"), 128.5) {
			t.Fatal("SetAnalysis failed")
		}
		c.DropPCM(key("a"))
		got, an, ok := c.Get(key("a"))
		if !ok || an != 128.5 || got.PCM != nil || got.StartSample != 1234 || !got.Exact || got.TotalSamples != 9999 {
			t.Fatalf("after DropPCM: %+v analysis %v ok %v", got, an, ok)
		}
		if c.PCMBytes() != 0 || len(orig.PCM) != 64 {
			t.Fatalf("bytes %d, caller's PCM len %d", c.PCMBytes(), len(orig.PCM))
		}
		c.Remove(key("a"))
		if c.Len() != 0 {
			t.Fatal("Remove left the entry")
		}
	})

	t.Run("Load decodes once", func(t *testing.T) {
		c := NewSegmentCache(0, 0)
		var calls atomic.Int32
		release := make(chan struct{})
		var wg sync.WaitGroup
		got := make([]*Segment, 8)
		for i := range got {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s, err := c.Load(context.Background(), key("a"), func(context.Context) (*Segment, error) {
					calls.Add(1)
					<-release
					return seg(8), nil
				})
				if err != nil {
					t.Error(err)
				}
				got[i] = s
			}()
		}
		close(release)
		wg.Wait()
		if calls.Load() != 1 {
			t.Fatalf("decode ran %d times, want 1", calls.Load())
		}
		for _, s := range got {
			if s != got[0] {
				t.Fatal("callers got different segments")
			}
		}
	})

	t.Run("Load does not cache errors", func(t *testing.T) {
		c := NewSegmentCache(0, 0)
		boom := errors.New("boom")
		if _, err := c.Load(context.Background(), key("a"), func(context.Context) (*Segment, error) { return nil, boom }); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
		s, err := c.Load(context.Background(), key("a"), func(context.Context) (*Segment, error) { return seg(4), nil })
		if err != nil || s == nil || c.Len() != 1 {
			t.Fatalf("retry: seg %v err %v len %d", s, err, c.Len())
		}
	})

	t.Run("waiter takes over from a cancelled decoder", func(t *testing.T) {
		c := NewSegmentCache(0, 0)
		leaderCtx, cancelLeader := context.WithCancel(context.Background())
		started := make(chan struct{})
		leaderDone := make(chan error, 1)
		go func() {
			_, err := c.Load(leaderCtx, key("a"), func(ctx context.Context) (*Segment, error) {
				close(started)
				<-ctx.Done()
				return nil, ctx.Err()
			})
			leaderDone <- err
		}()
		<-started
		waiterDone := make(chan *Segment, 1)
		go func() {
			s, err := c.Load(context.Background(), key("a"), func(context.Context) (*Segment, error) { return seg(4), nil })
			if err != nil {
				t.Error(err)
			}
			waiterDone <- s
		}()
		cancelLeader()
		if err := <-leaderDone; !errors.Is(err, context.Canceled) {
			t.Fatalf("leader err = %v", err)
		}
		if s := <-waiterDone; s == nil {
			t.Fatal("waiter got no segment")
		}
	})
}

// A key names a track, not a source: what ended the decoding caller's own
// source (closed, still downloading) must not be handed to a caller waiting
// with a different source of the same track.
func TestSegmentCacheWaiterIgnoresOtherSourcesFate(t *testing.T) {
	key := SegmentKey{TrackID: "a", Format: "MP3_320", Pos: SegmentTail, Dur: DefaultSegmentDur}
	for _, fate := range []error{ErrSegmentSourceClosed, ErrSegmentNotReady} {
		t.Run(fate.Error(), func(t *testing.T) {
			c := NewSegmentCache(0, 0)
			started, release := make(chan struct{}), make(chan struct{})
			leaderDone := make(chan error, 1)
			go func() {
				_, err := c.Load(context.Background(), key, func(context.Context) (*Segment, error) {
					close(started)
					<-release
					return nil, fmt.Errorf("decode: %w", fate)
				})
				leaderDone <- err
			}()
			<-started
			type result struct {
				seg *Segment
				err error
			}
			waiterDone := make(chan result, 1)
			go func() {
				seg, err := c.Load(context.Background(), key, func(context.Context) (*Segment, error) {
					return &Segment{PCM: make([]float32, 4), Channels: 2, SampleRate: 44100}, nil
				})
				waiterDone <- result{seg, err}
			}()
			time.Sleep(20 * time.Millisecond) // let the waiter park behind the leader
			close(release)
			if err := <-leaderDone; !errors.Is(err, fate) {
				t.Fatalf("leader err = %v, want its own %v", err, fate)
			}
			if r := <-waiterDone; r.err != nil || r.seg == nil {
				t.Fatalf("waiter: seg %v err %v, want its own decode", r.seg != nil, r.err)
			}
		})
	}
}

// After DropPCM the entry still answers Get with its position and analysis,
// but Load never hands out a segment without samples: it decodes again and
// keeps the analysis.
func TestSegmentCacheLoadAfterDropPCM(t *testing.T) {
	s := segStreams(t)[0]
	src := newSource(&deezer.StreamPlan{TrackID: "9", Format: s.format, Encrypted: true}, 2000)
	t.Cleanup(src.kill)
	src.sb.append(s.data)
	src.sb.finish(nil)
	cache := NewSegmentCache(0, 0)
	ctx := context.Background()
	const dur = 500 * time.Millisecond

	first, key, cached, err := src.CachedSegment(ctx, cache, SegmentTail, dur)
	if err != nil || !cached {
		t.Fatalf("first load: cached %v err %v", cached, err)
	}
	cache.SetAnalysis(key, "beats")
	cache.DropPCM(key)
	if got, an, ok := cache.Get(key); !ok || got.PCM != nil || an != "beats" || got.StartSample != first.StartSample {
		t.Fatalf("Get after DropPCM: %+v analysis %v ok %v", got, an, ok)
	}

	again, _, _, err := src.CachedSegment(ctx, cache, SegmentTail, dur)
	if err != nil {
		t.Fatal(err)
	}
	if again.PCM == nil {
		t.Fatal("Load returned a segment without PCM")
	}
	checkTail(t, s, again, dur)
	if got, an, ok := cache.Get(key); !ok || got != again || an != "beats" {
		t.Fatalf("after reload: same segment %v analysis %v ok %v", got == again, an, ok)
	}
	if cache.PCMBytes() == 0 || cache.Len() != 1 {
		t.Fatalf("cache: %d bytes, %d entries", cache.PCMBytes(), cache.Len())
	}
}

// Only one segment decode runs at a time; a caller queued behind another
// gives up when its context ends.
func TestDecodeSegmentOneAtATime(t *testing.T) {
	s := segStreams(t)[0]
	sb := segBuffer(t, s.data, false)
	segmentDecodeSlot <- struct{}{} // another decode is running
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	_, err := decodeSegment(ctx, sb, s.format, SegmentHead, time.Second)
	cancel()
	<-segmentDecodeSlot
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("queued decode: err = %v, want deadline exceeded", err)
	}
	seg, err := decodeSegment(context.Background(), sb, s.format, SegmentHead, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	checkHead(t, s, seg, time.Second)
}

// A track shorter than the requested segment does not get a buffer sized for
// the whole request.
func TestDecodeSegmentSizesBufferToTrack(t *testing.T) {
	streams := segStreams(t)
	for _, s := range []segStream{streams[0], streams[4]} {
		sb := segBuffer(t, s.data, false)
		limit := (segUnknownLenSecs + 1) * s.rate * s.nch
		for _, trackDur := range []time.Duration{0, 2 * time.Second} {
			for _, pos := range []SegmentPos{SegmentHead, SegmentTail} {
				seg, err := decodeSegmentHint(context.Background(), sb, s.format, pos, MaxSegmentDur, trackDur)
				if err != nil {
					t.Fatal(err)
				}
				if seg.Frames() != int(s.total()) {
					t.Fatalf("%s %v: %d frames, want the whole track (%d)", s.name, pos, seg.Frames(), s.total())
				}
				if cap(seg.PCM) > limit {
					t.Fatalf("%s %v: PCM capacity %d for a %d-sample track", s.name, pos, cap(seg.PCM), len(seg.PCM))
				}
			}
		}
	}
}

// An MP3 tail is only called exact when the decoder produced exactly the
// samples the frame walk counted after the target.
func TestMP3TailSegmentCrossChecksLength(t *testing.T) {
	const total, target = 100000, 60000
	if seg := mp3TailSegment(make([]float32, (total-target)*2), 44100, target, total); !seg.Exact {
		t.Fatal("matching length must be exact")
	}
	for _, frames := range []int{total - target - 1152, total - target + 1152, 0} {
		seg := mp3TailSegment(make([]float32, frames*2), 44100, target, total)
		if seg.Exact {
			t.Fatalf("%d frames decoded where the walk counted %d: must not be exact", frames, total-target)
		}
		if seg.StartSample != target || seg.TotalSamples != total {
			t.Fatalf("position lost: %+v", seg)
		}
	}
}

func TestSourceSegmentKey(t *testing.T) {
	full := newSource(&deezer.StreamPlan{TrackID: "7", Format: "MP3_128", Encrypted: true}, 1000)
	preview := newSource(&deezer.StreamPlan{TrackID: "7", Format: "MP3_128", Preview: true}, 1000)
	anon := newSource(&deezer.StreamPlan{Format: "MP3_128", Encrypted: true}, 1000)
	for _, s := range []*source{full, preview, anon} {
		t.Cleanup(s.kill)
	}
	kf, ok := full.segmentKey(SegmentTail, 0)
	if !ok || kf.Dur != DefaultSegmentDur || kf.Pos != SegmentTail {
		t.Fatalf("key = %+v ok %v", kf, ok)
	}
	if kp, _ := preview.segmentKey(SegmentTail, 0); kp == kf {
		t.Fatal("a preview and the full track share a key")
	}
	if kh, _ := full.segmentKey(SegmentHead, 0); kh == kf {
		t.Fatal("head and tail share a key")
	}
	if _, ok := anon.segmentKey(SegmentHead, 0); ok {
		t.Fatal("a stream without a track id must not be keyed")
	}
}

// BenchmarkDecodeSegment decodes a default 45 s segment and reports how many
// times faster than real time that is.
func BenchmarkDecodeSegment(b *testing.B) {
	vbr := readFixture(b, "synth-vbr-44100-stereo.mp3")
	cases := []struct {
		name, format string
		data         []byte
	}{
		{"mp3", "MP3_128", loopMP3(vbr, 45)},                // 90 s
		{"flac", "FLAC", synthFLAC(90, 44100, 2, 16, 4096)}, // 90 s
	}
	for _, c := range cases {
		sb := segBuffer(b, c.data, false)
		for _, pos := range []SegmentPos{SegmentHead, SegmentTail} {
			b.Run(c.name+"/"+pos.String(), func(b *testing.B) {
				var frames, rate int
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					// The track length is known, as it is for a real source.
					seg, err := decodeSegmentHint(context.Background(), sb, c.format, pos, DefaultSegmentDur, 90*time.Second)
					if err != nil {
						b.Fatal(err)
					}
					frames, rate = seg.Frames(), seg.SampleRate
				}
				audio := float64(frames) / float64(rate) * float64(b.N)
				b.ReportMetric(audio/b.Elapsed().Seconds(), "x_realtime")
			})
		}
	}
}

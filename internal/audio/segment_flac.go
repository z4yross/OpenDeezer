package audio

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/mewkiz/flac/frame"
)

// FLAC segments.
//
// FLAC frames are self-contained and each header states where the frame sits
// in the track: the sample number in a variable-blocksize stream, the frame
// number (times the stream's block size) in a fixed-blocksize one. So the
// tail needs neither a SEEKTABLE nor a scan of the whole file, which is what
// mewkiz/flac's Stream.Seek falls back to (it parses every frame to build a
// table). decodeFLACTail guesses a byte offset from the average bitrate,
// searches forward for a frame sync, and accepts a candidate only when the
// header's CRC-8, its stream parameters and the whole frame's CRC-16 check
// out. The position then comes from that header, not from the guess, so it
// is exact however far off the guess was; a guess that lands past the target
// is simply retried further back.
//
// Frames are decoded with frame.Parse directly, so samples are bit-identical
// to what flacStream produces before its conversion to 16-bit stereo.

const (
	// flacScanLimit is how far past a guessed offset a frame is looked for.
	// The largest frame of a 24-bit/192 kHz stereo stream is well under this.
	flacScanLimit = 2 << 20
	// flacBackoff is how far before the guess the first search starts.
	flacBackoff = 64 << 10
)

// flacInfo is what the segment decoder needs from STREAMINFO.
type flacInfo struct {
	dataStart int64 // offset of the first audio frame
	rate      int
	nch       int
	bps       int
	minBlock  int
	maxBlock  int
	total     int64 // sample frames in the stream, 0 when not recorded
}

// readFLACInfo reads the metadata that precedes the audio frames (past an
// ID3v2 tag, as mewkiz/flac allows) and leaves r at the first frame.
func readFLACInfo(r *bufio.Reader) (flacInfo, error) {
	var info flacInfo
	var off int64
	skip := func(n int) error {
		d, err := r.Discard(n)
		off += int64(d)
		return unexpectedEOF(err)
	}
	head, err := r.Peek(10)
	if err != nil {
		return info, unexpectedEOF(err)
	}
	if string(head[:3]) == "ID3" {
		size := int(head[6]&0x7F)<<21 | int(head[7]&0x7F)<<14 | int(head[8]&0x7F)<<7 | int(head[9]&0x7F)
		if head[5]&0x10 != 0 {
			size += 10 // footer
		}
		if err := skip(10 + size); err != nil {
			return info, err
		}
	}
	sig, err := r.Peek(4)
	if err != nil {
		return info, unexpectedEOF(err)
	}
	if string(sig) != "fLaC" {
		return info, fmt.Errorf("%w: not a FLAC stream", ErrSegmentUnsupported)
	}
	if err := skip(4); err != nil {
		return info, err
	}
	for first := true; ; first = false {
		h, err := r.Peek(4)
		if err != nil {
			return info, unexpectedEOF(err)
		}
		isLast := h[0]&0x80 != 0
		kind := h[0] & 0x7F
		length := int(h[1])<<16 | int(h[2])<<8 | int(h[3])
		if err := skip(4); err != nil {
			return info, err
		}
		if first {
			if kind != 0 || length < 34 {
				return info, fmt.Errorf("%w: FLAC stream without STREAMINFO", ErrSegmentUnsupported)
			}
			b, err := r.Peek(34)
			if err != nil {
				return info, unexpectedEOF(err)
			}
			info.minBlock = int(binary.BigEndian.Uint16(b[0:]))
			info.maxBlock = int(binary.BigEndian.Uint16(b[2:]))
			x := binary.BigEndian.Uint64(b[10:])
			info.rate = int(x >> 44)
			info.nch = int(x>>41)&7 + 1
			info.bps = int(x>>36)&31 + 1
			info.total = int64(x & (1<<36 - 1))
		}
		if err := skip(length); err != nil {
			return info, err
		}
		if isLast {
			break
		}
	}
	if info.rate <= 0 || info.bps < 4 || info.bps > 32 {
		return info, fmt.Errorf("%w: bad FLAC STREAMINFO", ErrSegmentUnsupported)
	}
	info.dataStart = off
	return info, nil
}

func unexpectedEOF(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

// parseFrame reads one whole frame from r, which must be at a frame
// boundary. io.EOF is a clean end of stream.
func (info flacInfo) parseFrame(r io.Reader) (*frame.Frame, error) {
	f, err := frame.New(r)
	if err != nil {
		return nil, err
	}
	if f.BitsPerSample == 0 {
		f.BitsPerSample = uint8(info.bps) // "as in STREAMINFO"
	}
	if f.Channels.Count() != info.nch || int(f.BitsPerSample) != info.bps {
		return nil, errors.New("audio: FLAC frame does not match STREAMINFO")
	}
	if err := f.Parse(); err != nil {
		return nil, err
	}
	if len(f.Subframes) != info.nch {
		return nil, errors.New("audio: FLAC frame is missing channels")
	}
	for _, sf := range f.Subframes {
		if len(sf.Samples) < int(f.BlockSize) {
			return nil, errors.New("audio: short FLAC subframe")
		}
	}
	return f, nil
}

// framePos is the index of f's first sample frame in the track. exact is
// false for a fixed-blocksize frame when STREAMINFO does not pin down the
// block size its frame number counts in.
func (info flacInfo) framePos(f *frame.Frame) (pos int64, exact bool) {
	if !f.HasFixedBlockSize {
		return int64(f.Num), true
	}
	return int64(f.Num) * int64(info.maxBlock), info.maxBlock > 0 && info.minBlock == info.maxBlock
}

// flacCollector turns decoded frames into interleaved float PCM, dropping
// what lies before the wanted start.
type flacCollector struct {
	info  flacInfo
	pcm   []float32
	skip  int64 // sample frames still to drop
	want  int64 // sample frames still to take
	scale float32
}

// newFLACCollector drops skip sample frames, then takes up to want. expect
// is how many the caller thinks will come; it sizes the buffer, so a short
// track does not cost a full-length allocation.
func newFLACCollector(info flacInfo, skip, want, expect int64) *flacCollector {
	return &flacCollector{
		info:  info,
		pcm:   make([]float32, 0, max(0, min(want, expect))*int64(info.nch)),
		skip:  skip,
		want:  want,
		scale: 1 / float32(int64(1)<<(info.bps-1)),
	}
}

func (c *flacCollector) add(f *frame.Frame) {
	n := int64(f.BlockSize)
	from := min(c.skip, n)
	c.skip -= from
	to := min(n, from+c.want)
	c.want -= to - from
	for i := from; i < to; i++ {
		for _, sf := range f.Subframes {
			c.pcm = append(c.pcm, float32(sf.Samples[i])*c.scale)
		}
	}
}

// run decodes consecutive frames from r into c until c is full or the stream
// ends. Like playback, it treats a frame it cannot parse as the end.
func (c *flacCollector) run(ctx context.Context, r io.Reader) error {
	for c.want > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		f, err := c.info.parseFrame(r)
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return cerr
			}
			if errors.Is(err, errBufferClosed) {
				return err
			}
			return nil
		}
		c.add(f)
	}
	return nil
}

func decodeFLACHead(ctx context.Context, sb *streamBuffer, dur time.Duration) (*Segment, error) {
	br := newSegBufReader(ctx, sb, 0)
	info, err := readFLACInfo(br)
	if err != nil {
		return nil, err
	}
	expect := info.total
	if expect == 0 {
		expect = int64(segUnknownLenSecs * info.rate)
	}
	c := newFLACCollector(info, 0, segFrames(dur, info.rate), expect)
	if err := c.run(ctx, br); err != nil {
		return nil, err
	}
	total := info.total
	if total == 0 {
		total = -1
	}
	return &Segment{PCM: c.pcm, Channels: info.nch, SampleRate: info.rate, Exact: true, TotalSamples: total}, nil
}

func decodeFLACTail(ctx context.Context, sb *streamBuffer, dur time.Duration) (*Segment, error) {
	size, _, _, _ := sb.snapshot()
	info, err := readFLACInfo(newSegBufReader(ctx, sb, 0))
	if err != nil {
		return nil, err
	}
	if info.dataStart >= size {
		return nil, fmt.Errorf("%w: no FLAC frames", ErrSegmentUnsupported)
	}
	total := info.total
	if total == 0 {
		// STREAMINFO does not say how long the stream is: read it off the
		// last frames.
		if total, err = flacMeasure(ctx, sb, info, size); err != nil {
			return nil, err
		}
	}
	want := segFrames(dur, info.rate)
	target := max(0, total-want)

	// Find a frame at or before the target: start a little before the byte
	// the average bitrate suggests and back off while the frame found there
	// is already past it.
	span := float64(size - info.dataStart)
	guess := info.dataStart + int64(span*float64(target)/float64(max(1, total)))
	var (
		off   int64
		pos   int64
		exact bool
	)
	for back := int64(flacBackoff); ; back *= 4 {
		from := max(info.dataStart, guess-back)
		off, pos, exact, err = flacFindFrame(ctx, sb, info, from, size)
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		if errors.Is(err, errBufferClosed) {
			return nil, err
		}
		if err == nil && pos <= target {
			break
		}
		if from == info.dataStart {
			if err == nil {
				err = fmt.Errorf("%w: FLAC frames do not start at sample 0", ErrSegmentUnsupported)
			}
			return nil, err
		}
	}
	// The guess assumes an even bitrate; when the end of the track is much
	// cheaper to encode than the rest, the frame found can be far too early.
	// Move closer while that is clearly worth it.
	for i := 0; i < 4 && target-pos > int64(5*info.rate); i++ {
		next := off + int64(float64(size-off)*float64(target-pos)/float64(max(1, total-pos))) - flacBackoff
		if next <= off+flacBackoff {
			break
		}
		o, p, e, err := flacFindFrame(ctx, sb, info, next, size)
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		if err != nil || p > target || p <= pos {
			break
		}
		off, pos, exact = o, p, e
	}

	c := newFLACCollector(info, target-pos, want, total-target)
	if err := c.run(ctx, newSegBufReader(ctx, sb, off)); err != nil {
		return nil, err
	}
	return &Segment{PCM: c.pcm, Channels: info.nch, SampleRate: info.rate, StartSample: target, Exact: exact, TotalSamples: total}, nil
}

// flacHeadMin is how many header bytes plausibleHeader looks at.
const flacHeadMin = 4

// flacHeaderRates are the sample rates a frame header can name directly,
// by its 4-bit code.
var flacHeaderRates = [12]int{0, 88200, 176400, 192000, 8000, 16000, 22050, 24000, 32000, 44100, 48000, 96000}

// plausibleHeader is a cheap test of the first bytes of a would-be frame
// header, so that only a handful of offsets get the full parse.
func (info flacInfo) plausibleHeader(b []byte) bool {
	// 14-bit sync code, then a reserved zero bit.
	if b[0] != 0xFF || b[1]&0xFE != 0xF8 {
		return false
	}
	if b[2]>>4 == 0 { // reserved block size
		return false
	}
	if rc := b[2] & 0x0F; rc == 15 || (rc >= 1 && rc <= 11 && flacHeaderRates[rc] != info.rate) {
		return false
	}
	if ch := b[3] >> 4; ch > 10 || (ch < 8 && int(ch)+1 != info.nch) || (ch >= 8 && info.nch != 2) {
		return false
	}
	return b[3]&1 == 0 // reserved
}

// flacFindFrame returns the byte offset and track position of the first
// frame that starts at or after from. A candidate sync code is accepted only
// when the complete frame parses and both of its checksums match.
func flacFindFrame(ctx context.Context, sb *streamBuffer, info flacInfo, from, size int64) (off, pos int64, exact bool, err error) {
	end := min(size, from+flacScanLimit)
	buf := make([]byte, segReadChunk)
	carry := 0 // bytes kept from the previous chunk: a header may straddle two
	for at := from; at < end; {
		if err := ctx.Err(); err != nil {
			return 0, 0, false, err
		}
		n, rerr := sb.readAt(ctx, buf[carry:], at, false)
		if n == 0 {
			if rerr == nil || rerr == io.EOF {
				break
			}
			return 0, 0, false, rerr
		}
		b := buf[:carry+n]
		base := at - int64(carry)
		for i := 0; i+flacHeadMin <= len(b); i++ {
			if !info.plausibleHeader(b[i:]) {
				continue
			}
			f, perr := info.parseFrame(newSegBufReader(ctx, sb, base+int64(i)))
			if perr != nil {
				if cerr := ctx.Err(); cerr != nil {
					return 0, 0, false, cerr
				}
				if errors.Is(perr, errBufferClosed) {
					return 0, 0, false, perr
				}
				continue
			}
			pos, exact = info.framePos(f)
			return base + int64(i), pos, exact, nil
		}
		at += int64(n)
		carry = copy(buf, b[max(0, len(b)-(flacHeadMin-1)):])
	}
	return 0, 0, false, fmt.Errorf("%w: no FLAC frame found", ErrSegmentUnsupported)
}

// flacMeasure returns the stream's length in sample frames from the position
// and size of its last frame.
func flacMeasure(ctx context.Context, sb *streamBuffer, info flacInfo, size int64) (int64, error) {
	for back := int64(512 << 10); ; back *= 4 {
		from := max(info.dataStart, size-back)
		off, pos, _, err := flacFindFrame(ctx, sb, info, from, size)
		if err != nil {
			if from == info.dataStart || ctx.Err() != nil || errors.Is(err, errBufferClosed) {
				return 0, err
			}
			continue
		}
		r := newSegBufReader(ctx, sb, off)
		end := pos
		for {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
			f, err := info.parseFrame(r)
			if err != nil {
				if errors.Is(err, errBufferClosed) {
					return 0, err
				}
				break
			}
			end += int64(f.BlockSize)
		}
		return end, nil
	}
}

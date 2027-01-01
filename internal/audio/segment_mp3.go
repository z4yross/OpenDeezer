package audio

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"time"

	"github.com/hajimehoshi/go-mp3"
)

// MP3 segments.
//
// The head is simply a fresh go-mp3 decoder from byte 0, so it is sample
// exact by construction.
//
// The tail must not decode the whole track, and an offset estimated from the
// bitrate (what mp3seek.go does for a seek during download) is off by an
// unknown number of frames on a variable bitrate, which is useless for beat
// alignment. Instead walkMP3Frames hops from frame header to frame header
// over the complete stream without decoding anything. It applies the same
// rules go-mp3 applies when it reads a stream (tag skipping, what counts as
// a header, how long a frame is, where the stream ends), so frame i of the
// walk is frame i of playback and starts at the sum of the sample counts
// before it. That holds for constant and variable bitrate alike and does not
// rely on a Xing/Info header, whose own frame go-mp3 decodes as one more
// (silent) frame; the walk counts it too.
//
// Decoding then starts a few frames before the target, because an MP3 frame
// is not self-contained: its main data may begin up to 511 bytes back in
// earlier frames (the bit reservoir), and the filterbank carries state from
// the frame before. The start is chosen so that the frames which matter see
// exactly the bytes and state they would in a decode from the start, which
// makes the tail bit-identical to the same span of a full decode.

const (
	// mp3TailWarmMax is how far before the target a start frame is looked
	// for.
	mp3TailWarmMax = 128
	// mp3TailSettle frames are decoded right before the target with their
	// main data intact, so the overlap and synthesis state they leave behind
	// is the real one.
	mp3TailSettle = 2
)

// mp3FrameRec is one frame seen by walkMP3Frames.
type mp3FrameRec struct {
	off     int64 // byte offset of the header
	start   int64 // index of its first sample frame in the track
	size    int32 // bytes, header included
	samples int32 // sample frames it decodes to
	// mainBegin is main_data_begin: how many bytes before this frame's own
	// main data its audio starts. Zero means the frame needs nothing from
	// the frames before it.
	mainBegin int32
	mainSize  int32 // bytes of main data the frame carries
}

var mp3WalkRates = [3]int{44100, 48000, 32000}

// walkMP3Frames visits every frame go-mp3 would decode from r, in order, and
// returns the sample rate of the first one (the rate go-mp3 reports for the
// stream). It stops where go-mp3 stops: at the end of the data, at a
// truncated last frame, or at a header go-mp3 refuses (free format, MPEG 2.5,
// not Layer III). Only a failing reader is an error.
func walkMP3Frames(r *bufio.Reader, visit func(mp3FrameRec)) (rate int, err error) {
	var off, pos int64
	discard := func(n int) error {
		d, err := r.Discard(n)
		off += int64(d)
		return err
	}
	// peek returns n bytes, ok false at the end of the stream.
	peek := func(n int) ([]byte, bool, error) {
		b, err := r.Peek(n)
		if err == nil {
			return b, true, nil
		}
		if err == io.EOF {
			return b, false, nil
		}
		return nil, false, err
	}

	// Leading tag, as go-mp3's skipTags does.
	if b, ok, err := peek(3); err != nil {
		return 0, err
	} else if ok {
		switch string(b) {
		case "TAG":
			if err := discard(128); err != nil {
				return 0, eofToNil(err)
			}
		case "ID3":
			h, ok, err := peek(10)
			if err != nil || !ok {
				return 0, err
			}
			size := int(h[6])<<21 | int(h[7])<<14 | int(h[8])<<7 | int(h[9])
			if err := discard(10 + size); err != nil {
				return 0, eofToNil(err)
			}
		}
	}

	for {
		b, ok, err := peek(4)
		if err != nil {
			return rate, err
		}
		if !ok {
			return rate, nil
		}
		h := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
		version := (h >> 19) & 3
		layer := (h >> 17) & 3
		bitrateIdx := (h >> 12) & 15
		rateIdx := (h >> 10) & 3
		// go-mp3's FrameHeader.IsValid; anything else is skipped a byte at a
		// time.
		if h&0xffe00000 != 0xffe00000 || version == 1 || bitrateIdx == 15 ||
			rateIdx == 3 || layer == 0 || h&3 == 2 {
			if err := discard(1); err != nil {
				return rate, eofToNil(err)
			}
			continue
		}
		// Headers go-mp3 fails on: playback ends here.
		if bitrateIdx == 0 || version == 0 || layer != 1 {
			return rate, nil
		}
		lsf := uint(0)
		bitrate := mp3Bitrates1[bitrateIdx] * 1000
		if version != 3 {
			lsf = 1
			bitrate = mp3Bitrates2[bitrateIdx] * 1000
		}
		freq := mp3WalkRates[rateIdx] >> lsf
		// go-mp3's FrameHeader.FrameSize, verbatim: it is what decides where
		// the decoder looks for the next header.
		size := (144*bitrate/freq + int((h>>9)&1)) >> lsf
		side := 32
		mono := (h>>6)&3 == 3
		switch {
		case lsf == 1 && mono:
			side = 9
		case lsf == 1, mono:
			side = 17
		}
		head := 4
		if (h>>16)&1 == 0 {
			head += 2 // CRC
		}
		if size < head+side {
			return rate, nil
		}
		fb, ok, err := peek(size)
		if err != nil {
			return rate, err
		}
		if !ok {
			return rate, nil // truncated last frame: never decoded
		}
		rec := mp3FrameRec{
			off:      off,
			start:    pos,
			size:     int32(size),
			samples:  int32(1152 >> lsf),
			mainSize: int32(size - head - side),
		}
		if lsf == 0 {
			rec.mainBegin = int32(fb[head])<<1 | int32(fb[head+1])>>7
		} else {
			rec.mainBegin = int32(fb[head])
		}
		if rate == 0 {
			rate = freq
		}
		visit(rec)
		pos += int64(rec.samples)
		if err := discard(size); err != nil {
			return rate, eofToNil(err)
		}
	}
}

func decodeMP3Head(ctx context.Context, sb *streamBuffer, dur, trackDur time.Duration) (*Segment, error) {
	dec, err := mp3.NewDecoder(&segReader{ctx: ctx, sb: sb})
	if err != nil {
		return nil, err
	}
	rate := dec.SampleRate()
	// An MP3 does not say how long it is up front: size the buffer from the
	// catalogue duration (plus slack) when there is one.
	expect := int64(segUnknownLenSecs * rate)
	if trackDur > 0 {
		expect = segFrames(trackDur+time.Second, rate)
	}
	pcm, _, err := readMP3PCM(ctx, dec, 0, segFrames(dur, rate), expect)
	if err != nil {
		return nil, err
	}
	return &Segment{PCM: pcm, Channels: 2, SampleRate: rate, Exact: true, TotalSamples: -1}, nil
}

func decodeMP3Tail(ctx context.Context, sb *streamBuffer, dur time.Duration) (*Segment, error) {
	// Keep only the last frames of the walk: enough for dur at the smallest
	// frame any stream uses, plus the warm-up.
	ring := make([]mp3FrameRec, int(segFrames(dur, 48000)/576)+mp3TailWarmMax+mp3TailSettle+8)
	var count int64
	rate, err := walkMP3Frames(newSegBufReader(ctx, sb, 0), func(f mp3FrameRec) {
		ring[count%int64(len(ring))] = f
		count++
	})
	if err != nil {
		return nil, err
	}
	if count == 0 || rate == 0 {
		return nil, fmt.Errorf("%w: no MP3 frames", ErrSegmentUnsupported)
	}
	rec := func(i int64) mp3FrameRec { return ring[i%int64(len(ring))] }
	lo := max(0, count-int64(len(ring))) // oldest frame still in the ring
	last := rec(count - 1)
	total := last.start + int64(last.samples)
	want := segFrames(dur, rate)
	target := max(0, total-want)
	if lo > 0 {
		// Only when frames shrink mid-stream can the ring be too short; start
		// where a full warm-up still fits.
		if first := rec(min(count-1, lo+mp3TailWarmMax+mp3TailSettle)).start; target < first {
			target = first
		}
	}
	// k is the frame holding the target sample.
	k := count - 1
	for k > lo && rec(k).start > target {
		k--
	}

	starts := mp3TailStarts(rec, lo, k)

	var lastErr error
	for _, j := range starts {
		f := rec(j)
		pcm, reached, err := mp3TailFrom(ctx, sb, f.off, target-f.start, total-target)
		if err == nil {
			return mp3TailSegment(pcm, rate, target, total), nil
		}
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		lastErr = err
		if reached {
			// Failed inside the segment itself, on frames decoded with full
			// history: another start would fail the same way.
			break
		}
	}
	return nil, lastErr
}

// mp3TailSegment wraps a decoded tail. The position rests on the frame walk
// agreeing with go-mp3 about what the stream holds, so it is cross-checked:
// decoding from target must yield exactly the total-target sample frames the
// walk counted up to the end of the stream. When it does not, the two
// disagree somewhere and the position is reported as inexact.
func mp3TailSegment(pcm []float32, rate int, target, total int64) *Segment {
	return &Segment{
		PCM:          pcm,
		Channels:     2,
		SampleRate:   rate,
		StartSample:  target,
		Exact:        int64(len(pcm)) == (total-target)*2,
		TotalSamples: total,
	}
}

// mp3TailStarts lists the frames a tail decode may start from so that frame
// k comes out exactly as in a decode from the start, best first. rec gives
// the walked frames from index lo on.
func mp3TailStarts(rec func(int64) mp3FrameRec, lo, k int64) []int64 {
	var starts []int64
	add := func(j int64) {
		if j < lo {
			return
		}
		for _, s := range starts {
			if s == j {
				return
			}
		}
		starts = append(starts, j)
	}
	settle := max(lo, k-mp3TailSettle)
	// A frame that takes nothing from the reservoir decodes right with no
	// history at all, and so does every frame after it.
	for j := settle; j >= lo && j >= settle-mp3TailWarmMax; j-- {
		if j == 0 || rec(j).mainBegin == 0 {
			add(j)
			break
		}
	}
	// Otherwise start far enough back that the frames in between carry the
	// whole reservoir the first frame that matters can reach into. The start
	// frame itself decodes to noise (or fails, hence the spares).
	reservoir := int32(511)
	if rec(k).samples != 1152 {
		reservoir = 255
	}
	j, have := settle, int32(0)
	for j > lo && have < reservoir && settle-j < mp3TailWarmMax {
		j--
		have += max(1, rec(j).mainSize)
	}
	for n := int64(0); n < 4; n++ {
		add(j - n)
	}
	if lo == 0 {
		add(0) // decode from the very start: slow, always right
	}
	return starts
}

// mp3TailFrom decodes from the frame at byte off, dropping skip sample
// frames. A panic in the decoder (a start frame decoded without its
// reservoir is garbage in) is reported as an error so another start can be
// tried.
func mp3TailFrom(ctx context.Context, sb *streamBuffer, off, skip, want int64) (pcm []float32, reached bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			pcm, err = nil, fmt.Errorf("audio: mp3 decode panicked: %v", r)
		}
	}()
	dec, err := mp3.NewDecoder(&segReader{ctx: ctx, sb: sb, off: off})
	if err != nil {
		return nil, false, err
	}
	return readMP3PCM(ctx, dec, skip, want, want)
}

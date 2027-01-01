package audio

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/hajimehoshi/go-mp3"
)

// Offline segment decoding.
//
// Playback decodes a track through a ~4 s pcmRing that the audio callback
// drains, so nothing downstream can look at more than a few seconds of PCM.
// Beat analysis needs the first seconds of the track that is about to play
// and the last seconds of the one that is playing. DecodeSegment produces
// exactly that, off the realtime path: it reads the bytes the source already
// holds in its streamBuffer through streamBuffer.readAt (its own offset, never
// the playback cursor), runs its own decoder instance on the caller's
// goroutine and returns float PCM together with the position of its first
// sample in the track.
//
// Positions are counted in sample frames at the stream's native sample rate,
// on the same timeline playback uses: sample n here is sample n of what
// newMP3Stream / newFLACStream yield from the start of the track, before any
// resampling to the output rate. See segment_mp3.go and segment_flac.go for
// how each format finds the tail without decoding the whole track.

// SegmentPos selects which end of the track to decode.
type SegmentPos int

const (
	// SegmentHead is the first seconds of the track.
	SegmentHead SegmentPos = iota
	// SegmentTail is the last seconds of the track.
	SegmentTail
)

func (p SegmentPos) String() string {
	if p == SegmentTail {
		return "tail"
	}
	return "head"
}

const (
	// DefaultSegmentDur is used when DecodeSegment is given no duration.
	DefaultSegmentDur = 45 * time.Second
	// MaxSegmentDur bounds a segment, and with it the PCM one call can
	// allocate (about 63 MB of float32 for 3 minutes of 44.1 kHz stereo).
	MaxSegmentDur = 3 * time.Minute

	// segReadChunk caps one streamBuffer.readAt, i.e. how long the buffer's
	// lock is held for a copy.
	segReadChunk = 64 * 1024
)

var (
	// ErrSegmentNotReady is returned for a tail segment while the track is
	// still downloading: where the tail begins is only known once every byte
	// has arrived. Retry after WaitDownloaded.
	ErrSegmentNotReady = errors.New("audio: segment not available until the download completes")
	// ErrSegmentSourceClosed is returned when the source was torn down (the
	// track was skipped or replaced) before or during the decode.
	ErrSegmentSourceClosed = errors.New("audio: source closed")
	// ErrSegmentUnsupported is returned when the stream holds nothing the
	// segment decoder can place (no audio frames, not the expected format).
	ErrSegmentUnsupported = errors.New("audio: stream not usable for segment decoding")
)

// Segment is a decoded stretch of one track.
type Segment struct {
	// PCM is interleaved, in [-1, 1], Channels values per sample frame.
	PCM        []float32
	Channels   int
	SampleRate int // native rate of the stream, not the output device's
	// StartSample is the index of PCM's first sample frame in the track, at
	// SampleRate. Divide by SampleRate for seconds.
	StartSample int64
	// Exact reports whether StartSample is known to the sample. When false it
	// is the decoder's best estimate and must not be used for beat alignment.
	Exact bool
	// TotalSamples is the track's length in sample frames when the stream
	// tells (always for a tail segment), else -1.
	TotalSamples int64
}

// Frames is the number of sample frames in the segment.
func (s *Segment) Frames() int {
	if s == nil || s.Channels <= 0 {
		return 0
	}
	return len(s.PCM) / s.Channels
}

// DecodeSegment decodes dur (DefaultSegmentDur when zero, at most
// MaxSegmentDur) of this source's track from its head or its tail, using the
// bytes already in the source's streamBuffer. It runs on the calling
// goroutine, which must not be the audio callback; playback of the same
// source is unaffected and may run concurrently.
//
// A head segment can be decoded while the track is still downloading: the
// call waits for the bytes it needs. A tail segment needs the complete
// stream and returns ErrSegmentNotReady until then. A track shorter than dur
// yields the whole track.
//
// The call returns ctx.Err() soon after ctx is cancelled, and
// ErrSegmentSourceClosed once the source has been killed.
//
// Cost: only one segment decode runs at a time in the process; further calls
// queue (and give up when their ctx ends). The queue is held for the whole
// call, so a head decode that is waiting on a slow download keeps later
// decodes waiting too. Besides the returned PCM (about 16 MB for 45 s of
// stereo), decoding 45 s of MP3 leaves roughly 100 MB of short-lived garbage
// behind, because go-mp3 allocates per frame. On memory-constrained targets
// (Android) schedule decodes well ahead of a transition, never during one.
func (s *source) DecodeSegment(ctx context.Context, from SegmentPos, dur time.Duration) (*Segment, error) {
	return decodeSegmentHint(ctx, s.sb, s.format, from, dur, time.Duration(s.durMS)*time.Millisecond)
}

// segmentDecodeSlot lets one segment decode run at a time: decodes are CPU
// and allocation heavy and only ever serve a transition that is still
// seconds away, so running them in parallel buys nothing.
var segmentDecodeSlot = make(chan struct{}, 1)

// WaitDownloaded blocks until the whole stream has been downloaded, then
// reports the download's error, if any. It returns early with ctx.Err() or
// ErrSegmentSourceClosed.
func (s *source) WaitDownloaded(ctx context.Context) error {
	stop := context.AfterFunc(ctx, s.sb.wake)
	defer stop()
	for {
		_, err := s.sb.readAt(ctx, nil, 1<<62, true)
		switch {
		case err == io.EOF:
			return nil
		case errors.Is(err, errBufferClosed):
			return ErrSegmentSourceClosed
		case err != nil:
			return err
		}
	}
}

// isFLACFormat mirrors the format test in source.decode.
func isFLACFormat(format string) bool {
	return strings.Contains(strings.ToUpper(format), "FLAC")
}

func decodeSegment(ctx context.Context, sb *streamBuffer, format string, from SegmentPos, dur time.Duration) (*Segment, error) {
	return decodeSegmentHint(ctx, sb, format, from, dur, 0)
}

// decodeSegmentHint is decodeSegment knowing roughly how long the track is
// (0 when unknown), which only sizes the PCM buffer of an MP3 head.
func decodeSegmentHint(ctx context.Context, sb *streamBuffer, format string, from SegmentPos, dur, trackDur time.Duration) (seg *Segment, err error) {
	if dur <= 0 {
		dur = DefaultSegmentDur
	}
	if dur > MaxSegmentDur {
		dur = MaxSegmentDur
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Wake readAt waiters when ctx ends, so a head decode parked on a stalled
	// download returns promptly.
	stop := context.AfterFunc(ctx, sb.wake)
	defer stop()

	if from == SegmentTail {
		_, done, closed, derr := sb.snapshot()
		switch {
		case closed:
			return nil, ErrSegmentSourceClosed
		case !done:
			return nil, ErrSegmentNotReady
		case derr != nil:
			return nil, derr
		}
	}

	select {
	case segmentDecodeSlot <- struct{}{}:
		defer func() { <-segmentDecodeSlot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if _, _, closed, _ := sb.snapshot(); closed {
		return nil, ErrSegmentSourceClosed // torn down while queued
	}

	// The decoders are fed by whatever the CDN served; like source.decode,
	// do not let a malformed stream take the process down.
	defer func() {
		if r := recover(); r != nil {
			seg, err = nil, fmt.Errorf("audio: segment decode panicked: %v", r)
		}
	}()

	switch {
	case isFLACFormat(format) && from == SegmentHead:
		seg, err = decodeFLACHead(ctx, sb, dur)
	case isFLACFormat(format):
		seg, err = decodeFLACTail(ctx, sb, dur)
	case from == SegmentHead:
		seg, err = decodeMP3Head(ctx, sb, dur, trackDur)
	default:
		seg, err = decodeMP3Tail(ctx, sb, dur)
	}
	if err == nil {
		// The decoders read any failing read as the end of the stream. A
		// segment cut short by a torn download, a teardown or a cancellation
		// is not the track's real audio, so it is never returned.
		if _, _, closed, derr := sb.snapshot(); closed {
			err = errBufferClosed
		} else if derr != nil {
			err = derr
		} else if cerr := ctx.Err(); cerr != nil {
			err = cerr
		}
	}
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		if errors.Is(err, errBufferClosed) {
			return nil, ErrSegmentSourceClosed
		}
		return nil, err
	}
	return seg, nil
}

// segReader is a sequential reader over a streamBuffer with its own offset.
// It waits for bytes still being downloaded and gives up when ctx ends. It
// deliberately has no Seek: go-mp3 scans a seekable source to its end when a
// decoder is built.
type segReader struct {
	ctx context.Context
	sb  *streamBuffer
	off int64
}

func (r *segReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) > segReadChunk {
		p = p[:segReadChunk]
	}
	n, err := r.sb.readAt(r.ctx, p, r.off, true)
	r.off += int64(n)
	return n, err
}

func newSegBufReader(ctx context.Context, sb *streamBuffer, off int64) *bufio.Reader {
	return bufio.NewReaderSize(&segReader{ctx: ctx, sb: sb, off: off}, segReadChunk)
}

// segFrames is how many sample frames dur lasts at rate.
func segFrames(dur time.Duration, rate int) int64 {
	return int64(dur) * int64(rate) / int64(time.Second)
}

// segUnknownLenSecs is how many seconds of PCM are allocated up front when
// the length of the track is not known; the buffer grows from there.
const segUnknownLenSecs = 10

// readMP3PCM drops skip sample frames from dec, then converts up to want
// sample frames to float. go-mp3 always yields 16-bit stereo. expect is how
// many sample frames the caller thinks will come (it sizes the buffer, so a
// short track does not cost a full-length allocation). reached is false when
// the stream ended or failed inside the dropped part.
func readMP3PCM(ctx context.Context, dec *mp3.Decoder, skip, want, expect int64) (pcm []float32, reached bool, err error) {
	const outFrameBytes = 4
	if skip > 0 {
		if _, err := io.CopyN(io.Discard, dec, skip*outFrameBytes); err != nil {
			return nil, false, err
		}
	}
	pcm = make([]float32, 0, max(0, min(want, expect))*2)
	buf := make([]byte, decodeChunk)
	for int64(len(pcm)) < want*2 {
		if err := ctx.Err(); err != nil {
			return nil, true, err
		}
		chunk := buf
		if left := (want*2 - int64(len(pcm))) * 2; left < int64(len(chunk)) {
			chunk = chunk[:left]
		}
		n, rerr := dec.Read(chunk)
		for i := 0; i+1 < n; i += 2 {
			v := int16(uint16(chunk[i]) | uint16(chunk[i+1])<<8)
			pcm = append(pcm, float32(v)/32768)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, true, rerr
		}
	}
	return pcm, true, nil
}

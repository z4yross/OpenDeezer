package audio

import (
	"bytes"
	"encoding/binary"
	"io"

	"github.com/hajimehoshi/go-mp3"
)

// Seeking an MP3 that is still downloading.
//
// go-mp3 seeks exactly only with a frame index of the whole file, which needs
// the whole download: a long podcast resumed at minute 40, or skipped forward
// in its first seconds, would wait for every byte. While the download runs,
// mp3Stream.Seek estimates instead: the byte where the target time lies (from
// the stream's average bitrate), then the first frame boundary there that the
// next two frames confirm, and a fresh decoder from a few frames earlier whose
// first output is dropped (its first frame lacks the bit reservoir of the
// ones before). Reading there waits only for the download to reach that byte.
// Once the download is complete the exact path is used again.
//
// The estimate is exact for a constant bitrate (most podcasts) and close for a
// variable one whose Xing/Info header gives the frame and byte counts. When
// nothing fits, Seek falls back to the exact path, so a seek is never worse
// than before.

const (
	// Frames decoded before the target and dropped (see warmFrames): never
	// fewer than the minimum, never more than the cap (a quarter of a second
	// or so at the lowest rates).
	mp3SeekWarmMin = 4
	mp3SeekWarmMax = 32
	// mp3SeekScan: how far past the estimate a frame boundary is looked for.
	mp3SeekScan = 64 * 1024
)

// mpegFrame is one MPEG audio (Layer III) frame header.
type mpegFrame struct {
	mpeg1      bool
	lsfKind    byte // version bits: 3 MPEG1, 2 MPEG2, 0 MPEG2.5
	sampleRate int
	bitrate    int  // bits per second
	size       int  // bytes, header included
	samples    int  // per channel per frame
	sideInfo   int  // bytes after the 4-byte header
	crc        bool // a 2-byte CRC follows the header
}

var (
	mp3Bitrates1 = [16]int{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 0}
	mp3Bitrates2 = [16]int{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, 0}
	mp3Rates     = map[byte][3]int{3: {44100, 48000, 32000}, 2: {22050, 24000, 16000}, 0: {11025, 12000, 8000}}
)

// parseMPEGFrame reads a Layer III frame header at b[0:4].
func parseMPEGFrame(b []byte) (mpegFrame, bool) {
	if len(b) < 4 || b[0] != 0xFF || b[1]&0xE0 != 0xE0 {
		return mpegFrame{}, false
	}
	version := (b[1] >> 3) & 3
	if version == 1 || (b[1]>>1)&3 != 1 { // reserved version; Layer III only (all go-mp3 decodes)
		return mpegFrame{}, false
	}
	bi, si := b[2]>>4, (b[2]>>2)&3
	if si == 3 {
		return mpegFrame{}, false
	}
	f := mpegFrame{mpeg1: version == 3, lsfKind: version, sampleRate: mp3Rates[version][si]}
	if f.mpeg1 {
		f.bitrate = mp3Bitrates1[bi] * 1000
		f.samples = 1152
	} else {
		f.bitrate = mp3Bitrates2[bi] * 1000
		f.samples = 576
	}
	if f.bitrate == 0 { // free format or a bad index
		return mpegFrame{}, false
	}
	pad := int((b[2] >> 1) & 1)
	f.crc = b[1]&1 == 0 // protection bit clear: CRC present
	f.size = f.samples/8*f.bitrate/f.sampleRate + pad
	mono := b[3]>>6 == 3
	switch {
	case f.mpeg1 && mono:
		f.sideInfo = 17
	case f.mpeg1:
		f.sideInfo = 32
	case mono:
		f.sideInfo = 9
	default:
		f.sideInfo = 17
	}
	return f, true
}

// warmFrames is how many frames a decoder started at a frame boundary must
// decode (and drop) before its output is right. A frame's main data can begin
// up to 511 bytes (MPEG1; 255 for MPEG2 and 2.5) back in the frames before it,
// the bit reservoir, and the first frame decoded has none of them: the frames
// that reach back into bytes the decoder never saw come out as noise. At a low
// bitrate a frame carries little main data, so the reservoir spans many
// frames. frameBytes is the stream's average frame length (a variable bitrate
// varies); the smaller of it and this frame's length counts. One more frame
// settles the filterbank's overlap.
func (f mpegFrame) warmFrames(frameBytes float64) int {
	size := float64(f.size)
	if frameBytes > 0 && frameBytes < size {
		size = frameBytes
	}
	main := int(size) - 4 - f.sideInfo
	if f.crc {
		main -= 2
	}
	reservoir := 511
	if !f.mpeg1 {
		reservoir = 255
	}
	n := mp3SeekWarmMax
	if main > 0 {
		n = (reservoir+main-1)/main + 1
	}
	return max(mp3SeekWarmMin, min(n, mp3SeekWarmMax))
}

// same reports whether g can follow f in one stream.
func (f mpegFrame) same(g mpegFrame) bool {
	return f.lsfKind == g.lsfKind && f.sampleRate == g.sampleRate
}

// findFrame returns the offset in b of the first frame header (like ref when
// ref is set) that the next two frames confirm. A stream that ends inside b
// needs only the frames it still has.
func findFrame(b []byte, ref *mpegFrame, atEOF bool) (int, mpegFrame, bool) {
	for i := 0; i+4 <= len(b); i++ {
		f, ok := parseMPEGFrame(b[i:])
		if !ok || (ref != nil && !ref.same(f)) {
			continue
		}
		j, good := i+f.size, true
		for k := 0; k < 2; k++ {
			if j+4 > len(b) {
				good = atEOF && j >= len(b)
				break
			}
			g, ok := parseMPEGFrame(b[j:])
			if !ok || !f.same(g) {
				good = false
				break
			}
			j += g.size
		}
		if good {
			return i, f, true
		}
	}
	return 0, mpegFrame{}, false
}

// mp3Layout is what an estimate needs about the stream, read once.
type mp3Layout struct {
	first       int64 // offset of the first audio frame
	frame       mpegFrame
	bytesPerSec float64
}

// readAt reads up to n bytes at off from the buffer, waiting for them as the
// download brings them. Short only at the end of the stream.
func (m *mp3Stream) readAt(off int64, n int) ([]byte, bool, error) {
	if _, err := m.sb.Seek(off, io.SeekStart); err != nil {
		return nil, false, err
	}
	buf := make([]byte, n)
	got, err := io.ReadFull(m.sb, buf)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return buf[:got], true, nil
	}
	if err != nil {
		return nil, false, err
	}
	return buf, false, nil
}

// scanFrom finds the first confirmed frame boundary at or after off (see
// findFrame), as an offset from off. It reads a few frames' worth first, so
// a seek waits for little more than the bytes it plays, and looks further
// only when that is not enough.
func (m *mp3Stream) scanFrom(off int64, ref *mpegFrame) (int, bool) {
	for _, n := range []int{mp3SeekScan / 8, mp3SeekScan} {
		b, eof, err := m.readAt(off, n)
		if err != nil {
			return 0, false
		}
		if i, _, ok := findFrame(b, ref, eof); ok {
			return i, true
		}
		if eof {
			break
		}
	}
	return 0, false
}

// layout finds the first frame (past an ID3v2 tag) and the average number of
// encoded bytes per second.
func (m *mp3Stream) layout() (mp3Layout, bool) {
	if m.lay != nil {
		return *m.lay, true
	}
	head, _, err := m.readAt(0, 10)
	if err != nil || len(head) < 10 {
		return mp3Layout{}, false
	}
	var start int64
	if bytes.HasPrefix(head, []byte("ID3")) {
		size := int64(head[6]&0x7F)<<21 | int64(head[7]&0x7F)<<14 | int64(head[8]&0x7F)<<7 | int64(head[9]&0x7F)
		start = 10 + size
		if head[5]&0x10 != 0 {
			start += 10 // footer
		}
	}
	// A few frames' worth first, as scanFrom does: a small file need not
	// arrive whole before its first frame is known.
	var (
		b  []byte
		i  int
		f  mpegFrame
		ok bool
	)
	for _, n := range []int{mp3SeekScan / 8, mp3SeekScan} {
		var eof bool
		var err error
		if b, eof, err = m.readAt(start, n); err != nil {
			return mp3Layout{}, false
		}
		if i, f, ok = findFrame(b, nil, eof); ok || eof {
			break
		}
	}
	if !ok {
		return mp3Layout{}, false
	}
	lay := mp3Layout{first: start + int64(i), frame: f, bytesPerSec: float64(f.bitrate) / 8}
	// A Xing/Info frame counts the frames (and bytes) of the whole stream: the
	// average rate of a variable bitrate.
	if tag := i + 4 + f.sideInfo; tag+12 <= len(b) {
		if id := string(b[tag : tag+4]); id == "Xing" || id == "Info" {
			flags := binary.BigEndian.Uint32(b[tag+4:])
			p := tag + 8
			var frames, size int64
			if flags&1 != 0 && p+4 <= len(b) {
				frames = int64(binary.BigEndian.Uint32(b[p:]))
				p += 4
			}
			if flags&2 != 0 && p+4 <= len(b) {
				size = int64(binary.BigEndian.Uint32(b[p:]))
			}
			if size <= 0 {
				if total := m.sb.Total(); total > lay.first {
					size = total - lay.first
				}
			}
			if frames > 0 && size > 0 {
				secs := float64(frames*int64(f.samples)) / float64(f.sampleRate)
				lay.bytesPerSec = float64(size) / secs
			}
		}
	}
	m.lay = &lay
	return lay, true
}

// seekPartial is Seek while the download runs (see above). pcmOff is in
// output bytes (2ch s16 at the stream's rate). ok is false when it could not
// place the decoder; the stream is then untouched apart from its position.
func (m *mp3Stream) seekPartial(pcmOff int64) (int64, bool) {
	lay, ok := m.layout()
	if !ok || lay.frame.sampleRate != m.rate {
		return 0, false
	}
	const outFrameBytes = 4 // 2 channels, s16
	secs := float64(pcmOff/outFrameBytes) / float64(m.rate)
	frameBytes := lay.bytesPerSec * float64(lay.frame.samples) / float64(lay.frame.sampleRate)
	warm := int64(lay.frame.warmFrames(frameBytes))
	at := lay.first + int64(secs*lay.bytesPerSec) - int64(float64(warm)*frameBytes)
	if at <= lay.first {
		// The target is within the first frames: decode them all.
		at, warm = lay.first, -1
	}
	if total := m.sb.Total(); total > 0 && at >= total {
		return 0, false
	}
	i, ok := m.scanFrom(at, &lay.frame)
	if !ok {
		return 0, false
	}
	if _, err := m.sb.Seek(at+int64(i), io.SeekStart); err != nil {
		return 0, false
	}
	dec, err := mp3.NewDecoder(readerOnly{m.sb})
	if err != nil || dec.SampleRate() != m.rate {
		return 0, false
	}
	var drop int64
	if warm < 0 {
		// From the very first frame: the target is an exact sample offset.
		drop = pcmOff - pcmOff%outFrameBytes
	} else {
		drop = warm * int64(lay.frame.samples) * outFrameBytes
	}
	if _, err := io.CopyN(io.Discard, dec, drop); err != nil {
		return 0, false
	}
	m.dec = dec
	// Only now: a failed attempt falls through to the exact path in Seek.
	m.estimated = warm >= 0
	return pcmOff, true
}

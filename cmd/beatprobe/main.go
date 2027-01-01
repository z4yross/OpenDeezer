// beatprobe runs the beat analysis of internal/beat on local audio files and
// prints what it finds, so the analysis can be judged on real music.
//
// For each file it analyses the head (the first seconds) and the tail (the
// last seconds), which are the two parts a beat-matched transition would look
// at. Given two or more files it also says whether each tail could be mixed
// into the next file's head, and at what playback rate.
//
// Usage:
//
//	go run ./cmd/beatprobe [-seconds 45] [-bpm 0] [-beats] [-maxrate 0.06] file.(wav|mp3|flac) [more files...]
//
// It only reads files. It does not touch the player, the network or any
// account.
package main

import (
	"bufio"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/hajimehoshi/go-mp3"
	"github.com/mewkiz/flac"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/beat"
)

func main() {
	seconds := flag.Float64("seconds", 45, "length of the head and tail segments to analyse")
	prior := flag.Float64("bpm", 0, "BPM hint (for example from the track's metadata), 0 for none")
	showBeats := flag.Bool("beats", false, "also print the first beat positions of each segment")
	maxRate := flag.Float64("maxrate", beat.DefaultMaxRate, "largest playback-rate change accepted when pairing files")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "usage: beatprobe [flags] file.(wav|mp3|flac) [more files...]\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	// The comparison is written so that NaN fails it too.
	if !(*seconds >= beat.MinSeconds && *seconds <= beat.MaxSeconds) {
		fmt.Fprintf(os.Stderr, "-seconds must be between %.0f and %.0f\n", beat.MinSeconds, beat.MaxSeconds)
		os.Exit(2)
	}
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	failed := false
	var prevTail *beat.Analysis
	var prevName string
	for _, path := range flag.Args() {
		clip, err := load(path, *seconds)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", path, err)
			failed = true
			prevTail = nil
			continue
		}
		name := filepath.Base(path)
		fmt.Printf("%s  (%s, %d Hz, %d ch)\n", name, formatTime(float64(clip.frames)/float64(clip.rate)), clip.rate, clip.channels)
		if clip.warning != "" {
			fmt.Printf("  warning: %s; analysing what was read\n", clip.warning)
		}
		head := beat.Analyze(clip.head, clip.channels, clip.rate, *prior)
		report("head", head, beat.EdgeHead, 0, *showBeats)
		tail := head
		if clip.tailStart > 0 {
			tail = beat.Analyze(clip.tail, clip.channels, clip.rate, *prior)
			report("tail", tail, beat.EdgeTail, clip.tailStart, *showBeats)
		} else {
			fmt.Printf("  tail  (file is no longer than one segment; same as head)\n")
		}
		if prevTail != nil {
			rate, mult, ok := beat.Mixable(*prevTail, head, *maxRate)
			verdict := "not mixable"
			if ok {
				verdict = "mixable"
			}
			fmt.Printf("  %s -> %s: %s, rate %.4f (%+.2f %%), relation x%g\n", prevName, name, verdict, rate, (rate-1)*100, mult)
		}
		t := tail
		prevTail, prevName = &t, name
		fmt.Println()
	}
	if failed {
		os.Exit(1)
	}
}

// report prints one analysed segment. edge is the end of the segment a
// transition would use (the start of a head, the end of a tail). offset is
// where the segment starts in the file, in frames, so beat times can be given
// in file time.
func report(label string, a beat.Analysis, edge beat.Edge, offset int, showBeats bool) {
	if a.BPM <= 0 {
		fmt.Printf("  %s  no tempo found (silent, too short or featureless)  confidence 0.00\n", label)
		return
	}
	verdict := "UNRELIABLE (no steady pulse found; treat the BPM as a guess)"
	switch {
	case a.ReliableAt(edge):
		verdict = "reliable"
	case a.Reliable():
		verdict = "UNRELIABLE AT THE EDGE (steady overall, but the grid does not hold at the " + map[beat.Edge]string{beat.EdgeHead: "start", beat.EdgeTail: "end"}[edge] + " of this segment)"
	}
	fmt.Printf("  %s  %7.2f BPM  beat %.1f ms  first beat at %s (+%.0f ms into the segment)  confidence %.2f  %s\n",
		label, a.BPM, a.Seconds(a.Period)*1000, formatTime(a.Seconds(float64(offset)+a.Phase)), a.Seconds(a.Phase)*1000, a.Confidence, verdict)
	fmt.Printf("        salience %.2f  steadiness %.2f  agreement %.2f  tightness %.2f  strength %.3f\n",
		a.Salience, a.Steadiness, a.Agreement, a.Tightness, a.Strength)
	fmt.Printf("        thirds %.2f %.2f %.2f  at the edge: grid error %.0f ms, tightness %.2f\n",
		a.Thirds[0], a.Thirds[1], a.Thirds[2], a.EdgeError[edge]*1000, a.EdgeTightness[edge])
	if showBeats {
		n := min(len(a.Beats), 16)
		parts := make([]string, n)
		for i, b := range a.Beats[:n] {
			parts[i] = formatTime(a.Seconds(float64(offset + b)))
		}
		fmt.Printf("        beats: %s ...\n", strings.Join(parts, " "))
	}
}

func formatTime(sec float64) string {
	m := int(sec) / 60
	return fmt.Sprintf("%d:%06.3f", m, sec-float64(m*60))
}

// clip is the head and tail of a decoded file, interleaved float32.
type clip struct {
	rate, channels int
	frames         int // total frames in the file
	head, tail     []float32
	tailStart      int    // frame index where tail begins (0 if the file fits in one segment)
	warning        string // set when decoding stopped before a clean end of file
}

// collector keeps the first and the last n samples of a stream, so a long
// file is never held in memory whole.
type collector struct {
	n     int
	head  []float32
	ring  []float32
	pos   int
	total int
}

func (c *collector) add(v float32) {
	if len(c.head) < c.n {
		c.head = append(c.head, v)
	}
	// The ring grows with the data until it holds n samples, so a header
	// that promises a huge format does not allocate anything up front.
	if len(c.ring) < c.n {
		c.ring = append(c.ring, v)
	} else {
		c.ring[c.pos] = v
	}
	c.pos = (c.pos + 1) % c.n
	c.total++
}

func (c *collector) clip(rate, channels int) clip {
	out := clip{rate: rate, channels: channels, frames: c.total / channels, head: c.head}
	if c.total <= c.n {
		out.tail = c.head
		return out
	}
	out.tail = make([]float32, c.n)
	copy(out.tail, c.ring[c.pos:])
	copy(out.tail[c.n-c.pos:], c.ring[:c.pos])
	out.tailStart = (c.total - c.n) / channels
	return out
}

// load decodes a file, picking the decoder from its first bytes.
func load(path string, seconds float64) (clip, error) {
	f, err := os.Open(path)
	if err != nil {
		return clip{}, err
	}
	defer func() { _ = f.Close() }()
	r := bufio.NewReaderSize(f, 1<<16)
	magic, _ := r.Peek(12)
	switch {
	case len(magic) >= 12 && string(magic[:4]) == "RIFF" && string(magic[8:12]) == "WAVE":
		return loadWAV(r, seconds)
	case len(magic) >= 4 && string(magic[:4]) == "fLaC":
		return loadFLAC(r, seconds)
	case strings.EqualFold(filepath.Ext(path), ".flac"):
		return loadFLAC(r, seconds) // FLAC behind an ID3 tag; the decoder skips it
	default:
		return loadMP3(r, seconds)
	}
}

func newCollector(seconds float64, rate, channels int) *collector {
	return &collector{n: int(seconds*float64(rate)) * channels}
}

// checkFormat rejects formats no real music file has. The limits also bound
// what a forged header can make this program allocate: at most
// MaxSeconds * maxSampleRate * maxChannels samples per segment.
func checkFormat(rate, channels int) error {
	const maxSampleRate, maxChannels = 192000, 8
	if rate < 4000 || rate > maxSampleRate || channels < 1 || channels > maxChannels {
		return fmt.Errorf("unsupported format: %d Hz, %d channels", rate, channels)
	}
	return nil
}

func loadMP3(r io.Reader, seconds float64) (clip, error) {
	dec, err := mp3.NewDecoder(r)
	if err != nil {
		return clip{}, fmt.Errorf("not a WAV, FLAC or MP3 file (%w)", err)
	}
	rate := dec.SampleRate() // go-mp3 always yields s16 stereo
	if err := checkFormat(rate, 2); err != nil {
		return clip{}, err
	}
	c := newCollector(seconds, rate, 2)
	warning := ""
	buf := make([]byte, 1<<15)
	for {
		n, err := io.ReadFull(dec, buf)
		n -= n % 4 // whole stereo frames only
		for i := 0; i < n; i += 2 {
			c.add(float32(int16(binary.LittleEndian.Uint16(buf[i:]))) / 32768)
		}
		if err != nil {
			if err != io.EOF && err != io.ErrUnexpectedEOF {
				warning = fmt.Sprintf("MP3 decoding stopped after %s: %v", formatTime(float64(c.total/2)/float64(rate)), err)
			}
			break
		}
	}
	if c.total == 0 {
		return clip{}, errors.New("no audio decoded")
	}
	out := c.clip(rate, 2)
	out.warning = warning
	return out, nil
}

func loadFLAC(r io.Reader, seconds float64) (clip, error) {
	s, err := flac.New(r)
	if err != nil {
		return clip{}, err
	}
	rate, channels, bits := int(s.Info.SampleRate), int(s.Info.NChannels), int(s.Info.BitsPerSample)
	if err := checkFormat(rate, channels); err != nil {
		return clip{}, err
	}
	if bits < 4 || bits > 32 {
		return clip{}, fmt.Errorf("unsupported FLAC bit depth %d", bits)
	}
	scale := float32(1 / math.Pow(2, float64(bits-1)))
	c := newCollector(seconds, rate, channels)
	warning := ""
	for {
		fr, err := s.ParseNext()
		if err != nil {
			if err != io.EOF {
				warning = fmt.Sprintf("FLAC decoding stopped after %s: %v", formatTime(float64(c.total/channels)/float64(rate)), err)
			}
			break
		}
		if len(fr.Subframes) < channels {
			warning = "FLAC frame with missing channels"
			break
		}
		for i := 0; i < int(fr.BlockSize); i++ {
			for ch := 0; ch < channels; ch++ {
				if i >= len(fr.Subframes[ch].Samples) {
					return clip{}, errors.New("corrupt FLAC frame")
				}
				c.add(float32(fr.Subframes[ch].Samples[i]) * scale)
			}
		}
	}
	if c.total == 0 {
		return clip{}, errors.New("no audio decoded")
	}
	out := c.clip(rate, channels)
	out.warning = warning
	return out, nil
}

// loadWAV reads PCM (8/16/24/32-bit) and IEEE float (32/64-bit) WAV files,
// including WAVE_FORMAT_EXTENSIBLE.
func loadWAV(r io.Reader, seconds float64) (clip, error) {
	var hdr [12]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return clip{}, err
	}
	var format, channels, rate, bits int
	for {
		var ch [8]byte
		if _, err := io.ReadFull(r, ch[:]); err != nil {
			return clip{}, errors.New("WAV file has no data chunk")
		}
		size := int64(binary.LittleEndian.Uint32(ch[4:]))
		switch string(ch[:4]) {
		case "fmt ":
			if size < 16 || size > 1<<16 {
				return clip{}, errors.New("bad WAV fmt chunk")
			}
			b := make([]byte, size+size&1)
			if _, err := io.ReadFull(r, b); err != nil {
				return clip{}, err
			}
			format = int(binary.LittleEndian.Uint16(b[0:]))
			channels = int(binary.LittleEndian.Uint16(b[2:]))
			rate = int(binary.LittleEndian.Uint32(b[4:]))
			bits = int(binary.LittleEndian.Uint16(b[14:]))
			if format == 0xFFFE && size >= 26 { // extensible: real format is in the sub-format GUID
				format = int(binary.LittleEndian.Uint16(b[24:]))
			}
		case "data":
			if channels == 0 {
				return clip{}, errors.New("WAV data chunk before fmt chunk")
			}
			if err := checkFormat(rate, channels); err != nil {
				return clip{}, err
			}
			return readWAVData(r, size, format, channels, rate, bits, seconds)
		default:
			if _, err := io.CopyN(io.Discard, r, size+size&1); err != nil {
				return clip{}, errors.New("WAV file has no data chunk")
			}
		}
	}
}

func readWAVData(r io.Reader, size int64, format, channels, rate, bits int, seconds float64) (clip, error) {
	var conv func(b []byte) float32
	switch {
	case format == 1 && bits == 8:
		conv = func(b []byte) float32 { return (float32(b[0]) - 128) / 128 }
	case format == 1 && bits == 16:
		conv = func(b []byte) float32 { return float32(int16(binary.LittleEndian.Uint16(b))) / 32768 }
	case format == 1 && bits == 24:
		conv = func(b []byte) float32 {
			return float32(int32(b[0])<<8|int32(b[1])<<16|int32(b[2])<<24) / 2147483648
		}
	case format == 1 && bits == 32:
		conv = func(b []byte) float32 { return float32(int32(binary.LittleEndian.Uint32(b))) / 2147483648 }
	case format == 3 && bits == 32:
		conv = func(b []byte) float32 { return math.Float32frombits(binary.LittleEndian.Uint32(b)) }
	case format == 3 && bits == 64:
		conv = func(b []byte) float32 { return float32(math.Float64frombits(binary.LittleEndian.Uint64(b))) }
	default:
		return clip{}, fmt.Errorf("unsupported WAV encoding (format %d, %d bits)", format, bits)
	}
	width := bits / 8
	frame := width * channels
	c := newCollector(seconds, rate, channels)
	// Streamed WAVs carry a size of 0 or 0xFFFFFFFF: read to the end then.
	streamed := size == 0 || size == 0xFFFFFFFF
	if streamed {
		size = math.MaxInt64
	}
	warning := ""
	buf := make([]byte, frame*4096)
	for size > 0 {
		want := int64(len(buf))
		if want > size {
			want = size - size%int64(frame)
		}
		if want == 0 {
			break
		}
		n, err := io.ReadFull(r, buf[:want])
		n -= n % frame // whole frames only, so channels stay aligned
		for i := 0; i < n; i += width {
			c.add(conv(buf[i:]))
		}
		size -= int64(n)
		if err != nil {
			switch {
			case err != io.EOF && err != io.ErrUnexpectedEOF:
				warning = fmt.Sprintf("reading stopped: %v", err)
			case !streamed:
				warning = "the WAV data chunk is shorter than its header says"
			}
			break
		}
	}
	if c.total == 0 {
		return clip{}, errors.New("WAV file has no samples")
	}
	out := c.clip(rate, channels)
	out.warning = warning
	return out, nil
}

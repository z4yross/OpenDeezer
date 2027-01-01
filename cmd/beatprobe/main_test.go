package main

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/beat"
)

// clicks renders a stereo click track: mono content, 100 BPM, first click at
// 0.25 s.
func clicks(rate int, seconds float64) []float32 {
	frames := int(seconds * float64(rate))
	out := make([]float32, 2*frames)
	period := 0.6 * float64(rate)
	for t := 0.25 * float64(rate); t < float64(frames); t += period {
		at := int(math.Round(t))
		for i := 0; i < rate*6/1000 && at+i < frames; i++ {
			x := float64(i) / float64(rate)
			v := float32(0.8 * math.Exp(-x*600) * math.Sin(2*math.Pi*1000*x))
			out[2*(at+i)], out[2*(at+i)+1] = v, v
		}
	}
	return out
}

// wav builds a WAV file in memory. format 1 is integer PCM, 3 is float.
func wav(t *testing.T, pcm []float32, rate, format, bits int, extensible, junk bool) []byte {
	t.Helper()
	le := binary.LittleEndian
	var data []byte
	for _, v := range pcm {
		switch {
		case format == 1 && bits == 8:
			data = append(data, byte(math.Round(float64(v)*127)+128))
		case format == 1 && bits == 16:
			data = le.AppendUint16(data, uint16(int16(math.Round(float64(v)*32767))))
		case format == 1 && bits == 24:
			s := int32(math.Round(float64(v) * 8388607))
			data = append(data, byte(s), byte(s>>8), byte(s>>16))
		case format == 1 && bits == 32:
			data = le.AppendUint32(data, uint32(int32(math.Round(float64(v)*2147483647))))
		case format == 3 && bits == 32:
			data = le.AppendUint32(data, math.Float32bits(v))
		case format == 3 && bits == 64:
			data = le.AppendUint64(data, math.Float64bits(float64(v)))
		default:
			t.Fatalf("no encoder for format %d/%d", format, bits)
		}
	}
	tag := uint16(format)
	if extensible {
		tag = 0xFFFE
	}
	var fmtChunk []byte
	fmtChunk = le.AppendUint16(fmtChunk, tag)
	fmtChunk = le.AppendUint16(fmtChunk, 2)
	fmtChunk = le.AppendUint32(fmtChunk, uint32(rate))
	fmtChunk = le.AppendUint32(fmtChunk, uint32(rate*2*bits/8))
	fmtChunk = le.AppendUint16(fmtChunk, uint16(2*bits/8))
	fmtChunk = le.AppendUint16(fmtChunk, uint16(bits))
	if extensible {
		fmtChunk = le.AppendUint16(fmtChunk, 22)
		fmtChunk = le.AppendUint16(fmtChunk, uint16(bits))
		fmtChunk = le.AppendUint32(fmtChunk, 3)
		fmtChunk = le.AppendUint16(fmtChunk, uint16(format))
		fmtChunk = append(fmtChunk, make([]byte, 14)...)
	}
	out := []byte("RIFF\x00\x00\x00\x00WAVE") // the RIFF size is not checked
	if junk {
		out = append(out, "LIST"...)
		out = le.AppendUint32(out, 5)
		out = append(out, 1, 2, 3, 4, 5, 0) // odd-sized chunk plus pad byte
	}
	out = append(out, "fmt "...)
	out = le.AppendUint32(out, uint32(len(fmtChunk)))
	out = append(out, fmtChunk...)
	out = append(out, "data"...)
	out = le.AppendUint32(out, uint32(len(data)))
	return append(out, data...)
}

func TestLoadWAV(t *testing.T) {
	const rate, seconds = 22050, 40.0
	pcm := clicks(rate, seconds)
	dir := t.TempDir()
	cases := []struct {
		name         string
		format, bits int
		ext, junk    bool
	}{
		{"pcm8", 1, 8, false, false},
		{"pcm16", 1, 16, false, true},
		{"pcm24", 1, 24, false, false},
		{"pcm32", 1, 32, true, false},
		{"float32", 3, 32, false, false},
		{"float64", 3, 64, true, true},
	}
	for _, c := range cases {
		path := filepath.Join(dir, c.name+".wav")
		if err := os.WriteFile(path, wav(t, pcm, rate, c.format, c.bits, c.ext, c.junk), 0o644); err != nil {
			t.Fatal(err)
		}
		cl, err := load(path, 15)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if cl.rate != rate || cl.channels != 2 || cl.frames != len(pcm)/2 {
			t.Errorf("%s: got %d Hz, %d ch, %d frames", c.name, cl.rate, cl.channels, cl.frames)
		}
		if len(cl.head) != 15*rate*2 || len(cl.tail) != 15*rate*2 || cl.tailStart != cl.frames-15*rate {
			t.Errorf("%s: head %d tail %d tailStart %d", c.name, len(cl.head), len(cl.tail), cl.tailStart)
			continue
		}
		// The tail must be the last 15 s, sample for sample (8-bit is coarse).
		tol := 1e-4
		if c.bits == 8 {
			tol = 0.01
		}
		for i, v := range cl.tail {
			if want := pcm[2*cl.tailStart+i]; math.Abs(float64(v-want)) > tol {
				t.Errorf("%s: tail[%d] = %v, want %v", c.name, i, v, want)
				break
			}
		}
		for _, seg := range [][]float32{cl.head, cl.tail} {
			a := beat.Analyze(seg, cl.channels, cl.rate, 0)
			if math.Abs(a.BPM-100) > 1 || !a.Reliable() {
				t.Errorf("%s: %.2f BPM, confidence %.2f; want 100", c.name, a.BPM, a.Confidence)
			}
		}
	}
}

func TestLoadShortAndBroken(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// Shorter than one segment: head and tail are the same audio.
	pcm := clicks(8000, 12)
	cl, err := load(write("short.wav", wav(t, pcm, 8000, 1, 16, false, false)), 45)
	if err != nil {
		t.Fatal(err)
	}
	if cl.tailStart != 0 || len(cl.head) != len(pcm) || len(cl.tail) != len(pcm) {
		t.Errorf("short file: head %d tail %d tailStart %d", len(cl.head), len(cl.tail), cl.tailStart)
	}
	// A data chunk cut off mid-frame still loads whole frames.
	full := wav(t, pcm, 8000, 1, 16, false, false)
	cl, err = load(write("cut.wav", full[:len(full)-5]), 5)
	if err != nil {
		t.Fatal(err)
	}
	if cl.frames != len(pcm)/2-2 || len(cl.tail) != 5*8000*2 {
		t.Errorf("cut file: %d frames, tail %d", cl.frames, len(cl.tail))
	}
	if cl.warning == "" {
		t.Error("cut file: expected a warning about the short data chunk")
	}
	if ok, err := load(write("whole.wav", full), 5); err != nil || ok.warning != "" {
		t.Errorf("intact file: err %v, warning %q", err, ok.warning)
	}
	// A header claiming an absurd format must be refused before anything is
	// sized from it.
	huge := bytes.Clone(full)
	binary.LittleEndian.PutUint32(huge[24:], 4000000) // sample rate
	wide := bytes.Clone(full)
	binary.LittleEndian.PutUint16(wide[22:], 64) // channels
	adpcm := bytes.Clone(full)
	adpcm[20] = 2 // format tag: MS ADPCM, which is not supported
	for name, b := range map[string][]byte{
		"empty.wav":   {},
		"garbage.mp3": bytes.Repeat([]byte{0x12, 0x34}, 4000),
		"nodata.wav":  full[:40],
		"header.flac": []byte("fLaC"),
		"adpcm.wav":   adpcm,
		"huge.wav":    huge,
		"wide.wav":    wide,
	} {
		if _, err := load(write(name, b), 15); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	if _, err := load(filepath.Join(dir, "missing.wav"), 15); err == nil {
		t.Error("missing file: expected an error")
	}
}

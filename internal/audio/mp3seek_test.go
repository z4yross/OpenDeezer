package audio

import (
	"io"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

// Silent MPEG1 Layer III frames: 128 kbps, 44.1 kHz, stereo, no CRC. Like an
// encoder, a frame is padded (418 bytes instead of 417) whenever that keeps
// the stream at exactly 16000 bytes a second. Zero side info decodes to 1152
// silent samples.
const (
	testFramePCM     = 1152 * 4 // bytes of 2ch s16 per frame
	testFramesPerSec = 44100.0 / 1152
)

// testFrameAt is where frame i starts, counted from the first frame.
func testFrameAt(i int) int { return i * 18432000 / 44100 }

func silentFrame(padded bool) []byte {
	n, b2 := 417, byte(0x90)
	if padded {
		n, b2 = 418, 0x92
	}
	f := make([]byte, n)
	f[0], f[1], f[2], f[3] = 0xFF, 0xFB, b2, 0x00
	return f
}

// testMP3 is id3 bytes of ID3v2 tag (0 for none) and n silent frames.
func testMP3(n, id3 int) []byte {
	var b []byte
	if id3 > 0 {
		size := id3 - 10
		b = append(b, 'I', 'D', '3', 4, 0, 0,
			byte(size>>21)&0x7F, byte(size>>14)&0x7F, byte(size>>7)&0x7F, byte(size)&0x7F)
		b = append(b, make([]byte, size)...)
	}
	for i := 0; i < n; i++ {
		b = append(b, silentFrame(testFrameAt(i+1)-testFrameAt(i) == 418)...)
	}
	return b
}

// pcmLeft reads the stream to its end and returns how many PCM bytes came.
func pcmLeft(t *testing.T, m *mp3Stream) int64 {
	t.Helper()
	n, err := io.Copy(io.Discard, m)
	if err != nil && err != io.EOF {
		t.Fatalf("decode after the seek: %v", err)
	}
	return n
}

func TestParseMPEGFrame(t *testing.T) {
	f, ok := parseMPEGFrame(silentFrame(false))
	if !ok || !f.mpeg1 || f.sampleRate != 44100 || f.bitrate != 128000 || f.size != 417 || f.samples != 1152 || f.sideInfo != 32 {
		t.Fatalf("parsed %+v %v", f, ok)
	}
	for _, bad := range [][]byte{
		{0xFF, 0xFB, 0xF0, 0x00}, // bitrate index 15
		{0xFF, 0xFB, 0x0C, 0x00}, // free format, reserved rate
		{0xFF, 0xFD, 0x90, 0x00}, // Layer II
		{0xFF, 0xEB, 0x90, 0x00}, // reserved version
		{0x00, 0xFB, 0x90, 0x00},
	} {
		if _, ok := parseMPEGFrame(bad); ok {
			t.Errorf("accepted %x", bad)
		}
	}
	// MPEG2 Layer III, 64 kbps, 22.05 kHz, mono.
	if g, ok := parseMPEGFrame([]byte{0xFF, 0xF3, 0x80, 0xC0}); !ok || g.mpeg1 || g.samples != 576 || g.sideInfo != 9 || g.size != 72*64000/22050 {
		t.Fatalf("mpeg2: %+v %v", g, ok)
	}
}

// A seek while the download runs lands where the target is, waiting only for
// the bytes it needs, through an ID3 tag and past a fake sync word.
func TestMP3SeekWhileDownloading(t *testing.T) {
	const frames = 4000 // about 104 s
	data := testMP3(frames, 3000)
	// A fake frame header inside a frame's main data, where the estimate for
	// 60 s lands: a boundary must be confirmed by the frames after it.
	at := 3000 + 60*16000 - 1671 + 10 // the estimate: 60 s at 16000 B/s, minus the warm-up frames
	copy(data[at:], []byte{0xFF, 0xFB, 0x90, 0x00})

	sb := newStreamBuffer()
	sb.setContentLength(int64(len(data)))
	half := len(data) * 3 / 4
	sb.append(data[:half])
	m, err := newMP3Stream(sb)
	if err != nil {
		t.Fatal(err)
	}

	target := int64(60*44100) * 4
	done := make(chan int64, 1)
	go func() {
		pos, err := m.Seek(target, io.SeekStart)
		if err != nil {
			t.Error(err)
		}
		done <- pos
	}()
	select {
	case pos := <-done:
		if pos != target {
			t.Fatalf("seek returned %d, want %d", pos, target)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the seek waited for the whole download")
	}
	if m.upgraded {
		t.Fatal("the exact (whole-download) path was taken")
	}

	// The rest of the stream arrives; what is left to play is what lies after
	// the target, within a couple of frames.
	go func() {
		sb.append(data[half:])
		sb.finish(nil)
	}()
	left := pcmLeft(t, m)
	want := int64(frames)*testFramePCM - target
	if d := left - want; d < -2*testFramePCM || d > 2*testFramePCM {
		t.Fatalf("%d PCM bytes after the seek, want about %d (off by %.1f frames)", left, want, float64(d)/testFramePCM)
	}
}

// A seek past what has arrived waits for those bytes only, not the end.
func TestMP3SeekWaitsForItsBytesOnly(t *testing.T) {
	const frames = 4000
	data := testMP3(frames, 0)
	sb := newStreamBuffer()
	sb.setContentLength(int64(len(data)))
	sb.append(data[:len(data)/4])
	m, err := newMP3Stream(sb)
	if err != nil {
		t.Fatal(err)
	}
	target := int64(70*44100) * 4 // about 2/3 in
	done := make(chan struct{})
	go func() {
		if _, err := m.Seek(target, io.SeekStart); err != nil {
			t.Error(err)
		}
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("the seek did not wait for its bytes")
	case <-time.After(100 * time.Millisecond):
	}
	// Up to a bit past the target, but not the end: the seek completes.
	upto := testFrameAt(2680 + 40) // 70 s is frame 2680
	sb.append(data[len(data)/4 : upto])
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the seek waited for more than its bytes")
	}
	if sb.complete() {
		t.Fatal("the download finished?")
	}
	go func() {
		sb.append(data[upto:])
		sb.finish(nil)
	}()
	left := pcmLeft(t, m)
	want := int64(frames)*testFramePCM - target
	if d := left - want; d < -2*testFramePCM || d > 2*testFramePCM {
		t.Fatalf("%d PCM bytes after the seek, want about %d", left, want)
	}
}

// Near the start, and once the download is complete, the seek is exact.
func TestMP3SeekExactCases(t *testing.T) {
	data := testMP3(400, 0)

	sb := newStreamBuffer()
	sb.append(data[:len(data)/2])
	m, err := newMP3Stream(sb)
	if err != nil {
		t.Fatal(err)
	}
	target := int64(2*testFramePCM + 400) // inside the third frame
	if _, err := m.Seek(target, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	go func() {
		sb.append(data[len(data)/2:])
		sb.finish(nil)
	}()
	if left := pcmLeft(t, m); left != int64(400*testFramePCM)-target {
		t.Fatalf("near the start: %d left, want %d", left, int64(400*testFramePCM)-target)
	}

	full := newStreamBuffer()
	full.append(data)
	full.finish(nil)
	m2, err := newMP3Stream(full)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m2.Seek(int64(100*testFramePCM), io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if !m2.upgraded {
		t.Fatal("a complete download uses the exact index")
	}
	if left := pcmLeft(t, m2); left != int64(300*testFramePCM) {
		t.Fatalf("exact: %d left", left)
	}
}

// The resume of an episode: a seek asked for before the first sample (as
// SeekMS right after Play does) on a stream still downloading. Audio starts
// at the target before the download ends, and plays from there to the very
// end of the stream: nothing is cut.
func TestMP3SourceResumesMidDownloadAndPlaysToTheEnd(t *testing.T) {
	const frames = 4000 // about 104 s, 1.67 MB
	// Plain streams spill to disk: keep only 64 KB in memory, so finding the
	// first frame and the frames before the target reads the spill file.
	withSpillWindow(t, 64*1024)
	data := testMP3(frames, 0)
	srv := throttledServer(data, 16*1024, 10*time.Millisecond) // about 1 s to download
	defer srv.Close()

	s := newSource(&deezer.StreamPlan{CDNURL: srv.URL, Format: "MP3", Encrypted: false}, int64(frames)*1152*1000/44100)
	defer s.kill()
	target := int64(60*44100) * 4
	s.requestSeek(target)
	go s.download()
	go s.decode()

	buf := make([]byte, 64*1024)
	var got int64
	early := false
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		n := s.ring.read(buf)
		if n > 0 && got == 0 && !sbDone(s.sb) {
			early = true
		}
		got += int64(n)
		if s.eof.Load() && s.ring.buffered() == 0 && s.seekTo.Load() < 0 {
			break
		}
		if n == 0 {
			time.Sleep(time.Millisecond)
		}
	}
	if !early {
		t.Error("the resumed audio waited for the whole download")
	}
	if err := s.lastErr(); err != "" {
		t.Fatalf("stream error: %s", err)
	}
	want := int64(frames)*testFramePCM - target
	if d := got - want; d < -2*testFramePCM || d > 2*testFramePCM {
		t.Fatalf("played %d PCM bytes from the target, want about %d (off by %.1f frames)", got, want, float64(d)/testFramePCM)
	}
}

// Something that is not MP3 frames where the estimate lands: the seek falls
// back to the exact path instead of failing.
func TestMP3SeekFallsBack(t *testing.T) {
	data := testMP3(400, 0)
	garbage := make([]byte, 200*1024)
	data = append(data[:testFrameAt(200)], append(garbage, data[testFrameAt(200):]...)...)
	sb := newStreamBuffer()
	last := len(data) - 2000
	sb.append(data[:last]) // the garbage and more, but not the end
	m, err := newMP3Stream(sb)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := m.Seek(int64(250*testFramePCM), io.SeekStart)
		done <- err
	}()
	select {
	case <-done:
		t.Fatal("the estimate was used on garbage")
	case <-time.After(200 * time.Millisecond): // the exact path waits for the end
	}
	sb.append(data[last:])
	sb.finish(nil)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stuck")
	}
	if !m.upgraded {
		t.Fatal("did not fall back to the exact path")
	}
	if left := pcmLeft(t, m); left != int64(150*testFramePCM) {
		t.Fatalf("after the fallback: %d left, want %d", left, 150*testFramePCM)
	}
}

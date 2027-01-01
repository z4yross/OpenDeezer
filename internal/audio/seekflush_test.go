package audio

import (
	"bytes"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// TestSeekAfterDecodeEndKeepsFirstChunks: seeking in a track that is already
// decoded to its end (the decoder is parked, so it serves the seek at once)
// must play from the target. SeekMS flushes the ring after requesting the
// seek; a decoder that had already served the request and written its first
// chunks lost them to that flush and carried on past them, so playback
// resumed later than asked, or the track ended.
func TestSeekAfterDecodeEndKeepsFirstChunks(t *testing.T) {
	pcm := counterPCM(sampleRate, 0) // 1 s: fits the ring, so the decoder reaches EOF
	const seekMS = 250
	off := seekMS * bytesPerSec / 1000
	// The window is a few instructions wide: the control goroutine has to lose
	// the processor between its two calls. Busy goroutines on every processor
	// make that happen often enough to catch the bug within the loop below.
	var stop atomic.Bool
	defer stop.Store(true)
	for i := 0; i < 2*runtime.GOMAXPROCS(0); i++ {
		go func() {
			for !stop.Load() {
				runtime.Gosched()
			}
		}()
	}
	for iter := 0; iter < 1500; iter++ {
		p := newPlaybackTestPlayer()
		p.state.Store(int32(Paused)) // no callback running: the seek needs no fade-out
		s := trackSource(pcm)
		p.cur.Store(s)
		p.totalMS.Store(s.durMS)
		deadline := time.Now().Add(5 * time.Second)
		for !s.eof.Load() {
			if time.Now().After(deadline) {
				t.Fatal("decoder never reached the end")
			}
			time.Sleep(50 * time.Microsecond)
		}
		p.SeekMS(seekMS)
		for s.seekTo.Load() >= 0 || !s.eof.Load() {
			if time.Now().After(deadline) {
				t.Fatal("seek never served")
			}
			time.Sleep(50 * time.Microsecond)
		}
		got := make([]byte, len(pcm))
		n := s.ring.read(got)
		s.kill()
		if !bytes.Equal(got[:n], pcm[off:]) {
			t.Fatalf("iteration %d: after the seek the ring holds %d bytes, want the %d from the target on", iter, n, len(pcm)-off)
		}
	}
}

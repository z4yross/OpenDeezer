package audio

import (
	"bytes"
	"errors"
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
		for s.seekPending() || !s.eof.Load() {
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

// countingPCM counts the seeks it serves and can hold one of them back.
type countingPCM struct {
	memPCM
	seeks   atomic.Int64
	entered chan struct{} // receives when a Seek starts, if non-nil
	gate    chan struct{} // Seek waits for it, if non-nil
	onSeek  func(n int64) // called at the start of the n-th Seek, if non-nil
}

func (c *countingPCM) Seek(off int64, whence int) (int64, error) {
	n := c.seeks.Add(1)
	if c.onSeek != nil {
		c.onSeek(n)
	}
	if c.entered != nil {
		c.entered <- struct{}{}
	}
	if c.gate != nil {
		<-c.gate
	}
	return c.memPCM.Seek(off, whence)
}

func seekTestPlayer(dec pcmStream, durMS int64) (*Player, *source) {
	p := newPlaybackTestPlayer()
	p.state.Store(int32(Paused))
	s := trackSourceFrom(dec, durMS)
	p.cur.Store(s)
	p.totalMS.Store(durMS)
	return p, s
}

func waitSettled(t *testing.T, s *source) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for s.seekPending() || !s.eof.Load() {
		if time.Now().After(deadline) {
			t.Fatal("seek never settled")
		}
		time.Sleep(50 * time.Microsecond)
	}
}

// TestSeekServedBeforeFlushIsServedAgain forces the losing interleaving: the
// decoder serves the seek, writes everything up to the end of the track and
// parks, and only then does SeekMS flush the ring. The decoder must serve
// the seek once more, and meanwhile the empty ring must not read as "track
// finished".
func TestSeekServedBeforeFlushIsServedAgain(t *testing.T) {
	pcm := counterPCM(sampleRate, 0)
	dec := &countingPCM{memPCM: memPCM{buf: pcm}}
	p, s := seekTestPlayer(dec, 1000)
	defer s.kill()
	waitSettled(t, s)
	const off = 250 * bytesPerSec / 1000
	var pendingAtFlush bool
	// The repeat is the second Seek: at that point the flush is published and
	// the repeat not yet served, and the seek must still count as pending.
	var repeatSeen, pendingAtRepeat atomic.Bool
	dec.onSeek = func(n int64) {
		if n == 2 {
			repeatSeen.Store(true)
			pendingAtRepeat.Store(s.seekPending() && s.flushing.Load() == 0 && s.seekTo.Load() < 0)
		}
	}
	seekFlushHook = func(src *source) {
		// The decoder has the whole remainder in the ring and is parked.
		deadline := time.Now().Add(5 * time.Second)
		for src.seekTo.Load() >= 0 || !src.eof.Load() || src.ring.buffered() != len(pcm)-off {
			if time.Now().After(deadline) {
				t.Error("decoder did not serve the seek before the flush")
				return
			}
			time.Sleep(50 * time.Microsecond)
		}
		pendingAtFlush = src.seekPending()
	}
	defer func() { seekFlushHook = nil }()
	p.SeekMS(250)
	seekFlushHook = nil
	if !pendingAtFlush {
		t.Fatal("between the request and the flush the seek must count as pending")
	}
	waitSettled(t, s)
	if !repeatSeen.Load() || !pendingAtRepeat.Load() {
		t.Fatal("after the flush is published and until the repeat is served, the seek must count as pending")
	}
	if s.flushing.Load() != 0 {
		t.Fatalf("flushing counter left at %d", s.flushing.Load())
	}
	got := make([]byte, len(pcm))
	if n := s.ring.read(got); !bytes.Equal(got[:n], pcm[off:]) {
		t.Fatalf("after the seek the ring holds %d bytes, want the %d from the target on", n, len(pcm)-off)
	}
	if n := dec.seeks.Load(); n != 2 {
		t.Fatalf("decoder served %d seeks, want 2 (the one lost to the flush, and its repeat)", n)
	}
}

// TestSeekServedAfterFlushIsServedOnce forces the other interleaving: the
// decoder has taken the request but is still inside its Seek when SeekMS
// flushes, so what it writes afterwards is good. It must not be made to seek
// again: the ring may already be playing, and a repeat would replay its head.
func TestSeekServedAfterFlushIsServedOnce(t *testing.T) {
	pcm := counterPCM(sampleRate, 0)
	dec := &countingPCM{memPCM: memPCM{buf: pcm}}
	p, s := seekTestPlayer(dec, 1000)
	defer s.kill()
	waitSettled(t, s)
	const off = 250 * bytesPerSec / 1000
	dec.entered, dec.gate = make(chan struct{}, 4), make(chan struct{})
	seekFlushHook = func(*source) { <-dec.entered } // the decoder is inside Seek: flush now
	defer func() { seekFlushHook = nil }()
	p.SeekMS(250)
	seekFlushHook = nil
	if !s.seekPending() && s.eof.Load() {
		t.Fatal("a seek being served must not read as a finished track")
	}
	close(dec.gate) // let the decoder finish its seek, after the flush
	// A device callback may take the head of the ring as soon as it is there.
	head := make([]byte, 4096)
	deadline := time.Now().Add(5 * time.Second)
	for s.ring.buffered() < len(head) {
		if time.Now().After(deadline) {
			t.Fatal("no PCM after the seek")
		}
		time.Sleep(50 * time.Microsecond)
	}
	s.ring.read(head)
	waitSettled(t, s)
	rest := make([]byte, len(pcm))
	n := s.ring.read(rest)
	head = append(head, rest[:n]...)
	if got := head; !bytes.Equal(got, pcm[off:]) {
		t.Fatalf("the stream after the seek is not the track from the target on, once (%d bytes, want %d)", len(got), len(pcm)-off)
	}
	if n := dec.seeks.Load(); n != 1 {
		t.Fatalf("decoder served %d seeks, want 1", n)
	}
}

// failingSeekPCM is a decoder whose Seek fails, leaving it wherever it was.
type failingSeekPCM struct{ memPCM }

func (f *failingSeekPCM) Seek(int64, int) (int64, error) { return 0, errors.New("seek failed") }

// TestFailedSeekMarksTimelineInexact: when the decoder cannot be placed, the
// position the player reports is not where the audio is, and the source must
// say so.
func TestFailedSeekMarksTimelineInexact(t *testing.T) {
	p, s := seekTestPlayer(&failingSeekPCM{memPCM{buf: counterPCM(sampleRate, 0)}}, 1000)
	defer s.kill()
	waitSettled(t, s)
	if !p.TimelineExact() {
		t.Fatal("exact before any seek")
	}
	p.SeekMS(250)
	waitSettled(t, s)
	if !s.inexact.Load() || p.TimelineExact() {
		t.Fatal("a failed seek must mark the source inexact")
	}
}

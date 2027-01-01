package audio

import (
	"bytes"
	"errors"
	"io"
	"math"
	"math/rand"
	"sync"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

// ---- harness ----

// trackSource is a source decoding pcm through the real decode loop (rate
// stage, seek handling, ring), with no network or codec involved.
func trackSource(pcm []byte) *source {
	frames := int64(len(pcm) / frameBytes)
	return trackSourceFrom(&memPCM{buf: pcm}, frames*1000/sampleRate)
}

func trackSourceFrom(dec pcmStream, durMS int64) *source {
	s := newSource(&deezer.StreamPlan{Format: "MP3", TrackID: "t", Encrypted: true}, durMS)
	go s.decodeLoop(dec)
	return s
}

// newTransitionPlayer builds a Player with the manage goroutine running and
// cur/next decoding the given PCM. There is no output device: the test plays
// the part of the audio callback through pull.
func newTransitionPlayer(t *testing.T, cur, next []byte) *Player {
	t.Helper()
	p := newPlaybackTestPlayer()
	p.out = &mockOutput{}
	p.stopMgr = make(chan struct{})
	p.cur.Store(trackSource(cur))
	if next != nil {
		p.next.Store(trackSource(next))
	}
	p.totalMS.Store(p.cur.Load().durMS)
	p.state.Store(int32(Playing))
	go p.manage()
	t.Cleanup(func() {
		p.mgrOnce.Do(func() { close(p.stopMgr) })
		p.stopSources()
	})
	return p
}

// waitRing blocks until s can serve need bytes (or has nothing more coming).
func waitRing(t *testing.T, s *source, need int) {
	t.Helper()
	if s == nil {
		return
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if s.ring.buffered() >= need || (s.eof.Load() && !s.seekPending()) || s.dead.Load() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("ring never filled (%d of %d bytes)", s.ring.buffered(), need)
		}
		time.Sleep(200 * time.Microsecond)
	}
}

const pullBuf = 480 // frames per simulated device callback (does not divide the plan's start)

// pull plays `frames` frames through readPCM the way a device would, but
// never faster than the decoders can follow, so the output is deterministic.
// Callbacks that come back short (a track ended and the promote has not
// happened yet) are retried; only produced frames are returned.
func pull(t *testing.T, p *Player, frames int) []byte {
	t.Helper()
	out := make([]byte, 0, frames*frameBytes)
	buf := make([]byte, pullBuf*frameBytes)
	deadline := time.Now().Add(20 * time.Second)
	for len(out) < frames*frameBytes {
		b := buf
		if rem := frames*frameBytes - len(out); rem < len(b) {
			b = b[:rem]
		}
		waitRing(t, p.cur.Load(), len(b))
		waitRing(t, p.next.Load(), len(b))
		n := p.readPCM(b)
		out = append(out, b[:n]...)
		if n == 0 {
			if time.Now().After(deadline) {
				t.Fatalf("playback stalled after %d frames", len(out)/frameBytes)
			}
			time.Sleep(time.Millisecond)
		}
	}
	return out
}

// setPlan arms a plan and waits for the incoming source to be re-cued, which
// real playback gets from the lead time a plan must be set with (the tests
// play much faster than real time).
func setPlan(t *testing.T, p *Player, plan TransitionPlan) {
	t.Helper()
	if err := p.SetTransitionPlan(plan); err != nil {
		t.Fatal(err)
	}
	waitRing(t, p.next.Load(), planPrimeBytes)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// clickTrack renders a click every period frames, the first centered on frame
// phase, on one channel only (ch 0 left, 1 right), so two tracks stay
// separable after mixing.
func clickTrack(frames, period, phase, ch int) []byte {
	const half = 24
	b := make([]byte, frames*frameBytes)
	s := pcm16(b)
	for c := phase; c < frames; c += period {
		for i := -half; i <= half; i++ {
			if f := c + i; f >= 0 && f < frames {
				w := 0.5 * (1 + math.Cos(math.Pi*float64(i)/half))
				s[2*f+ch] = int16(20000 * w)
			}
		}
	}
	return b
}

// peak returns the frame of the largest sample of channel ch within ±win of
// center, and that sample's magnitude.
func peak(b []byte, ch, center, win int) (int, int) {
	s := pcm16(b)
	best, at := -1, -1
	for f := center - win; f <= center+win; f++ {
		if f < 0 || 2*f+ch >= len(s) {
			continue
		}
		v := int(s[2*f+ch])
		if v < 0 {
			v = -v
		}
		if v > best {
			best, at = v, f
		}
	}
	return at, best
}

// ---- the beat-matched transition itself ----

// TestPlannedTransitionAlignsClicks is the whole mechanism on two click
// tracks at different tempi with known phases. The plan is worked out by
// hand: the incoming track (126 BPM) is slowed to the outgoing one's 120 BPM,
// one of its clicks is put on one of the outgoing track's clicks, and the
// rate glides back to 1.0 after the overlap. The clicks of both tracks must
// then coincide through the overlap, and afterwards the incoming track must
// be back at its own tempo, exactly where the position mapping says.
func TestPlannedTransitionAlignsClicks(t *testing.T) {
	const (
		periodA, phaseA = 22050, 3000 // 120 BPM, left channel
		periodB, phaseB = 21000, 5000 // 126 BPM, right channel
		outStart        = phaseA + 6*periodA
		length          = 8 * periodA
		inStart         = phaseB + 2*periodB
		rateReturn      = 2 * sampleRate
		framesA         = outStart + length + sampleRate
		framesB         = 20 * sampleRate
	)
	for _, equalPower := range []bool{false, true} {
		p := newTransitionPlayer(t, clickTrack(framesA, periodA, phaseA, 0), clickTrack(framesB, periodB, phaseB, 1))
		finished := make(chan struct{}, 4)
		p.SetOnFinish(func() { finished <- struct{}{} })
		next := p.next.Load()
		plan := TransitionPlan{
			OutStartSample: outStart, LengthSamples: length, InStartOffset: inStart,
			InRate: float64(periodB) / periodA, RateReturnSamples: rateReturn, EqualPower: equalPower,
		}
		setPlan(t, p, plan)
		if !p.TransitionPending() {
			t.Fatal("plan not pending after SetTransitionPlan")
		}
		total := outStart + length + rateReturn + 4*sampleRate
		out := pull(t, p, total)

		// Before the start: the outgoing track alone, untouched.
		if !bytes.Equal(out[:outStart*frameBytes], clickTrack(framesA, periodA, phaseA, 0)[:outStart*frameBytes]) {
			t.Fatal("audio before the transition start was altered")
		}
		// Through the overlap the clicks of both tracks coincide. Click 0 of
		// the incoming track sits at fade gain 0, so start from 1.
		worst := 0
		for m := 1; m < 8; m++ {
			center := outStart + m*periodA
			a, av := peak(out, 0, center, 300)
			b, bv := peak(out, 1, center, 300)
			if av < 500 || bv < 500 {
				t.Fatalf("click %d missing in the overlap (outgoing peak %d, incoming peak %d)", m, av, bv)
			}
			d := a - b
			if d < 0 {
				d = -d
			}
			if d > worst {
				worst = d
			}
			if d > sampleRate/1000 || a != center {
				t.Fatalf("click %d: outgoing at frame %d, incoming at %d (want both at %d, within 1 ms)", m, a, b, center)
			}
		}
		t.Logf("equalPower=%v: worst click offset in the overlap %d frame(s)", equalPower, worst)
		if worst > 1 {
			t.Fatalf("clicks drift by %d frames inside the overlap", worst)
		}
		// The outgoing track is gone after the overlap.
		if _, v := peak(out, 0, outStart+length+sampleRate/2, sampleRate/2-10); v != 0 {
			t.Fatalf("outgoing track still audible after the overlap (peak %d)", v)
		}
		// After the rate return the incoming track is the source again, bit
		// for bit, at the frame the mapping predicts: 1.0x, nothing skipped.
		sc, _ := newRateSched(inStart, plan.InRate, length, rateReturn)
		k0 := int(sc.total) + 100 // episode frame
		g0 := outStart + k0       // same frame in the output
		src := clickTrack(framesB, periodB, phaseB, 1)
		from := int(sc.srcFrame(int64(k0)))
		if !bytes.Equal(out[g0*frameBytes:], src[from*frameBytes:from*frameBytes+len(out)-g0*frameBytes]) {
			t.Fatal("after the rate return the incoming track is not its source at 1.0x from the mapped frame")
		}
		if _, v := peak(out, 1, g0+periodB, periodB); v != 20000 {
			t.Fatalf("no full-level click after the rate return (peak %d)", v)
		}
		// Promoted like a gapless transition: one onFinish, next is current,
		// and the position is the incoming track's own timeline.
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			t.Fatal("onFinish did not fire for the promote")
		}
		waitFor(t, "plan to be retired", func() bool { return p.plan.Load() == nil })
		if p.cur.Load() != next || p.next.Load() != nil || p.State() != Playing {
			t.Fatal("incoming track was not promoted")
		}
		wantPos := sc.srcFrame(int64(total-outStart)) * 1000 / sampleRate
		if got := p.PositionMS(); got != wantPos {
			t.Fatalf("PositionMS = %d, want %d", got, wantPos)
		}
		if p.DurationMS() != next.durMS {
			t.Fatalf("DurationMS = %d, want the incoming track's %d", p.DurationMS(), next.durMS)
		}
		p.mgrOnce.Do(func() { close(p.stopMgr) })
		p.stopSources()
	}
}

// TestPlannedTransitionContinuity fades a sine in over silence through a
// full plan (overlap at 1.05x, glide back) and bounds the second difference
// of the output: the start of the overlap, the rate glide, the promote and
// the return to the pass-through must not put a step in the waveform.
func TestPlannedTransitionContinuity(t *testing.T) {
	const (
		freq, amp  = 200.0, 0.5
		outStart   = 3 * sampleRate
		length     = 2 * sampleRate
		rateReturn = sampleRate
	)
	for _, bass := range []bool{false, true} {
		p := newTransitionPlayer(t, make([]byte, (outStart+length+sampleRate)*frameBytes), sineS16(freq, 12*sampleRate, amp))
		setPlan(t, p, TransitionPlan{
			OutStartSample: outStart, LengthSamples: length, InStartOffset: 7777,
			InRate: 1.05, RateReturnSamples: rateReturn, BassSwap: bass,
		})
		out := pcm16(pull(t, p, outStart+length+rateReturn+2*sampleRate))
		w := 2 * math.Pi * freq / sampleRate * (1 + MaxRateDeviation)
		bound := amp*32767*w*w + 6
		for i := 2; i < len(out)/2; i++ {
			d2 := math.Abs(float64(out[2*i]) - 2*float64(out[2*(i-1)]) + float64(out[2*(i-2)]))
			if d2 > bound {
				t.Fatalf("bassSwap=%v: discontinuity at output frame %d (second difference %.1f > %.1f)", bass, i, d2, bound)
			}
		}
		// Back at full level and 1.0x at the end: the last second is the
		// source sine itself.
		tail := out[len(out)-2*sampleRate:]
		var pk int16
		for _, v := range tail {
			if v > pk {
				pk = v
			}
		}
		if float64(pk) < amp*32767-2 {
			t.Fatalf("bassSwap=%v: incoming track not back at full level (peak %d)", bass, pk)
		}
		p.mgrOnce.Do(func() { close(p.stopMgr) })
		p.stopSources()
	}
}

// TestPlannedTransitionPositionMapping follows the reported position through
// a rate episode on a self-describing track: during the glide it must match
// what is coming out of the speaker to within a frame, after it exactly, and
// a seek afterwards must land on the requested frame at 1.0x.
func TestPlannedTransitionPositionMapping(t *testing.T) {
	const (
		outStart   = 3 * sampleRate
		length     = sampleRate
		rateReturn = 2 * sampleRate
		inStart    = 40000
		base       = 100
	)
	p := newTransitionPlayer(t, make([]byte, (outStart+length+sampleRate)*frameBytes), counterPCM(15*sampleRate, base))
	next := p.next.Load()
	setPlan(t, p, TransitionPlan{
		OutStartSample: outStart, LengthSamples: length, InStartOffset: inStart, InRate: 0.96, RateReturnSamples: rateReturn,
	})
	pull(t, p, outStart+length)
	waitFor(t, "promote", func() bool { return p.cur.Load() == next && p.plan.Load() == nil })
	// Inside the glide: the left channel is a ramp, so its value is the
	// source position of the frame just played.
	for i := 0; i < 40; i++ {
		b := pull(t, p, 1000)
		s := pcm16(b)
		pos := p.timelinePlayed()/frameBytes - 1 // frame the last sample came from
		want := float64(pos%counterMod - 10000)
		if pos%counterMod > 50 && pos%counterMod < counterMod-50 && math.Abs(float64(s[len(s)-2])-want) > 1.5 {
			t.Fatalf("during the glide: position says frame %d (ramp %.0f), audio says %d", pos, want, s[len(s)-2])
		}
	}
	// Past the glide (40000 of its 88200 frames done above): exact.
	pull(t, p, rateReturn-40000+123)
	for i := 0; i < 20; i++ {
		b := pull(t, p, 777)
		if got, want := counterIdx(b, 776, base), p.timelinePlayed()/frameBytes-1; got != want {
			t.Fatalf("after the episode: audio is at frame %d, position says %d", got, want)
		}
	}
	if got, want := p.PositionMS(), p.timelinePlayed()*1000/bytesPerSec; got != want {
		t.Fatalf("PositionMS %d, want %d", got, want)
	}
	// Seek on the promoted track: lands on the frame asked for, at 1.0x.
	p.SeekMS(5000)
	b := pull(t, p, 4000)
	for _, f := range []int{1000, 2000, 3999} { // past the anti-click fade-in
		if got, want := counterIdx(b, f, base), int64(5*sampleRate+f); got != want {
			t.Fatalf("after seek: output frame %d is source frame %d, want %d", f, got, want)
		}
	}
	if got := p.PositionMS(); got != (5*sampleRate+4000)*1000/sampleRate {
		t.Fatalf("PositionMS after seek = %d", got)
	}
}

// ---- cancelling ----

// midTransition starts a plan between two self-describing tracks and plays
// into the middle of the overlap.
func midTransition(t *testing.T, bass bool) (p *Player, cur, next *source, played int) {
	t.Helper()
	const outStart, length = 3 * sampleRate, 4 * sampleRate
	p = newTransitionPlayer(t, counterPCM(12*sampleRate, 0), counterPCM(12*sampleRate, 1000))
	cur, next = p.cur.Load(), p.next.Load()
	setPlan(t, p, TransitionPlan{
		OutStartSample: outStart, LengthSamples: length, InStartOffset: 30000, InRate: 1.04,
		RateReturnSamples: sampleRate, BassSwap: bass,
	})
	played = outStart + length/2
	pull(t, p, played)
	if tp := p.plan.Load(); tp == nil || tp.state.Load() != planRunning {
		t.Fatal("transition is not mixing at its midpoint")
	}
	return p, cur, next, played
}

// expectRestartedNext plays the outgoing track to its end and checks the
// incoming one then starts from its first frame at 1.0x, i.e. the cancelled
// plan left no offset and no rate behind.
func expectRestartedNext(t *testing.T, p *Player, next *source, curFramesLeft int) {
	t.Helper()
	if next.ep.Load() != nil {
		t.Fatal("incoming source still carries a rate episode after the cancel")
	}
	pull(t, p, curFramesLeft)
	waitFor(t, "gapless promote", func() bool { return p.cur.Load() == next })
	b := pull(t, p, 30000)
	for _, f := range []int{0, 1, 4000, 29999} {
		if got := counterIdx(b, f, 1000); got != int64(f) {
			t.Fatalf("incoming track frame %d decodes to %d: not restarted at 1.0x", f, got)
		}
	}
	if got := p.PositionMS(); got != 30000*1000/sampleRate {
		t.Fatalf("PositionMS on the restarted track = %d", got)
	}
}

func TestPlannedTransitionCancelOnSeek(t *testing.T) {
	p, cur, next, _ := midTransition(t, true)
	p.SeekMS(2000)
	if p.plan.Load() != nil || p.TransitionPending() {
		t.Fatal("seek did not cancel the transition")
	}
	if p.cur.Load() != cur || p.next.Load() != next {
		t.Fatal("seek changed the sources")
	}
	// The outgoing track plays alone from the seek target, at full level.
	b := pull(t, p, 5000)
	for _, f := range []int{1000, 4999} {
		if got, want := counterIdx(b, f, 0), int64(2*sampleRate+f); got != want {
			t.Fatalf("after seek: frame %d decodes to %d, want %d (outgoing track alone)", f, got, want)
		}
	}
	expectRestartedNext(t, p, next, 12*sampleRate-2*sampleRate-5000)
}

func TestPlannedTransitionCancelOnPause(t *testing.T) {
	p, cur, next, played := midTransition(t, false)
	p.Pause()
	if p.State() != Paused || p.plan.Load() != nil {
		t.Fatal("pause did not cancel the transition")
	}
	buf := make([]byte, 4096)
	if n := p.readPCM(buf); n != 0 {
		t.Fatalf("paused player produced %d bytes", n)
	}
	p.Resume()
	// The outgoing track carries on alone from where it was.
	b := pull(t, p, 5000)
	for _, f := range []int{1000, 4999} {
		if got, want := counterIdx(b, f, 0), int64(played+f); got != want {
			t.Fatalf("after resume: frame %d decodes to %d, want %d", f, got, want)
		}
	}
	if p.cur.Load() != cur {
		t.Fatal("pause changed the current source")
	}
	expectRestartedNext(t, p, next, 12*sampleRate-played-5000)
}

// A pause before the start leaves an armed plan alone: it is all counted in
// samples, so it still starts on the right frame after the resume.
func TestPlannedTransitionSurvivesPauseWhileArmed(t *testing.T) {
	const outStart, length = 3 * sampleRate, sampleRate
	p := newTransitionPlayer(t, counterPCM(6*sampleRate, 0), counterPCM(8*sampleRate, 1000))
	setPlan(t, p, TransitionPlan{OutStartSample: outStart, LengthSamples: length, InStartOffset: 500, InRate: 1})
	pull(t, p, sampleRate)
	p.Pause()
	p.Resume()
	if !p.TransitionPending() {
		t.Fatal("armed plan lost on pause")
	}
	b := pull(t, p, outStart+length-sampleRate+2000)
	// First frame after the overlap: incoming frame 500+length, rate 1.0.
	f := outStart + length - sampleRate
	if got, want := counterIdx(b, f, 1000), int64(500+length); got != want {
		t.Fatalf("incoming track at frame %d after the overlap, want %d", got, want)
	}
}

func TestPlannedTransitionCancelOnStopAndSkip(t *testing.T) {
	p, cur, next, _ := midTransition(t, false)
	p.Stop()
	if p.plan.Load() != nil || p.State() != Stopped || !cur.dead.Load() || !next.dead.Load() {
		t.Fatal("stop did not tear the transition down")
	}
	// Skip away from the incoming track (what a queue edit or a skip does to
	// the preload): the outgoing track plays on alone.
	p, _, next, played := midTransition(t, false)
	p.ClearPreload()
	if p.plan.Load() != nil || !next.dead.Load() || p.next.Load() != nil {
		t.Fatal("dropping the preload did not cancel the transition")
	}
	b := pull(t, p, 5000)
	if got, want := counterIdx(b, 4999, 0), int64(played+4999); got != want {
		t.Fatalf("after the preload was dropped: frame decodes to %d, want %d", got, want)
	}
	// An explicit clear does the same and keeps the preload.
	p, _, next, played = midTransition(t, false)
	if !p.ClearTransitionPlan() {
		t.Fatal("ClearTransitionPlan reported nothing to clear")
	}
	b = pull(t, p, 5000)
	if got, want := counterIdx(b, 4999, 0), int64(played+4999); got != want {
		t.Fatalf("after ClearTransitionPlan: frame decodes to %d, want %d", got, want)
	}
	expectRestartedNext(t, p, next, 12*sampleRate-played-5000)
}

// ---- fallbacks ----

// legacyReadPCM is readPCM as it was before planned transitions existed,
// kept verbatim as the reference for the idle-path comparisons.
//
// It is a frozen copy: it does not follow readPCM. A change to the ordinary
// (no-plan) path of readPCM, a new gain stage, a different crossfade curve,
// will make TestIdlePathBitIdentical fail even though nothing is wrong with
// the planned path; apply the same change here in that case. What this copy
// must never pick up is anything from transition.go.
func legacyReadPCM(p *Player, out []byte) int {
	for i := range out {
		out[i] = 0
	}
	if State(p.state.Load()) != Playing {
		return 0
	}
	cur := p.cur.Load()
	next := p.next.Load()
	xfadeMS := p.crossfadeMS.Load()
	if cur == nil {
		return 0
	}

	n := cur.ring.read(out)
	gainApplied := false

	if xfadeMS > 0 && next != nil {
		total := cur.durMS
		pos := p.played.Load() * 1000 / bytesPerSec
		if total > 0 && pos >= total-xfadeMS {
			if cap(p.mix) < len(out) {
				p.mix = make([]byte, len(out))
			}
			mix := p.mix[:len(out)]
			for i := range mix {
				mix[i] = 0
			}
			m := next.ring.read(mix)
			next.xfadeConsumed.Add(int64(m))
			fade := float64(pos-(total-xfadeMS)) / float64(xfadeMS)
			if fade < 0 {
				fade = 0
			} else if fade > 1 {
				fade = 1
			}
			vs := volumeTaper(p.Volume()) * p.sleepGainClamped()
			curG, nextG := vs, vs
			if p.rgOn.Load() {
				curG *= cur.rgFac
				nextG *= next.rgFac
			}
			mixPCM(out[:n], out[:n], curG*(1-fade))
			mixPCM(mix[:m], mix[:m], nextG*fade)
			addPCM(out, mix)
			if m > n {
				n = m
			}
			gainApplied = true
		}
	}

	if !gainApplied {
		applyGain(out[:n], p.effectiveVolume())
	}
	p.applyEQ(out[:n])
	if fl := p.fadeLeft.Load(); fl > 0 {
		p.fadeLeft.Store(applyFadeIn(out[:n], fl))
	}
	if p.fadeOutArmed.Load() {
		if fo := p.fadeOut.Load(); fo > 0 {
			p.fadeOut.Store(applyFadeOut(out[:n], fo))
		} else {
			for i := 0; i < n; i++ {
				out[i] = 0
			}
		}
	}
	p.played.Add(int64(n))
	p.cbCount.Add(1)
	if n < len(out) {
		p.cbUnderrun.Add(1)
	}
	return n
}

func noisePCM(seed int64, frames int) []byte {
	b := make([]byte, frames*frameBytes)
	_, _ = rand.New(rand.NewSource(seed)).Read(b)
	return b
}

// idlePair builds one of two identical players for the idle comparison:
// ReplayGain on with different gains, volume below unity, EQ on, crossfade
// on, and rings preloaded with the same noise.
func idlePair(t *testing.T) *Player {
	t.Helper()
	p := newPlaybackTestPlayer()
	p.volume.Store(math.Float64bits(0.8))
	p.rgOn.Store(true)
	p.crossfadeMS.Store(1500)
	gains := [eqBands]float64{3, 0, -2, 0, 4, 0, 0, -3, 0, 2}
	p.eqCfg.Store(newEQConfig(true, false, -1, gains, "custom"))
	mk := func(seed int64, gainDB float64) *source {
		s := newSource(&deezer.StreamPlan{Format: "MP3", Encrypted: true, GainDB: gainDB}, 3000)
		if !s.ring.write(noisePCM(seed, 3*sampleRate), s.ring.seq()) {
			t.Fatal("preload failed")
		}
		s.eof.Store(true)
		return s
	}
	cur, next := mk(1, -3), mk(2, -7)
	p.cur.Store(cur)
	p.next.Store(next)
	p.gainFac.Store(math.Float64bits(cur.rgFac))
	p.fadeLeft.Store(fadeInFrames)
	p.state.Store(int32(Playing))
	return p
}

// TestIdlePathBitIdentical: with no plan set, the callback must produce
// exactly what it produced before this code existed, through plain playback,
// the crossfade window, an underrun and the fade-out, for any buffer size,
// and leave the same counters behind.
func TestIdlePathBitIdentical(t *testing.T) {
	a, b := idlePair(t), idlePair(t)
	rng := rand.New(rand.NewSource(7))
	bufA, bufB := make([]byte, 8192), make([]byte, 8192)
	total := 0
	for step := 0; total < 5*bytesPerSec; step++ {
		n := (1 + rng.Intn(2000)) * frameBytes
		if step%97 == 13 {
			n -= 2 // devices never ask for half frames; the old code coped, so must the new
		}
		if step == 150 {
			for _, p := range []*Player{a, b} {
				p.fadeOut.Store(fadeOutFrames)
				p.fadeOutArmed.Store(true)
			}
		}
		if step == 153 {
			a.endFadeOut()
			b.endFadeOut()
		}
		na, nb := a.readPCM(bufA[:n]), legacyReadPCM(b, bufB[:n])
		if na != nb || !bytes.Equal(bufA[:n], bufB[:n]) {
			t.Fatalf("step %d: output differs from the pre-transition callback (n %d vs %d)", step, na, nb)
		}
		if a.played.Load() != b.played.Load() ||
			a.next.Load().xfadeConsumed.Load() != b.next.Load().xfadeConsumed.Load() ||
			a.cbUnderrun.Load() != b.cbUnderrun.Load() || a.fadeLeft.Load() != b.fadeLeft.Load() {
			t.Fatalf("step %d: counters differ", step)
		}
		if a.PositionMS() != b.played.Load()*1000/bytesPerSec {
			t.Fatalf("step %d: PositionMS differs", step)
		}
		total += n
	}
	if a.next.Load().xfadeConsumed.Load() == 0 || a.cbUnderrun.Load() == 0 {
		t.Fatal("the comparison never reached the crossfade window or an underrun")
	}
}

// TestIdleDecodeBitIdentical: the decode loop behind the idle rate stage
// writes the decoder's bytes to the ring unchanged, also across a seek.
func TestIdleDecodeBitIdentical(t *testing.T) {
	pcm := noisePCM(3, 6*sampleRate)
	s := trackSource(pcm)
	defer s.kill()
	drain := func(want []byte) {
		t.Helper()
		got := make([]byte, 0, len(want))
		buf := make([]byte, 3000)
		for len(got) < len(want) {
			waitRing(t, s, 1)
			b := buf
			if rem := len(want) - len(got); rem < len(b) {
				b = b[:rem]
			}
			n := s.ring.read(b)
			if n == 0 && s.eof.Load() && s.ring.buffered() == 0 {
				break
			}
			got = append(got, buf[:n]...)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("ring content differs from the decoder output (%d vs %d bytes)", len(got), len(want))
		}
	}
	drain(pcm[:bytesPerSec])
	// Seek as SeekMS does, with the decoder blocked on the full ring.
	waitRing(t, s, ringMax)
	off := int64(sampleRate / 2 * frameBytes)
	s.requestSeek(off)
	s.ring.flush()
	drain(pcm[off:])
	if s.decoded.Load() < int64(len(pcm)) {
		t.Fatalf("decoded counter %d", s.decoded.Load())
	}
}

// TestPlanTooLateFallsBack: a plan whose start is closer than the incoming
// source can be re-cued is refused, and the ordinary crossfade then runs
// exactly as it does on a player that never saw a plan.
func TestPlanTooLateFallsBack(t *testing.T) {
	const frames = 6 * sampleRate
	mk := func() *Player {
		p := newTransitionPlayer(t, noisePCM(11, frames), noisePCM(12, frames))
		p.crossfadeMS.Store(2000)
		return p
	}
	a, b := mk(), mk()
	outA := pull(t, a, 3*sampleRate)
	outB := pull(t, b, 3*sampleRate)
	next := a.next.Load()
	err := a.SetTransitionPlan(TransitionPlan{
		OutStartSample: 3*sampleRate + sampleRate/2, LengthSamples: sampleRate, InStartOffset: 1000, InRate: 1.03,
	})
	if !errors.Is(err, ErrTransitionLate) {
		t.Fatalf("late plan: got %v, want ErrTransitionLate", err)
	}
	if a.plan.Load() != nil || next.ep.Load() != nil || next.armReq.Load() != nil || next.seekTo.Load() >= 0 {
		t.Fatal("a refused plan touched the incoming source")
	}
	// Up to just before the outgoing track ends (the promote that follows is
	// timed by the manage goroutine, so it is not compared sample by sample).
	rest := 3*sampleRate - sampleRate/10
	outA = append(outA, pull(t, a, rest)...)
	outB = append(outB, pull(t, b, rest)...)
	if !bytes.Equal(outA, outB) {
		t.Fatal("after a refused plan the crossfade differs from a player that never had one")
	}
	if next.xfadeConsumed.Load() == 0 {
		t.Fatal("the ordinary crossfade did not run")
	}
	// And once the ordinary crossfade is playing the incoming track, a plan
	// is refused as well.
	if err := a.SetTransitionPlan(TransitionPlan{OutStartSample: 5 * sampleRate, LengthSamples: 100, InRate: 1}); err == nil {
		t.Fatal("plan accepted while the ordinary crossfade is running")
	}
}

// TestPlanFallsBackWhenIncomingNotReady: the plan was accepted, but when its
// start arrives the incoming ring has nothing (stalled download). The
// callback gives the plan up on the spot and the outgoing track plays on
// untouched; the manage goroutine then re-cues the incoming source.
func TestPlanFallsBackWhenIncomingNotReady(t *testing.T) {
	const outStart = 3 * sampleRate
	cur := counterPCM(6*sampleRate, 0)
	p := newTransitionPlayer(t, cur, nil)
	// An incoming source whose decoder never runs.
	stuck := newSource(&deezer.StreamPlan{Format: "MP3", Encrypted: true}, 10000)
	if !stuck.ring.write(make([]byte, bytesPerSec), stuck.ring.seq()) {
		t.Fatal("preload failed")
	}
	p.next.Store(stuck)
	if err := p.SetTransitionPlan(TransitionPlan{OutStartSample: outStart, LengthSamples: sampleRate, InStartOffset: 100, InRate: 1.02}); err != nil {
		t.Fatal(err)
	}
	if stuck.ring.buffered() != 0 {
		t.Fatal("arming did not flush the incoming ring")
	}
	// Play across the start. pull would wait for the stuck source, so drive
	// the callback here, waiting on the outgoing track only.
	var out []byte
	buf := make([]byte, pullBuf*frameBytes)
	for len(out) < (outStart+4000)*frameBytes {
		waitRing(t, p.cur.Load(), len(buf))
		if n := p.readPCM(buf); n != len(buf) {
			t.Fatalf("short read across the start: %d", n)
		}
		out = append(out, buf...)
	}
	if !bytes.Equal(out, cur[:len(out)]) {
		t.Fatal("outgoing track was altered although the transition could not start")
	}
	waitFor(t, "plan clean-up", func() bool { return p.plan.Load() == nil })
	if stuck.ep.Load() != nil || p.TransitionPending() {
		t.Fatal("incoming source not reset after the fallback")
	}
	if req := stuck.armReq.Load(); req == nil || req.off != 0 || req.sc != nil || stuck.seekTo.Load() != 0 || stuck.ring.buffered() != 0 {
		t.Fatal("incoming source not re-cued to its start")
	}
}

// TestPlanValidation covers the refusals that have nothing to do with timing.
func TestPlanValidation(t *testing.T) {
	good := TransitionPlan{OutStartSample: 3 * sampleRate, LengthSamples: sampleRate, InStartOffset: 0, InRate: 1.02}
	p := newTransitionPlayer(t, counterPCM(6*sampleRate, 0), nil)
	if err := p.SetTransitionPlan(good); !errors.Is(err, ErrNoTransitionPair) {
		t.Fatalf("no preload: %v", err)
	}
	p.next.Store(trackSource(counterPCM(6*sampleRate, 0)))
	for name, mut := range map[string]func(*TransitionPlan){
		"rate too high":        func(tp *TransitionPlan) { tp.InRate = 1.07 },
		"rate too low":         func(tp *TransitionPlan) { tp.InRate = 0.9 },
		"zero length":          func(tp *TransitionPlan) { tp.LengthSamples = 0 },
		"negative offset":      func(tp *TransitionPlan) { tp.InStartOffset = -1 },
		"negative return":      func(tp *TransitionPlan) { tp.RateReturnSamples = -1 },
		"ends after outgoing":  func(tp *TransitionPlan) { tp.OutStartSample = 5*sampleRate + 1 },
		"runs out of incoming": func(tp *TransitionPlan) { tp.InStartOffset = 5*sampleRate + 100 },
	} {
		tp := good
		mut(&tp)
		if err := p.SetTransitionPlan(tp); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if p.plan.Load() != nil {
			t.Fatalf("%s: left a plan behind", name)
		}
	}
	// Podcasts (plain streams) never get a planned transition.
	pod := newSource(&deezer.StreamPlan{Format: "MP3", Encrypted: false}, 6000)
	old := p.next.Swap(pod)
	if err := p.SetTransitionPlan(good); !errors.Is(err, ErrTransitionPodcast) {
		t.Fatalf("podcast: %v", err)
	}
	p.next.Store(old)
	pod.kill()
	// A valid plan replaces an armed one.
	setPlan(t, p, good)
	first := p.plan.Load()
	good.InStartOffset = 2000
	setPlan(t, p, good)
	if p.plan.Load() == first || first.state.Load() != planCancelled {
		t.Fatal("armed plan not replaced")
	}
}

// ---- interactions ----

// TestPlannedTransitionReplayGain: inside the overlap each track plays at its
// own ReplayGain, and afterwards the incoming track keeps its own.
func TestPlannedTransitionReplayGain(t *testing.T) {
	const outStart, length, level = 3 * sampleRate, 2 * sampleRate, 10000
	p := newPlaybackTestPlayer()
	p.out = &mockOutput{}
	p.stopMgr = make(chan struct{})
	p.rgOn.Store(true)
	mk := func(frames int, ch int, gainDB float64) *source {
		b := make([]byte, frames*frameBytes)
		s := pcm16(b)
		for i := 0; i < frames; i++ {
			s[2*i+ch] = level
		}
		src := newSource(&deezer.StreamPlan{Format: "MP3", Encrypted: true, GainDB: gainDB}, int64(frames)*1000/sampleRate)
		go src.decodeLoop(&memPCM{buf: b})
		return src
	}
	cur, next := mk(outStart+length+sampleRate, 0, -6), mk(10*sampleRate, 1, -12)
	p.cur.Store(cur)
	p.next.Store(next)
	p.gainFac.Store(math.Float64bits(cur.rgFac))
	p.state.Store(int32(Playing))
	go p.manage()
	t.Cleanup(func() { p.mgrOnce.Do(func() { close(p.stopMgr) }); p.stopSources() })
	setPlan(t, p, TransitionPlan{OutStartSample: outStart, LengthSamples: length, InRate: 1})
	out := pcm16(pull(t, p, outStart+length+sampleRate))
	near := func(got int16, want float64) bool { return math.Abs(float64(got)-want) <= 2 }
	mid := outStart + length/2
	if l, r := out[2*mid], out[2*mid+1]; !near(l, level*cur.rgFac*0.5) || !near(r, level*next.rgFac*0.5) {
		t.Fatalf("mid-overlap levels %d/%d, want %.0f/%.0f", l, r, level*cur.rgFac*0.5, level*next.rgFac*0.5)
	}
	end := outStart + length + sampleRate - 1
	if l, r := out[2*end], out[2*end+1]; l != 0 || !near(r, level*next.rgFac) {
		t.Fatalf("after the overlap levels %d/%d, want 0/%.0f", l, r, level*next.rgFac)
	}
	waitFor(t, "promote", func() bool { return p.cur.Load() == next && p.plan.Load() == nil })
	if got := math.Float64frombits(p.gainFac.Load()); got != next.rgFac {
		t.Fatalf("gain factor after promote %.4f, want the incoming track's %.4f", got, next.rgFac)
	}
}

// TestPlannedTransitionBassSwap: with BassSwap, a bass tone on the incoming
// track is held back during the first half of the overlap and the outgoing
// track's bass is removed in the second half; without it both play.
func TestPlannedTransitionBassSwap(t *testing.T) {
	const outStart, length = 3 * sampleRate, 4 * sampleRate
	// 50 Hz on both tracks: left channel outgoing, right channel incoming.
	tone := func(frames, ch int) []byte {
		b := make([]byte, frames*frameBytes)
		s := pcm16(b)
		for i := 0; i < frames; i++ {
			s[2*i+ch] = int16(12000 * math.Sin(2*math.Pi*50*float64(i)/sampleRate))
		}
		return b
	}
	rms := func(s []int16, ch, from, to int) float64 {
		var sum float64
		for f := from; f < to; f++ {
			v := float64(s[2*f+ch])
			sum += v * v
		}
		return math.Sqrt(sum / float64(to-from))
	}
	run := func(bass bool) []int16 {
		p := newTransitionPlayer(t, tone(outStart+length+sampleRate, 0), tone(12*sampleRate, 1))
		setPlan(t, p, TransitionPlan{OutStartSample: outStart, LengthSamples: length, InRate: 1, BassSwap: bass})
		return pcm16(pull(t, p, outStart+length+sampleRate))
	}
	plain, swapped := run(false), run(true)
	q1a, q1b := outStart+length/8, outStart+3*length/8 // inside the first half
	q3a, q3b := outStart+5*length/8, outStart+7*length/8
	// First half: incoming bass held back (>= 30 dB down), outgoing untouched.
	if in, ref := rms(swapped, 1, q1a, q1b), rms(plain, 1, q1a, q1b); in > ref*0.03 {
		t.Fatalf("incoming bass in the first half: %.1f with swap vs %.1f without", in, ref)
	}
	if o, ref := rms(swapped, 0, q1a, q1b), rms(plain, 0, q1a, q1b); math.Abs(o-ref) > ref*0.01 {
		t.Fatalf("outgoing bass altered in the first half: %.1f vs %.1f", o, ref)
	}
	// Second half: the other way round.
	if o, ref := rms(swapped, 0, q3a, q3b), rms(plain, 0, q3a, q3b); o > ref*0.03 {
		t.Fatalf("outgoing bass in the second half: %.1f with swap vs %.1f without", o, ref)
	}
	if in, ref := rms(swapped, 1, q3a, q3b), rms(plain, 1, q3a, q3b); math.Abs(in-ref) > ref*0.01 {
		t.Fatalf("incoming bass altered in the second half: %.1f vs %.1f", in, ref)
	}
	// After the overlap the incoming track is unfiltered.
	tail := outStart + length + sampleRate/2
	if in, ref := rms(swapped, 1, tail, tail+sampleRate/4), rms(plain, 1, tail, tail+sampleRate/4); in != ref {
		t.Fatalf("incoming track still filtered after the overlap: %.1f vs %.1f", in, ref)
	}
	// The swap itself is click-free: the 50 Hz tones leave the second
	// difference tiny, so any step at the blend shows.
	for i := outStart + 2; i < outStart+length; i++ {
		for ch := 0; ch < 2; ch++ {
			d2 := math.Abs(float64(swapped[2*i+ch]) - 2*float64(swapped[2*(i-1)+ch]) + float64(swapped[2*(i-2)+ch]))
			if d2 > 8 {
				t.Fatalf("bass swap clicks at frame %d (second difference %.1f)", i, d2)
			}
		}
	}
}

// TestPlannedTransitionSleepEndOfTrack: an end-of-track sleep timer wins
// over a plan — the track plays to its end and playback stops.
func TestPlannedTransitionSleepEndOfTrack(t *testing.T) {
	const outStart = 3 * sampleRate
	cur := counterPCM(5*sampleRate, 0)
	p := newTransitionPlayer(t, cur, counterPCM(8*sampleRate, 1000))
	fired := false
	p.SetOnFinish(func() { fired = true })
	setPlan(t, p, TransitionPlan{OutStartSample: outStart, LengthSamples: sampleRate, InRate: 1.03})
	p.SetSleepTimer(0, true)
	out := pull(t, p, 5*sampleRate)
	if !bytes.Equal(out, cur) {
		t.Fatal("outgoing track altered although the sleep timer cancels the transition")
	}
	waitFor(t, "stop at end of track", func() bool { return p.State() == Stopped })
	if fired || p.cur.Load() != nil || p.plan.Load() != nil {
		t.Fatal("end-of-track sleep did not stop cleanly")
	}
}

// TestPlannedTransitionRepeatOne: the same track as both outgoing and
// incoming (repeat-one preloads it again) is just another pair.
func TestPlannedTransitionRepeatOne(t *testing.T) {
	const outStart, length = 3 * sampleRate, sampleRate
	pcm := counterPCM(5*sampleRate, 0)
	p := newTransitionPlayer(t, pcm, pcm)
	next := p.next.Load()
	setPlan(t, p, TransitionPlan{OutStartSample: outStart, LengthSamples: length, InStartOffset: 1000, InRate: 1})
	out := pull(t, p, outStart+length+5000)
	if got, want := counterIdx(out, outStart+length+4999, 0), int64(1000+length+4999); got != want {
		t.Fatalf("second pass at frame %d, want %d", got, want)
	}
	waitFor(t, "promote", func() bool { return p.cur.Load() == next })
	if got, want := p.PositionMS(), int64(1000+length+5000)*1000/sampleRate; got != want {
		t.Fatalf("PositionMS %d, want %d", got, want)
	}
}

// TestPlannedTransitionChained: a track that came in through a plan can be
// the outgoing track of the next one; its start is counted on its own
// timeline, through the rate episode it went through.
func TestPlannedTransitionChained(t *testing.T) {
	const outStart, length, ret = 3 * sampleRate, sampleRate, sampleRate
	p := newTransitionPlayer(t, counterPCM(5*sampleRate, 0), counterPCM(12*sampleRate, 1000))
	b := p.next.Load()
	setPlan(t, p, TransitionPlan{OutStartSample: outStart, LengthSamples: length, InStartOffset: 2000, InRate: 1.05, RateReturnSamples: ret})
	pull(t, p, outStart+length+ret+1000)
	waitFor(t, "first promote", func() bool { return p.cur.Load() == b && p.plan.Load() == nil })
	c := trackSource(counterPCM(8*sampleRate, 2000))
	p.next.Store(c)
	at := p.timelinePlayed() / frameBytes
	start2 := at + 3*sampleRate
	setPlan(t, p, TransitionPlan{OutStartSample: start2, LengthSamples: length, InStartOffset: 300, InRate: 0.97, RateReturnSamples: ret})
	out := pull(t, p, 3*sampleRate+length+ret+3000)
	// Last frame before the second overlap is b's frame start2-1, untouched.
	if got := counterIdx(out, 3*sampleRate-1, 1000); got != start2-1 {
		t.Fatalf("second transition started at the wrong frame: last solo frame is %d, want %d", got, start2-1)
	}
	sc, _ := newRateSched(300, 0.97, length, ret)
	k := length + ret + 2999
	if got, want := counterIdx(out, 3*sampleRate+k, 2000), sc.srcFrame(int64(k)); got != want {
		t.Fatalf("third track at frame %d after its episode, want %d", got, want)
	}
}

// TestPlannedCallbackDoesNotAllocate: the callback's planned path (overlap
// with bass swap and equal-power fade, the worst case) must not allocate.
func TestPlannedCallbackDoesNotAllocate(t *testing.T) {
	p := newPlaybackTestPlayer()
	mk := func(seed int64) *source {
		s := newSource(&deezer.StreamPlan{Format: "MP3", Encrypted: true}, 60000)
		if !s.ring.write(noisePCM(seed, 3*sampleRate), s.ring.seq()) {
			t.Fatal("preload failed")
		}
		return s
	}
	cur, next := mk(1), mk(2)
	p.cur.Store(cur)
	p.next.Store(next)
	p.state.Store(int32(Playing))
	sc, _ := newRateSched(0, 1, 0, 0)
	tp := &activePlan{
		plan: TransitionPlan{LengthSamples: 10 * sampleRate, InRate: 1, BassSwap: true, EqualPower: true},
		cur:  cur, next: next, ep: &episode{sc: sc}, mix: make([]byte, planMixBytes),
	}
	tp.hp[0], tp.hp[1] = highpassCoeffs(bassSwapHz, 0.54119610), highpassCoeffs(bassSwapHz, 1.30656296)
	tp.state.Store(planRunning)
	next.ep.Store(tp.ep)
	p.plan.Store(tp)
	buf := make([]byte, 512*frameBytes)
	allocs := testing.AllocsPerRun(100, func() {
		if n := p.readPCM(buf); n != len(buf) {
			t.Fatalf("short read %d", n)
		}
	})
	if allocs != 0 {
		t.Fatalf("planned callback allocates (%.1f allocs per call)", allocs)
	}
	if tp.elapsed.Load() != 101*512 || tp.ep.consumed.Load() != 101*512*frameBytes {
		t.Fatalf("overlap accounting off: elapsed %d, consumed %d", tp.elapsed.Load(), tp.ep.consumed.Load())
	}
}

// BenchmarkPlannedOverlap is the callback-side cost of one second of overlap
// (per-frame fade of two tracks; with and without the bass swap filters).
func BenchmarkPlannedOverlap(b *testing.B) {
	for _, bass := range []bool{false, true} {
		name := "plain"
		if bass {
			name = "bassSwap"
		}
		b.Run(name, func(b *testing.B) {
			tp := &activePlan{plan: TransitionPlan{LengthSamples: sampleRate, BassSwap: bass}}
			tp.hp[0], tp.hp[1] = highpassCoeffs(bassSwapHz, 0.54119610), highpassCoeffs(bassSwapHz, 1.30656296)
			tp.swapA, tp.swapInvLen = 0.5-bassSwapSpan/2, 1/bassSwapSpan
			out, in := noisePCM(1, sampleRate), noisePCM(2, sampleRate)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				tp.mixFrames(out, in, 0, 0.8, 0.7)
			}
		})
	}
}

// ---- review follow-ups ----

// TestFLACSeekIsSampleExact: a FLAC seek lands on the requested sample, not
// on the start of the block that contains it.
func TestFLACSeekIsSampleExact(t *testing.T) {
	data := makeFLAC(20, 4096)
	ref, err := newFLACStream(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	want := decodeAll(t, ref)
	f, err := newFLACStream(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	for _, frame := range []int{0, 1, 4095, 4096, 4097, 10000, 3*4096 + 2048, 20*4096 - 1} {
		off := int64(frame * frameBytes)
		if got, err := f.Seek(off, io.SeekStart); err != nil || got != off {
			t.Fatalf("seek to frame %d: %d, %v", frame, got, err)
		}
		if got := decodeAll(t, f); !bytes.Equal(got, want[off:]) {
			t.Fatalf("seek to frame %d: decoded %d bytes that are not the stream from that frame (want %d)", frame, len(got), len(want)-int(off))
		}
	}
}

// TestRateStageArmsFLACExactly: an episode that starts beyond the
// decode-from-the-start window relies on the decoder's seek. On FLAC, in the
// middle of a block, the stage must still start on the armed frame.
func TestRateStageArmsFLACExactly(t *testing.T) {
	const blocks, block = 330, 4096 // a little over 30 s
	data := makeFLAC(blocks, block)
	ref, err := newFLACStream(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	want := decodeAll(t, ref)
	start := int64(rateExactSeekFrames + 5*block + 1234)
	if start*frameBytes >= int64(len(want)) {
		t.Fatal("test stream too short")
	}
	f, err := newFLACStream(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	sc, err := newRateSched(start, 1, 0, 0) // unity rate: the output is the source from start
	if err != nil {
		t.Fatal(err)
	}
	rs := newRateStream(f)
	if err := rs.arm(sc); err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, rs, 4096); !bytes.Equal(got, want[start*frameBytes:]) {
		t.Fatalf("armed FLAC stream does not start on frame %d (%d bytes, want %d)", start, len(got), int64(len(want))-start*frameBytes)
	}
	// And with a rate: the first output frame is the armed source frame.
	sc, _ = newRateSched(start, 1.03, 2000, 0)
	if err := rs.arm(sc); err != nil {
		t.Fatal(err)
	}
	got := readAll(t, rs, 4096)
	if !bytes.Equal(got[:frameBytes], want[start*frameBytes:(start+1)*frameBytes]) {
		t.Fatal("rate episode on FLAC does not start on the armed frame")
	}
}

// TestMP3EstimatedSeekIsFlagged: a seek placed by estimate (download still
// running) is reported, an exact one is not.
func TestMP3EstimatedSeekIsFlagged(t *testing.T) {
	data := testMP3(4000, 0)
	sb := newStreamBuffer()
	sb.setContentLength(int64(len(data)))
	sb.append(data[:len(data)*3/4])
	m, err := newMP3Stream(sb)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Seek(int64(60*sampleRate)*frameBytes, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if m.upgraded || !m.seekEstimated() {
		t.Fatal("a seek into a downloading MP3 must be flagged as estimated")
	}
	if !newRateStream(m).seekEstimated() {
		t.Fatal("the rate stage does not pass the flag on")
	}
	if _, err := m.Seek(400, io.SeekStart); err != nil { // inside the first frame: decoded from the start
		t.Fatal(err)
	}
	if m.seekEstimated() {
		t.Fatal("a seek decoded from the first frame is exact")
	}
	if newRateStream(&memPCM{}).seekEstimated() {
		t.Fatal("a decoder without the flag counts as exact")
	}
}

// TestPlanRefusedOnInexactTimeline: no plan on a track whose position is not
// known to the sample.
func TestPlanRefusedOnInexactTimeline(t *testing.T) {
	good := TransitionPlan{OutStartSample: 3 * sampleRate, LengthSamples: sampleRate, InRate: 1.02}
	p := newTransitionPlayer(t, counterPCM(6*sampleRate, 0), counterPCM(6*sampleRate, 1000))
	cur, next := p.cur.Load(), p.next.Load()
	if !p.TimelineExact() {
		t.Fatal("a freshly started track is exact")
	}
	cur.inexact.Store(true)
	if err := p.SetTransitionPlan(good); !errors.Is(err, ErrTransitionInexact) || p.TimelineExact() {
		t.Fatalf("inexact timeline: %v", err)
	}
	if p.plan.Load() != nil || next.armReq.Load() != nil {
		t.Fatal("a refused plan touched the player")
	}
	// An exact seek makes the track usable again.
	p.state.Store(int32(Paused))
	p.SeekMS(100)
	waitFor(t, "seek", func() bool { return !cur.seekPending() })
	if !p.TimelineExact() {
		t.Fatal("an exact seek must clear the flag")
	}
	if err := p.SetTransitionPlan(good); err != nil {
		t.Fatal(err)
	}
	// A track that comes in through the ms-based crossfade is not exact.
	q := newPlaybackTestPlayer()
	a, b := filledSource(t, 4000), filledSource(t, 4000)
	q.cur.Store(a)
	q.next.Store(b)
	b.xfadeConsumed.Store(400)
	if !q.promoteNext(a, b) || !b.inexact.Load() || q.TimelineExact() {
		t.Fatal("a crossfaded-in track must be marked inexact")
	}
	b.kill()
}

// gatedPCM is a decoder that, once it has been seeked (re-cued for a plan),
// blocks after serving limit bytes, like a download that stalls, until
// released.
type gatedPCM struct {
	memPCM
	limit   int
	seeked  bool
	release chan struct{}
}

func (g *gatedPCM) Seek(off int64, whence int) (int64, error) {
	g.seeked = true
	return g.memPCM.Seek(off, whence)
}

func (g *gatedPCM) Read(p []byte) (int, error) {
	if g.seeked {
		if g.pos >= g.limit {
			<-g.release
		} else if rem := g.limit - g.pos; len(p) > rem {
			p = p[:rem]
		}
	}
	return g.memPCM.Read(p)
}

// TestPlanAbandonedWhenIncomingStarves: the incoming track runs dry in the
// middle of the overlap. The pair is held for a moment, then the plan is
// given up and the outgoing track plays on alone at full level.
func TestPlanAbandonedWhenIncomingStarves(t *testing.T) {
	const outStart, length = 3 * sampleRate, 4 * sampleRate
	curPCM := counterPCM(12*sampleRate, 0)
	p := newTransitionPlayer(t, curPCM, nil)
	cur := p.cur.Load()
	g := &gatedPCM{memPCM: memPCM{buf: counterPCM(12*sampleRate, 1000)}, limit: sampleRate * frameBytes, release: make(chan struct{})}
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(g.release) }) })
	next := newSource(&deezer.StreamPlan{Format: "MP3", Encrypted: true}, 12000)
	go next.decodeLoop(g)
	p.next.Store(next)
	if err := p.SetTransitionPlan(TransitionPlan{OutStartSample: outStart, LengthSamples: length, InRate: 1}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "incoming ring", func() bool { return next.ring.buffered() == sampleRate*frameBytes })
	// Drive the callback by hand: pull would wait for the stalled source.
	buf := make([]byte, pullBuf*frameBytes)
	var silent, curFrames int
	var tail []byte
	for i := 0; i < 2000 && len(tail) < 6000*frameBytes; i++ {
		waitRing(t, cur, len(buf))
		n := p.readPCM(buf)
		st := planCancelled
		if tp := p.plan.Load(); tp != nil {
			st = tp.state.Load()
		}
		if n < len(buf) {
			silent += pullBuf - n/frameBytes
		}
		if st == planCancelled && curFrames > 0 {
			tail = append(tail, buf[:n]...)
		}
		if st == planCancelled && curFrames == 0 {
			curFrames = int(p.played.Load() / frameBytes)
			tail = nil
		}
	}
	if len(tail) < 6000*frameBytes {
		t.Fatal("the plan was never given up")
	}
	// The hold is bounded: about planStarveFrames of silence, not the rest of
	// the overlap.
	if silent < planStarveFrames/2 || silent > planStarveFrames+2*pullBuf {
		t.Fatalf("held for %d frames, want about %d", silent, planStarveFrames)
	}
	// After the give-up (and the fade-in) the outgoing track is itself again:
	// full level, contiguous from where the pair stopped.
	for _, f := range []int{2000, 5999} {
		if got, want := counterIdx(tail, f, 0), int64(curFrames+f); got != want {
			t.Fatalf("outgoing track after the give-up: frame %d decodes to %d, want %d", f, got, want)
		}
	}
	if got := curFrames; got < outStart+sampleRate-pullBuf || got > outStart+sampleRate+pullBuf {
		t.Fatalf("outgoing track stopped at frame %d, want near %d (where the incoming ran dry)", got, outStart+sampleRate)
	}
	waitFor(t, "plan clean-up", func() bool { return p.plan.Load() == nil })
	if next.ep.Load() != nil || p.TransitionPending() {
		t.Fatal("incoming source not reset after the give-up")
	}
	once.Do(func() { close(g.release) })
}

// TestDroppedPlanAtFrameZeroStaysGapless: a plan whose incoming track starts
// at its first frame at rate 1.0, dropped because the outgoing track ended
// before the start (shorter than announced), must not flush the incoming
// ring: the promote that follows in the same tick stays gapless.
func TestDroppedPlanAtFrameZeroStaysGapless(t *testing.T) {
	curPCM, nextPCM := counterPCM(3*sampleRate, 0), counterPCM(8*sampleRate, 1000)
	p := newTransitionPlayer(t, curPCM, nextPCM)
	cur, next := p.cur.Load(), p.next.Load()
	cur.durMS = 6000 // announced longer than it is
	setPlan(t, p, TransitionPlan{OutStartSample: 4 * sampleRate, LengthSamples: sampleRate, InRate: 1})
	out := pull(t, p, 3*sampleRate+20000)
	if !bytes.Equal(out[:len(curPCM)], curPCM) || !bytes.Equal(out[len(curPCM):], nextPCM[:20000*frameBytes]) {
		t.Fatal("the track change is not the two tracks back to back")
	}
	if p.cur.Load() != next || p.plan.Load() != nil || next.ep.Load() != nil {
		t.Fatal("plan not dropped or track not promoted")
	}
	if next.recuedAt.Load() != 0 {
		t.Fatal("the incoming ring was re-cued although it already sat at frame 0 at rate 1.0")
	}
}

// TestHoldPromoteAfterRecue: a source a dropped plan had to re-cue is given a
// bounded moment to refill before it is promoted.
func TestHoldPromoteAfterRecue(t *testing.T) {
	p := newPlaybackTestPlayer()
	s := newSource(&deezer.StreamPlan{Format: "MP3", Encrypted: true}, 10000)
	defer s.kill()
	if p.holdPromote(s) {
		t.Fatal("a source that was never re-cued must not hold a promote")
	}
	sc, _ := newRateSched(5000, 1.03, 1000, 0)
	s.ep.Store(&episode{sc: sc})
	p.resetIncoming(s)
	if s.recuedAt.Load() == 0 || s.seekTo.Load() != 0 || !p.holdPromote(s) {
		t.Fatal("a re-cued source with its seek pending must hold the promote")
	}
	s.seekTo.Store(-1)
	s.servedSeq.Store(s.flushGen.Load()) // as if the decoder had served it
	if !p.holdPromote(s) {
		t.Fatal("an empty ring just after a re-cue must hold the promote")
	}
	if !s.ring.write(make([]byte, planPrimeBytes), s.ring.seq()) {
		t.Fatal("write failed")
	}
	if p.holdPromote(s) {
		t.Fatal("a refilled ring must release the promote")
	}
	s.ring.flush()
	s.recuedAt.Store(time.Now().Add(-2 * planRefillWait).UnixNano())
	if p.holdPromote(s) {
		t.Fatal("the hold must be bounded")
	}
}

// TestPlanNotReplacedWhileMixing: once the callback is mixing a plan, a new
// plan for the same pair is refused and the incoming ring is left alone.
func TestPlanNotReplacedWhileMixing(t *testing.T) {
	p, _, next, played := midTransition(t, false)
	tp := p.plan.Load()
	buffered := next.ring.buffered()
	err := p.SetTransitionPlan(TransitionPlan{OutStartSample: int64(played) + 3*sampleRate, LengthSamples: sampleRate, InRate: 1})
	if !errors.Is(err, ErrTransitionBusy) {
		t.Fatalf("replacing a mixing plan: %v", err)
	}
	if p.plan.Load() != tp || tp.state.Load() != planRunning || next.ep.Load() != tp.ep || next.seekTo.Load() >= 0 || next.ring.buffered() < buffered {
		t.Fatal("a refused plan disturbed the running transition")
	}
}

// TestSeekDroppedWhenTransitionCompletes: a seek that arrives as the overlap
// completes waits for the promote; the position it carried belonged to the
// outgoing track, so it must not be applied to the incoming one.
func TestSeekDroppedWhenTransitionCompletes(t *testing.T) {
	const outStart, length = 3 * sampleRate, sampleRate
	p := newTransitionPlayer(t, counterPCM(6*sampleRate, 0), counterPCM(10*sampleRate, 1000))
	next := p.next.Load()
	setPlan(t, p, TransitionPlan{OutStartSample: outStart, LengthSamples: length, InStartOffset: 2000, InRate: 1})
	p.mgrOnce.Do(func() { close(p.stopMgr) }) // keep the plan in "done" until the seek is waiting
	time.Sleep(60 * time.Millisecond)
	pull(t, p, outStart+length)
	tp := p.plan.Load()
	if tp == nil || tp.state.Load() != planDone {
		t.Fatal("overlap not complete")
	}
	done := make(chan struct{})
	go func() { p.SeekMS(1000); close(done) }()
	// The seek fades out, then waits for the promote; do the manage
	// goroutine's part by hand while it waits.
	time.Sleep(300 * time.Millisecond)
	if !p.managePlan() {
		t.Fatal("promote did not happen")
	}
	<-done
	if p.cur.Load() != next || next.seekTo.Load() >= 0 || next.ep.Load() != tp.ep {
		t.Fatal("the seek was applied to the promoted track")
	}
	if got, want := p.timelinePlayed()/frameBytes, int64(2000+length); got != want {
		t.Fatalf("position after the dropped seek: frame %d, want %d", got, want)
	}
	b := pull(t, p, 3000)
	if got, want := counterIdx(b, 2999, 1000), int64(2000+length+2999); got != want {
		t.Fatalf("incoming track at frame %d, want %d", got, want)
	}
}

// TestSleepTimerPauseCancelsMixingPlan: the duration sleep timer pauses from
// the manage goroutine; it follows the same rule as Pause().
func TestSleepTimerPauseCancelsMixingPlan(t *testing.T) {
	p, _, next, _ := midTransition(t, false)
	p.SetSleepTimer(time.Millisecond, false)
	waitFor(t, "sleep pause", func() bool { return p.State() == Paused })
	waitFor(t, "plan cancel", func() bool { return p.plan.Load() == nil })
	if next.ep.Load() != nil {
		t.Fatal("incoming source still armed after the sleep timer paused mid-transition")
	}
}

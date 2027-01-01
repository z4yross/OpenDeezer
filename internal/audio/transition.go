// transition.go — planned (beat-matched) transitions on top of the crossfade.
//
// A TransitionPlan describes one transition between the current track and the
// preloaded next one in plain numbers: where on the outgoing track it starts,
// how long it lasts, which sample of the incoming track lines up with the
// start, and the rate the incoming track plays at while the two overlap.
// Nothing here analyzes audio; whoever sets the plan did that.
//
// How it runs:
//
//   - SetTransitionPlan (control side) validates the plan and re-cues the
//     incoming source: its decoder seeks to InStartOffset and the rate stage
//     (ratestage.go) is armed with the schedule "LengthSamples at InRate, then
//     RateReturnSamples back to 1.0". The ring then holds exactly the PCM the
//     transition will play, from its first frame.
//   - The realtime callback (readPlanned) counts the outgoing track's frames
//     and starts mixing on the exact frame OutStartSample. While mixing it
//     consumes both rings in lockstep, so an underrun on either side delays
//     both instead of sliding one against the other.
//   - After LengthSamples the callback plays the incoming track alone. The
//     manage goroutine then promotes it through the same swap the gapless path
//     uses, so the rest of the player (onFinish, queue sync) sees an ordinary
//     promote.
//
// A plan that cannot run (set too late, incoming track not buffered when the
// start arrives, end-of-track sleep timer, a seek) is dropped and the incoming
// track is re-cued to its beginning at rate 1.0; the ordinary gapless/crossfade
// logic then handles the track change as if no plan had been set.
//
// Realtime rules: the callback reads the plan through atomics, writes only
// its own fields of activePlan, and uses a scratch buffer allocated when the
// plan was set. The only locks it touches are the PCM rings', as before.

package audio

import (
	"errors"
	"fmt"
	"math"
	"sync/atomic"
	"time"
)

// TransitionPlan is one planned transition from the current track to the
// preloaded next track. Sample counts are stereo frames at 44100 Hz.
type TransitionPlan struct {
	// OutStartSample is the frame of the outgoing track where the transition
	// starts.
	OutStartSample int64
	// LengthSamples is how long both tracks overlap, in output frames.
	LengthSamples int64
	// InStartOffset is the frame of the incoming track that plays at
	// OutStartSample; earlier frames are skipped.
	InStartOffset int64
	// InRate is the playback rate of the incoming track during the overlap
	// (1.0 = unchanged, within 1±MaxRateDeviation).
	InRate float64
	// RateReturnSamples is how many output frames the incoming track takes to
	// glide from InRate back to 1.0 after the overlap.
	RateReturnSamples int64
	// BassSwap high-passes the incoming track for the first half of the
	// overlap and the outgoing one for the second half, so only one bass line
	// plays at a time.
	BassSwap bool
	// EqualPower selects a constant-power fade (sin/cos) in place of the
	// linear one. Linear suits phase-aligned material, which beat-matched
	// tracks mostly are.
	EqualPower bool
}

const (
	planArmed int32 = iota
	planRunning
	planDone
	planCancelled
)

const (
	// planMinLeadFrames: a plan must be set at least this long before its
	// start, the time the incoming source needs to seek and refill its ring.
	planMinLeadFrames = 2 * sampleRate
	// planPrimeBytes of incoming PCM must be buffered when the start arrives.
	planPrimeBytes = bytesPerSec / 4
	planMaxFrames  = 60 * sampleRate // longest overlap accepted
	planMixBytes   = 256 * 1024      // scratch for the incoming track, per callback
	// planStarveFrames: how long the overlap waits for a starved incoming ring
	// (both tracks held, so they stay aligned) before the plan is given up and
	// the outgoing track plays on alone.
	planStarveFrames = sampleRate / 5
	// planRefillWait bounds how long a promote waits for a source that a
	// dropped plan just re-cued to its start.
	planRefillWait = 500 * time.Millisecond

	bassSwapHz = 200.0
	// bassSwapSpan is the share of the overlap, centered on its middle, over
	// which the high-pass moves from the incoming to the outgoing track.
	bassSwapSpan = 0.10
)

// Reasons SetTransitionPlan refuses a plan.
var (
	ErrNoTransitionPair  = errors.New("transition plan: needs a playing track and a preloaded next track")
	ErrTransitionLate    = errors.New("transition plan: too close to (or past) its start")
	ErrTransitionBusy    = errors.New("transition plan: a transition is already under way")
	ErrTransitionPodcast = errors.New("transition plan: not applied to podcasts or previews")
	ErrTransitionInexact = errors.New("transition plan: the current track's position is not sample-exact")
)

// episode ties a source to the rate schedule it was armed with and counts the
// output bytes the realtime callback has taken from it since, which is what
// positions are derived from while (and after) the rate was off 1.0.
type episode struct {
	sc       *rateSched
	consumed atomic.Int64
	failed   atomic.Bool // the decoder could not be positioned for it
}

// timelineBytes is the source-timeline PCM byte offset now playing.
func (e *episode) timelineBytes() int64 {
	c := e.consumed.Load()
	return e.sc.srcFrame(c/frameBytes)*frameBytes + c%frameBytes
}

// armRequest accompanies the seek request that re-cues a source for a plan:
// the decode goroutine arms the rate stage with sc (nil: plain seek).
type armRequest struct {
	off int64 // matches the seekTo it belongs to
	sc  *rateSched
}

// activePlan is a plan bound to the pair of sources it was set for.
type activePlan struct {
	plan      TransitionPlan
	cur, next *source
	ep        *episode // next's episode

	state   atomic.Int32
	elapsed atomic.Int64 // frames mixed so far (written by the callback)
	starved int64        // frames the overlap has waited on the incoming ring (callback only)

	// Bass swap: a 4th-order high-pass per source and channel. Coefficients
	// are fixed; the memory is touched only by the callback.
	hp         [2]biquad
	zIn, zOut  [channels][2][2]float64
	mix        []byte
	swapA      float64 // overlap fraction where the swap ramp begins
	swapInvLen float64
}

// timelinePlayed is the current track's position as PCM bytes on its own
// timeline: the callback's byte counter, or the episode mapping for a track
// that came in through a planned transition.
func (p *Player) timelinePlayed() int64 {
	if cur := p.cur.Load(); cur != nil {
		if ep := cur.ep.Load(); ep != nil {
			return ep.timelineBytes()
		}
	}
	return p.played.Load()
}

// SetTransitionPlan arms a planned transition between the current track and
// the preloaded next one, replacing a plan that has not started yet. On error
// nothing changed and the ordinary gapless/crossfade transition applies.
func (p *Player) SetTransitionPlan(plan TransitionPlan) error {
	p.planMu.Lock()
	defer p.planMu.Unlock()
	cur, next := p.cur.Load(), p.next.Load()
	if cur == nil || next == nil || cur.dead.Load() || next.dead.Load() {
		return ErrNoTransitionPair
	}
	if cur.plan == nil || next.plan == nil || !cur.plan.Encrypted || !next.plan.Encrypted ||
		cur.plan.Preview || next.plan.Preview {
		return ErrTransitionPodcast
	}
	if plan.LengthSamples <= 0 || plan.LengthSamples > planMaxFrames || plan.OutStartSample < 0 ||
		plan.InStartOffset < 0 || plan.RateReturnSamples < 0 {
		return fmt.Errorf("transition plan: out of range (start %d, length %d, in offset %d, rate return %d)",
			plan.OutStartSample, plan.LengthSamples, plan.InStartOffset, plan.RateReturnSamples)
	}
	if cur.durMS > 0 && plan.OutStartSample+plan.LengthSamples > cur.durMS*sampleRate/1000 {
		return fmt.Errorf("transition plan: ends after the outgoing track (%d+%d frames)",
			plan.OutStartSample, plan.LengthSamples)
	}
	sc, err := newRateSched(plan.InStartOffset, plan.InRate, plan.LengthSamples, plan.RateReturnSamples)
	if err != nil {
		return fmt.Errorf("transition plan: %w", err)
	}
	if next.durMS > 0 && sc.srcFrame(plan.LengthSamples) >= next.durMS*sampleRate/1000 {
		return fmt.Errorf("transition plan: overlap runs past the end of the incoming track")
	}
	if cur.inexact.Load() || cur.seekTo.Load() >= 0 {
		return ErrTransitionInexact
	}
	// Too late when the start is closer than the incoming source needs to be
	// re-cued, or the ordinary crossfade already began playing it.
	if plan.OutStartSample-p.timelinePlayed()/frameBytes < planMinLeadFrames || next.xfadeConsumed.Load() > 0 {
		return ErrTransitionLate
	}

	tp := &activePlan{plan: plan, cur: cur, next: next, ep: &episode{sc: sc}}
	if plan.BassSwap {
		tp.hp[0] = highpassCoeffs(bassSwapHz, 0.54119610)
		tp.hp[1] = highpassCoeffs(bassSwapHz, 1.30656296)
		tp.swapA = 0.5 - bassSwapSpan/2
		tp.swapInvLen = 1 / bassSwapSpan
	}
	tp.mix = make([]byte, planMixBytes)
	// Retire a plan that has not started. The callback may be moving it to
	// mixing at this very moment, so take it with a CAS: once it runs, the
	// incoming ring must not be re-cued under it.
	if old := p.plan.Load(); old != nil {
		if !old.state.CompareAndSwap(planArmed, planCancelled) && old.state.Load() != planCancelled {
			return ErrTransitionBusy
		}
		p.plan.CompareAndSwap(old, nil)
	}
	next.ep.Store(tp.ep)
	off := plan.InStartOffset * frameBytes
	next.armReq.Store(&armRequest{off: off, sc: sc})
	next.recue(off)
	p.plan.Store(tp) // published last: the callback only ever sees a re-cued ring
	return nil
}

// ClearTransitionPlan drops the plan, if any. One that has not started is
// simply forgotten; one that is mixing is cut with the usual short fade and
// the outgoing track plays on alone. Reports whether a plan was dropped.
func (p *Player) ClearTransitionPlan() bool {
	tp := p.plan.Load()
	if tp == nil {
		return false
	}
	if tp.state.Load() != planRunning {
		return p.settlePlan(true)
	}
	p.fadeOutAndWait()
	ok := p.settlePlan(true)
	p.endFadeOut()
	p.fadeLeft.Store(fadeInFrames)
	return ok
}

// TransitionPending reports whether a plan is armed or mixing.
func (p *Player) TransitionPending() bool {
	tp := p.plan.Load()
	if tp == nil {
		return false
	}
	st := tp.state.Load()
	return st == planArmed || st == planRunning
}

// planMixing reports whether the callback is currently mixing (or has just
// finished mixing) a plan, i.e. dropping the incoming source would be heard.
func (p *Player) planMixing() bool {
	tp := p.plan.Load()
	if tp == nil {
		return false
	}
	st := tp.state.Load()
	return st == planRunning || st == planDone
}

// resetIncoming re-cues a source that was armed for a plan back to its first
// frame at rate 1.0. Caller holds planMu.
func (p *Player) resetIncoming(s *source) {
	ep := s.ep.Swap(nil)
	if ep != nil && ep.sc.start == 0 && ep.sc.total == 0 && ep.consumed.Load() == 0 && !ep.failed.Load() {
		// Armed at its first frame at rate 1.0 and never played: the ring
		// already holds what an unarmed source would. Leave it alone, so a
		// promote that follows at once stays gapless.
		return
	}
	s.armReq.Store(&armRequest{off: 0})
	s.recuedAt.Store(time.Now().UnixNano())
	s.recue(0)
}

// holdPromote reports whether promoting next should wait a little: a dropped
// plan re-cued it moments ago and its ring has not refilled, so promoting now
// would start the track on an underrun. Bounded by planRefillWait.
func (p *Player) holdPromote(next *source) bool {
	at := next.recuedAt.Load()
	if at == 0 || time.Now().UnixNano()-at > int64(planRefillWait) {
		return false
	}
	return next.seekTo.Load() >= 0 || (next.ring.buffered() < planPrimeBytes && !next.eof.Load())
}

// TimelineExact reports whether the current track's position is known to the
// sample, which a planned transition needs. It is not after a seek that had
// to estimate (an MP3 still downloading), while a seek is pending, or on a
// track that came in through the ms-based crossfade.
func (p *Player) TimelineExact() bool {
	cur := p.cur.Load()
	return cur != nil && !cur.inexact.Load() && cur.seekTo.Load() < 0
}

// recue seeks a source nobody is listening to yet and empties its ring. The
// flush is what wakes a decoder blocked on a full ring, but it can also land
// after a quick decoder already served the seek and wrote its first chunks,
// throwing those away; asking a second time makes the decoder start over in
// that case, so the ring always ends up holding the stream from off.
func (s *source) recue(off int64) {
	s.requestSeek(off)
	s.ring.flush()
	s.requestSeek(off)
}

// dropPlanLocked retires tp: marks it cancelled, unpublishes it and re-cues
// the incoming source if it is still the preloaded one. Caller holds planMu.
func (p *Player) dropPlanLocked(tp *activePlan) {
	tp.state.Store(planCancelled)
	if p.next.Load() == tp.next && !tp.next.dead.Load() && tp.next.ep.Load() == tp.ep {
		p.resetIncoming(tp.next)
	}
	p.plan.CompareAndSwap(tp, nil)
}

// settlePlan is called by control operations that break a transition (seek,
// pause, explicit clear), after their fade-out so the cut is not heard. A
// plan that is mixing is cancelled. With all set (seek, clear) an armed plan
// goes too, and one whose mix just completed is left a moment for the manage
// goroutine to promote, then dropped if that did not happen (paused player).
// Without it (pause) those two are left alone: they survive a pause as they
// are.
func (p *Player) settlePlan(all bool) bool {
	tp := p.plan.Load()
	if tp == nil {
		return false
	}
	if all && tp.state.Load() == planDone && State(p.state.Load()) == Playing {
		deadline := time.Now().Add(200 * time.Millisecond)
		for p.plan.Load() == tp && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
	}
	p.planMu.Lock()
	defer p.planMu.Unlock()
	if p.plan.Load() != tp {
		return false
	}
	if !all && !tp.state.CompareAndSwap(planRunning, planCancelled) {
		return false
	}
	p.dropPlanLocked(tp)
	return true
}

// forgetPlan unpublishes the plan without touching the sources (they are
// being killed or replaced by the caller).
func (p *Player) forgetPlan() {
	if tp := p.plan.Swap(nil); tp != nil {
		tp.state.Store(planCancelled)
	}
}

// managePlan is the manage goroutine's share: promote the incoming track once
// the callback finished the mix, and clean up plans the callback gave up on
// or whose sources were replaced. Returns true when onFinish must fire.
func (p *Player) managePlan() (fire bool) {
	tp := p.plan.Load()
	if tp == nil {
		return false
	}
	p.planMu.Lock()
	defer p.planMu.Unlock()
	if p.plan.Load() != tp {
		return false
	}
	cur, next := p.cur.Load(), p.next.Load()
	if cur != tp.cur || next != tp.next {
		p.dropPlanLocked(tp) // sources changed under the plan
		return false
	}
	switch tp.state.Load() {
	case planCancelled:
		p.dropPlanLocked(tp)
	case planDone:
		if State(p.state.Load()) != Playing {
			return false // promote on resume, so onFinish sees a playing player
		}
		if p.sleepArmed.Load() && p.sleepEOT.Load() {
			// End-of-track sleep timer armed during the mix: stop here, as the
			// ordinary finish does, without advancing.
			if p.cur.CompareAndSwap(cur, nil) {
				cur.kill()
				p.state.Store(int32(Stopped))
				p.clearSleep()
			}
			if p.next.CompareAndSwap(next, nil) {
				next.kill()
			}
			p.plan.CompareAndSwap(tp, nil)
			return false
		}
		// Promote before unpublishing the plan: until cur is the incoming
		// source the callback must keep following the plan, not fall back to
		// the tail of the outgoing track.
		fire = p.promoteNext(cur, next)
		p.plan.CompareAndSwap(tp, nil)
		return fire
	case planRunning:
		// The outgoing track is consumed in lockstep with the incoming one, so
		// an incoming track that has nothing more to give would stall the pair
		// forever. Give the plan up; the ordinary finish logic takes over.
		if next.eof.Load() && next.seekTo.Load() < 0 && next.ring.buffered() == 0 {
			p.dropPlanLocked(tp)
		}
	}
	return false
}

// planHoldsFinish is consulted when the current track has drained. A plan
// that is mixing finishes on its own (the callback carries on with the
// incoming track), so the ordinary finish must wait; an armed plan whose
// start was never reached (track shorter than announced) is dropped so the
// ordinary finish can proceed.
func (p *Player) planHoldsFinish(cur, next *source) bool {
	tp := p.plan.Load()
	if tp == nil || tp.cur != cur || tp.next != next {
		return false
	}
	switch tp.state.Load() {
	case planRunning, planDone:
		return true
	}
	p.planMu.Lock()
	if p.plan.Load() == tp {
		if st := tp.state.Load(); st == planRunning || st == planDone {
			p.planMu.Unlock()
			return true
		}
		p.dropPlanLocked(tp)
	}
	p.planMu.Unlock()
	return false
}

// ---- realtime side ----

const (
	planIdle  = iota // no plan for this pair: ordinary path
	planHold         // a plan owns the pair but is not mixing: ordinary read, no legacy crossfade
	planMixed        // out is filled and gained
)

// readFrames reads whole frames only, so a ring holding a partial frame can
// never shift the channel order or the frame count.
func readFrames(r *pcmRing, p []byte) int {
	n := r.buffered()
	if n > len(p) {
		n = len(p)
	}
	n &^= frameBytes - 1
	if n == 0 {
		return 0
	}
	return r.read(p[:n])
}

// sourceGain is the gain of a source played on its own by the planned path:
// volume, sleep fade and its own ReplayGain.
func (p *Player) sourceGain(s *source) float64 {
	g := volumeTaper(p.Volume()) * p.sleepGainClamped()
	if p.rgOn.Load() {
		g *= s.rgFac
	}
	return g
}

// readPlanned is the callback's planned-transition path. out is zeroed. It
// returns the bytes produced and one of planIdle/planHold/planMixed.
func (p *Player) readPlanned(tp *activePlan, cur, next *source, out []byte) (int, int) {
	if tp.cur != cur {
		return 0, planIdle
	}
	if tp.next != next {
		// The manage goroutine is half-way through promoting the incoming
		// track (next already cleared, cur not yet swapped): keep playing it.
		if tp.state.Load() == planDone {
			return p.readIncoming(tp, out), planMixed
		}
		return 0, planIdle
	}
	switch tp.state.Load() {
	case planDone:
		return p.readIncoming(tp, out), planMixed
	case planRunning:
		return p.mixPlanned(tp, out), planMixed
	case planArmed:
	default:
		return 0, planHold
	}

	// Armed: find the outgoing track's frame at the head of this buffer.
	ce := cur.ep.Load()
	var curFrame int64
	if ce != nil {
		c := ce.consumed.Load() / frameBytes
		if c < ce.sc.total {
			return 0, planHold // still in its own rate episode
		}
		curFrame = ce.sc.srcFrame(c)
	} else {
		curFrame = p.played.Load() / frameBytes
	}
	lead := tp.plan.OutStartSample - curFrame
	if lead < 0 {
		tp.state.CompareAndSwap(planArmed, planCancelled) // start missed
		return 0, planHold
	}
	if lead >= int64(len(out)/frameBytes) {
		return 0, planHold
	}
	// The start falls inside this buffer: play the outgoing track alone up to
	// it, then begin mixing on the exact frame.
	n := 0
	if lead > 0 {
		n = readFrames(cur.ring, out[:lead*frameBytes])
		if ce != nil {
			ce.consumed.Add(int64(n))
		}
		if int64(n) < lead*frameBytes {
			applyGain(out[:n], p.curGain(cur, ce))
			return n, planMixed // underrun before the start; try again next time
		}
	}
	if !p.planCanStart(tp) || !tp.state.CompareAndSwap(planArmed, planRunning) {
		tp.state.CompareAndSwap(planArmed, planCancelled)
		m := readFrames(cur.ring, out[n:])
		if ce != nil {
			ce.consumed.Add(int64(m))
		}
		applyGain(out[:n+m], p.curGain(cur, ce))
		return n + m, planMixed
	}
	applyGain(out[:n], p.curGain(cur, ce))
	return n + p.mixPlanned(tp, out[n:]), planMixed
}

// curGain is the gain the ordinary path applies to the current track.
func (p *Player) curGain(cur *source, ce *episode) float64 {
	if ce != nil {
		return p.sourceGain(cur)
	}
	return p.effectiveVolume()
}

// planCanStart checks, at the start frame, that the transition may run: no
// end-of-track sleep timer, and the incoming ring holds re-cued PCM.
func (p *Player) planCanStart(tp *activePlan) bool {
	if p.sleepArmed.Load() && p.sleepEOT.Load() {
		return false
	}
	if tp.ep.failed.Load() || tp.next.ep.Load() != tp.ep || tp.next.seekTo.Load() >= 0 {
		return false
	}
	b := tp.next.ring.buffered()
	return b >= planPrimeBytes || (b > 0 && tp.next.eof.Load())
}

// mixPlanned mixes the next stretch of the overlap into out and, when the
// overlap completes inside this buffer, continues with the incoming track
// alone. Returns the bytes written (contiguous from out[0]).
func (p *Player) mixPlanned(tp *activePlan, out []byte) int {
	if len(out) > len(tp.mix) {
		out = out[:len(tp.mix)]
	}
	cur, next := tp.cur, tp.next
	length := tp.plan.LengthSamples
	el := tp.elapsed.Load()
	k := int64(len(out) / frameBytes)
	if rem := length - el; k > rem {
		k = rem
	}
	// Lockstep: take the same number of frames from both rings, so a short
	// ring delays the pair instead of sliding the tracks apart. Once the
	// outgoing track has really ended it just contributes silence.
	curEOF := cur.eof.Load() && cur.seekTo.Load() < 0
	curAvail := int64(cur.ring.buffered() / frameBytes)
	curSilent := curEOF && curAvail == 0
	if a := int64(next.ring.buffered() / frameBytes); k > a {
		// The incoming ring is short. Hold both tracks for a moment (they stay
		// aligned if it recovers), but not for long while the outgoing track
		// still has audio: then give the plan up and let that track play on
		// alone, faded back in, as if no plan had been set.
		if !curSilent && curAvail > a {
			if tp.starved += k - a; tp.starved > planStarveFrames && tp.state.CompareAndSwap(planRunning, planCancelled) {
				p.fadeLeft.Store(fadeInFrames)
				n := readFrames(cur.ring, out)
				ce := cur.ep.Load()
				if ce != nil {
					ce.consumed.Add(int64(n))
				}
				applyGain(out[:n], p.curGain(cur, ce))
				return n
			}
		}
		k = a
	} else {
		tp.starved = 0
	}
	if !curSilent && k > curAvail {
		k = curAvail
	}
	if k > 0 {
		ob := out[:k*frameBytes]
		mb := tp.mix[:k*frameBytes]
		if !curSilent {
			got := cur.ring.read(ob)
			if ce := cur.ep.Load(); ce != nil {
				ce.consumed.Add(int64(got))
			}
		}
		if got := next.ring.read(mb); got < len(mb) {
			for i := got; i < len(mb); i++ {
				mb[i] = 0
			}
		}
		tp.ep.consumed.Add(k * frameBytes)
		tp.mixFrames(ob, mb, el, p.sourceGain(cur), p.sourceGain(next))
		el += k
		tp.elapsed.Store(el)
	}
	n := int(k) * frameBytes
	if el >= length && tp.state.CompareAndSwap(planRunning, planDone) {
		n += p.readIncoming(tp, out[n:])
	}
	return n
}

// readIncoming plays the incoming track alone (after the overlap, until the
// manage goroutine promotes it).
func (p *Player) readIncoming(tp *activePlan, out []byte) int {
	n := readFrames(tp.next.ring, out)
	tp.ep.consumed.Add(int64(n))
	applyGain(out[:n], p.sourceGain(tp.next))
	return n
}

// mixFrames writes the faded sum of the outgoing PCM (ob, in place) and the
// incoming PCM (mb). el is the overlap frame ob[0] sits on.
func (tp *activePlan) mixFrames(ob, mb []byte, el int64, gOut, gIn float64) {
	o, m := pcm16(ob), pcm16(mb)
	inv := 1 / float64(tp.plan.LengthSamples)
	frames := len(o) / channels
	for i := 0; i < frames; i++ {
		t := float64(el+int64(i)) * inv
		fo, fi := 1-t, t
		if tp.plan.EqualPower {
			fi, fo = math.Sincos(t * math.Pi / 2)
		}
		ol, or := float64(o[2*i]), float64(o[2*i+1])
		il, ir := float64(m[2*i]), float64(m[2*i+1])
		if tp.plan.BassSwap {
			// w: share of the high-passed signal on the incoming track, and of
			// the dry one on the outgoing track. Both filters run all the time
			// so their memory is warm when the blend moves; blending dry and
			// filtered signals is what keeps the swap free of clicks.
			w := 1 - (t-tp.swapA)*tp.swapInvLen
			if w > 1 {
				w = 1
			} else if w < 0 {
				w = 0
			}
			hl := tp.hp[1].step(&tp.zIn[0][1], tp.hp[0].step(&tp.zIn[0][0], il))
			hr := tp.hp[1].step(&tp.zIn[1][1], tp.hp[0].step(&tp.zIn[1][0], ir))
			il += w * (hl - il)
			ir += w * (hr - ir)
			hl = tp.hp[1].step(&tp.zOut[0][1], tp.hp[0].step(&tp.zOut[0][0], ol))
			hr = tp.hp[1].step(&tp.zOut[1][1], tp.hp[0].step(&tp.zOut[1][0], or))
			ol += (1 - w) * (hl - ol)
			or += (1 - w) * (hr - or)
		}
		o[2*i] = clampS16(ol*gOut*fo + il*gIn*fi)
		o[2*i+1] = clampS16(or*gOut*fo + ir*gIn*fi)
	}
}

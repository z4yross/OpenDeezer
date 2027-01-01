package audio

import (
	"context"
	"time"
)

// TransitionPair names the current track and the preloaded next one as they
// were at one moment. It is how code outside this package analyses the two
// tracks of an upcoming transition (OutgoingTail, IncomingHead) and then sets
// a plan for those two (SetTransitionPlanFor): a plan computed for a pair
// that has since been replaced is refused, or at worst dropped before it
// plays, instead of being applied to whatever is playing now.
//
// A pair holds no resources of its own. Once either track has been replaced
// its decodes fail with ErrSegmentSourceClosed.
type TransitionPair struct {
	cur, next *source
}

// TransitionPair returns the current track and the preloaded next one. ok is
// false when there is no such pair.
func (p *Player) TransitionPair() (pair TransitionPair, ok bool) {
	cur, next := p.cur.Load(), p.next.Load()
	if cur == nil || next == nil || cur.dead.Load() || next.dead.Load() {
		return TransitionPair{}, false
	}
	return TransitionPair{cur: cur, next: next}, true
}

// IsCurrent reports whether pair is still the player's current and preloaded
// track.
func (p *Player) IsCurrent(pair TransitionPair) bool {
	return pair.cur != nil && pair.next != nil &&
		p.cur.Load() == pair.cur && p.next.Load() == pair.next &&
		!pair.cur.dead.Load() && !pair.next.dead.Load()
}

// TransitionMixing reports whether a planned transition has started and the
// incoming track is audible: the overlap is running, or it has finished and
// the promote is about to happen. Clearing the plan now would be heard.
func (p *Player) TransitionMixing() bool { return p.planMixing() }

func sourceTrackID(s *source) string {
	if s == nil || s.plan == nil {
		return ""
	}
	return s.plan.TrackID
}

// OutgoingID and IncomingID are the track ids of the two streams ("" when a
// stream has none).
func (tp TransitionPair) OutgoingID() string { return sourceTrackID(tp.cur) }
func (tp TransitionPair) IncomingID() string { return sourceTrackID(tp.next) }

// OutgoingDurationMS and IncomingDurationMS are the durations the tracks were
// started with (the catalogue's, 0 when unknown). SetTransitionPlan checks a
// plan against these.
func (tp TransitionPair) OutgoingDurationMS() int64 {
	if tp.cur == nil {
		return 0
	}
	return tp.cur.durMS
}

func (tp TransitionPair) IncomingDurationMS() int64 {
	if tp.next == nil {
		return 0
	}
	return tp.next.durMS
}

func plannable(s *source) bool {
	return s != nil && s.plan != nil && s.plan.Encrypted && !s.plan.Preview
}

// Plannable reports whether both streams are full music tracks. Podcasts
// (plain streams) and 30 s previews never get a planned transition;
// SetTransitionPlan refuses them with ErrTransitionPodcast.
func (tp TransitionPair) Plannable() bool { return plannable(tp.cur) && plannable(tp.next) }

// OutgoingTailKey and IncomingHeadKey are the cache keys OutgoingTail and
// IncomingHead store their segments under. ok is false for a stream without a
// track id, which is not cached.
func (tp TransitionPair) OutgoingTailKey(dur time.Duration) (SegmentKey, bool) {
	if tp.cur == nil {
		return SegmentKey{}, false
	}
	return tp.cur.segmentKey(SegmentTail, dur)
}

func (tp TransitionPair) IncomingHeadKey(dur time.Duration) (SegmentKey, bool) {
	if tp.next == nil {
		return SegmentKey{}, false
	}
	return tp.next.segmentKey(SegmentHead, dur)
}

// OutgoingTail decodes the last dur of the current track (see DecodeSegment),
// through cache when it is not nil. A tail needs the whole stream, so the call
// first waits for the download to complete; cancel ctx to stop waiting.
func (tp TransitionPair) OutgoingTail(ctx context.Context, cache *SegmentCache, dur time.Duration) (*Segment, error) {
	if tp.cur == nil {
		return nil, ErrNoTransitionPair
	}
	if err := tp.cur.WaitDownloaded(ctx); err != nil {
		return nil, err
	}
	seg, _, _, err := tp.cur.CachedSegment(ctx, cache, SegmentTail, dur)
	return seg, err
}

// IncomingHead decodes the first dur of the preloaded track, through cache
// when it is not nil. It can run while that track is still downloading and
// then waits for the bytes it needs, holding the process-wide decode slot
// meanwhile: give ctx a deadline.
func (tp TransitionPair) IncomingHead(ctx context.Context, cache *SegmentCache, dur time.Duration) (*Segment, error) {
	if tp.next == nil {
		return nil, ErrNoTransitionPair
	}
	seg, _, _, err := tp.next.CachedSegment(ctx, cache, SegmentHead, dur)
	return seg, err
}

// SetTransitionPlanFor is SetTransitionPlan for the pair the plan was
// computed for. It returns ErrNoTransitionPair, and changes nothing, when
// either track is found to have been replaced since.
//
// The check is made under the plan lock, which Play, Stop, Preload and
// ClearPreload do not take: one of them can replace a track while this call
// is arming the plan. Such a plan never plays. The callback only follows a
// plan whose two sources are the ones it is reading, and the manage goroutine
// drops a plan for sources that are gone on its next tick.
func (p *Player) SetTransitionPlanFor(pair TransitionPair, plan TransitionPlan) error {
	p.planMu.Lock()
	defer p.planMu.Unlock()
	if !p.IsCurrent(pair) {
		return ErrNoTransitionPair
	}
	return p.setTransitionPlanLocked(pair.cur, pair.next, plan)
}

//go:build webapp

package main

// Automix: beat-matched transitions between consecutive tracks.
//
// A user setting, off by default. While it is off nothing in this file does
// any work: no segment is decoded, nothing is analysed and no plan is set, so
// playback is exactly what it is without this file.
//
// While it is on, one goroutine (automixLoop) watches the track that is
// playing. Once it is within automixLeadMS of its end and the preloader
// (ensurePreload) has the queue's next track armed on the player, a job
// decodes the tail of the current track and the head of the next one,
// analyses both and places a transition (internal/automix). If the two can be
// matched, the plan is set on the player, which then blends them on the beat
// and promotes the next track through the same swap a gapless transition
// uses. The player's finish callback therefore sees an ordinary promote and
// the queue, now-playing, history and play reporting run as for any gapless
// advance (engineSyncOnGaplessPromote).
//
// The plan rides on the armed preload, and that is what keeps it in step
// with the queue: the transition can only ever end on the track the preloader
// armed, which is the one a normal advance would start. Everything that
// changes the upcoming track (a queue edit, next/prev, a jump, shuffle or
// repeat, a guest request taking the next row, a new play) already drops the
// preload with clearEnginePreload, and the player forgets its plan with the
// preload. A seek cancels the plan inside the player too.
//
// On top of that, every pass of automixStep checks from scratch whether a
// transition may be planned right now. When it may not, the job in flight is
// cancelled and a plan this file set is cleared; the ordinary gapless
// transition then applies, silently. That covers the setting being switched
// off, pause and stop, the sleep timer's end-of-track mode, the crossfade or
// gapless settings changing, a remote device taking over and a track change.
//
// Once the overlap is audible the rules narrow (automixMixing): it is cut by
// the setting being switched off and by whatever takes the incoming track
// away (stop, a track change, a queue edit), not by a setting that only makes
// a new plan unwanted.
//
// Precedence against the other transition settings:
//
//   - Crossfade on (crossfadeMs > 0): the crossfade wins and Automix stays
//     out. The user asked for a fixed-length fade; a track that came in
//     through it has no sample-exact position to plan from either.
//   - Gapless off (and no crossfade): nothing preloads the next track, so
//     there is no pair to blend. Automix does not turn preloading back on.
//   - Shuffle or repeat one: the next track is not known before the current
//     one ends (preloadCandidate yields nothing), so there is no Automix.
//
// It is also left out for podcasts and previews, tracks shorter than
// automixMinTrackMS (which covers streams of unknown length), while a remote
// device plays, and on Android (automixSupported).

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/audio"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/automix"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/history"
	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
)

const (
	// automixLeadMS: the job starts once the current track has this much left.
	// Decoding and analysing the two ends takes about a second on a desktop;
	// the rest is slack for a track that is still downloading.
	automixLeadMS = 90_000
	// automixMinTrackMS: shorter tracks (jingles, skits, and anything whose
	// length is unknown) are left to the ordinary transition.
	automixMinTrackMS = 60_000
	// automixReinstallLeadMS: a plan the player dropped (a seek back) is set
	// again only while its start is at least this far ahead.
	automixReinstallLeadMS = 4_000
	// automixMaxInstalls bounds how often a plan is set for one pair of
	// sources. Every install re-cues the preloaded source, and a seek, a pause
	// or scrubbing near the end of the track each lead to another one; past
	// this many the pair gets the ordinary transition.
	automixMaxInstalls = 4
	// automixPoll is how often the loop looks again while a track is loaded.
	automixPoll = time.Second
)

// automixSupported reports whether this build offers Automix. Decoding 45 s
// of MP3 leaves about 100 MB of short-lived garbage and the analysis needs a
// core for a while; neither has been measured on a phone, where it competes
// with the playback decoder, so the setting is not offered on Android.
var automixSupported = func() bool { return runtime.GOOS != "android" && runtime.GOOS != "ios" }

// automixPlayer is what Automix needs from the player. *audio.Player provides
// it through automixLive; tests use a fake.
type automixPlayer interface {
	State() audio.State
	Gapless() bool
	CrossfadeMS() int
	PositionMS() int64
	DurationMS() int64
	SleepEndOfTrack() bool
	TimelineExact() bool
	TransitionPending() bool
	// TransitionMixing: the overlap has started and the incoming track is
	// audible.
	TransitionMixing() bool
	ClearTransitionPlan() bool
	// Pair is the current track and the preloaded next one.
	Pair() (automixPair, bool)
}

// automixPair is the two tracks of one upcoming transition. Implementations
// are comparable: two values are equal exactly when they name the same two
// sources.
type automixPair interface {
	// Current reports whether the player still holds exactly these two.
	Current() bool
	// Plannable is false for podcasts and previews.
	Plannable() bool
	// Prepare decodes and analyses both ends and places the transition.
	Prepare(ctx context.Context) (audio.TransitionPlan, error)
	// Install sets the plan on the player, for this pair only.
	Install(plan audio.TransitionPlan) error
}

// automixSegments caches the decoded ends and their analyses, so a pair that
// is prepared again (after a pause or a seek) is not decoded again.
var automixSegments = audio.NewSegmentCache(0, 0)

type automixLive struct{ *audio.Player }

func (l automixLive) Pair() (automixPair, bool) {
	pair, ok := l.Player.TransitionPair()
	if !ok {
		return nil, false
	}
	return automixLivePair{p: l.Player, pair: pair}, true
}

type automixLivePair struct {
	p    *audio.Player
	pair audio.TransitionPair
}

func (lp automixLivePair) Current() bool   { return lp.p.IsCurrent(lp.pair) }
func (lp automixLivePair) Plannable() bool { return lp.pair.Plannable() }
func (lp automixLivePair) Prepare(ctx context.Context) (audio.TransitionPlan, error) {
	return automix.Prepare(ctx, lp.pair, automixSegments)
}
func (lp automixLivePair) Install(plan audio.TransitionPlan) error {
	return lp.p.SetTransitionPlanFor(lp.pair, plan)
}

// automixFake, when set (tests only), stands in for the live player.
var automixFake atomic.Pointer[automixPlayer]

// automixPlayerFor returns the player Automix works on, nil when there is
// none.
func automixPlayerFor() automixPlayer {
	if f := automixFake.Load(); f != nil {
		return *f
	}
	if p := curPlayer(); p != nil {
		return automixLive{p}
	}
	return nil
}

const (
	automixPreparing = iota // the job is decoding and analysing
	automixReady            // a plan was computed and is not on the player yet
	automixInstalled        // the plan was set on the player
	automixGaveUp           // this pair gets the ordinary transition
)

// automixJob is the work for one pair of tracks.
type automixJob struct {
	pair   automixPair
	cancel context.CancelFunc
	state  int
	plan   audio.TransitionPlan
	// curID and nextID are the now-playing track and the armed preload the
	// job was started for.
	curID, nextID string
}

var (
	automixOn   atomic.Bool
	automixKick = make(chan struct{}, 1)
	automixOnce sync.Once

	// automixMu guards automixCur, the fields of the job it points to, and
	// automixInstalls.
	automixMu  sync.Mutex
	automixCur *automixJob
	// automixInstalls counts the plans set for one pair of sources. It
	// outlives the job: a seek drops the job and the next pass starts a new
	// one for the same pair, which must not start counting again.
	automixInstalls struct {
		pair automixPair
		n    int
	}
)

// automixInstallsFor is the number of plans already set for pair. Caller
// holds automixMu.
func automixInstallsFor(pair automixPair) int {
	if automixInstalls.pair != pair {
		automixInstalls.pair, automixInstalls.n = pair, 0
	}
	return automixInstalls.n
}

// startAutomix loads the setting and starts the loop. Called once per web
// server; the loop is started only the first time.
func startAutomix() {
	automixOn.Store(automixSupported() && config.LoadAutomix())
	automixOnce.Do(func() { go automixLoop() })
	kickAutomix()
}

// automixEnabled reports the setting as the engine applies it.
func automixEnabled() bool { return automixOn.Load() }

// setAutomix switches Automix. Switching it off cancels the job in flight
// and clears a plan it set, before returning.
func setAutomix(on bool) {
	on = on && automixSupported()
	automixOn.Store(on)
	if !on {
		automixMu.Lock()
		automixDropLocked(automixPlayerFor())
		automixInstalls.pair, automixInstalls.n = nil, 0
		automixMu.Unlock()
		// Nothing of Automix stays in memory while it is off.
		automixSegments.Purge()
		return
	}
	kickAutomix()
}

// kickAutomix asks the loop to look again. Non-blocking and coalescing; it
// does nothing while the setting is off.
func kickAutomix() {
	if !automixOn.Load() {
		return
	}
	select {
	case automixKick <- struct{}{}:
	default:
	}
}

func automixLoop() {
	var tick <-chan time.Time
	for {
		select {
		case <-automixKick:
		case <-tick:
		}
		tick = nil
		if automixStep() {
			tick = time.After(automixPoll)
		}
	}
}

// automixDrop cancels the job in flight and clears a plan this file set.
func automixDrop(pl automixPlayer) {
	automixMu.Lock()
	defer automixMu.Unlock()
	automixDropLocked(pl)
}

func automixDropLocked(pl automixPlayer) {
	j := automixCur
	if j == nil {
		return
	}
	automixCur = nil
	j.cancel()
	if j.state == automixInstalled && pl != nil {
		pl.ClearTransitionPlan()
	}
}

// automixEligible reports whether a transition may be planned right now, and
// for which pair. See the file comment for the rules.
func automixEligible(pl automixPlayer) (automixPair, bool) {
	if routedRemote() != nil || pl.State() != audio.Playing {
		return nil, false
	}
	if !pl.Gapless() || pl.CrossfadeMS() > 0 || pl.SleepEndOfTrack() {
		return nil, false
	}
	cur, kind := currentTrackSnapshot()
	if cur.ID == "" || cur.Episode || kind == history.KindEpisode {
		return nil, false
	}
	// The plan rides on the armed preload: it must be the track the queue
	// would advance to, which is what a promote moves the cursor onto.
	want, ok := preloadCandidate()
	if !ok || armedPreload().ID != want.ID {
		return nil, false
	}
	if cur.DurationMS < automixMinTrackMS || want.DurationMS < automixMinTrackMS {
		return nil, false
	}
	dur := pl.DurationMS()
	if dur < automixMinTrackMS || dur-pl.PositionMS() > automixLeadMS {
		return nil, false // not close enough to the end yet
	}
	if !pl.TimelineExact() {
		return nil, false
	}
	pair, ok := pl.Pair()
	if !ok || !pair.Plannable() {
		return nil, false
	}
	return pair, true
}

// automixStep is one pass of the loop: it brings the job in line with what is
// playing. It reports whether the loop should look again on its own (a track
// is loaded), since nothing notifies it of playback merely getting closer to
// the end of a track.
func automixStep() (again bool) {
	if !automixOn.Load() {
		return false // switching off already dropped the job (setAutomix)
	}
	pl := automixPlayerFor()
	if pl == nil {
		automixDrop(nil)
		return false
	}
	switch pl.State() {
	case audio.Playing, audio.Paused, audio.Loading:
		again = true
	}
	automixMu.Lock()
	defer automixMu.Unlock()
	if !automixOn.Load() { // switched off while this pass was starting
		automixDropLocked(pl)
		return false
	}
	if automixMixing(pl) {
		// The overlap is playing. From here only what takes the incoming
		// track away ends it, and those paths (a queue edit, a skip, a new
		// play, stop) drop the preload and with it the player's plan, so this
		// is no longer reached. A setting that merely makes a new plan
		// unwanted (the end-of-track sleep timer, crossfade) does not cut a
		// transition that is already audible; the player handles the sleep
		// timer in the middle of an overlap itself.
		return again
	}
	pair, ok := automixEligible(pl)
	if !ok {
		automixDropLocked(pl)
		return again
	}
	j := automixCur
	if j != nil && !j.pair.Current() {
		// The sources were replaced (the same track armed again, a replay):
		// positions and the plan belong to streams that are gone.
		automixDropLocked(pl)
		j = nil
	}
	if j == nil {
		if pl.TransitionPending() {
			return again // never decode or analyse next to a running transition
		}
		if automixInstallsFor(pair) >= automixMaxInstalls {
			return again // this pair had its share of re-cues
		}
		ctx, cancel := context.WithCancel(context.Background())
		j = &automixJob{pair: pair, cancel: cancel, curID: currentTrack().ID, nextID: armedPreload().ID}
		automixCur = j
		go j.prepare(ctx)
		return again
	}
	switch j.state {
	case automixReady:
		j.install()
	case automixInstalled:
		// The player dropped the plan without a track change: a seek. Set it
		// again while its start is still comfortably ahead.
		if !pl.TransitionPending() &&
			j.plan.OutStartSample*1000/44100-pl.PositionMS() >= automixReinstallLeadMS {
			j.install()
		}
	}
	return again
}

// automixMixing reports whether the plan of the current job is audibly under
// way for the tracks it was made for: the player is mixing, its two sources
// are still the job's, and now-playing and the armed preload have not moved.
// Caller holds automixMu.
func automixMixing(pl automixPlayer) bool {
	j := automixCur
	return j != nil && j.state == automixInstalled && pl.TransitionMixing() && j.pair.Current() &&
		currentTrack().ID == j.curID && armedPreload().ID == j.nextID
}

// prepare runs the decode and analysis off every lock and hands the plan to
// the loop, which sets it after checking once more that it still applies.
func (j *automixJob) prepare(ctx context.Context) {
	plan, err := j.pair.Prepare(ctx)
	automixMu.Lock()
	defer automixMu.Unlock()
	if automixCur != j {
		return // cancelled or replaced meanwhile
	}
	if err != nil {
		j.state = automixGaveUp
		if !errors.Is(err, context.Canceled) {
			odlog.Debug("automix: ordinary transition for this pair: %v", err)
		}
		return
	}
	j.plan, j.state = plan, automixReady
	kickAutomix()
}

// install sets the job's plan on the player. Any refusal (too close to the
// start, a transition already under way, a position that is not exact, the
// pair gone) leaves the ordinary transition in place. Caller holds automixMu.
func (j *automixJob) install() {
	if automixInstallsFor(j.pair) >= automixMaxInstalls {
		j.state = automixGaveUp
		odlog.Debug("automix: plan set %d times for this pair, ordinary transition", automixMaxInstalls)
		return
	}
	automixInstalls.n++
	if err := j.pair.Install(j.plan); err != nil {
		j.state = automixGaveUp
		odlog.Debug("automix: plan not set, ordinary transition: %v", err)
		return
	}
	j.state = automixInstalled
	odlog.Debug("automix: plan set (start %d, length %d, in %d, rate %.4f)",
		j.plan.OutStartSample, j.plan.LengthSamples, j.plan.InStartOffset, j.plan.InRate)
}

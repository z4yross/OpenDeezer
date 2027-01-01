//go:build webapp

package main

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/audio"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/automix"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/control"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/history"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

// ---- fakes ----

// mixPlayer is the player as Automix sees it. Every call that would cost
// something on the real one is counted.
type mixPlayer struct {
	mu        sync.Mutex
	state     audio.State
	gapless   bool
	crossfade int
	pos, dur  int64
	sleepEOT  bool
	exact     bool
	pending   bool // a plan is armed
	mixing    bool // its overlap is playing
	pair      *mixPair
	pairAsks  int
	clears    int
}

func (p *mixPlayer) State() audio.State { p.mu.Lock(); defer p.mu.Unlock(); return p.state }
func (p *mixPlayer) Gapless() bool      { p.mu.Lock(); defer p.mu.Unlock(); return p.gapless }
func (p *mixPlayer) CrossfadeMS() int   { p.mu.Lock(); defer p.mu.Unlock(); return p.crossfade }
func (p *mixPlayer) PositionMS() int64  { p.mu.Lock(); defer p.mu.Unlock(); return p.pos }
func (p *mixPlayer) DurationMS() int64  { p.mu.Lock(); defer p.mu.Unlock(); return p.dur }
func (p *mixPlayer) SleepEndOfTrack() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sleepEOT
}
func (p *mixPlayer) TimelineExact() bool     { p.mu.Lock(); defer p.mu.Unlock(); return p.exact }
func (p *mixPlayer) TransitionPending() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.pending }
func (p *mixPlayer) TransitionMixing() bool  { p.mu.Lock(); defer p.mu.Unlock(); return p.mixing }
func (p *mixPlayer) ClearTransitionPlan() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.clears++
	had := p.pending
	p.pending, p.mixing = false, false
	return had
}
func (p *mixPlayer) Pair() (automixPair, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pairAsks++
	if p.pair == nil {
		return nil, false
	}
	return p.pair, true
}

func (p *mixPlayer) set(f func(p *mixPlayer)) { p.mu.Lock(); f(p); p.mu.Unlock() }

// mixPair is one pair of tracks: Prepare stands for the two decodes and the
// two analyses, Install for setting the plan.
type mixPair struct {
	pl         *mixPlayer
	mu         sync.Mutex
	gone       bool // the player replaced these sources
	notMusic   bool
	plan       audio.TransitionPlan
	prepErr    error
	installErr error
	hold       chan struct{} // when set, Prepare waits for it (or its ctx)
	prepares   int
	cancelled  int
	installs   []audio.TransitionPlan
}

func (m *mixPair) Current() bool   { m.mu.Lock(); defer m.mu.Unlock(); return !m.gone }
func (m *mixPair) Plannable() bool { m.mu.Lock(); defer m.mu.Unlock(); return !m.notMusic }
func (m *mixPair) Prepare(ctx context.Context) (audio.TransitionPlan, error) {
	m.mu.Lock()
	m.prepares++
	hold, plan, err := m.hold, m.plan, m.prepErr
	m.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			m.mu.Lock()
			m.cancelled++
			m.mu.Unlock()
			return audio.TransitionPlan{}, ctx.Err()
		}
	}
	return plan, err
}
func (m *mixPair) Install(plan audio.TransitionPlan) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.installErr != nil {
		return m.installErr
	}
	m.installs = append(m.installs, plan)
	m.pl.set(func(p *mixPlayer) { p.pending = true })
	return nil
}

func (m *mixPair) counts() (prepares, cancelled, installs int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.prepares, m.cancelled, len(m.installs)
}

// ---- scene ----

var (
	mixA = deezer.Track{ID: "A", Name: "Out", DurationMS: 200_000}
	mixB = deezer.Track{ID: "B", Name: "In", DurationMS: 180_000}
	mixC = deezer.Track{ID: "C", Name: "Later", DurationMS: 190_000}

	// The plan the fake Prepare returns: starts 188 s into A.
	mixPlan = audio.TransitionPlan{
		OutStartSample: 188 * 44100, LengthSamples: 8 * 44100, InStartOffset: 12345,
		InRate: 0.97, RateReturnSamples: 4 * 44100, BassSwap: true,
	}
)

// automixScene sets up everything a transition from A to B needs: A playing
// from the queue [A B C] with 60 s left, B armed as the preload, gapless on,
// no crossfade. Automix itself is left off.
func automixScene(t *testing.T) (*mixPlayer, *mixPair) {
	t.Helper()
	webTestEngine(t)
	setHistoryStore(history.New(filepath.Join(t.TempDir(), "history.jsonl")))
	queueMu.Lock()
	engineQ.Set([]deezer.Track{mixA, mixB, mixC}, 0)
	queueMu.Unlock()
	setCurrentTrack(mixA)
	setPreloadedTrack(mixB)

	pl := &mixPlayer{state: audio.Playing, gapless: true, exact: true, pos: 140_000, dur: 200_000}
	pl.pair = &mixPair{pl: pl, plan: mixPlan}
	var ap automixPlayer = pl
	automixFake.Store(&ap)
	t.Cleanup(func() {
		setAutomix(false)
		automixFake.Store(nil)
	})
	if automixEnabled() {
		t.Fatal("Automix must be off until it is switched on")
	}
	return pl, pl.pair
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// planned switches Automix on and waits until the plan for the scene's pair
// is on the player.
func planned(t *testing.T, pl *mixPlayer, pair *mixPair) {
	t.Helper()
	setAutomix(true)
	eventually(t, "the plan to be set", func() bool {
		automixStep()
		_, _, installs := pair.counts()
		return installs == 1
	})
	if !pl.TransitionPending() {
		t.Fatal("no plan pending after the install")
	}
}

// settled runs a few passes and reports what the pair and player saw.
func settled(pl *mixPlayer, pair *mixPair) (prepares, cancelled, installs, clears int) {
	for i := 0; i < 5; i++ {
		automixStep()
		time.Sleep(2 * time.Millisecond)
	}
	prepares, cancelled, installs = pair.counts()
	pl.mu.Lock()
	clears = pl.clears
	pl.mu.Unlock()
	return
}

func automixJobState() (state int, ok bool) {
	automixMu.Lock()
	defer automixMu.Unlock()
	if automixCur == nil {
		return 0, false
	}
	return automixCur.state, true
}

// ---- the setting ----

// With the setting off nothing is asked of the player: no pair, no decode,
// no analysis, no plan, and the loop does not keep itself running.
func TestAutomixOffDoesNothing(t *testing.T) {
	pl, pair := automixScene(t)
	for i := 0; i < 5; i++ {
		if automixStep() {
			t.Fatal("the loop asked to run again with Automix off")
		}
		notifyWebState()
	}
	time.Sleep(20 * time.Millisecond) // anything the notifications started
	prepares, cancelled, installs, clears := settled(pl, pair)
	if pl.pairAsks != 0 || prepares != 0 || cancelled != 0 || installs != 0 || clears != 0 {
		t.Fatalf("Automix off, yet: pair asked %d, prepares %d, installs %d, plan clears %d",
			pl.pairAsks, prepares, installs, clears)
	}
	if _, ok := automixJobState(); ok {
		t.Fatal("a job exists with Automix off")
	}
}

// Switched on with a pair that can be matched: the plan Prepare placed is
// set on the player, once, exactly as computed.
func TestAutomixOnInstallsThePlan(t *testing.T) {
	pl, pair := automixScene(t)
	planned(t, pl, pair)
	prepares, _, installs, clears := settled(pl, pair)
	if prepares != 1 || installs != 1 || clears != 0 {
		t.Fatalf("prepares %d, installs %d, clears %d; want 1, 1, 0", prepares, installs, clears)
	}
	if got := pair.installs[0]; got != mixPlan {
		t.Fatalf("installed %+v, want %+v", got, mixPlan)
	}
	if st, ok := automixJobState(); !ok || st != automixInstalled {
		t.Fatalf("job state %d (present %v), want installed", st, ok)
	}
}

// The job waits until the track is close to its end.
func TestAutomixWaitsForTheEndOfTheTrack(t *testing.T) {
	pl, pair := automixScene(t)
	pl.set(func(p *mixPlayer) { p.pos = 200_000 - automixLeadMS - 5_000 })
	setAutomix(true)
	if prepares, _, installs, _ := settled(pl, pair); prepares != 0 || installs != 0 || pl.pairAsks != 0 {
		t.Fatalf("worked %d s before the end: prepares %d, installs %d", (automixLeadMS+5_000)/1000, prepares, installs)
	}
	if !automixStep() {
		t.Fatal("the loop must keep looking while a track plays")
	}
	pl.set(func(p *mixPlayer) { p.pos = 200_000 - automixLeadMS + 1_000 })
	eventually(t, "the plan once inside the lead", func() bool {
		automixStep()
		_, _, installs := pair.counts()
		return installs == 1
	})
}

// ---- fallbacks: the ordinary transition stays, silently ----

func TestAutomixFallbacks(t *testing.T) {
	cases := []struct {
		name string
		edit func(pl *mixPlayer, pair *mixPair)
		// prepared: the pair is analysed before the fallback is known.
		prepared bool
	}{
		{"crossfade is on", func(pl *mixPlayer, _ *mixPair) { pl.crossfade = 4000 }, false},
		{"gapless is off", func(pl *mixPlayer, _ *mixPair) { pl.gapless = false }, false},
		{"paused", func(pl *mixPlayer, _ *mixPair) { pl.state = audio.Paused }, false},
		{"stopped", func(pl *mixPlayer, _ *mixPair) { pl.state = audio.Stopped }, false},
		{"still loading", func(pl *mixPlayer, _ *mixPair) { pl.state = audio.Loading }, false},
		{"sleep timer at end of track", func(pl *mixPlayer, _ *mixPair) { pl.sleepEOT = true }, false},
		{"position not sample-exact", func(pl *mixPlayer, _ *mixPair) { pl.exact = false }, false},
		{"no preloaded track on the player", func(pl *mixPlayer, _ *mixPair) { pl.pair = nil }, false},
		{"podcast or preview stream", func(_ *mixPlayer, pair *mixPair) { pair.notMusic = true }, false},
		{"player reports no duration (live stream)", func(pl *mixPlayer, _ *mixPair) { pl.dur = 0 }, false},
		{"nothing armed as the preload", func(*mixPlayer, *mixPair) { clearPreloadedTrack() }, false},
		{"another track armed than the queue's next", func(*mixPlayer, *mixPair) { setPreloadedTrack(mixC) }, false},
		{"current item is an episode", func(*mixPlayer, *mixPair) { setCurrentEpisode(mixA) }, false},
		{"current track is not the queue's row", func(*mixPlayer, *mixPair) { setCurrentTrack(mixC) }, false},
		{"very short current track", func(*mixPlayer, *mixPair) {
			short := mixA
			short.DurationMS = 40_000
			queueMu.Lock()
			engineQ.Set([]deezer.Track{short, mixB}, 0)
			queueMu.Unlock()
			setCurrentTrack(short)
		}, false},
		{"very short next track", func(*mixPlayer, *mixPair) {
			short := mixB
			short.DurationMS = 40_000
			queueMu.Lock()
			engineQ.Set([]deezer.Track{mixA, short}, 0)
			queueMu.Unlock()
			setPreloadedTrack(short)
		}, false},
		{"next row is an episode", func(*mixPlayer, *mixPair) {
			ep := mixB
			ep.Episode = true
			queueMu.Lock()
			engineQ.Set([]deezer.Track{mixA, ep}, 0)
			queueMu.Unlock()
		}, false},
		{"shuffle", func(*mixPlayer, *mixPair) {
			queueMu.Lock()
			engineQ.SetShuffle(true)
			queueMu.Unlock()
		}, false},
		{"repeat one", func(*mixPlayer, *mixPair) {
			queueMu.Lock()
			engineQ.SetRepeat(queue.RepeatOne)
			queueMu.Unlock()
		}, false},
		{"last track of the queue", func(*mixPlayer, *mixPair) {
			queueMu.Lock()
			engineQ.Set([]deezer.Track{mixA}, 0)
			queueMu.Unlock()
		}, false},
		{"tracks cannot be beat-matched", func(_ *mixPlayer, pair *mixPair) { pair.prepErr = automix.ErrNotMixable }, true},
		{"segment position not exact", func(_ *mixPlayer, pair *mixPair) { pair.prepErr = automix.ErrInexact }, true},
		{"no room for the overlap", func(_ *mixPlayer, pair *mixPair) { pair.prepErr = automix.ErrNoRoom }, true},
		{"tail not downloaded in time", func(_ *mixPlayer, pair *mixPair) { pair.prepErr = audio.ErrSegmentNotReady }, true},
		{"head decode ran out of time", func(_ *mixPlayer, pair *mixPair) { pair.prepErr = context.DeadlineExceeded }, true},
		{"player: a transition is already under way", func(_ *mixPlayer, pair *mixPair) { pair.installErr = audio.ErrTransitionBusy }, true},
		{"player: position not exact", func(_ *mixPlayer, pair *mixPair) { pair.installErr = audio.ErrTransitionInexact }, true},
		{"player: too late for the plan", func(_ *mixPlayer, pair *mixPair) { pair.installErr = audio.ErrTransitionLate }, true},
		{"player: the pair is gone", func(_ *mixPlayer, pair *mixPair) { pair.installErr = audio.ErrNoTransitionPair }, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pl, pair := automixScene(t)
			pl.mu.Lock()
			pair.mu.Lock()
			tc.edit(pl, pair)
			pair.mu.Unlock()
			pl.mu.Unlock()
			setAutomix(true)
			if tc.prepared {
				eventually(t, "the job to give up", func() bool {
					automixStep()
					st, ok := automixJobState()
					return ok && st == automixGaveUp
				})
			}
			prepares, _, installs, clears := settled(pl, pair)
			wantPrepares := 0
			if tc.prepared {
				wantPrepares = 1 // once: a pair that fell back is not tried again
			}
			if prepares != wantPrepares || installs != 0 || clears != 0 || pl.TransitionPending() {
				t.Fatalf("prepares %d (want %d), installs %d, plan clears %d, pending %v",
					prepares, wantPrepares, installs, clears, pl.TransitionPending())
			}
		})
	}
}

// A remote device playing is a fallback too; it needs the real routing state.
func TestAutomixNotWhileRemoteDevicePlays(t *testing.T) {
	pl, pair := automixScene(t)
	mu.Lock()
	prev := remoteCli
	remoteCli = control.NewClient("http://127.0.0.1:1", "", "")
	mu.Unlock()
	t.Cleanup(func() { mu.Lock(); remoteCli = prev; mu.Unlock() })
	setAutomix(true)
	if prepares, _, installs, _ := settled(pl, pair); prepares != 0 || installs != 0 {
		t.Fatalf("planned while a remote device plays: prepares %d, installs %d", prepares, installs)
	}
}

// ---- cancel paths ----

// Each of these must cancel the work in flight and clear a plan already set.
func TestAutomixCancelPaths(t *testing.T) {
	cases := []struct {
		name string
		do   func(t *testing.T, pl *mixPlayer, pair *mixPair)
	}{
		{"setting switched off", func(_ *testing.T, _ *mixPlayer, _ *mixPair) { setAutomix(false) }},
		{"pause", func(_ *testing.T, pl *mixPlayer, _ *mixPair) {
			pl.set(func(p *mixPlayer) { p.state = audio.Paused })
		}},
		{"stop", func(_ *testing.T, pl *mixPlayer, _ *mixPair) {
			pl.set(func(p *mixPlayer) { p.state = audio.Stopped })
		}},
		{"seek back out of the lead", func(_ *testing.T, pl *mixPlayer, _ *mixPair) {
			pl.set(func(p *mixPlayer) { p.pos = 10_000 })
		}},
		{"seek that leaves the position inexact", func(_ *testing.T, pl *mixPlayer, _ *mixPair) {
			pl.set(func(p *mixPlayer) { p.exact = false })
		}},
		{"queue edit: the next row removed", func(_ *testing.T, _ *mixPlayer, _ *mixPair) {
			_ = engineQueueRemove(1)
		}},
		{"queue edit: a track inserted as next", func(_ *testing.T, _ *mixPlayer, _ *mixPair) {
			engineQueueInsertNext([]deezer.Track{{ID: "N", DurationMS: 200_000}})
		}},
		{"skip to the next track", func(_ *testing.T, _ *mixPlayer, _ *mixPair) {
			// What a skip leaves behind: cursor and now-playing on B, the
			// preload dropped.
			queueMu.Lock()
			engineQ.Next()
			queueMu.Unlock()
			clearEnginePreload()
			setCurrentTrack(mixB)
		}},
		{"repeat one", func(_ *testing.T, _ *mixPlayer, _ *mixPair) { engineSetRepeat("one") }},
		{"shuffle", func(_ *testing.T, _ *mixPlayer, _ *mixPair) { engineSetShuffle(true) }},
		{"track change", func(_ *testing.T, _ *mixPlayer, _ *mixPair) { setCurrentTrack(mixC) }},
		{"crossfade switched on", func(_ *testing.T, pl *mixPlayer, _ *mixPair) {
			pl.set(func(p *mixPlayer) { p.crossfade = 3000 })
		}},
		{"gapless switched off", func(_ *testing.T, pl *mixPlayer, _ *mixPair) {
			pl.set(func(p *mixPlayer) { p.gapless = false })
		}},
		{"sleep timer set to end of track", func(_ *testing.T, pl *mixPlayer, _ *mixPair) {
			pl.set(func(p *mixPlayer) { p.sleepEOT = true })
		}},
		{"preload dropped", func(_ *testing.T, _ *mixPlayer, _ *mixPair) { clearEnginePreload() }},
	}
	for _, tc := range cases {
		t.Run(tc.name+"/plan set", func(t *testing.T) {
			pl, pair := automixScene(t)
			planned(t, pl, pair)
			tc.do(t, pl, pair)
			_, _, installs, clears := settled(pl, pair)
			if pl.TransitionPending() || clears == 0 {
				t.Fatalf("plan still pending (%v) or never cleared (%d clears)", pl.TransitionPending(), clears)
			}
			if installs != 1 {
				t.Fatalf("%d installs, want the first one only", installs)
			}
			if _, ok := automixJobState(); ok {
				t.Fatal("the job survived")
			}
		})
		t.Run(tc.name+"/work in flight", func(t *testing.T) {
			pl, pair := automixScene(t)
			hold := make(chan struct{})
			pair.hold = hold
			setAutomix(true)
			eventually(t, "the job to start", func() bool {
				automixStep()
				prepares, _, _ := pair.counts()
				return prepares == 1
			})
			tc.do(t, pl, pair)
			eventually(t, "the job to be cancelled", func() bool {
				automixStep()
				_, cancelled, _ := pair.counts()
				return cancelled == 1
			})
			close(hold)
			if _, _, installs, _ := settled(pl, pair); installs != 0 || pl.TransitionPending() {
				t.Fatalf("a plan was set after the cancel (%d installs)", installs)
			}
		})
	}
}

// A job whose analysis finishes after it was cancelled must not set its plan,
// even when the cancel did not reach the decode in time.
func TestAutomixLateResultIsDropped(t *testing.T) {
	pl, pair := automixScene(t)
	hold := make(chan struct{})
	slow := &slowPair{mixPair: pair, release: hold}
	pl.set(func(p *mixPlayer) { p.pair = nil })
	var ap automixPlayer = &slowPlayer{mixPlayer: pl, pair: slow}
	automixFake.Store(&ap)
	setAutomix(true)
	eventually(t, "the job to start", func() bool { automixStep(); return slow.started() })
	setAutomix(false)
	close(hold) // the analysis completes now, ignoring its cancelled context
	time.Sleep(20 * time.Millisecond)
	if _, _, installs := pair.counts(); installs != 0 || pl.TransitionPending() {
		t.Fatalf("a cancelled job set its plan (%d installs)", installs)
	}
}

type slowPlayer struct {
	*mixPlayer
	pair *slowPair
}

func (p *slowPlayer) Pair() (automixPair, bool) { return p.pair, true }

// slowPair's Prepare ignores cancellation and returns a plan once released.
type slowPair struct {
	*mixPair
	release chan struct{}
	mu      sync.Mutex
	began   bool
}

func (s *slowPair) started() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.began }
func (s *slowPair) Prepare(context.Context) (audio.TransitionPlan, error) {
	s.mu.Lock()
	s.began = true
	s.mu.Unlock()
	<-s.release
	return mixPlan, nil
}

// The player replaced the two sources (the same tracks armed again): the old
// job is dropped and the new pair is prepared on its own.
func TestAutomixNewSourcesGetANewJob(t *testing.T) {
	pl, pair := automixScene(t)
	planned(t, pl, pair)
	pair.mu.Lock()
	pair.gone = true
	pair.mu.Unlock()
	fresh := &mixPair{pl: pl, plan: mixPlan}
	pl.set(func(p *mixPlayer) { p.pair, p.pending = fresh, false }) // the player forgot the plan with the preload
	eventually(t, "the new pair's plan", func() bool {
		automixStep()
		_, _, installs := fresh.counts()
		return installs == 1
	})
	if _, _, installs := pair.counts(); installs != 1 {
		t.Fatalf("the replaced pair got %d installs, want only its first", installs)
	}
}

// A seek drops the plan inside the player. While its start is still ahead it
// is set again, from the analysis already made; once the start is too close
// it is not.
func TestAutomixSetsThePlanAgainAfterASeek(t *testing.T) {
	pl, pair := automixScene(t)
	planned(t, pl, pair)
	pl.set(func(p *mixPlayer) { p.pending, p.pos = false, 150_000 }) // seek inside the lead
	eventually(t, "the plan to be set again", func() bool {
		automixStep()
		_, _, installs := pair.counts()
		return installs == 2
	})
	if prepares, _, _ := pair.counts(); prepares != 1 {
		t.Fatalf("%d prepares, want 1: the analysis is not repeated", prepares)
	}
	// The start is at 188 s: from 186 s there is no room to set it again.
	pl.set(func(p *mixPlayer) { p.pending, p.pos = false, 186_000 })
	if _, _, installs, _ := settled(pl, pair); installs != 2 {
		t.Fatalf("%d installs, want 2: too close to the start to set it again", installs)
	}
	// Nor is it set again without end.
	pl.set(func(p *mixPlayer) { p.pos = 150_000 })
	for i := 0; i < 2*automixMaxInstalls; i++ {
		pl.set(func(p *mixPlayer) { p.pending = false })
		automixStep()
	}
	if _, _, installs := pair.counts(); installs != automixMaxInstalls {
		t.Fatalf("%d installs, want the cap of %d", installs, automixMaxInstalls)
	}
}

// Scrubbing near the end of a track: every seek out of the lead drops the
// job, and every return starts a new one for the same two sources. The count
// of plans set belongs to the pair, not to the job, so the preloaded source
// is re-cued a bounded number of times however long this goes on.
func TestAutomixInstallCapSurvivesNewJobs(t *testing.T) {
	pl, pair := automixScene(t)
	setAutomix(true)
	for i := 0; i < 3*automixMaxInstalls; i++ {
		pl.set(func(p *mixPlayer) { p.pos = 150_000 }) // inside the lead
		want := min(i+1, automixMaxInstalls)
		deadline := time.Now().Add(200 * time.Millisecond)
		for {
			automixStep()
			if _, _, installs := pair.counts(); installs >= want || (i >= automixMaxInstalls && time.Now().After(deadline)) {
				break
			}
			if time.Now().After(deadline.Add(5 * time.Second)) {
				t.Fatalf("round %d: plan not set", i)
			}
			time.Sleep(time.Millisecond)
		}
		pl.set(func(p *mixPlayer) { p.pos, p.pending = 10_000, false }) // seek far back: the player drops the plan
		automixStep()
		if _, ok := automixJobState(); ok {
			t.Fatalf("round %d: the job survived the seek out of the lead", i)
		}
	}
	prepares, _, installs := pair.counts()
	if installs != automixMaxInstalls {
		t.Fatalf("%d plans set over %d seeks, want the cap of %d", installs, 3*automixMaxInstalls, automixMaxInstalls)
	}
	if prepares != automixMaxInstalls {
		t.Fatalf("%d prepares, want %d: past the cap no new job starts", prepares, automixMaxInstalls)
	}
	// New sources (the next track armed again) start a new count.
	pair.mu.Lock()
	pair.gone = true
	pair.mu.Unlock()
	fresh := &mixPair{pl: pl, plan: mixPlan}
	pl.set(func(p *mixPlayer) { p.pair, p.pos = fresh, 150_000 })
	eventually(t, "the new pair's plan", func() bool {
		automixStep()
		_, _, installs := fresh.counts()
		return installs == 1
	})
}

// Once the overlap is audible, a setting that only makes a new plan unwanted
// does not cut it. The player deals with the end-of-track sleep timer in the
// middle of an overlap on its own.
func TestAutomixRunningTransitionSurvivesSoftChanges(t *testing.T) {
	for name, change := range map[string]func(p *mixPlayer){
		"sleep timer set to end of track": func(p *mixPlayer) { p.sleepEOT = true },
		"crossfade switched on":           func(p *mixPlayer) { p.crossfade = 3000 },
		"position no longer exact":        func(p *mixPlayer) { p.exact = false },
		"gapless flag off":                func(p *mixPlayer) { p.gapless = false },
	} {
		t.Run(name, func(t *testing.T) {
			pl, pair := automixScene(t)
			planned(t, pl, pair)
			pl.set(func(p *mixPlayer) { p.mixing, p.pos = true, 190_000 })
			pl.set(change)
			_, _, installs, clears := settled(pl, pair)
			if clears != 0 || installs != 1 || !pl.TransitionPending() {
				t.Fatalf("running transition touched: %d clears, %d installs, pending %v", clears, installs, pl.TransitionPending())
			}
			if st, ok := automixJobState(); !ok || st != automixInstalled {
				t.Fatalf("job state %d (present %v), want installed", st, ok)
			}
			// The same change before the overlap starts does clear the plan.
			pl.set(func(p *mixPlayer) { p.mixing = false })
			if _, _, _, clears := settled(pl, pair); clears == 0 || pl.TransitionPending() {
				t.Fatalf("armed plan kept: %d clears, pending %v", clears, pl.TransitionPending())
			}
		})
	}
}

// What takes the incoming track away, and the setting itself, still end a
// transition that is running.
func TestAutomixRunningTransitionHardCancels(t *testing.T) {
	for name, do := range map[string]func(pl *mixPlayer){
		"setting switched off": func(*mixPlayer) { setAutomix(false) },
		"track change":         func(*mixPlayer) { setCurrentTrack(mixC) },
		"queue edit":           func(*mixPlayer) { _ = engineQueueRemove(1) },
		"preload dropped":      func(*mixPlayer) { clearEnginePreload() },
		"repeat one":           func(*mixPlayer) { engineSetRepeat("one") },
		// The real player forgets its plan on Stop; the job must go with it.
		"stop": func(pl *mixPlayer) {
			pl.set(func(p *mixPlayer) { p.state, p.mixing, p.pending = audio.Stopped, false, false })
		},
		"sources replaced": func(pl *mixPlayer) {
			pl.pair.mu.Lock()
			pl.pair.gone = true
			pl.pair.mu.Unlock()
			pl.set(func(p *mixPlayer) { p.pair = nil })
		},
	} {
		t.Run(name, func(t *testing.T) {
			pl, pair := automixScene(t)
			planned(t, pl, pair)
			pl.set(func(p *mixPlayer) { p.mixing, p.pos = true, 190_000 })
			do(pl)
			_, _, installs, clears := settled(pl, pair)
			if _, ok := automixJobState(); ok {
				t.Fatal("the job survived")
			}
			if name != "stop" && clears == 0 {
				t.Fatal("the running plan was not cleared")
			}
			if installs != 1 {
				t.Fatalf("%d installs, want 1", installs)
			}
		})
	}
}

// Switching Automix off releases the decoded segments and analyses it cached.
func TestAutomixOffReleasesTheSegmentCache(t *testing.T) {
	automixScene(t)
	setAutomix(true)
	key := audio.SegmentKey{TrackID: "A", Pos: audio.SegmentTail, Dur: automix.SegmentDur}
	automixSegments.Put(key, &audio.Segment{PCM: make([]float32, 4096), Channels: 2, SampleRate: 44100})
	automixSegments.SetAnalysis(key, automix.Edge{})
	if automixSegments.Len() == 0 || automixSegments.PCMBytes() == 0 {
		t.Fatal("the cache did not take the segment")
	}
	setAutomix(false)
	if n, b := automixSegments.Len(), automixSegments.PCMBytes(); n != 0 || b != 0 {
		t.Fatalf("after switching off: %d entries, %d bytes of PCM", n, b)
	}
}

// No decode or analysis starts next to a transition that is already running.
func TestAutomixDoesNotWorkDuringATransition(t *testing.T) {
	pl, pair := automixScene(t)
	pl.set(func(p *mixPlayer) { p.pending = true })
	setAutomix(true)
	if prepares, _, installs, _ := settled(pl, pair); prepares != 0 || installs != 0 {
		t.Fatalf("worked during a transition: prepares %d, installs %d", prepares, installs)
	}
}

// ---- end state ----

type mixEndState struct {
	Queue   string
	Index   int
	Current string
	Armed   string
	History string
	Reports string
	Owned   bool
}

// promoteScene plays the scene up to the player's promote of B (what the
// manage goroutine's onFinish callback does for a gapless swap and for a
// planned transition alike) and returns the engine's state after it.
func promoteScene(t *testing.T, withAutomix bool) mixEndState {
	t.Helper()
	pl, pair := automixScene(t)
	setTestClient(&deezer.Client{})
	t.Cleanup(func() { setTestClient(nil) })
	reported := make(chan string, 8)
	prevReport := reportPlay
	reportPlay = func(_ *deezer.Client, id string) { reported <- id }
	t.Cleanup(func() { reportPlay = prevReport })

	if withAutomix {
		planned(t, pl, pair)
	}
	// The player promotes: the plan is consumed, the preloaded source is the
	// current one, nothing is preloaded.
	pl.set(func(p *mixPlayer) { p.pending, p.pair, p.pos, p.dur = false, nil, 9_000, mixB.DurationMS })
	pair.mu.Lock()
	pair.gone = true
	pair.mu.Unlock()
	noteTrackFinished()
	owned := engineSyncOnGaplessPromote()
	notifyControlState()
	_, _, _, clears := settled(pl, pair)

	var st mixEndState
	st.Owned = owned
	ts, idx, _ := engineQueueSnapshot()
	ids := make([]string, len(ts))
	for i, tr := range ts {
		ids[i] = tr.ID
	}
	st.Queue, st.Index = strings.Join(ids, ","), idx
	st.Current, st.Armed = currentTrack().ID, armedPreload().ID
	for _, e := range waitHistory(t, 1) {
		st.History += e.TrackID + ":" + e.Kind + " "
	}
	select {
	case id := <-reported:
		st.Reports = id
	case <-time.After(2 * time.Second):
		t.Fatal("the promoted track was not reported")
	}
	select {
	case id := <-reported:
		t.Fatalf("a second play was reported: %s", id)
	case <-time.After(30 * time.Millisecond):
	}
	if withAutomix {
		if _, ok := automixJobState(); ok {
			t.Fatal("the job for the finished pair is still there")
		}
		if pl.TransitionPending() {
			t.Fatal("a plan is pending after the promote")
		}
		_ = clears // clearing a plan the player already consumed is a no-op
	}
	return st
}

// The engine's state after a planned transition is the state after an
// ordinary gapless advance: same queue row, now-playing, history and play
// report, and nothing left armed.
func TestAutomixEndStateEqualsNormalAdvance(t *testing.T) {
	normal := promoteScene(t, false)
	mixed := promoteScene(t, true)
	if normal != mixed {
		t.Fatalf("after a planned transition: %+v\nafter a gapless advance:   %+v", mixed, normal)
	}
	want := mixEndState{Queue: "A,B,C", Index: 1, Current: "B", History: "A: ", Reports: "B", Owned: true}
	if normal != want {
		t.Fatalf("end state %+v, want %+v", normal, want)
	}
}

// ---- settings API ----

func TestAutomixSetting(t *testing.T) {
	_, eng := webTestEngine(t)
	setTestClient(&deezer.Client{})
	t.Cleanup(func() { setAutomix(false); setTestClient(nil) })
	// Settings are patched with a player present (as after a login) and read
	// without one: a zero Player has no output device to report.
	update := func(patch webapi.SettingsPatch) error {
		mu.Lock()
		player = &audio.Player{}
		mu.Unlock()
		defer func() { mu.Lock(); player = nil; mu.Unlock() }()
		return eng.UpdateSettings(patch)
	}

	if s := eng.Settings(); s.Automix || !s.AutomixAvailable {
		t.Fatalf("default: automix %v, available %v; want off and available", s.Automix, s.AutomixAvailable)
	}
	if err := update(webapi.SettingsPatch{Automix: ptrTo(true)}); err != nil {
		t.Fatalf("switching Automix on: %v", err)
	}
	if !eng.Settings().Automix || !config.LoadAutomix() || !automixEnabled() {
		t.Fatal("switched on, but not applied or not persisted")
	}
	// A restart (a new web server) starts from the persisted value.
	automixOn.Store(false)
	startAutomix()
	if !automixEnabled() {
		t.Fatal("the persisted setting was not loaded at start")
	}
	// A patch that does not mention it leaves it alone.
	if err := update(webapi.SettingsPatch{Gapless: ptrTo(true)}); err != nil || !automixEnabled() {
		t.Fatalf("unrelated patch: err %v, automix %v", err, automixEnabled())
	}
	if err := update(webapi.SettingsPatch{Automix: ptrTo(false)}); err != nil {
		t.Fatalf("switching Automix off: %v", err)
	}
	if eng.Settings().Automix || config.LoadAutomix() || automixEnabled() {
		t.Fatal("switched off, but still applied or persisted")
	}

	// Where the engine does not offer it (Android) the setting cannot be
	// switched on, and a persisted "on" is ignored.
	prev := automixSupported
	automixSupported = func() bool { return false }
	t.Cleanup(func() { automixSupported = prev })
	if s := eng.Settings(); s.Automix || s.AutomixAvailable {
		t.Fatalf("unsupported: automix %v, available %v", s.Automix, s.AutomixAvailable)
	}
	err := update(webapi.SettingsPatch{Automix: ptrTo(true)})
	var se *webapi.StatusError
	if !errors.As(err, &se) || se.Code != http.StatusBadRequest {
		t.Fatalf("switching it on where unsupported: %v, want a 400", err)
	}
	if config.LoadAutomix() || automixEnabled() {
		t.Fatal("a refused patch was applied or persisted")
	}
	if err := update(webapi.SettingsPatch{Automix: ptrTo(false)}); err != nil {
		t.Fatalf("switching it off where unsupported: %v", err)
	}
	if err := config.SaveAutomix(true); err != nil {
		t.Fatal(err)
	}
	startAutomix()
	if automixEnabled() {
		t.Fatal("a persisted setting switched Automix on where it is unsupported")
	}
}

func ptrTo[T any](v T) *T { return &v }

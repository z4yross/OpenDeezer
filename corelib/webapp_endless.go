//go:build webapp

package main

// Endless queue sources. A queue loaded from Flow or from a track/artist mix
// remembers that source (queue.Source, set by engineLoadAndPlayFrom). The
// refiller below appends another batch whenever fewer than endlessLowWater
// tracks are left after the cursor, so playback never runs out and the next
// track is always there for the preloader to arm. It runs in the engine, off
// every audio path, so it works with the window hidden and for every
// controller (web UI, phone remote, tokens).
//
// A client that shows the queue can also ask for the next batch before the
// queue is low (POST /api/queue/more, endlessMore): a list scrolled to its
// end then keeps growing. That request runs the same step under the same
// lock, gap and back-off; it only replaces the low-water test with a cap on
// how many tracks may be waiting (endlessMaxAhead).
//
// Rules:
//   - queue.Set clears the source, so anything that replaces or clears the
//     queue (album, playlist, single track, explicit list, PUT/DELETE
//     /api/queue, logout, an account switch) ends the refills.
//   - Tracks already in the queue, and tracks recently trimmed from it, are
//     skipped. After endlessStaleAfter batches in a row with nothing new the
//     memory is dropped and only the playing and upcoming rows are excluded,
//     so a small catalogue repeats instead of stopping.
//   - repeat: all never gets to wrap, because the list never reaches its end;
//     repeat: one replays the track and needs no refill until it is turned
//     off. Under shuffle the new tracks join the unplayed part of the cycle.
//   - Rows added by the user stay where they are; batches go to the end.
//   - Tracks, artists and genres on the listener's "not for me" list are
//     dropped from every batch before it is appended (webapp_blocklist.go).
//     A batch that is dropped whole counts as one that brought nothing new.
//   - Failures back off (5 s doubling to 2 min) and are retried only while
//     the queue is still low. Nothing is fetched while logged out or while
//     playback is routed to a Connect device.
//   - The refiller's memory is not saved. A queue restored after a restart
//     (webapp_resume.go) keeps its source and is a new generation here: its
//     rows are excluded from the first batch like any queued row.

import (
	"errors"
	"sync"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

const (
	// endlessLowWater: refill while fewer tracks than this are left to play.
	// At 10 a queue on screen always shows a screenful of upcoming tracks, so
	// it does not look like a list about to end, and a failing source has
	// about half an hour of retries before playback would run out.
	endlessLowWater = 10
	// endlessMaxAhead: a requested refill (endlessMore) is refused while this
	// many tracks or more are waiting. With the trim below it bounds the queue
	// whatever a client asks for, and leaves room for played rows.
	endlessMaxAhead = 300
	// Queue growth cap: above endlessMaxQueue rows, already-played rows are
	// dropped (oldest first) down to endlessTrimTo.
	endlessMaxQueue = 600
	endlessTrimTo   = 400
	endlessSeenMax  = 2000 // remembered ids of tracks that were in the queue
	// endlessStaleAfter batches in a row without a new track relax the dedupe.
	endlessStaleAfter = 3
	endlessMinGap     = 2 * time.Second // between two fetches, also after a success
	endlessRetryMin   = 5 * time.Second
	endlessRetryMax   = 2 * time.Minute
)

// endlessFetch asks the source for another batch. seed, when set, is the id
// of the last queued track: a track mix is deterministic for its seed, so it
// continues from where the queue ends. A variable so tests need no network.
var endlessFetch = func(c *deezer.Client, src queue.Source, seed string) ([]deezer.Track, error) {
	switch src.Kind {
	case queue.SourceFlow:
		return c.Flow()
	case queue.SourceMixArtist:
		if seed == "" {
			return c.ArtistMix(src.ID)
		}
		return c.TrackMix(seed)
	case queue.SourceMixTrack:
		if seed == "" {
			seed = src.ID
		}
		return c.TrackMix(seed)
	case queue.SourceFlowLanes:
		return lanesNext(c, src.ID) // webapp_flowlanes.go
	}
	return nil, nil
}

// endlessNow is the refiller's clock (tests replace it).
var endlessNow = time.Now

// endlessState is the refiller's memory for one queue generation.
type endlessState struct {
	gen     uint64
	fails   int // fetches in a row that failed or brought nothing new
	stale   int // of those, the ones that brought nothing new
	retryAt time.Time
	seen    map[string]struct{}
	order   []string // seen, oldest first
}

func (s *endlessState) remember(ids []string) {
	if s.seen == nil {
		s.seen = map[string]struct{}{}
	}
	for _, id := range ids {
		if _, ok := s.seen[id]; ok || id == "" {
			continue
		}
		s.seen[id] = struct{}{}
		s.order = append(s.order, id)
	}
	if over := len(s.order) - endlessSeenMax; over > 0 {
		for _, id := range s.order[:over] {
			delete(s.seen, id)
		}
		s.order = append([]string(nil), s.order[over:]...)
	}
}

var (
	// endlessMu serialises every refill and guards endless. It is held across the fetch; nothing on
	// the audio or request path takes it.
	endlessMu sync.Mutex
	endless   endlessState

	endlessKick = make(chan struct{}, 1)
	endlessOnce sync.Once
)

// kickEndless asks the refiller to re-check the queue. Non-blocking.
func kickEndless() {
	select {
	case endlessKick <- struct{}{}:
	default:
	}
}

// startEndless starts the single refiller goroutine.
func startEndless() {
	endlessOnce.Do(func() {
		go func() {
			timer := time.NewTimer(time.Hour)
			timer.Stop()
			for {
				select {
				case <-endlessKick:
				case <-timer.C:
				}
				timer.Stop()
				if d := endlessStep(); d > 0 {
					timer.Reset(d)
				}
			}
		}()
	})
}

// clearEndlessSource makes the queue finite again. It reports whether there
// was a source to clear. Callers notify.
func clearEndlessSource() bool {
	queueMu.Lock()
	defer queueMu.Unlock()
	if !engineQ.Source().Endless() {
		return false
	}
	engineQ.SetSource(queue.Source{})
	return true
}

// endlessStep runs one refill check and returns how long to wait before the
// next one when a retry is pending (0: wait for the next engine notification).
func endlessStep() time.Duration {
	return endlessRefill(false).wait
}

// endlessMore is a refill a client asked for: the next batch now, even though
// the queue is not low. Everything else is endlessStep.
func endlessMore() webapi.QueueMoreResult {
	r := endlessRefill(true)
	// The refiller may be waiting on a deadline this call moved.
	kickEndless()
	return webapi.QueueMoreResult{Added: r.added, Reason: r.reason, RetryAfterMS: r.wait.Milliseconds()}
}

// endlessOutcome is what one refill did. reason is "" when tracks were added
// (and when an automatic check found nothing to do), else a webapi.More*
// value. wait is the time before another fetch is allowed, when one is set.
type endlessOutcome struct {
	added  int
	reason string
	wait   time.Duration
}

// endlessRefill is the one refill path. requested is false for the refiller
// (fetch only while the queue is low) and true for endlessMore (fetch unless
// endlessMaxAhead tracks are already waiting).
func endlessRefill(requested bool) endlessOutcome {
	endlessMu.Lock()
	defer endlessMu.Unlock()
	// A mix that changed mode drops the rows it handed out in the other one
	// (webapp_flowlanes.go); under endlessMu, so no refill is mid-append.
	lanesDropSwitched()

	c := curClient()
	queueMu.Lock()
	src, gen := engineQ.Source(), engineQ.Generation()
	remaining := engineQ.Remaining()
	seed := ""
	if ts := engineQ.Tracks(); len(ts) > 0 {
		seed = ts[len(ts)-1].ID
	}
	queueMu.Unlock()

	if !src.Endless() {
		return endlessOutcome{reason: webapi.MoreNotEndless}
	}
	if c == nil || routedRemote() != nil {
		return endlessOutcome{reason: webapi.MoreUnavailable}
	}
	if endless.gen != gen {
		endless = endlessState{gen: gen}
	}
	if requested {
		if remaining >= endlessMaxAhead {
			return endlessOutcome{reason: webapi.MoreFull}
		}
	} else if remaining >= endlessLowWater {
		return endlessOutcome{}
	}
	now := endlessNow()
	if now.Before(endless.retryAt) {
		return endlessOutcome{reason: webapi.MoreWait, wait: endless.retryAt.Sub(now)}
	}
	// Flow is a fresh batch per call. A track mix continues from the last
	// queued track; an artist mix does the same once it stops bringing
	// anything new.
	if src.Kind == queue.SourceFlow || (src.Kind == queue.SourceMixArtist && endless.stale == 0) {
		seed = ""
	}
	relaxed := endless.stale >= endlessStaleAfter
	ts, err := endlessFetch(c, src, seed)
	if errors.Is(err, errLanesReplaced) {
		// A mix's run was replaced mid-fetch (its mode changed): nothing was
		// wrong with the source and nothing is waited for; the new run fills
		// in on the next pass, at once.
		kickEndless()
		return endlessOutcome{reason: webapi.MoreChanged}
	}
	added := 0
	if err == nil {
		// The listener's "not for me" list (webapp_blocklist.go). A batch
		// that is blocked whole adds nothing and is handled like a batch
		// with nothing new: the same back-off, then the next fetch.
		ts = blockFilter(c, ts, "")
		// Then which recording of a song (webapp_versions.go).
		ts = versionFilter(c, ts, "")
		if relaxed {
			endless.seen, endless.order = nil, nil
		}
		fresh, ok := endlessAppend(c, gen, ts, relaxed)
		if !ok {
			// The queue was replaced or the session ended meanwhile.
			return endlessOutcome{reason: webapi.MoreChanged}
		}
		added = len(fresh)
	}
	if added > 0 {
		endless.fails, endless.stale = 0, 0
		endless.retryAt = now.Add(endlessMinGap)
		return endlessOutcome{added: added, wait: endlessMinGap}
	}
	reason := webapi.MoreNothingNew
	endless.fails++
	if err != nil {
		reason = webapi.MoreFailed
		if endless.fails == 1 { // once per streak; the text may quote a URL
			odlog.Warn("endless queue: %s refill failed: %s", src.Kind, webapi.Redact(err.Error()))
		}
	} else {
		endless.stale++
	}
	wait := endlessRetryMax
	if endless.fails <= 5 {
		wait = endlessRetryMin << (endless.fails - 1)
	}
	if wait > endlessRetryMax {
		wait = endlessRetryMax
	}
	endless.retryAt = now.Add(wait)
	return endlessOutcome{reason: reason, wait: wait}
}

// endlessAppend appends the tracks of a batch that are new to the queue and
// returns them. ok is false when the batch no longer belongs: the queue was
// replaced (gen), lost its source, or the session changed. gen 0 skips that
// check. relaxed excludes only the playing and upcoming
// rows instead of every row and everything remembered. Callers hold
// endlessMu.
func endlessAppend(c *deezer.Client, gen uint64, batch []deezer.Track, relaxed bool) (fresh []deezer.Track, ok bool) {
	queueMu.Lock()
	if gen != 0 && (engineQ.Generation() != gen || !engineQ.Source().Endless() || curClient() != c) {
		queueMu.Unlock()
		return nil, false
	}
	rows := engineQ.Tracks()
	from := 0
	if relaxed {
		from = max(engineQ.Index(), 0)
	}
	have := make(map[string]struct{}, len(rows)+len(batch))
	for _, t := range rows[from:] {
		have[t.ID] = struct{}{}
	}
	for _, t := range batch {
		if t.ID == "" {
			continue
		}
		if _, dup := have[t.ID]; dup {
			continue
		}
		if _, dup := endless.seen[t.ID]; dup && !relaxed {
			continue
		}
		have[t.ID] = struct{}{}
		fresh = append(fresh, t)
	}
	if len(fresh) == 0 {
		queueMu.Unlock()
		return nil, true
	}
	ids := make([]string, 0, len(rows)+len(fresh))
	for _, t := range rows {
		ids = append(ids, t.ID)
	}
	for _, t := range fresh {
		ids = append(ids, t.ID)
	}
	endless.remember(ids) // before the trim: trimmed rows must not come back soon
	wasLast := engineQ.Remaining() == 0
	engineQ.AppendUnplayed(fresh...)
	if n := engineQ.Len(); n > endlessMaxQueue {
		engineQ.DropPlayed(n - endlessTrimTo)
	}
	queueMu.Unlock()
	// The upcoming track only changes when there was none (or a repeat-all
	// wrap) before; otherwise the armed preload is still right and stays.
	if wasLast {
		clearEnginePreload()
	}
	notifyControlState()
	return fresh, true
}

// queueSource is the wire form of the queue's source.
func queueSource(s queue.Source) webapi.QueueSource {
	return webapi.QueueSource{Kind: s.Kind, ID: s.ID, Endless: s.Endless()}
}

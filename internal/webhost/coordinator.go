package webhost

import (
	"strconv"
	"sync"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/party"
)

// Playback is what the party coordinator needs from the player. The engine
// adapter in corelib implements it on the engine queue; tests use a fake.
type Playback interface {
	// EnsureNext makes t the track the queue plays right after the current
	// one, in linear order (it turns shuffle and repeat-one off if needed).
	// It must be idempotent and must not notify when nothing changed. A
	// queue whose cursor already moved onto t while t has not started yet
	// (the stream is still being resolved) counts as satisfied: inserting
	// again there would leave a duplicate behind.
	EnsureNext(t party.Track) error
	// Unqueue removes the first upcoming queue row holding trackID, if any.
	Unqueue(trackID string)
	// HasNext reports whether the queue has a track after the current one.
	HasNext() bool
	// Idle reports that nothing is playing, paused or loading.
	Idle() bool
	// Next skips to the next queue row and plays it.
	Next() error
	// AppendFlow appends a batch of Flow tracks to the queue and returns
	// their ids.
	AppendFlow() ([]string, error)
}

const (
	coordRetry   = 5 * time.Second // back-off after an engine failure
	coordMaxFlow = 512             // remembered Flow track ids
	// coordMaxFails is how many entries in a row may fail to play before the
	// coordinator stops dropping them: by then the cause is the engine (signed
	// out, offline), not the tracks, and the pool must survive it.
	coordMaxFails = 3
	// coordSubID is the id the coordinator subscribes to the party with. It is
	// its own: the subscriptions of party.HostID are shared with every host
	// event stream and the oldest is closed beyond the cap.
	coordSubID = "\x00coordinator"
)

// Coordinator makes a party drive playback while it is active:
//
//   - the party's next entry is pinned and kept as the engine queue's next
//     row, so the engine's preload and gapless transition work unchanged;
//   - when that track starts the entry is popped and the next one pinned;
//   - every track start is reported with SetNowPlaying and a fresh PlayID;
//   - with an empty pool and Rules.FlowFill the queue is topped up from Flow;
//   - a passed skip vote (party.Options.OnSkip) skips to the next row;
//   - an entry whose track cannot be played is dropped (OnFail reports it)
//     and playback moves on.
//
// It never replaces the queue: the host's own queue keeps playing whenever
// the pool is empty, and Stop leaves the queue exactly as it is, so ending the
// party simply returns it to its normal behaviour.
//
// All work happens in Sync, one pass at a time. TrackStarted, Skip and Kick
// only record the event and wake the Run loop, so they are safe to call from
// the engine's own goroutines (including from inside a Playback call).
type Coordinator struct {
	p     *party.Party
	eng   Playback
	clock func() time.Time
	logf  func(format string, args ...any)

	mu      sync.Mutex // guards the event inbox
	started []party.Track
	failed  []string
	skip    bool

	// OnFail, when set before Run, is called with an entry that is dropped
	// because its track could not be played.
	OnFail func(party.Entry)

	runMu       sync.Mutex   // serialises Sync; guards everything below
	pinned      *party.Entry // entry currently queued as the engine's next row
	flow        map[string]bool
	seq         uint64
	fails       int       // entries that failed to play in a row
	advance     bool      // a dropped entry left the cursor on a dead row: move on
	retryAt     time.Time // back-off for queueing the next entry
	flowRetryAt time.Time // back-off for the Flow fill

	kick     chan struct{}
	stop     chan struct{}
	stopOnce sync.Once
}

// NewCoordinator returns a coordinator for p. Call Run on a goroutine, or
// drive it with Sync.
func NewCoordinator(p *party.Party, eng Playback, clock func() time.Time, logf func(string, ...any)) *Coordinator {
	if clock == nil {
		clock = time.Now
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Coordinator{
		p: p, eng: eng, clock: clock, logf: logf,
		flow: map[string]bool{},
		kick: make(chan struct{}, 1), stop: make(chan struct{}),
	}
}

// Kick asks for a pass. Non-blocking and coalescing.
func (c *Coordinator) Kick() {
	select {
	case c.kick <- struct{}{}:
	default:
	}
}

// TrackStarted reports that the engine started t.
func (c *Coordinator) TrackStarted(t party.Track) {
	if t.ID == "" {
		return
	}
	c.mu.Lock()
	if len(c.started) < 64 { // the loop drains far faster than tracks start
		c.started = append(c.started, t)
	}
	c.mu.Unlock()
	c.Kick()
}

// TrackFailed reports that the engine could not start the track trackID.
func (c *Coordinator) TrackFailed(trackID string) {
	if trackID == "" {
		return
	}
	c.mu.Lock()
	if len(c.failed) < 64 {
		c.failed = append(c.failed, trackID)
	}
	c.mu.Unlock()
	c.Kick()
}

// Skip requests a skip to the next track (a passed skip vote).
func (c *Coordinator) Skip() {
	c.mu.Lock()
	c.skip = true
	c.mu.Unlock()
	c.Kick()
}

// Stop ends Run. The engine queue is left untouched.
func (c *Coordinator) Stop() { c.stopOnce.Do(func() { close(c.stop) }) }

func (c *Coordinator) stopped() bool {
	select {
	case <-c.stop:
		return true
	default:
		return false
	}
}

// Run processes events until Stop is called or the party ends.
func (c *Coordinator) Run() {
	snaps, cancel := c.p.Subscribe(coordSubID)
	defer func() { cancel() }()
	retry := time.NewTicker(coordRetry)
	defer retry.Stop()
	for {
		select {
		case <-c.stop:
			return
		case _, ok := <-snaps:
			if !ok {
				// Only the end of the party ends the coordinator. A closed
				// subscription on a live party is opened again.
				cancel()
				if c.p.Ended() {
					return
				}
				snaps, cancel = c.p.Subscribe(coordSubID)
			}
		case <-c.kick:
		case <-retry.C:
			if !c.retryPending() {
				continue
			}
		}
		c.Sync()
	}
}

func (c *Coordinator) retryPending() bool {
	c.runMu.Lock()
	defer c.runMu.Unlock()
	return !c.retryAt.IsZero() || !c.flowRetryAt.IsZero()
}

// Sync runs one pass: it reports the tracks that started, applies a pending
// skip and reconciles the engine queue with the party's next entry.
func (c *Coordinator) Sync() {
	c.runMu.Lock()
	defer c.runMu.Unlock()
	if c.stopped() || c.p.Ended() {
		return
	}
	c.mu.Lock()
	started, failed, skip := c.started, c.failed, c.skip
	c.started, c.failed, c.skip = nil, nil, false
	c.mu.Unlock()

	now := c.clock()
	for _, t := range started {
		c.report(t, now)
	}
	for _, id := range failed {
		c.drop(id)
	}
	if skip {
		if err := c.eng.Next(); err != nil {
			c.logf("party: skip: %v", err)
		}
	}
	c.reconcile(now)
}

// drop removes the queued entry whose track could not be played, so the party
// does not sit on it forever, and asks reconcile to move on. After
// coordMaxFails failures in a row entries are kept: the next successful start
// (the host pressing play once the engine is back) resumes normal service.
func (c *Coordinator) drop(trackID string) {
	if c.pinned == nil || c.pinned.Track.ID != trackID {
		return
	}
	c.fails++
	if c.fails > coordMaxFails {
		c.logf("party: %d entries in a row failed to play; keeping the pool until playback works again", c.fails-1)
		return
	}
	e := *c.pinned
	c.pinned = nil
	c.advance = true
	if c.OnFail != nil {
		c.OnFail(e)
	}
	_ = c.p.Remove(e.ID)
}

// report tells the party what just started. When it is the entry queued as
// next, the entry is popped from the pool.
func (c *Coordinator) report(t party.Track, now time.Time) {
	c.seq++
	c.fails, c.advance = 0, false
	var np *party.NowPlaying
	if c.pinned != nil && c.pinned.Track.ID == t.ID {
		// Pop only if the party still has our entry pinned: the host may have
		// removed it after it was queued, in which case PopNext would take an
		// unrelated entry.
		if cur, ok := c.p.PinNext(); ok && cur.ID == c.pinned.ID {
			if e, ok := c.p.PopNext(); ok && e.ID == c.pinned.ID {
				np = e.NowPlaying(now)
			}
		}
		c.pinned = nil
	}
	if np == nil {
		np = &party.NowPlaying{Track: t, FromFlow: c.flow[t.ID], StartedAt: now}
	}
	// Distinct per play, also when the same track plays twice in a row.
	np.PlayID = strconv.FormatInt(now.UnixNano(), 36) + "-" + strconv.FormatUint(c.seq, 10)
	c.p.SetNowPlaying(np)
}

// reconcile keeps the party's pinned entry as the engine queue's next row and
// tops the queue up from Flow when the pool is empty.
func (c *Coordinator) reconcile(now time.Time) {
	e, ok := c.p.PinNext()
	if c.pinned != nil && (!ok || e.ID != c.pinned.ID) {
		c.eng.Unqueue(c.pinned.Track.ID) // the host removed the entry we queued
		c.pinned = nil
	}
	switch {
	case ok:
		if !due(&c.retryAt, now) {
			return
		}
		fresh := c.pinned == nil
		if err := c.eng.EnsureNext(e.Track); err != nil {
			c.logf("party: could not queue the next entry: %v", err)
			c.retryAt = now.Add(coordRetry)
			return
		}
		c.pinned = &e
		// Start playback only when a new entry arrives on a silent player; a
		// later pass must not undo a deliberate stop. After a dropped entry
		// the cursor sits on a row that never started: always move on.
		advance := c.advance
		c.advance = false
		if advance || (fresh && c.eng.Idle()) {
			if err := c.eng.Next(); err != nil {
				c.logf("party: could not start the next entry: %v", err)
			}
		}
	case c.advance && c.eng.HasNext():
		c.advance = false
		if err := c.eng.Next(); err != nil {
			c.logf("party: could not move past a failed entry: %v", err)
		}
	case c.p.NeedsFlow() && !c.eng.HasNext():
		// Its own back-off: a failing Flow must not delay a proposal.
		if !due(&c.flowRetryAt, now) {
			return
		}
		ids, err := c.eng.AppendFlow()
		if err != nil || len(ids) == 0 {
			if err != nil {
				c.logf("party: flow fill: %v", err)
			}
			c.flowRetryAt = now.Add(coordRetry)
			return
		}
		if len(c.flow)+len(ids) > coordMaxFlow {
			c.flow = map[string]bool{}
		}
		for _, id := range ids {
			c.flow[id] = true
		}
		if c.eng.Idle() {
			if err := c.eng.Next(); err != nil {
				c.logf("party: could not start flow: %v", err)
			}
		}
	}
}

// due reports whether the back-off in at is over, clearing it when it is.
func due(at *time.Time, now time.Time) bool {
	if at.IsZero() {
		return true
	}
	if now.Before(*at) {
		return false
	}
	*at = time.Time{}
	return true
}

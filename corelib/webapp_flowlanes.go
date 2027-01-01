//go:build webapp

package main

// The varied Flow: saved mixes of lanes (internal/flowmix) played as one
// endless queue, source "flow_lanes" with the mix id (webapp_endless.go).
//
// Lanes:
//   - "flow": the listener's own Flow (radio.getUserRadio);
//   - "profile": the Flow of a Deezer Family profile of the same plan. It is
//     fetched by a second client signed in as that profile
//     (deezer.Client.WithProfile), one per profile, kept until the session
//     changes. The engine's own session is never switched;
//   - "seeds": radios from seed artists (smart.getSmartRadio) and tracks
//     (song.getSearchTrackMix), one seed after the other.
//
// How a refill works: the refiller calls lanesNext through endlessFetch,
// under endlessMu and its 2 s gap and back-off. The first call fetches the
// first lane and starts with a few of its tracks; the other lanes are fetched
// in the background, a few at a time, lanesStartGap apart. While they warm
// up, every call hands out at most flowmix.MaxRun tracks and does not fetch
// a lane that still has tracks waiting: the queue must not fill up from the
// first lanes before the others arrive, since rows already queued stay and
// the next refill only comes when fewer than endlessLowWater are left. Every
// later call fetches one lane, the one with the least waiting for its weight
// (a lane whose last fetches added nothing rests, see flowmix.Mixer). Each batch goes through the "not
// for me" list and the versions preference before it waits in the lane.
// Then up to lanesBatch tracks are interleaved by weight (flowmix.Mixer):
// at most 3 in a row from one lane, at most one track per artist in any 10.
// Every track carries its lane's label (deezer.Track.Lane) for the "from"
// line of the queue.
//
// A lane that fails is set aside for lanesLaneRetry (it does not hold the
// others back). Every fetch result is logged per lane (rate-limited, see
// lanesLogLocked) and kept for GET /api/mixes (Mixes.Playing). Tracks of a mix saved with learn off carry
// deezer.Track.NoLearn. Nothing holds lanesMu while Deezer is asked. Mixes are per Deezer user: <config dir>/flowmixes-<id>.json.

import (
	"errors"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/flowmix"
	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

var _ webapi.FlowMixes = (*webEngine)(nil)

const (
	// lanesBatch: tracks handed to the queue per refill.
	lanesBatch = 12
	// lanesLaneRetry: a lane whose fetch failed is not asked again before.
	lanesLaneRetry = time.Minute
	// lanesStaleAfter refills in a row with nothing to hand out make the
	// mixer forget what it handed out, so a small catalogue repeats.
	lanesStaleAfter = 3
	// lanesStartParallel: background fetches of a starting mix in flight at once.
	lanesStartParallel = 4
	// lanesLogEvery: a lane's fetch result is logged again after this long
	// even when it did not change.
	lanesLogEvery = 10 * time.Minute
)

var (
	mixMu     sync.Mutex
	mixStores = map[string]*flowmix.Store{} // by file path (or dir, in memory)

	// mixUserID names the owner of a store. A variable for tests.
	mixUserID = func(c *deezer.Client) string { return c.UserID() }

	// laneFetch fetches one batch of a lane. step counts the lane's fetches
	// (a seeds lane uses its seeds round-robin). A variable so tests need no
	// network.
	laneFetch = func(c *deezer.Client, l flowmix.Lane, step int) ([]deezer.Track, error) {
		switch l.Kind {
		case flowmix.KindFlow:
			return c.Flow()
		case flowmix.KindProfile:
			pc, err := laneProfileClient(c, l.ProfileID)
			if err != nil {
				return nil, err
			}
			return pc.Flow()
		case flowmix.KindSeeds:
			artist, id := seedAt(l, step)
			if id == "" {
				return nil, nil
			}
			if artist {
				return c.ArtistMix(id)
			}
			return c.TrackMix(id)
		}
		return nil, nil
	}

	// lanesProfiles lists the session's Family profiles. A variable for tests.
	lanesProfiles = func(c *deezer.Client) []deezer.Profile { return c.Profiles() }

	lanesNow = time.Now
	// lanesSleep paces the background fetches of a starting mix (tests).
	lanesSleep = time.Sleep
	// lanesStartGap separates the starts of the background fetches.
	lanesStartGap = 500 * time.Millisecond

	lanesMu sync.Mutex
	lanes   lanesRun
	// lanesGen numbers the runs, never reused (guarded by lanesMu).
	lanesGen uint64

	profileMu      sync.Mutex
	profileOwner   *deezer.Client
	profileClients = map[string]*deezer.Client{}
)

// lanesRun is the state of the mix the queue plays.
type lanesRun struct {
	gen      uint64 // changes with every reset: a fetch of an older run is dropped
	c        *deezer.Client
	mixID    string
	storeVer uint64
	mix      flowmix.Mix
	mixer    *flowmix.Mixer
	steps    map[string]int       // lane id -> fetches so far
	downTill map[string]time.Time // lane id -> set aside until
	pending  map[string]bool      // lane id -> a fetch is in flight
	stale    int
	status   map[string]laneStatus    // lane id -> its last fetch
	logged   map[string]laneStatus    // lane id -> the last result logged
	relax    map[string]flowmix.Relax // lane id -> its relaxation (docs/flow-modes.md)
}

// laneStatus is the result of a lane's last fetch.
type laneStatus struct {
	state   string // webapi.LaneOK, LaneEmpty, LaneFiltered, LaneRepeats or LaneFailed
	fetched int    // tracks the source returned
	kept    int    // of those, left by the "not for me" and versions filters
	added   int    // of those, new to the mix
	err     string
	at      time.Time
}

// mixStore returns the mixes of the client's user, loading them on first use.
func mixStore(c *deezer.Client) *flowmix.Store {
	dir, _ := config.Dir()
	path, key := "", dir+"|memory"
	if name, ok := flowmix.FileName(mixUserID(c)); ok && dir != "" {
		path = filepath.Join(dir, name)
		key = path
	}
	mixMu.Lock()
	defer mixMu.Unlock()
	if st := mixStores[key]; st != nil {
		return st
	}
	st, err := flowmix.Open(path)
	if err != nil {
		odlog.Warn("flow mixes: could not read %s: %v", filepath.Base(path), err)
	}
	mixStores[key] = st
	return st
}

// mixesVersion is PlayerState.MixesVersion: 0 while logged out.
func mixesVersion() uint64 {
	c := curClient()
	if c == nil {
		return 0
	}
	return mixStore(c).Version()
}

// mixNoLearn reports whether the saved mix with that id has learn off.
func mixNoLearn(id string) bool {
	c := curClient()
	if c == nil {
		return false
	}
	m, ok := mixStore(c).Get(id)
	return ok && !m.Learn
}

// seedAt is the seed of a seeds lane for one fetch: artists and tracks
// alternate, each list in its order.
func seedAt(l flowmix.Lane, step int) (artist bool, id string) {
	n := len(l.Artists) + len(l.Tracks)
	if n == 0 {
		return false, ""
	}
	i := step % n
	// Interleave: a0 t0 a1 t1 ..., then the rest of the longer list.
	a, t := len(l.Artists), len(l.Tracks)
	short := min(a, t)
	if i < 2*short {
		if i%2 == 0 {
			return true, l.Artists[i/2].ID
		}
		return false, l.Tracks[i/2].ID
	}
	i -= short
	if a > t {
		return true, l.Artists[i].ID
	}
	return false, l.Tracks[i].ID
}

// laneProfileClient returns the client that acts as a Family profile,
// signing it in on first use. The sign-in runs without profileMu held; two
// callers racing for the same profile keep the first client stored.
func laneProfileClient(c *deezer.Client, profileID string) (*deezer.Client, error) {
	if profileID == c.UserID() {
		return c, nil
	}
	profileMu.Lock()
	if profileOwner != c {
		profileOwner, profileClients = c, map[string]*deezer.Client{}
	}
	pc := profileClients[profileID]
	profileMu.Unlock()
	if pc != nil {
		return pc, nil
	}
	pc, err := c.WithProfile(profileID)
	if err != nil {
		return nil, err
	}
	if err := pc.Login(); err != nil {
		return nil, err
	}
	profileMu.Lock()
	defer profileMu.Unlock()
	if profileOwner != c {
		return pc, nil // the session changed meanwhile: use it once, keep nothing
	}
	if known := profileClients[profileID]; known != nil {
		return known, nil
	}
	profileClients[profileID] = pc
	return pc, nil
}

// lanesForget drops the playing mix's state and the profile clients: the
// session ended or changed (resetPlayback, Logout).
func lanesForget() {
	lanesMu.Lock()
	lanesGen++
	lanes = lanesRun{gen: lanesGen}
	lanesMu.Unlock()
	profileMu.Lock()
	profileOwner, profileClients = nil, map[string]*deezer.Client{}
	profileMu.Unlock()
}

// laneProfilesCheck refuses profile lanes that are not profiles of this
// session, or that are hidden: by the listener, or by a built-in default not
// stored yet (flowmix.DefaultStyles).
func laneProfilesCheck(c *deezer.Client, st *flowmix.Store, m flowmix.Mix) error {
	known := map[string]bool{}
	for _, p := range lanesProfiles(c) {
		known[p.ID] = true
	}
	hidden := map[string]bool{}
	for _, p := range st.Profiles() {
		hidden[p.ID] = p.Hidden
	}
	_, styles := mixStyles(c, st)
	for _, p := range styles {
		hidden[p.ID] = hidden[p.ID] || p.Hidden
	}
	for _, l := range m.Lanes {
		if l.Kind != flowmix.KindProfile {
			continue
		}
		if !known[l.ProfileID] && l.ProfileID != c.UserID() {
			return webapi.BadRequestf("%s is not a profile of this account", l.Label)
		}
		if hidden[l.ProfileID] {
			return webapi.BadRequestf("the profile of %s is hidden", l.Label)
		}
	}
	return nil
}

// lanesStart resets the lanes for a mix about to play. It fetches nothing.
func lanesStart(c *deezer.Client, mixID string) error {
	lanesMu.Lock()
	err := lanesResetLocked(c, mixID)
	m := lanes.mix
	lanesMu.Unlock()
	if err == nil {
		tasteWarm(c, m) // in the background: the first refill does not wait
	}
	return err
}

func lanesResetLocked(c *deezer.Client, mixID string) error {
	lanesGen++
	gen := lanesGen
	lanes = lanesRun{gen: gen}
	st := mixStore(c)
	m, ok := st.Get(mixID)
	if !ok {
		return &webapi.StatusError{Code: http.StatusNotFound, Err: errors.New("no such mix")}
	}
	if err := laneProfilesCheck(c, st, m); err != nil {
		return err
	}
	lanes = lanesRun{
		gen: gen, c: c, mixID: mixID, storeVer: st.Version(), mix: m,
		mixer:    flowmix.NewMixer(laneWeights(m)),
		steps:    map[string]int{},
		downTill: map[string]time.Time{},
		pending:  map[string]bool{},
		status:   map[string]laneStatus{},
		logged:   map[string]laneStatus{},
		relax:    map[string]flowmix.Relax{},
	}
	return nil
}

func laneWeights(m flowmix.Mix) []int {
	w := make([]int, len(m.Lanes))
	for i, l := range m.Lanes {
		w[i] = l.EffectiveWeight()
	}
	return w
}

// sameLanes: the two mixes have the same lanes in the same order (weights,
// labels and seeds may differ).
func sameLanes(a, b flowmix.Mix) bool {
	if len(a.Lanes) != len(b.Lanes) {
		return false
	}
	for i := range a.Lanes {
		if a.Lanes[i].ID != b.Lanes[i].ID || a.Lanes[i].Kind != b.Lanes[i].Kind || a.Lanes[i].ProfileID != b.Lanes[i].ProfileID {
			return false
		}
	}
	return true
}

// laneJob is one lane fetch planned under lanesMu and run without it
// (laneJob.run, webapp_flowtaste.go).
type laneJob struct {
	lane flowmix.Lane
	step int
	mode flowmix.Mode
	// level is the lane's relaxation level (flowmix.NextLevel); fresh: the
	// lane's first fetch of the run, whose level the run decides.
	level   int
	fresh   bool
	fetched int
	ts      []deezer.Track
	err     error
}

// lanesApplyLocked feeds a finished job to its lane (found by id: the mix
// may have been edited meanwhile). Callers hold lanesMu.
func lanesApplyLocked(j *laneJob, now time.Time) {
	delete(lanes.pending, j.lane.ID)
	if j.mode != lanes.mix.EffectiveMode() {
		return // chosen for the other mode (the run was synced meanwhile)
	}
	at := -1
	for i, l := range lanes.mix.Lanes {
		if l.ID == j.lane.ID {
			at = i
		}
	}
	if at < 0 {
		return
	}
	label := lanes.mix.Lanes[at].Label
	if j.err != nil {
		lanes.downTill[j.lane.ID] = now.Add(lanesLaneRetry)
		lanesLogLocked(j.lane.ID, label, at, laneStatus{state: webapi.LaneFailed, err: webapi.Redact(j.err.Error()), at: now})
		return
	}
	for k := range j.ts {
		j.ts[k].Lane = label
	}
	added := lanes.mixer.Feed(at, j.ts)
	r := lanes.relax[j.lane.ID]
	r.Level = j.level // a fresh lane's level is the job's to decide
	lanes.relax[j.lane.ID] = r.Next(added)
	st := laneStatus{state: webapi.LaneOK, fetched: j.fetched, kept: len(j.ts), added: added, at: now}
	switch {
	case j.fetched == 0:
		st.state = webapi.LaneEmpty
	case len(j.ts) == 0:
		st.state = webapi.LaneFiltered
	case added == 0:
		st.state = webapi.LaneRepeats
	}
	lanesLogLocked(j.lane.ID, label, at, st)
}

// lanesLogLocked records a lane's fetch result and logs it: the first
// result, a change of state, and then again every lanesLogEvery. Callers
// hold lanesMu.
func lanesLogLocked(id, label string, lane int, st laneStatus) {
	if lanes.status == nil {
		lanes.status, lanes.logged = map[string]laneStatus{}, map[string]laneStatus{}
	}
	lanes.status[id] = st
	if last, ok := lanes.logged[id]; ok && last.state == st.state && st.at.Sub(last.at) < lanesLogEvery {
		return
	}
	lanes.logged[id] = st
	if st.state == webapi.LaneFailed {
		odlog.Warn("flow mix: lane %q failed: %s", label, st.err)
		return
	}
	odlog.Info("flow mix: lane %q %s: fetched %d, kept %d, new %d, waiting %d",
		label, st.state, st.fetched, st.kept, st.added, lanes.mixer.Buffered(lane))
}

// lanesSyncLocked brings the run in line with the store: a restored queue,
// a changed session, an edited mix. Callers hold lanesMu.
func lanesSyncLocked(c *deezer.Client, mixID string) error {
	if lanes.c != c || lanes.mixID != mixID || lanes.mixer == nil {
		return lanesResetLocked(c, mixID)
	}
	st := mixStore(c)
	if st.Version() == lanes.storeVer {
		return nil
	}
	m, ok := st.Get(mixID)
	if !ok {
		return &webapi.StatusError{Code: http.StatusNotFound, Err: errors.New("no such mix")}
	}
	if err := laneProfilesCheck(c, st, m); err != nil {
		return err
	}
	if m.EffectiveMode() != lanes.mix.EffectiveMode() {
		// Another mode starts the run over: what the lanes hold, and every
		// fetch in flight (a new generation drops their results, here and in
		// lanesNext), was chosen for the other one.
		lanesGen++
		lanes.gen = lanesGen
		lanes.pending = map[string]bool{}
		lanes.mixer = flowmix.NewMixer(laneWeights(m))
		lanes.relax = map[string]flowmix.Relax{}
		lanes.stale = 0
	} else if !sameLanes(lanes.mix, m) {
		lanes.mixer = flowmix.NewMixer(laneWeights(m))
	} else {
		lanes.mixer.SetWeights(laneWeights(m))
	}
	lanes.mix, lanes.storeVer = m, st.Version()
	return nil
}

// lanesNext is endlessFetch for a varied Flow: it fetches what the lanes
// need and returns the next interleaved tracks. An edit of the mix applies
// from the next call on.
//
// The first call of a run fetches the first lane only and hands out a few of
// its tracks, so playback starts after one fetch; the other lanes are
// fetched in the background, lanesStartGap apart, and the refills after that
// interleave them. Every later call fetches the hungriest lane. No lock is
// held while Deezer is asked.
func lanesNext(c *deezer.Client, mixID string) ([]deezer.Track, error) {
	lanesMu.Lock()
	if err := lanesSyncLocked(c, mixID); err != nil {
		lanesMu.Unlock()
		return nil, err
	}
	now := lanesNow()
	mx := lanes.mixer
	for i, l := range lanes.mix.Lanes {
		mx.SetDown(i, now.Before(lanes.downTill[l.ID]) || lanes.pending[l.ID])
	}
	start := len(lanes.pending) == 0
	// warming: lanes of the starting mix are still on their first fetch.
	warming := false
	for i, l := range lanes.mix.Lanes {
		if mx.Fed(i) {
			start = false
		} else if lanes.pending[l.ID] {
			warming = true
		}
	}
	if lanes.relax == nil {
		lanes.relax = map[string]flowmix.Relax{}
	}
	plan := func(i int) *laneJob {
		l := lanes.mix.Lanes[i]
		step := lanes.steps[l.ID]
		lanes.steps[l.ID] = step + 1
		lanes.pending[l.ID] = true
		r, known := lanes.relax[l.ID]
		return &laneJob{lane: l, step: step, mode: lanes.mix.EffectiveMode(), level: r.Level, fresh: !known}
	}
	var now1 *laneJob
	var later []*laneJob
	if start {
		for i, l := range lanes.mix.Lanes {
			if now.Before(lanes.downTill[l.ID]) {
				continue
			}
			if now1 == nil {
				now1 = plan(i)
			} else {
				later = append(later, plan(i))
			}
		}
	} else if i := mx.Hungriest(); i >= 0 && !(warming && mx.Buffered(i) > 0) {
		// While the others warm up, a lane with tracks waiting is not
		// fetched again: it would only grow its lead.
		now1 = plan(i)
	}
	gen := lanes.gen
	lanesMu.Unlock()

	if now1 != nil {
		now1.run(c)
	}

	lanesMu.Lock()
	defer lanesMu.Unlock()
	if lanes.gen != gen {
		// Replaced meanwhile (a mode switch, another mix, a logout): what was
		// fetched belongs to the old run. Not an empty fetch: no back-off.
		return nil, errLanesReplaced
	}
	if now1 != nil {
		lanesApplyLocked(now1, lanesNow())
	}
	if len(later) > 0 {
		go lanesBackground(c, gen, later)
	}
	n := lanesBatch
	if start || warming {
		// A few tracks keep playback going; full batches wait for the other
		// lanes, so the queue does not fill up from the first ones.
		n = flowmix.MaxRun
	}
	picks := lanes.mixer.Take(n)
	if len(picks) == 0 {
		if now1 != nil && now1.err != nil {
			return nil, now1.err
		}
		if lanes.stale++; lanes.stale >= lanesStaleAfter {
			lanes.mixer.Forget()
			lanes.stale = 0
			// Nothing left to hand out: every lane relaxes all the way.
			for _, l := range lanes.mix.Lanes {
				lanes.relax[l.ID] = flowmix.Relax{Level: flowmix.MaxLevel}
			}
		}
		return nil, nil
	}
	lanes.stale = 0
	out := make([]deezer.Track, len(picks))
	for k, p := range picks {
		out[k] = p.Track
		// A mix that does not learn stays so for its rows, even if it is
		// edited or deleted before they play (webapp_private.go).
		out[k].NoLearn = !lanes.mix.Learn
	}
	return out, nil
}

// lanesBackground fetches the other lanes of a starting mix: their starts
// lanesStartGap apart, at most lanesStartParallel in flight, so one slow lane
// (a profile signing in) does not hold back the ones after it. Each result
// asks the refiller to look again.
func lanesBackground(c *deezer.Client, gen uint64, jobs []*laneJob) {
	sem := make(chan struct{}, lanesStartParallel)
	var wg sync.WaitGroup
	for _, j := range jobs {
		lanesSleep(lanesStartGap)
		sem <- struct{}{}
		lanesMu.Lock()
		stale := lanes.gen != gen
		lanesMu.Unlock()
		if stale {
			<-sem
			break
		}
		wg.Add(1)
		go func(j *laneJob) {
			defer wg.Done()
			j.run(c)
			<-sem
			lanesMu.Lock()
			applied := lanes.gen == gen
			if applied {
				lanesApplyLocked(j, lanesNow())
			}
			lanesMu.Unlock()
			if applied {
				kickEndless()
			}
		}(j)
	}
	wg.Wait()
}

// lanesPlaying is Mixes.Playing: the state of each lane of the mix the queue
// plays; nil when it plays none or the mix's run has not started.
func lanesPlaying() *webapi.MixPlaying {
	queueMu.Lock()
	src := engineQ.Source()
	queueMu.Unlock()
	if src.Kind != queue.SourceFlowLanes {
		return nil
	}
	lanesMu.Lock()
	defer lanesMu.Unlock()
	if lanes.mixID != src.ID || lanes.mixer == nil {
		return nil
	}
	out := &webapi.MixPlaying{
		MixID: lanes.mixID, Mode: string(lanes.mix.EffectiveMode()),
		Lanes: make([]webapi.MixLaneStatus, len(lanes.mix.Lanes)),
	}
	for i, l := range lanes.mix.Lanes {
		w := webapi.MixLaneStatus{
			ID: l.ID, Label: l.Label, State: webapi.LaneIdle, Waiting: lanes.mixer.Buffered(i), Relax: lanes.relax[l.ID].Level,
		}
		if st, ok := lanes.status[l.ID]; ok {
			w.State, w.Fetched, w.Kept, w.Added, w.Error = st.state, st.fetched, st.kept, st.added, st.err
			w.At = st.at.UTC().Format(time.RFC3339)
		}
		if lanes.pending[l.ID] {
			w.State = webapi.LaneLoading
		}
		out.Lanes[i] = w
	}
	return out
}

// ---- webapi.FlowMixes ----

func mixToWire(m flowmix.Mix) webapi.Mix {
	w := webapi.Mix{ID: m.ID, Name: m.Name, Learn: m.Learn, Mode: string(m.EffectiveMode()), Lanes: lanesToWire(m.Lanes)}
	if !m.CreatedAt.IsZero() {
		w.CreatedAt = m.CreatedAt.UTC().Format(time.RFC3339)
	}
	if !m.UpdatedAt.IsZero() {
		w.UpdatedAt = m.UpdatedAt.UTC().Format(time.RFC3339)
	}
	return w
}

func lanesToWire(ls []flowmix.Lane) []webapi.MixLane {
	out := make([]webapi.MixLane, len(ls))
	for i, l := range ls {
		out[i] = webapi.MixLane{
			ID: l.ID, Kind: string(l.Kind), Label: l.Label, ProfileID: l.ProfileID,
			Artists: seedsToWire(l.Artists), Tracks: seedsToWire(l.Tracks), Weight: l.Weight,
		}
	}
	return out
}

func seedsToWire(in []flowmix.Seed) []webapi.MixSeed {
	if len(in) == 0 {
		return nil
	}
	out := make([]webapi.MixSeed, len(in))
	for i, s := range in {
		out[i] = webapi.MixSeed{ID: s.ID, Name: s.Name}
	}
	return out
}

func mixFromWire(w webapi.Mix) flowmix.Mix {
	m := flowmix.Mix{Name: w.Name, Learn: w.Learn, Mode: flowmix.Mode(w.Mode), Lanes: make([]flowmix.Lane, len(w.Lanes))}
	for i, l := range w.Lanes {
		m.Lanes[i] = flowmix.Lane{
			ID: l.ID, Kind: flowmix.LaneKind(l.Kind), Label: l.Label, ProfileID: l.ProfileID,
			Artists: seedsFromWire(l.Artists), Tracks: seedsFromWire(l.Tracks), Weight: l.Weight,
		}
	}
	return m
}

func seedsFromWire(in []webapi.MixSeed) []flowmix.Seed {
	if len(in) == 0 {
		return nil
	}
	out := make([]flowmix.Seed, len(in))
	for i, s := range in {
		out[i] = flowmix.Seed{ID: s.ID, Name: s.Name}
	}
	return out
}

// mixErr maps a store error to an answer.
func mixErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, flowmix.ErrInvalid):
		return webapi.BadRequest(err)
	case errors.Is(err, flowmix.ErrNotFound):
		return &webapi.StatusError{Code: http.StatusNotFound, Err: err}
	case errors.Is(err, flowmix.ErrFull):
		return &webapi.StatusError{Code: http.StatusConflict, Err: err}
	}
	return err
}

// mixStyles resolves the profile styles of the session.
func mixStyles(c *deezer.Client, st *flowmix.Store) ([]deezer.Profile, []flowmix.ProfileStyle) {
	profiles := lanesProfiles(c)
	refs := make([]flowmix.ProfileRef, len(profiles))
	for i, p := range profiles {
		refs[i] = flowmix.ProfileRef{ID: p.ID, Name: p.Name, Self: p.Current || p.ID == c.UserID()}
	}
	return profiles, st.Resolve(refs)
}

// Mixes answers GET /api/mixes.
func (e *webEngine) Mixes() (webapi.Mixes, error) {
	c, err := session()
	if err != nil {
		return webapi.Mixes{}, err
	}
	st := mixStore(c)
	profiles, styles := mixStyles(c, st)
	pics := map[string]deezer.Profile{}
	for _, p := range profiles {
		pics[p.ID] = p
	}
	out := webapi.Mixes{Mixes: []webapi.Mix{}, Profiles: []webapi.MixProfile{}}
	for _, s := range styles {
		p := pics[s.ID]
		out.Profiles = append(out.Profiles, webapi.MixProfile{
			ID: s.ID, Name: p.Name, Picture: p.Picture, Label: s.Label, Hidden: s.Hidden,
		})
	}
	for _, m := range st.List() {
		out.Mixes = append(out.Mixes, mixToWire(m))
	}
	if len(out.Mixes) == 0 {
		if m, ok := flowmix.Suggestion(styles); ok {
			w := mixToWire(m)
			out.Suggestion = &w
		}
	}
	if imp := st.Import(); imp != nil {
		out.Import = &webapi.MixImport{
			Source: imp.Source, At: imp.At.UTC().Format(time.RFC3339), Lanes: lanesToWire(imp.Lanes),
			Artists: imp.Artists, Tracks: imp.Tracks, Unmatched: imp.Unmatched,
		}
	}
	out.Version = st.Version()
	out.Playing = lanesPlaying()
	return out, nil
}

// MixCreate answers POST /api/mixes.
func (e *webEngine) MixCreate(w webapi.Mix) (webapi.Mix, error) {
	c, err := session()
	if err != nil {
		return webapi.Mix{}, err
	}
	st := mixStore(c)
	m := mixFromWire(w)
	if err := flowmix.Validate(&m); err != nil {
		return webapi.Mix{}, mixErr(err)
	}
	if err := laneProfilesCheck(c, st, m); err != nil {
		return webapi.Mix{}, err
	}
	saved, err := st.Create(m)
	if err != nil {
		return webapi.Mix{}, mixErr(err)
	}
	tasteWarm(c, saved)
	notifyWebState()
	return mixToWire(saved), nil
}

// MixUpdate answers PUT /api/mixes/{id}. A mix that plays takes the change
// from its next refill.
func (e *webEngine) MixUpdate(id string, w webapi.Mix) (webapi.Mix, error) {
	c, err := session()
	if err != nil {
		return webapi.Mix{}, err
	}
	st := mixStore(c)
	m := mixFromWire(w)
	before, _ := st.Get(id)
	if w.Mode == "" {
		// A client that does not know modes (an older app, an integration)
		// keeps the mix's mode: an edit must not flip a Comfy mix.
		m.Mode = before.Mode
	}
	if err := flowmix.Validate(&m); err != nil {
		return webapi.Mix{}, mixErr(err)
	}
	if err := laneProfilesCheck(c, st, m); err != nil {
		return webapi.Mix{}, err
	}
	saved, err := st.Update(id, m)
	if err != nil {
		return webapi.Mix{}, mixErr(err)
	}
	if before.EffectiveMode() != saved.EffectiveMode() {
		odlog.Info("flow mix: %q now plays %s", saved.Name, saved.EffectiveMode())
		tasteWarm(c, saved)
		lanesModeSwitched(c, id)
	}
	notifyWebState()
	return mixToWire(saved), nil
}

// MixSetMode answers PUT /api/mixes/{id}/mode: the mode and nothing else, so
// the caller needs no copy of the lanes. A mix that plays takes it like a
// mode changed by MixUpdate.
func (e *webEngine) MixSetMode(id, mode string) (webapi.Mix, error) {
	c, err := session()
	if err != nil {
		return webapi.Mix{}, err
	}
	saved, before, err := mixStore(c).SetMode(id, flowmix.Mode(mode))
	if err != nil {
		return webapi.Mix{}, mixErr(err)
	}
	if before != saved.EffectiveMode() {
		odlog.Info("flow mix: %q now plays %s", saved.Name, saved.EffectiveMode())
		tasteWarm(c, saved)
		lanesModeSwitched(c, id)
		notifyWebState()
	}
	return mixToWire(saved), nil
}

// errLanesReplaced: the run was replaced while a refill fetched for it (a
// mode switch, another mix, a logout). The refiller reports "changed" and
// tries again at once (webapp_endless.go); a start sees an empty batch.
var errLanesReplaced = errors.New("the mix's run was replaced")

var (
	// lanesSwitchMu guards lanesSwitched: the mixes whose mode changed and
	// whose upcoming rows the refiller has still to drop.
	lanesSwitchMu sync.Mutex
	lanesSwitched = map[string]bool{}
)

// lanesModeSwitched follows a change of a mix's mode. If its run is the
// current one, the run starts over at once (a new generation: fetches in
// flight for the old mode are dropped, and a refill waiting on one returns
// nothing). Its upcoming queue rows are dropped by the refiller
// (lanesDropSwitched), under endlessMu: a refill of the old mode that is
// already appending finishes first, and its rows go too. Nothing here waits
// for a fetch or for the refiller.
func lanesModeSwitched(c *deezer.Client, mixID string) {
	lanesMu.Lock()
	if lanes.c == c && lanes.mixID == mixID && lanes.mixer != nil {
		if err := lanesSyncLocked(c, mixID); err != nil {
			odlog.Debug("flow mix: mode switch: %v", err)
		}
	}
	lanesMu.Unlock()
	lanesSwitchMu.Lock()
	lanesSwitched[mixID] = true
	lanesSwitchMu.Unlock()
	kickEndless()
}

// lanesDropSwitched runs at the start of every refill, under endlessMu: when
// the queue plays a mix whose mode changed, it takes out the upcoming rows
// that mix handed out. The row the queue goes to next stays (it may be
// preloaded already; under shuffle nothing is), and so do rows the listener
// added. Nothing happens while playback is on another device (the flag waits).
func lanesDropSwitched() (removed int) {
	lanesSwitchMu.Lock()
	if len(lanesSwitched) == 0 {
		lanesSwitchMu.Unlock()
		return 0
	}
	lanesSwitchMu.Unlock()
	if routedRemote() != nil {
		return 0
	}
	queueMu.Lock()
	src := engineQ.Source()
	lanesSwitchMu.Lock()
	switched := src.Kind == queue.SourceFlowLanes && lanesSwitched[src.ID]
	lanesSwitched = map[string]bool{} // another mix's switch has nothing left to drop
	lanesSwitchMu.Unlock()
	if switched {
		keep := ""
		if next, ok := engineQ.PeekNext(); ok {
			keep = next.ID
		}
		for i := engineQ.Len() - 1; i > engineQ.Index() && i >= 0; i-- {
			if t := engineQ.Tracks()[i]; t.Lane != "" && t.ID != keep && engineQ.Remove(i) {
				removed++
			}
		}
	}
	queueMu.Unlock()
	if removed > 0 {
		notifyControlState()
	}
	return removed
}

// MixDelete answers DELETE /api/mixes/{id}. A queue playing the mix keeps
// its tracks and becomes finite.
func (e *webEngine) MixDelete(id string) error {
	c, err := session()
	if err != nil {
		return err
	}
	if err := mixStore(c).Delete(id); err != nil {
		return mixErr(err)
	}
	queueMu.Lock()
	playing := engineQ.Source() == queue.Source{Kind: queue.SourceFlowLanes, ID: id}
	queueMu.Unlock()
	if playing {
		// Its queued rows stay, and keep their NoLearn mark.
		clearEndlessSource()
	}
	notifyWebState()
	return nil
}

// MixProfileSet answers PATCH /api/mixes/profiles/{id}.
func (e *webEngine) MixProfileSet(id string, p webapi.MixProfilePatch) (webapi.Mixes, error) {
	c, err := session()
	if err != nil {
		return webapi.Mixes{}, err
	}
	st := mixStore(c)
	_, styles := mixStyles(c, st)
	var cur *flowmix.ProfileStyle
	for i := range styles {
		if styles[i].ID == id {
			cur = &styles[i]
		}
	}
	if cur == nil {
		return webapi.Mixes{}, &webapi.StatusError{Code: http.StatusNotFound, Err: errors.New("unknown profile")}
	}
	next := *cur
	if p.Label != nil {
		next.Label = *p.Label
	}
	if p.Hidden != nil {
		next.Hidden = *p.Hidden
	}
	if _, err := st.SetProfileStyle(next); err != nil {
		return webapi.Mixes{}, mixErr(err)
	}
	return e.Mixes()
}

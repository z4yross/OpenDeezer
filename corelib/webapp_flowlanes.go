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
// under endlessMu and its 2 s gap and back-off. The first call fetches every
// lane once, one after the other; every later call fetches one lane, the one
// with the least waiting for its weight. Each batch goes through the "not
// for me" list and the versions preference before it waits in the lane.
// Then up to lanesBatch tracks are interleaved by weight (flowmix.Mixer):
// at most 3 in a row from one lane, at most one track per artist in any 10.
// Every track carries its lane's label (deezer.Track.Lane) for the "from"
// line of the queue.
//
// A lane that fails is set aside for lanesLaneRetry (it does not hold the
// others back). Mixes are per Deezer user: <config dir>/flowmixes-<id>.json.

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

	lanesMu sync.Mutex
	lanes   lanesRun

	profileMu      sync.Mutex
	profileOwner   *deezer.Client
	profileClients = map[string]*deezer.Client{}
)

// lanesRun is the state of the mix the queue plays.
type lanesRun struct {
	c        *deezer.Client
	mixID    string
	storeVer uint64
	mix      flowmix.Mix
	mixer    *flowmix.Mixer
	steps    map[string]int       // lane id -> fetches so far
	downTill map[string]time.Time // lane id -> set aside until
	stale    int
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
// signing it in on first use.
func laneProfileClient(c *deezer.Client, profileID string) (*deezer.Client, error) {
	if profileID == c.UserID() {
		return c, nil
	}
	profileMu.Lock()
	defer profileMu.Unlock()
	if profileOwner != c {
		profileOwner, profileClients = c, map[string]*deezer.Client{}
	}
	if pc := profileClients[profileID]; pc != nil {
		return pc, nil
	}
	pc, err := c.WithProfile(profileID)
	if err != nil {
		return nil, err
	}
	if err := pc.Login(); err != nil {
		return nil, err
	}
	profileClients[profileID] = pc
	return pc, nil
}

// laneProfilesCheck refuses profile lanes that are not profiles of this
// session, or that the listener hid.
func laneProfilesCheck(c *deezer.Client, st *flowmix.Store, m flowmix.Mix) error {
	known := map[string]bool{}
	for _, p := range lanesProfiles(c) {
		known[p.ID] = true
	}
	hidden := map[string]bool{}
	for _, p := range st.Profiles() {
		hidden[p.ID] = p.Hidden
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
	defer lanesMu.Unlock()
	return lanesResetLocked(c, mixID)
}

func lanesResetLocked(c *deezer.Client, mixID string) error {
	st := mixStore(c)
	ver := st.Version()
	m, ok := st.Get(mixID)
	if !ok {
		lanes = lanesRun{}
		return &webapi.StatusError{Code: http.StatusNotFound, Err: errors.New("no such mix")}
	}
	if err := laneProfilesCheck(c, st, m); err != nil {
		lanes = lanesRun{}
		return err
	}
	lanes = lanesRun{
		c: c, mixID: mixID, storeVer: ver, mix: m,
		mixer:    flowmix.NewMixer(laneWeights(m)),
		steps:    map[string]int{},
		downTill: map[string]time.Time{},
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

// lanesNext is endlessFetch for a varied Flow: it fetches what the lanes
// need and returns the next interleaved tracks. An edit of the mix applies
// from the next call on.
func lanesNext(c *deezer.Client, mixID string) ([]deezer.Track, error) {
	lanesMu.Lock()
	defer lanesMu.Unlock()
	if lanes.c != c || lanes.mixID != mixID || lanes.mixer == nil {
		// A queue restored after a restart, or the session changed.
		if err := lanesResetLocked(c, mixID); err != nil {
			return nil, err
		}
	} else if st := mixStore(c); st.Version() != lanes.storeVer {
		m, ok := st.Get(mixID)
		if !ok {
			return nil, &webapi.StatusError{Code: http.StatusNotFound, Err: errors.New("no such mix")}
		}
		if err := laneProfilesCheck(c, st, m); err != nil {
			return nil, err
		}
		if !sameLanes(lanes.mix, m) {
			lanes.mixer = flowmix.NewMixer(laneWeights(m))
		} else {
			lanes.mixer.SetWeights(laneWeights(m))
		}
		lanes.mix, lanes.storeVer = m, st.Version()
	}

	now := lanesNow()
	mx := lanes.mixer
	for i, l := range lanes.mix.Lanes {
		mx.SetDown(i, now.Before(lanes.downTill[l.ID]))
	}
	// What to fetch: every lane not fetched yet, else the hungriest one.
	var todo []int
	for i := range lanes.mix.Lanes {
		if !mx.Fed(i) && !now.Before(lanes.downTill[lanes.mix.Lanes[i].ID]) {
			todo = append(todo, i)
		}
	}
	if len(todo) == 0 {
		if i := mx.Hungriest(); i >= 0 {
			todo = []int{i}
		}
	}
	var firstErr error
	fetched := 0
	for _, i := range todo {
		l := lanes.mix.Lanes[i]
		step := lanes.steps[l.ID]
		lanes.steps[l.ID] = step + 1
		ts, err := laneFetch(c, l, step)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			lanes.downTill[l.ID] = now.Add(lanesLaneRetry)
			mx.SetDown(i, true)
			odlog.Warn("flow mix: lane %q failed: %s", l.Label, webapi.Redact(err.Error()))
			continue
		}
		fetched++
		ts = versionFilter(c, blockFilter(c, ts, ""), "")
		for k := range ts {
			ts[k].Lane = l.Label
		}
		mx.Feed(i, ts)
	}
	picks := mx.Take(lanesBatch)
	if len(picks) == 0 {
		if fetched == 0 && firstErr != nil {
			return nil, firstErr
		}
		if lanes.stale++; lanes.stale >= lanesStaleAfter {
			mx.Forget()
			lanes.stale = 0
		}
		return nil, nil
	}
	lanes.stale = 0
	out := make([]deezer.Track, len(picks))
	for k, p := range picks {
		out[k] = p.Track
	}
	return out, nil
}

// ---- webapi.FlowMixes ----

func mixToWire(m flowmix.Mix) webapi.Mix {
	w := webapi.Mix{ID: m.ID, Name: m.Name, Learn: m.Learn, Lanes: lanesToWire(m.Lanes)}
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
	m := flowmix.Mix{Name: w.Name, Learn: w.Learn, Lanes: make([]flowmix.Lane, len(w.Lanes))}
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
	notifyWebState()
	return mixToWire(saved), nil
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

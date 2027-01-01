package flowmix

import (
	"math"
	"sort"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

// The judge (docs/flow-modes.md, sections 3 to 5): what a lane's batch keeps
// in each mode and in which order, given the listener's taste, the implicit
// feedback and the lane's relaxation level.

// MaxLevel is the highest relaxation level.
const MaxLevel = 3

// Per relaxation level (index = level).
var (
	// ComfyThresholds: the familiarity a Comfy flow/profile lane keeps.
	ComfyThresholds = [MaxLevel + 1]float64{0.45, 0.30, 0.15, 0.001}
	// AdjacentShares: the share of a Comfy flow/profile batch left to
	// adjacent artists.
	AdjacentShares = [MaxLevel + 1]float64{0.15, 0.20, 0.25, 0.30}
	// TrackCooldowns: a track played within this is not sent again. Even a
	// fully relaxed lane does not replay a song heard the same day.
	TrackCooldowns = [MaxLevel + 1]time.Duration{72 * time.Hour, 72 * time.Hour, 48 * time.Hour, 24 * time.Hour}
)

const (
	// TrackCooldown is the cooldown of a lane that is not relaxed.
	TrackCooldown = 72 * time.Hour
	// RelaxBelow: a fetch that adds fewer tracks raises the lane's level.
	RelaxBelow = 3
	// TightenFrom: a fetch that adds this many lowers it at once. A Comfy
	// seeds fetch hands out at most ComfySeedsPerFetch*ComfyTracksPerSeed
	// (12) and a Flow page about 12, so it is half of that.
	TightenFrom = 6
	// TightenAfter fetches in a row that add at least RelaxBelow lower it
	// too: a lane that is doing fine goes back to the strict rules.
	TightenAfter = 3
	// ComfyWant: a Comfy flow/profile lane fetches more Flow pages while
	// fewer tracks than this passed, up to ComfyMaxPages per refill.
	ComfyWant     = 6
	ComfyMaxPages = 3
	// The known core: Kept tracks of the lane's familiar artists.
	ComfyCorePerArtist = 2
	ComfyCoreMax       = 4
	// A Comfy seeds fetch: this many seeds, this many tracks of each.
	ComfySeedsPerFetch = 4
	ComfyTracksPerSeed = 3
	// Discover down-weights very familiar artists: at most this share of a
	// batch (level 0).
	DiscoverFamiliar      = 0.8
	DiscoverFamiliarShare = 0.2
	// DiscoverKeptFrom: only a fully relaxed lane (dry fetch after fetch, or
	// the whole mix dry) lets Kept tracks back into Discover.
	DiscoverKeptFrom = MaxLevel
	// ComfyAnyCoreFrom: from this level on, a Comfy flow/profile lane short
	// of tracks takes Kept tracks of any artist.
	ComfyAnyCoreFrom = 2
	// ColdStartFamiliar: a taste with fewer familiar artists starts Comfy
	// flow/profile lanes fully relaxed.
	ColdStartFamiliar = 10
)

// Judge decides for one lane fetch. The zero Taste and Feedback read as
// knowing nothing.
type Judge struct {
	Mode     Mode
	Taste    TasteView
	Feedback FeedbackView
	Now      time.Time
	Level    int
	// Rotate moves the known core along the listener's Kept tracks from one
	// fetch to the next (the lane's fetch count), so tracks handed out but not
	// played yet are not offered again at once.
	Rotate int
}

func (j Judge) level() int { return max(0, min(j.Level, MaxLevel)) }

func (j Judge) taste() TasteView {
	if j.Taste == nil {
		return Tastes(nil)
	}
	return j.Taste
}

// Out reports a track neither mode sends now: skipped lately, or played
// within the lane's cooldown.
func (j Judge) Out(t deezer.Track) bool {
	if j.Feedback == nil {
		return false
	}
	if j.Feedback.TrackScore(t.ID) <= TrackSkipped {
		return true
	}
	last := j.Feedback.LastPlayed(t.ID)
	return !last.IsZero() && j.Now.Sub(last) < TrackCooldowns[j.level()]
}

func (j Judge) artistAdjust(t deezer.Track) float64 {
	if j.Feedback == nil {
		return 0
	}
	return j.Feedback.ArtistAdjust(ArtistKey(t))
}

// Familiarity is how familiar the track is: the higher of its artist's
// affinity and its own, plus the artist's feedback adjustment.
func (j Judge) Familiarity(t deezer.Track) float64 {
	tv := j.taste()
	return math.Max(tv.ArtistAffinity(ArtistKey(t)), tv.TrackAffinity(t.ID)) + j.artistAdjust(t)
}

// Passthrough reports whether lanes play as sent: Comfy without any taste cannot tell familiar from unknown;
// its flow/profile lanes then play as sent (minus Out).
func (j Judge) Passthrough() bool { return j.taste().Empty() }

// StartLevel is a lane's first relaxation level: a thin taste starts Comfy
// flow/profile lanes fully relaxed (a level that then tightens as fetches go
// well, see Relax).
func StartLevel(mode Mode, kind LaneKind, taste TasteView) int {
	if mode == ModeComfy && kind != KindSeeds && taste != nil && !taste.Empty() && taste.Familiar() < ColdStartFamiliar {
		return MaxLevel
	}
	return 0
}

// Relax is a lane's relaxation: its level and how many fetches in a row
// added enough (to tighten again).
type Relax struct {
	Level  int
	Streak int
}

// Next is the relaxation after a fetch that added n tracks: fewer than
// RelaxBelow raises the level; TightenFrom or more, or TightenAfter fetches
// in a row of at least RelaxBelow, lower it.
func (r Relax) Next(n int) Relax {
	switch {
	case n < RelaxBelow:
		return Relax{Level: min(r.Level+1, MaxLevel)}
	case n >= TightenFrom:
		return Relax{Level: max(r.Level-1, 0)}
	}
	if r.Streak+1 >= TightenAfter {
		return Relax{Level: max(r.Level-1, 0)}
	}
	return Relax{Level: r.Level, Streak: r.Streak + 1}
}

// scored is a track and its rank score.
type scored struct {
	t deezer.Track
	s float64
}

func sortScored(in []scored) []deezer.Track {
	sort.SliceStable(in, func(a, b int) bool { return in[a].s > in[b].s })
	out := make([]deezer.Track, len(in))
	for i, x := range in {
		out[i] = x.t
	}
	return out
}

// ---- Discover ----

// Discover filters and orders a Discover batch: Kept tracks out (until
// DiscoverKeptFrom), Out tracks out, very familiar artists capped (level 0)
// and ranked last, novelty first.
func (j Judge) Discover(ts []deezer.Track) []deezer.Track {
	tv := j.taste()
	lv := j.level()
	var keep, familiar []scored
	for _, t := range ts {
		if j.Out(t) || (lv < DiscoverKeptFrom && tv.Kept(t.ID)) {
			continue
		}
		aff := tv.ArtistAffinity(ArtistKey(t))
		x := scored{t: t, s: 1 - 0.5*aff + j.artistAdjust(t)}
		if aff >= DiscoverFamiliar {
			familiar = append(familiar, x)
		} else {
			keep = append(keep, x)
		}
	}
	out := sortScored(keep)
	fam := sortScored(familiar)
	if lv == 0 {
		limit := int(math.Floor(float64(len(out)+len(fam)) * DiscoverFamiliarShare))
		limit = max(limit, 1)
		if len(fam) > limit {
			fam = fam[:limit]
		}
	}
	return append(out, fam...)
}

// ---- Comfy flow / profile lanes ----

// ComfySplit sorts a Comfy flow/profile batch: familiar tracks (at or above
// the level's threshold), adjacent ones (artist related to a favorite, or
// known but under the threshold from level 1 on), each best first. vibe
// lists the familiar artists of the batch, in order, for the known core.
// Everything else is dropped: never totally unknown.
func (j Judge) ComfySplit(ts []deezer.Track) (familiar, adjacent []deezer.Track, vibe []string) {
	tv := j.taste()
	thr := ComfyThresholds[j.level()]
	var fam, adj []scored
	seenArtist := map[string]bool{}
	for _, t := range ts {
		f := j.Familiarity(t)
		key := ArtistKey(t)
		if f >= thr && key != "" && !seenArtist[key] && tv.ArtistAffinity(key) >= thr {
			seenArtist[key] = true
			vibe = append(vibe, key)
		}
		if j.Out(t) {
			continue
		}
		switch {
		case f >= thr:
			fam = append(fam, scored{t, f})
		case tv.Adjacent(key) || (j.level() > 0 && f > 0):
			adj = append(adj, scored{t, f})
		}
	}
	return sortScored(fam), sortScored(adj), vibe
}

// ComfyCore is the known core: Kept tracks of the vibe's artists, at most
// ComfyCorePerArtist each and ComfyCoreMax in all, none of exclude and none
// Out. With anyArtist, artists outside the vibe fill what is left (the
// listener's most liked first).
func (j Judge) ComfyCore(vibe []string, exclude map[string]bool, anyArtist bool) []deezer.Track {
	tv := j.taste()
	var out []deezer.Track
	from := func(keys []string) {
		for _, k := range keys {
			n := 0
			// Start further along the artist's Kept tracks on every fetch, so
			// the core moves on even before what it handed out has played
			// (Out holds back what did play).
			kept := tv.KeptBy(k)
			start := 0
			if len(kept) > 0 {
				start = (max(j.Rotate, 0) * ComfyCorePerArtist) % len(kept)
			}
			for i := range kept {
				t := kept[(start+i)%len(kept)]
				if len(out) >= ComfyCoreMax || n >= ComfyCorePerArtist {
					break
				}
				if exclude[t.ID] || j.Out(t) {
					continue
				}
				exclude[t.ID] = true
				out = append(out, t)
				n++
			}
			if len(out) >= ComfyCoreMax {
				return
			}
		}
	}
	from(vibe)
	if anyArtist && len(out) < ComfyCoreMax {
		from(tv.KeptArtists())
	}
	return out
}

// ComfyAssemble is a Comfy flow/profile batch: the familiar tracks and the
// core, with adjacent tracks spread among them up to the level's share.
func (j Judge) ComfyAssemble(familiar, core, adjacent []deezer.Track) []deezer.Track {
	seen := map[string]bool{}
	var base []deezer.Track
	for _, t := range append(append([]deezer.Track(nil), familiar...), core...) {
		if !seen[t.ID] {
			seen[t.ID] = true
			base = append(base, t)
		}
	}
	share := AdjacentShares[j.level()]
	quota := int(math.Round(float64(len(base)) * share / (1 - share)))
	if j.level() > 0 && len(base) > 0 {
		quota = max(quota, 1)
	}
	var adj []deezer.Track
	for _, t := range adjacent {
		if len(adj) >= quota {
			break
		}
		if !seen[t.ID] {
			seen[t.ID] = true
			adj = append(adj, t)
		}
	}
	if len(adj) == 0 {
		return base
	}
	// Spread: one adjacent track after every step familiar ones.
	step := max(1, len(base)/(len(adj)+1))
	out := make([]deezer.Track, 0, len(base)+len(adj))
	a := 0
	for i, t := range base {
		out = append(out, t)
		if (i+1)%step == 0 && a < len(adj) {
			out = append(out, adj[a])
			a++
		}
	}
	return append(out, adj[a:]...)
}

// ---- Comfy seeds lanes ----

// ComfySeedPlan is which seeds a Comfy seeds fetch uses: for fetch step of
// a lane of n seeds, the indexes of its ComfySeedsPerFetch seeds and the
// round (how many times the lane went through all its seeds).
func ComfySeedPlan(n, step int) (seeds []int, round int) {
	if n <= 0 {
		return nil, 0
	}
	k := min(ComfySeedsPerFetch, n)
	first := step * k
	for i := 0; i < k; i++ {
		seeds = append(seeds, (first+i)%n)
	}
	return seeds, first / n
}

// ComfySeeds picks a Comfy seeds batch from the seeds' own tracks (lists,
// one per seed, its best first): ComfyTracksPerSeed of each from a window
// that moves on every round, none Out, interleaved across the seeds so one
// artist never fills the lane.
func (j Judge) ComfySeeds(lists [][]deezer.Track, round int) []deezer.Track {
	picks := make([][]deezer.Track, len(lists))
	seen := map[string]bool{}
	for i, l := range lists {
		if len(l) == 0 {
			continue
		}
		start := (round * ComfyTracksPerSeed) % len(l)
		for k := 0; k < len(l) && len(picks[i]) < ComfyTracksPerSeed; k++ {
			t := l[(start+k)%len(l)]
			if t.ID == "" || seen[t.ID] || j.Out(t) {
				continue
			}
			seen[t.ID] = true
			picks[i] = append(picks[i], t)
		}
	}
	var out []deezer.Track
	for r := 0; r < ComfyTracksPerSeed; r++ {
		for _, p := range picks {
			if r < len(p) {
				out = append(out, p[r])
			}
		}
	}
	return out
}

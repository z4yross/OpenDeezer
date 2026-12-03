package flowmix

import (
	"strings"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

// Diversity rules of the interleaving.
const (
	// MaxRun: at most this many tracks in a row from one lane (when the mix
	// has more than one lane).
	MaxRun = 3
	// ArtistWindow: at most one track per artist in any ArtistWindow
	// consecutive tracks.
	ArtistWindow = 10
	// laneBufferMax bounds what one lane may hold back (oldest out first).
	laneBufferMax = 150
	// seenMax bounds the remembered track ids.
	seenMax = 3000
)

// Mixer interleaves the lanes of a mix: weighted round-robin (smooth, so the
// shares hold over any stretch, not only on average) under the two diversity
// rules. The lanes' tracks are fed in batches as they are fetched; Take hands
// out the next tracks. A track is handed out once; tracks held back by a rule
// stay buffered for a later Take. Not safe for concurrent use.
type Mixer struct {
	weights []int
	current []int // smooth weighted round-robin state
	bufs    [][]deezer.Track
	fed     []bool // the lane was fed at least once
	down    []bool // the lane cannot be fetched for now (SetDown)
	// dry counts the fetches in a row that added nothing to a lane (empty,
	// all filtered out, or only repeats); restAt is the fetch count before
	// which Hungriest leaves the lane alone because of that.
	dry     []int
	restAt  []int
	lastAt  []int // the fetch count when the lane was last fed
	fetches int

	lastLane, run int
	recent        []string // artist keys of the last ArtistWindow-1 tracks handed out
	seen          map[string]struct{}
	seenOrder     []string
}

// Pick is one track handed out, with the index of its lane.
type Pick struct {
	Lane  int
	Track deezer.Track
}

// NewMixer makes a mixer for lanes of the given weights (a weight below 1
// counts as 1).
func NewMixer(weights []int) *Mixer {
	m := &Mixer{lastLane: -1, seen: map[string]struct{}{}}
	m.SetWeights(weights)
	return m
}

// SetWeights changes the lanes (a mix was edited). Buffers of lanes that
// still exist are kept; the rules carry on from what was handed out.
func (m *Mixer) SetWeights(weights []int) {
	n := len(weights)
	m.weights = make([]int, n)
	for i, w := range weights {
		if w < 1 {
			w = 1
		}
		m.weights[i] = w
	}
	resize := func(cur []int) []int {
		out := make([]int, n)
		copy(out, cur)
		return out
	}
	m.current = resize(m.current)
	bufs := make([][]deezer.Track, n)
	copy(bufs, m.bufs)
	m.bufs = bufs
	fed := make([]bool, n)
	copy(fed, m.fed)
	m.fed = fed
	down := make([]bool, n)
	copy(down, m.down)
	m.down = down
	m.dry = resize(m.dry)
	m.restAt = resize(m.restAt)
	m.lastAt = resize(m.lastAt)
	if m.lastLane >= n {
		m.lastLane, m.run = -1, 0
	}
}

// Lanes is the number of lanes.
func (m *Mixer) Lanes() int { return len(m.weights) }

// Fed reports whether the lane was fed at least once.
func (m *Mixer) Fed(lane int) bool { return lane >= 0 && lane < len(m.fed) && m.fed[lane] }

// Buffered is how many tracks the lane holds back.
func (m *Mixer) Buffered(lane int) int {
	if lane < 0 || lane >= len(m.bufs) {
		return 0
	}
	return len(m.bufs[lane])
}

// Feed adds a fetched batch to a lane. Tracks handed out before and tracks
// any lane holds already are dropped. It returns how many were added. A batch
// that adds nothing makes the lane rest: Hungriest skips it for the next 2,
// 4, 8 then 16 fetches of the mix, so one dry lane cannot take every fetch.
func (m *Mixer) Feed(lane int, ts []deezer.Track) int {
	if lane < 0 || lane >= len(m.bufs) {
		return 0
	}
	m.fed[lane] = true
	m.fetches++
	m.lastAt[lane] = m.fetches
	defer func() {
		if m.dry[lane] > 0 {
			m.restAt[lane] = m.fetches + 1<<min(m.dry[lane], 4)
		} else {
			m.restAt[lane] = 0
		}
	}()
	held := map[string]bool{}
	for _, b := range m.bufs {
		for _, t := range b {
			held[t.ID] = true
		}
	}
	added := 0
	for _, t := range ts {
		if t.ID == "" || held[t.ID] {
			continue
		}
		if _, ok := m.seen[t.ID]; ok {
			continue
		}
		held[t.ID] = true
		m.bufs[lane] = append(m.bufs[lane], t)
		added++
	}
	if over := len(m.bufs[lane]) - laneBufferMax; over > 0 {
		m.bufs[lane] = append([]deezer.Track(nil), m.bufs[lane][over:]...)
	}
	if added == 0 {
		m.dry[lane]++
	} else {
		m.dry[lane] = 0
	}
	return added
}

// Dry reports how many fetches in a row added nothing to the lane.
func (m *Mixer) Dry(lane int) int {
	if lane < 0 || lane >= len(m.dry) {
		return 0
	}
	return m.dry[lane]
}

// SetDown marks a lane that cannot be fetched for now (its source fails).
// Hungriest skips down lanes.
func (m *Mixer) SetDown(lane int, down bool) {
	if lane >= 0 && lane < len(m.down) {
		m.down[lane] = down
	}
}

// Hungriest is the lane to fetch next: a lane never fed first, else the one
// whose buffer is the smallest for its weight. Down lanes are skipped, and so
// are resting lanes (their last fetches added nothing) while another lane
// can be fetched. -1 when there is none.
func (m *Mixer) Hungriest() int {
	pick := func(resting bool) int {
		best, bestScore := -1, 0.0
		for i, w := range m.weights {
			if m.down[i] || (!resting && m.restAt[i] > m.fetches) {
				continue
			}
			if !m.fed[i] {
				return i
			}
			score := float64(len(m.bufs[i])) / float64(w)
			if resting {
				score += float64(m.dry[i]) * laneBufferMax // the least dry first, when all rest
			}
			// A tie goes to the lane fetched longest ago.
			if best < 0 || score < bestScore || (score == bestScore && m.lastAt[i] < m.lastAt[best]) {
				best, bestScore = i, score
			}
		}
		return best
	}
	if i := pick(false); i >= 0 {
		return i
	}
	return pick(true)
}

// Forget clears the memory of the tracks handed out, so they may come back:
// for a small catalogue that has nothing new left. The artist window and the
// lanes' rest go too, so what is buffered can play at once.
func (m *Mixer) Forget() {
	m.seen = map[string]struct{}{}
	m.seenOrder = nil
	m.recent = nil
	for i := range m.dry {
		m.dry[i], m.restAt[i] = 0, 0
	}
}

// Take hands out up to n tracks. It stops early when no lane has a track the
// artist rule allows; what is held back stays buffered. The run rule (at most
// MaxRun in a row from one lane) gives way when no other lane has a track to
// offer: the mix goes on rather than stops.
func (m *Mixer) Take(n int) []Pick {
	var out []Pick
	for len(out) < n {
		// The candidate of each lane: its first buffered track whose artist
		// is not in the window.
		cand := make([]int, len(m.weights))
		others := false
		for i := range m.weights {
			cand[i] = -1
			for j, t := range m.bufs[i] {
				if !m.artistRecent(t) {
					cand[i] = j
					break
				}
			}
			if cand[i] >= 0 && i != m.lastLane {
				others = true
			}
		}
		if m.lastLane >= 0 && m.run >= MaxRun && others {
			cand[m.lastLane] = -1
		}
		total := 0
		for i := range m.weights {
			if cand[i] >= 0 {
				total += m.weights[i]
			}
		}
		if total == 0 {
			break
		}
		pick := -1
		for i, w := range m.weights {
			if cand[i] < 0 {
				continue
			}
			m.current[i] += w
			if pick < 0 || m.current[i] > m.current[pick] {
				pick = i
			}
		}
		m.current[pick] -= total
		j := cand[pick]
		t := m.bufs[pick][j]
		m.bufs[pick] = append(m.bufs[pick][:j:j], m.bufs[pick][j+1:]...)
		if pick == m.lastLane {
			m.run++
		} else {
			m.lastLane, m.run = pick, 1
		}
		m.remember(t)
		out = append(out, Pick{Lane: pick, Track: t})
	}
	return out
}

func (m *Mixer) remember(t deezer.Track) {
	if _, ok := m.seen[t.ID]; !ok {
		m.seen[t.ID] = struct{}{}
		m.seenOrder = append(m.seenOrder, t.ID)
		if over := len(m.seenOrder) - seenMax; over > 0 {
			for _, id := range m.seenOrder[:over] {
				delete(m.seen, id)
			}
			m.seenOrder = append([]string(nil), m.seenOrder[over:]...)
		}
	}
	m.recent = append(m.recent, ArtistKey(t))
	if over := len(m.recent) - (ArtistWindow - 1); over > 0 {
		m.recent = append([]string(nil), m.recent[over:]...)
	}
}

func (m *Mixer) artistRecent(t deezer.Track) bool {
	k := ArtistKey(t)
	if k == "" {
		return false
	}
	for _, r := range m.recent {
		if r == k {
			return true
		}
	}
	return false
}

// ArtistKey names a track's main artist for the artist rule: its id, else
// its lowercased name, else "" (no rule applies).
func ArtistKey(t deezer.Track) string {
	if len(t.Artists) == 0 {
		return ""
	}
	a := t.Artists[0]
	if a.ID != "" && a.ID != "0" {
		return "id:" + a.ID
	}
	if n := strings.ToLower(strings.TrimSpace(a.Name)); n != "" {
		return "n:" + n
	}
	return ""
}

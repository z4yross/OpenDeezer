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
// any lane holds already are dropped. It returns how many were added.
func (m *Mixer) Feed(lane int, ts []deezer.Track) int {
	if lane < 0 || lane >= len(m.bufs) {
		return 0
	}
	m.fed[lane] = true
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
	return added
}

// SetDown marks a lane that cannot be fetched for now (its source fails).
// The run rule then does not wait for it: when every other lane is down, one
// lane may play more than MaxRun in a row. Hungriest skips down lanes.
func (m *Mixer) SetDown(lane int, down bool) {
	if lane >= 0 && lane < len(m.down) {
		m.down[lane] = down
	}
}

// Hungriest is the lane to fetch next: a lane never fed first, else the one
// whose buffer is the smallest for its weight. Down lanes are skipped. -1
// when there is none.
func (m *Mixer) Hungriest() int {
	best, bestScore := -1, 0.0
	for i, w := range m.weights {
		if m.down[i] {
			continue
		}
		if !m.fed[i] {
			return i
		}
		score := float64(len(m.bufs[i])) / float64(w)
		if best < 0 || score < bestScore {
			best, bestScore = i, score
		}
	}
	return best
}

// Forget clears the memory of the tracks handed out, so they may come back:
// for a small catalogue that has nothing new left.
func (m *Mixer) Forget() {
	m.seen = map[string]struct{}{}
	m.seenOrder = nil
}

// Take hands out up to n tracks. It stops early when no lane has a track the
// rules allow; what is held back stays buffered.
func (m *Mixer) Take(n int) []Pick {
	var out []Pick
	for len(out) < n {
		// The candidate of each lane: its first buffered track whose artist
		// is not in the window.
		cand := make([]int, len(m.weights))
		total := 0
		for i := range m.weights {
			cand[i] = -1
			if i == m.lastLane && m.run >= MaxRun && m.othersUp(i) {
				continue
			}
			for j, t := range m.bufs[i] {
				if !m.artistRecent(t) {
					cand[i] = j
					break
				}
			}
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

// othersUp reports whether a lane other than i is not down.
func (m *Mixer) othersUp(i int) bool {
	for j := range m.weights {
		if j != i && !m.down[j] {
			return true
		}
	}
	return false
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

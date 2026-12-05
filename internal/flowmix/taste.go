package flowmix

import (
	"encoding/json"
	"math"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

// The familiarity model (docs/flow-modes.md, section 1): per artist and per
// track, how well the listener knows and likes it, from durable explicit
// signals only. Recent listening history is deliberately not a signal.

// Points per signal, and the cap of each kind per artist.
const (
	pointsFavArtist  = 3.0
	pointsSeedArtist = 2.5
	pointsKept       = 1.0
	capKept          = 4.0
	pointsAlbum      = 1.5
	capAlbum         = 3.0
	pointsTop        = 1.0
	capTop           = 3.0
	pointsPlaylist   = 0.5
	capPlaylist      = 2.0
	// AffinityScale shapes affinity = 1 - exp(-points/AffinityScale).
	AffinityScale = 2.5
)

// Track affinities by signal.
const (
	trackKept     = 1.0
	trackSeed     = 1.0
	trackTop      = 0.8
	trackPlaylist = 0.6
)

// Bounds of one taste.
const (
	maxTasteArtists = 8000
	maxTasteTracks  = 20000
	// maxKeptIDs bounds the Kept ids, far above any real library (Deezer
	// lists at most a few thousand); maxKeptIndexed bounds the Kept tracks
	// kept whole for the known core.
	maxKeptIDs     = 100_000
	maxKeptIndexed = 5000
	maxAdjacent    = 400
	// AdjacentFrom: the adjacent set is the related artists of this many
	// artists of highest affinity.
	AdjacentFrom = 20
	// TasteMaxAge: a taste older than this is rebuilt (in the background).
	TasteMaxAge = 6 * time.Hour
)

// Signals are the durable taste signals of one Deezer user. Every list may
// be empty (a signal the API did not give).
type Signals struct {
	Kept           []deezer.Track  // liked tracks
	FavArtists     []deezer.Artist // favorite artists
	AlbumArtists   []deezer.Artist // the main artist of each saved album
	PlaylistTracks []deezer.Track  // tracks of the listener's own playlists
	TopTracks      []deezer.Track  // long-term top tracks
	SeedArtists    []Seed          // the seeds of the saved mixes
	SeedTracks     []Seed
	// Related lists, by artist key, the related artists of the artists of
	// highest affinity (see Taste.TopArtists); they make the adjacent set.
	Related map[string][]deezer.Artist
	// Blocked artist keys ("not for me"): never familiar, never adjacent.
	Blocked map[string]bool
}

// Taste is the familiarity model of one user. It is not changed once built
// (WithKept returns a copy), so it is safe to share between goroutines.
type Taste struct {
	Built time.Time
	// Seeds is a signature of the mixes' seeds the taste was built with
	// (set by the caller): a taste of other seeds is rebuilt.
	Seeds    string
	points   map[string]float64 // artist key -> points
	tracks   map[string]float64 // track id -> affinity
	kept     map[string]bool
	keptBy   map[string][]deezer.Track
	adjacent map[string]bool
}

// ArtistKeyOf is ArtistKey for an artist entry.
func ArtistKeyOf(a deezer.Artist) string {
	return ArtistKey(deezer.Track{Artists: []deezer.Artist{a}})
}

// BuildTaste scores the signals.
func BuildTaste(sig Signals, now time.Time) *Taste {
	t := &Taste{
		Built: now, points: map[string]float64{}, tracks: map[string]float64{},
		kept: map[string]bool{}, keptBy: map[string][]deezer.Track{}, adjacent: map[string]bool{},
	}
	// Points per kind, so each kind is capped on its own.
	add := func(m map[string]float64, key string, p, limit float64) {
		if key != "" && !sig.Blocked[key] {
			m[key] = math.Min(m[key]+p, limit)
		}
	}
	fav, seed, kept, album, top, pl := map[string]float64{}, map[string]float64{}, map[string]float64{},
		map[string]float64{}, map[string]float64{}, map[string]float64{}
	for _, a := range sig.FavArtists {
		add(fav, ArtistKeyOf(a), pointsFavArtist, pointsFavArtist)
	}
	for _, s := range sig.SeedArtists {
		add(seed, ArtistKeyOf(deezer.Artist{ID: s.ID, Name: s.Name}), pointsSeedArtist, pointsSeedArtist)
	}
	for _, tr := range sig.Kept {
		add(kept, ArtistKey(tr), pointsKept, capKept)
	}
	for _, a := range sig.AlbumArtists {
		add(album, ArtistKeyOf(a), pointsAlbum, capAlbum)
	}
	for _, tr := range sig.TopTracks {
		add(top, ArtistKey(tr), pointsTop, capTop)
	}
	for _, tr := range sig.PlaylistTracks {
		add(pl, ArtistKey(tr), pointsPlaylist, capPlaylist)
	}
	for _, m := range []map[string]float64{fav, seed, kept, album, top, pl} {
		for k, p := range m {
			t.points[k] += p
		}
	}
	t.boundArtists()

	// Tracks, strongest signal first so the bound drops the weakest.
	indexed := 0
	setTrack := func(id string, a float64) {
		if id == "" || (len(t.tracks) >= maxTasteTracks && t.tracks[id] == 0) {
			return
		}
		t.tracks[id] = math.Max(t.tracks[id], a)
	}
	for _, tr := range sig.Kept {
		if tr.ID == "" || sig.Blocked[ArtistKey(tr)] {
			continue
		}
		setTrack(tr.ID, trackKept)
		if t.kept[tr.ID] || len(t.kept) >= maxKeptIDs {
			continue
		}
		t.kept[tr.ID] = true
		// The tracks themselves (for the known core) only up to a bound; the
		// ids above are all of them, so Discover leaves every Kept track out.
		if k := ArtistKey(tr); k != "" && indexed < maxKeptIndexed {
			t.keptBy[k] = append(t.keptBy[k], slimTrack(tr))
			indexed++
		}
	}
	for _, s := range sig.SeedTracks {
		setTrack(s.ID, trackSeed)
	}
	for _, tr := range sig.TopTracks {
		setTrack(tr.ID, trackTop)
	}
	for _, tr := range sig.PlaylistTracks {
		setTrack(tr.ID, trackPlaylist)
	}

	// Adjacent: related artists of the top artists that are not familiar.
	for _, k := range t.TopArtists(AdjacentFrom) {
		for _, a := range sig.Related[k] {
			key := ArtistKeyOf(a)
			if key == "" || sig.Blocked[key] || t.ArtistAffinity(key) >= ComfyThresholds[0] || len(t.adjacent) >= maxAdjacent {
				continue
			}
			t.adjacent[key] = true
		}
	}
	return t
}

// boundArtists keeps the maxTasteArtists artists with the most points.
func (t *Taste) boundArtists() {
	if len(t.points) <= maxTasteArtists {
		return
	}
	keys := t.sortedArtists()
	for _, k := range keys[maxTasteArtists:] {
		delete(t.points, k)
	}
}

func (t *Taste) sortedArtists() []string {
	keys := make([]string, 0, len(t.points))
	for k := range t.points {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if t.points[keys[i]] != t.points[keys[j]] {
			return t.points[keys[i]] > t.points[keys[j]]
		}
		return keys[i] < keys[j]
	})
	return keys
}

// slimTrack keeps what the queue needs of a Kept track.
func slimTrack(t deezer.Track) deezer.Track {
	return deezer.Track{
		ID: t.ID, Name: t.Name, DurationMS: t.DurationMS, Artists: t.Artists, AlbumName: t.AlbumName,
		AlbumID: t.AlbumID, ArtworkURL: t.ArtworkURL, Explicit: t.Explicit, Version: t.Version,
	}
}

// TopArtists is the n artist keys of highest affinity, best first.
func (t *Taste) TopArtists(n int) []string {
	if t == nil {
		return nil
	}
	keys := t.sortedArtists()
	if len(keys) > n {
		keys = keys[:n]
	}
	return keys
}

// ArtistAffinity is how well the listener likes the artist, 0..1.
func (t *Taste) ArtistAffinity(key string) float64 {
	if t == nil || key == "" {
		return 0
	}
	return affinity(t.points[key])
}

func affinity(points float64) float64 {
	if points <= 0 {
		return 0
	}
	return 1 - math.Exp(-points/AffinityScale)
}

// TrackAffinity is how well the listener knows the track, 0..1.
func (t *Taste) TrackAffinity(id string) float64 {
	if t == nil {
		return 0
	}
	return t.tracks[id]
}

// Kept reports whether the track is one the listener keeps.
func (t *Taste) Kept(id string) bool { return t != nil && t.kept[id] }

// Adjacent reports whether the artist is related to a favorite one.
func (t *Taste) Adjacent(key string) bool { return t != nil && t.adjacent[key] }

// KeptBy is the listener's Kept tracks by that artist.
func (t *Taste) KeptBy(key string) []deezer.Track {
	if t == nil {
		return nil
	}
	return t.keptBy[key]
}

// KeptArtists is the artist keys that have Kept tracks, most points first.
func (t *Taste) KeptArtists() []string {
	if t == nil {
		return nil
	}
	var out []string
	for _, k := range t.sortedArtists() {
		if len(t.keptBy[k]) > 0 {
			out = append(out, k)
		}
	}
	return out
}

// Familiar counts the artists at or above the first Comfy threshold.
func (t *Taste) Familiar() int {
	if t == nil {
		return 0
	}
	n := 0
	for _, p := range t.points {
		if affinity(p) >= ComfyThresholds[0] {
			n++
		}
	}
	return n
}

// Empty reports a taste without any signal.
func (t *Taste) Empty() bool { return t == nil || (len(t.points) == 0 && len(t.tracks) == 0) }

// Stale reports a taste older than TasteMaxAge.
func (t *Taste) Stale(now time.Time) bool { return t == nil || now.Sub(t.Built) > TasteMaxAge }

// WithKept is the taste after the listener kept (on) or stopped keeping a
// track: the Kept set and the artist's points follow at once, without a
// rebuild.
func (t *Taste) WithKept(tr deezer.Track, on bool) *Taste {
	if t == nil || tr.ID == "" || t.kept[tr.ID] == on {
		return t
	}
	n := &Taste{
		Built: t.Built, Seeds: t.Seeds, points: cloneFloats(t.points), tracks: cloneFloats(t.tracks),
		kept: make(map[string]bool, len(t.kept)+1), keptBy: map[string][]deezer.Track{}, adjacent: t.adjacent,
	}
	for k, v := range t.kept {
		n.kept[k] = v
	}
	for k, v := range t.keptBy {
		n.keptBy[k] = v
	}
	key := ArtistKey(tr)
	if on {
		n.kept[tr.ID] = true
		n.tracks[tr.ID] = trackKept
		if key != "" {
			n.points[key] += pointsKept
			n.keptBy[key] = append(append([]deezer.Track(nil), n.keptBy[key]...), slimTrack(tr))
		}
		return n
	}
	delete(n.kept, tr.ID)
	delete(n.tracks, tr.ID)
	if key != "" {
		if n.points[key] -= pointsKept; n.points[key] <= 0 {
			delete(n.points, key)
		}
		var rest []deezer.Track
		for _, k := range n.keptBy[key] {
			if k.ID != tr.ID {
				rest = append(rest, k)
			}
		}
		n.keptBy[key] = rest
	}
	return n
}

func cloneFloats(in map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// ---- views ----

// TasteView is what the judge reads of a taste.
type TasteView interface {
	ArtistAffinity(key string) float64
	TrackAffinity(id string) float64
	Kept(id string) bool
	Adjacent(key string) bool
	KeptBy(key string) []deezer.Track
	KeptArtists() []string
	Familiar() int
	Empty() bool
}

// Tastes is the union of several tastes (the session's and a Family
// profile's): the highest affinity wins. Nil entries are skipped.
type Tastes []*Taste

func (ts Tastes) max(f func(*Taste) float64) float64 {
	best := 0.0
	for _, t := range ts {
		if t != nil {
			best = math.Max(best, f(t))
		}
	}
	return best
}

func (ts Tastes) any(f func(*Taste) bool) bool {
	for _, t := range ts {
		if t != nil && f(t) {
			return true
		}
	}
	return false
}

func (ts Tastes) ArtistAffinity(key string) float64 {
	return ts.max(func(t *Taste) float64 { return t.ArtistAffinity(key) })
}
func (ts Tastes) TrackAffinity(id string) float64 {
	return ts.max(func(t *Taste) float64 { return t.TrackAffinity(id) })
}
func (ts Tastes) Kept(id string) bool { return ts.any(func(t *Taste) bool { return t.Kept(id) }) }
func (ts Tastes) Adjacent(key string) bool {
	return ts.any(func(t *Taste) bool { return t.Adjacent(key) })
}
func (ts Tastes) Empty() bool { return !ts.any(func(t *Taste) bool { return !t.Empty() }) }
func (ts Tastes) Familiar() int {
	n := 0
	for _, t := range ts {
		n = max(n, t.Familiar())
	}
	return n
}
func (ts Tastes) KeptBy(key string) []deezer.Track {
	var out []deezer.Track
	seen := map[string]bool{}
	for _, t := range ts {
		for _, k := range t.KeptBy(key) {
			if !seen[k.ID] {
				seen[k.ID] = true
				out = append(out, k)
			}
		}
	}
	return out
}
func (ts Tastes) KeptArtists() []string {
	var out []string
	seen := map[string]bool{}
	for _, t := range ts {
		for _, k := range t.KeptArtists() {
			if !seen[k] {
				seen[k] = true
				out = append(out, k)
			}
		}
	}
	return out
}

// ---- on disk ----

// tasteFile is the on-disk form of a taste.
type tasteFile struct {
	Version  int                       `json:"version"`
	Built    time.Time                 `json:"built"`
	Seeds    string                    `json:"seeds"`
	Points   map[string]float64        `json:"points"`
	Tracks   map[string]float64        `json:"tracks"`
	Kept     []string                  `json:"kept"`
	KeptBy   map[string][]deezer.Track `json:"keptBy"`
	Adjacent []string                  `json:"adjacent"`
}

// TasteFileName is the file a user's taste is cached in.
func TasteFileName(userID string) (string, bool) {
	if !validID(userID) {
		return "", false
	}
	return "flowtaste-" + userID + ".json", true
}

// SaveTaste writes the taste to path atomically.
func SaveTaste(path string, t *Taste) error {
	if t == nil || path == "" {
		return nil
	}
	f := tasteFile{Version: 2, Built: t.Built, Seeds: t.Seeds, Points: t.points, Tracks: t.tracks, KeptBy: t.keptBy}
	for k := range t.adjacent {
		f.Adjacent = append(f.Adjacent, k)
	}
	sort.Strings(f.Adjacent)
	f.Kept = make([]string, 0, len(t.kept))
	for id := range t.kept {
		f.Kept = append(f.Kept, id)
	}
	sort.Strings(f.Kept)
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return writeAtomic(path, b)
}

// LoadTaste reads a taste saved by SaveTaste, applying the bounds again.
func LoadTaste(path string) (*Taste, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f tasteFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	t := &Taste{
		Built: f.Built, Seeds: f.Seeds, points: map[string]float64{}, tracks: map[string]float64{},
		kept: map[string]bool{}, keptBy: map[string][]deezer.Track{}, adjacent: map[string]bool{},
	}
	for _, id := range f.Kept {
		if id != "" && len(t.kept) < maxKeptIDs {
			t.kept[id] = true
		}
	}
	for k, p := range f.Points {
		if k != "" && p > 0 && !math.IsInf(p, 0) && !math.IsNaN(p) {
			t.points[k] = p
		}
	}
	t.boundArtists()
	for id, a := range f.Tracks {
		if id != "" && a > 0 && a <= 1 && len(t.tracks) < maxTasteTracks {
			t.tracks[id] = a
		}
	}
	indexed := 0
	seen := map[string]bool{}
	for k, ts := range f.KeptBy {
		for _, tr := range ts {
			if tr.ID == "" || seen[tr.ID] || indexed >= maxKeptIndexed || ArtistKey(tr) != k {
				continue
			}
			seen[tr.ID] = true
			indexed++
			t.keptBy[k] = append(t.keptBy[k], slimTrack(tr))
			if len(t.kept) < maxKeptIDs {
				t.kept[tr.ID] = true // a file without the id list
			}
		}
	}
	for _, k := range f.Adjacent {
		if strings.TrimSpace(k) != "" && len(t.adjacent) < maxAdjacent {
			t.adjacent[k] = true
		}
	}
	return t, nil
}

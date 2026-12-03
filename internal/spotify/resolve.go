package spotify

import (
	"context"
	"sort"
	"strings"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/flowmix"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/impex"
)

// Deezer is what resolving needs from Deezer's public API. Narrow so tests
// use a fake; corelib adapts *deezer.Client.
type Deezer interface {
	impex.Resolver // ByISRC, Search (artist + title)
	SearchArtists(name string) ([]deezer.ArtistInfo, error)
	ArtistTop(id string) ([]deezer.Track, error)
	AlbumGenres(albumID string) ([]deezer.Genre, error)
}

// Bounds of one import.
const (
	MaxArtists = 60  // artists resolved, strongest first
	MaxTracks  = 100 // tracks resolved
	// artistCandidates: the top results of /search/artist compared by name.
	artistCandidates = 5
	// lane caps: seeds per lane of each kind, and lanes suggested.
	laneArtists = 15
	laneTracks  = 15
	maxLanes    = 12
	otherLabel  = "More of your taste"
)

// Result is a resolved taste: seeds lanes grouped by album genre.
type Result struct {
	Lanes     []flowmix.Lane
	Artists   int // artists matched
	Tracks    int // tracks matched
	Unmatched int // artists and tracks that matched nothing
}

// Resolve matches the taste on Deezer and groups it by genre. An artist
// matches when its normalised name equals the normalised name of one of the
// top results of an artist search. A track matches by ISRC when Spotify sent
// one, else by artist and title through the playlist importer's fuzzy match
// (impex.Resolve). The genre of a seed is the first genre of an album: the
// track's own album, or the album of the artist's top track. progress, when
// set, is called after each item.
func Resolve(ctx context.Context, d Deezer, taste Taste, progress func(done, total int)) (Result, error) {
	artists := taste.Artists
	if len(artists) > MaxArtists {
		artists = artists[:MaxArtists]
	}
	tracks := taste.Tracks
	if len(tracks) > MaxTracks {
		tracks = tracks[:MaxTracks]
	}
	total, done := len(artists)+len(tracks), 0
	step := func() {
		done++
		if progress != nil {
			progress(done, total)
		}
	}

	genres := map[string]string{} // album id -> genre name ("" when none)
	genreOf := func(albumID string) string {
		if albumID == "" {
			return ""
		}
		if g, ok := genres[albumID]; ok {
			return g
		}
		g := ""
		if gs, err := d.AlbumGenres(albumID); err == nil && len(gs) > 0 {
			g = strings.TrimSpace(gs[0].Name)
		}
		genres[albumID] = g
		return g
	}

	type group struct {
		label   string
		order   int
		artists []flowmix.Seed
		tracks  []flowmix.Seed
	}
	groups := map[string]*group{}
	add := func(genre string, artist *flowmix.Seed, track *flowmix.Seed) {
		key := strings.ToLower(genre)
		g := groups[key]
		if g == nil {
			g = &group{label: genre, order: len(groups)}
			groups[key] = g
		}
		if artist != nil {
			g.artists = append(g.artists, *artist)
		}
		if track != nil {
			g.tracks = append(g.tracks, *track)
		}
	}

	var res Result
	seenArtist := map[string]bool{}
	for _, a := range artists {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		ai, ok := matchArtist(d, a.Name)
		step()
		if !ok || seenArtist[ai.ID] {
			if !ok {
				res.Unmatched++
			}
			continue
		}
		seenArtist[ai.ID] = true
		res.Artists++
		genre := ""
		if top, err := d.ArtistTop(ai.ID); err == nil {
			for _, t := range top {
				if t.AlbumID != "" {
					genre = genreOf(t.AlbumID)
					break
				}
			}
		}
		add(genre, &flowmix.Seed{ID: ai.ID, Name: ai.Name}, nil)
	}
	seenTrack := map[string]bool{}
	for _, t := range tracks {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		row := impex.Row{Title: t.Name, ISRC: t.ISRC}
		if len(t.Artists) > 0 {
			row.Artist = t.Artists[0]
		}
		dt, ok := impex.Resolve(d, row)
		step()
		if !ok || dt.ID == "" || seenTrack[dt.ID] {
			if !ok || dt.ID == "" {
				res.Unmatched++
			}
			continue
		}
		seenTrack[dt.ID] = true
		res.Tracks++
		name := dt.Name
		if line := dt.ArtistLine(); line != "" {
			name = line + " - " + dt.Name
		}
		add(genreOf(dt.AlbumID), nil, &flowmix.Seed{ID: dt.ID, Name: name})
	}

	// Biggest groups first; groups of one seed and seeds without a genre
	// go to one lane at the end.
	list := make([]*group, 0, len(groups))
	other := &group{label: otherLabel}
	for _, g := range groups {
		if g.label == "" || len(g.artists)+len(g.tracks) < 2 {
			other.artists = append(other.artists, g.artists...)
			other.tracks = append(other.tracks, g.tracks...)
			continue
		}
		list = append(list, g)
	}
	sort.SliceStable(list, func(i, j int) bool {
		ni, nj := len(list[i].artists)+len(list[i].tracks), len(list[j].artists)+len(list[j].tracks)
		if ni != nj {
			return ni > nj
		}
		return list[i].order < list[j].order
	})
	if len(list) > maxLanes-1 {
		for _, g := range list[maxLanes-1:] {
			other.artists = append(other.artists, g.artists...)
			other.tracks = append(other.tracks, g.tracks...)
		}
		list = list[:maxLanes-1]
	}
	if len(other.artists)+len(other.tracks) > 0 {
		list = append(list, other)
	}
	for _, g := range list {
		l := flowmix.Lane{Kind: flowmix.KindSeeds, Label: g.label, Artists: g.artists, Tracks: g.tracks}
		if len(l.Artists) > laneArtists {
			l.Artists = l.Artists[:laneArtists]
		}
		if len(l.Tracks) > laneTracks {
			l.Tracks = l.Tracks[:laneTracks]
		}
		res.Lanes = append(res.Lanes, l)
	}
	return res, nil
}

// matchArtist finds the Deezer artist whose normalised name equals name's.
func matchArtist(d Deezer, name string) (deezer.ArtistInfo, bool) {
	want := impex.Normalize(name)
	if want == "" {
		return deezer.ArtistInfo{}, false
	}
	cands, err := d.SearchArtists(name)
	if err != nil {
		return deezer.ArtistInfo{}, false
	}
	if len(cands) > artistCandidates {
		cands = cands[:artistCandidates]
	}
	for _, c := range cands {
		if c.ID != "" && c.ID != "0" && impex.Normalize(c.Name) == want {
			return c, true
		}
	}
	return deezer.ArtistInfo{}, false
}

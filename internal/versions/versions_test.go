package versions

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

func track(id, title, artistID, artist string, composers ...string) deezer.Track {
	return deezer.Track{ID: id, Name: title, Artists: []deezer.Artist{{ID: artistID, Name: artist}}, Composers: composers, ComposersKnown: composers != nil}
}

func TestSongKeyAndLabel(t *testing.T) {
	for _, tc := range []struct{ title, key, label, base string }{
		{"Hallelujah", "hallelujah", "", "Hallelujah"},
		{"Hallelujah (Live)", "hallelujah", "live", "Hallelujah"},
		{"Help! - Remastered 2009", "help", "remastered 2009", "Help!"},
		{"Hurt - Live at Glastonbury", "hurt", "live at glastonbury", "Hurt"},
		{"Part I - The Beginning", "part i the beginning", "", "Part I - The Beginning"},
		{"Don't Stop Me Now [2011 Remaster]", "dont stop me now", "2011 remaster", "Don't Stop Me Now"},
		{"Café del Mar (feat. Someone)", "cafe del mar", "", "Café del Mar"},
		{"Rock & Roll ft. X", "rock and roll", "", "Rock & Roll"},
		{"(I Can't Get No) Satisfaction", "satisfaction", "i cant get no", "Satisfaction"},
		{"(Untitled)", "untitled", "", "Untitled"},
		{"Hurt - Radio Edit", "hurt", "radio edit", "Hurt"},
	} {
		if got := SongKey(tc.title); got != tc.key {
			t.Errorf("SongKey(%q) = %q, want %q", tc.title, got, tc.key)
		}
		if got := Label(deezer.Track{Name: tc.title}); got != tc.label {
			t.Errorf("Label(%q) = %q, want %q", tc.title, got, tc.label)
		}
		if got := BaseTitle(tc.title); got != tc.base {
			t.Errorf("BaseTitle(%q) = %q, want %q", tc.title, got, tc.base)
		}
	}
	// Deezer's own label wins over the title.
	if got := Label(deezer.Track{Name: "Hurt", Version: "(Live)"}); got != "live" {
		t.Errorf("Label with VERSION = %q", got)
	}
}

func TestRelate(t *testing.T) {
	cohen := track("1", "Hallelujah", "10", "Leonard Cohen", "Leonard Cohen")
	buckley := track("2", "Hallelujah", "20", "Jeff Buckley", "Leonard Cohen")
	paramore := track("3", "Hallelujah", "30", "Paramore", "Hayley Williams", "Josh Farro")
	nin := track("4", "Hurt", "40", "Nine Inch Nails", "Trent Reznor")
	cash := track("5", "Hurt", "50", "Johnny Cash", "Trent Reznor")
	aguilera := track("6", "Hurt", "60", "Christina Aguilera", "Christina Aguilera", "Linda Perry", "Mark Ronson")
	ninLive := track("7", "Hurt (Live)", "40", "Nine Inch Nails")
	ninRemaster := deezer.Track{ID: "8", Name: "Hurt", Version: "Remastered 2014", Artists: []deezer.Artist{{ID: "40", Name: "Nine Inch Nails"}}}
	ninCompilation := track("9", "Hurt", "40", "Nine Inch Nails")
	noWriters := func(tr deezer.Track) deezer.Track { tr.Composers, tr.ComposersKnown = nil, false; return tr }

	for _, tc := range []struct {
		name string
		a, b deezer.Track
		want Relation
	}{
		{"Cohen vs Buckley, with songwriters", cohen, buckley, Cover},
		{"Cohen vs Buckley, without songwriters", noWriters(cohen), noWriters(buckley), None},
		{"Cohen vs Buckley, one side without songwriters", cohen, noWriters(buckley), None},
		{"another song of the same title", cohen, paramore, None},
		{"Hurt: NIN vs Cash", nin, cash, Cover},
		{"Hurt: NIN vs Aguilera", nin, aguilera, None},
		{"Hurt: the same track", nin, nin, Same},
		{"same artist, Live", nin, ninLive, Version},
		{"same artist, Remaster from VERSION", noWriters(nin), ninRemaster, Version},
		{"same artist, same label (a reissue)", nin, ninCompilation, None},
		{"traditional is not a shared songwriter", track("a", "Greensleeves", "1", "A", "Traditional"), track("b", "Greensleeves", "2", "B", "Traditional"), None},
		{"generic title, shared writer", track("a", "Intro", "1", "A", "Max Martin"), track("b", "Intro", "2", "B", "Max Martin"), None},
		{"generic title, same artist, Live", track("a", "Intro", "1", "A"), track("b", "Intro (Live)", "1", "A"), None},
		{"generic numbered title", track("a", "Interlude 2", "1", "A"), track("b", "Interlude 2 (Live)", "1", "A"), None},
		{"title alone never links", track("a", "Angel", "1", "Massive Attack"), track("b", "Angel", "2", "Shaggy"), None},
	} {
		if got := Relate(tc.a, tc.b); got != tc.want {
			t.Errorf("%s: Relate = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestWritesOwn(t *testing.T) {
	if !WritesOwn(track("1", "Hallelujah", "10", "Leonard Cohen", "Leonard Cohen")) {
		t.Error("Cohen writes his own")
	}
	if WritesOwn(track("2", "Hallelujah", "20", "Jeff Buckley", "Leonard Cohen")) {
		t.Error("Buckley does not")
	}
	if WritesOwn(track("3", "Hallelujah", "20", "Jeff Buckley")) {
		t.Error("nothing known, nothing claimed")
	}
}

func TestStorePutReplacesTheSameSong(t *testing.T) {
	path := filepath.Join(t.TempDir(), "versions-1.json")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	cohen := track("1", "Hallelujah", "10", "Leonard Cohen", "Leonard Cohen")
	buckley := track("2", "Hallelujah", "20", "Jeff Buckley", "Leonard Cohen")
	aguilera := track("6", "Hurt", "60", "Christina Aguilera", "Linda Perry")
	nin := track("4", "Hurt", "40", "Nine Inch Nails", "Trent Reznor")

	e, err := NewEntry(ModePrefer, buckley, cohen)
	if err != nil {
		t.Fatal(err)
	}
	first, err := st.Put(e)
	if err != nil || first.ID == "" || !first.Enabled || first.PreferID != "1" {
		t.Fatalf("put: %+v %v", first, err)
	}
	// The same song again (another mode): replaced, same id.
	e2, _ := NewEntry(ModeNoCovers, cohen, deezer.Track{})
	second, err := st.Put(e2)
	if err != nil || second.ID != first.ID || second.Mode != ModeNoCovers || !second.AddedAt.Equal(first.AddedAt) {
		t.Fatalf("replace: %+v %v", second, err)
	}
	// Two different songs titled Hurt are two entries.
	h1, _ := NewEntry(ModePrefer, nin, nin)
	h2, _ := NewEntry(ModePrefer, aguilera, aguilera)
	a, _ := st.Put(h1)
	b, _ := st.Put(h2)
	if a.ID == b.ID || len(st.List()) != 3 {
		t.Fatalf("two Hurts: %+v %+v, %d entries", a, b, len(st.List()))
	}

	// Saved, and read back.
	again, err := Open(path)
	if err != nil || len(again.List()) != 3 {
		t.Fatalf("reload: %v, %d entries", err, len(again.List()))
	}
	if got, ok := again.For(buckley); !ok || got.ID != first.ID {
		t.Fatalf("For(buckley) = %+v %v", got, ok)
	}
	if _, err := again.SetEnabled(first.ID, false); err != nil {
		t.Fatal(err)
	}
	if len(again.Rules()) != 2 {
		t.Errorf("a switched-off entry is not a rule")
	}
	if err := again.Remove(first.ID); err != nil || len(again.List()) != 2 {
		t.Fatalf("remove: %v", err)
	}
	if err := again.Remove(first.ID); err != ErrNotFound {
		t.Errorf("remove twice: %v", err)
	}
}

func TestStoreRefusesAndSurvivesBadInput(t *testing.T) {
	if _, err := NewEntry(ModePrefer, track("1", "Hurt", "1", "A"), track("2", "Other", "1", "A")); err != ErrInvalid {
		t.Errorf("a preferred track of another song: %v", err)
	}
	if _, err := NewEntry("sometimes", track("1", "Hurt", "1", "A"), deezer.Track{}); err != ErrInvalid {
		t.Errorf("unknown mode: %v", err)
	}
	if _, ok := FileName("../x"); ok {
		t.Error("a path in a user id")
	}
	path := filepath.Join(t.TempDir(), "versions-1.json")
	body := `{"version":1,"entries":[
		{"id":"ok1","songKey":"Hurt","title":"Hurt","mode":"prefer","preferId":"4","enabled":true,"image":"http://evil/x.jpg"},
		{"id":"bad/id","songKey":"hurt","mode":"prefer","preferId":"4"},
		{"id":"nokey","songKey":"","mode":"noCovers"},
		{"id":"nopref","songKey":"x y z","mode":"prefer"},
		{"id":"ok1","songKey":"dup","mode":"noCovers"}]}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if es := st.List(); len(es) != 1 || es[0].SongKey != "hurt" || es[0].Image != "" {
		t.Fatalf("got %+v", es)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, err := Open(path); err == nil || len(st.List()) != 0 {
		t.Error("a broken file is an empty list and an error")
	}
}

func TestDecide(t *testing.T) {
	cohen := track("1", "Hallelujah", "10", "Leonard Cohen", "Leonard Cohen")
	buckley := track("2", "Hallelujah", "20", "Jeff Buckley", "Leonard Cohen")
	cale := track("3", "Hallelujah", "30", "John Cale", "Leonard Cohen")
	paramore := track("4", "Hallelujah", "40", "Paramore", "Hayley Williams")
	cohenLive := track("5", "Hallelujah (Live in London)", "10", "Leonard Cohen")
	bare := func(tr deezer.Track) deezer.Track { tr.Composers = nil; return tr }

	prefer, _ := NewEntry(ModePrefer, buckley, cohen)
	prefer.Enabled = true
	r := RulesFor(prefer)
	for _, tc := range []struct {
		name string
		t    deezer.Track
		want Action
	}{
		{"the preferred one", cohen, Keep},
		{"the cover it was made on", buckley, Swap},
		{"another cover, by songwriter", cale, Swap},
		{"another cover, no songwriters", bare(cale), Keep},
		{"the cover it was made on, no songwriters (linked by artist)", bare(buckley), Swap},
		{"the original artist's live take", cohenLive, Swap},
		{"another song of the same title", paramore, Keep},
	} {
		if got, _ := r.Decide(tc.t); got != tc.want {
			t.Errorf("prefer: %s: %v, want %v", tc.name, got, tc.want)
		}
	}

	noCovers, _ := NewEntry(ModeNoCovers, cohen, deezer.Track{})
	noCovers.Enabled = true
	r = RulesFor(noCovers)
	for _, tc := range []struct {
		name string
		t    deezer.Track
		want Action
	}{
		{"the original", cohen, Keep},
		{"the original artist's live take", cohenLive, Keep},
		{"a cover", buckley, Drop},
		{"a cover without songwriters (not recognised)", bare(buckley), Keep},
		{"another song of the same title", paramore, Keep},
	} {
		if got, _ := r.Decide(tc.t); got != tc.want {
			t.Errorf("noCovers: %s: %v, want %v", tc.name, got, tc.want)
		}
	}

	// "No covers" chosen on a cover, the original known: the cover it was
	// made on is one of the covers, the original artist is kept.
	fromCover, err := NewEntry(ModeNoCovers, buckley, cohen)
	if err != nil || fromCover.Subtitle != "Leonard Cohen" || len(fromCover.ArtistIDs) != 1 || fromCover.ArtistIDs[0] != "10" {
		t.Fatalf("no covers from a cover: %+v %v", fromCover, err)
	}
	fromCover.Enabled = true
	r = RulesFor(fromCover)
	for _, tc := range []struct {
		name string
		t    deezer.Track
		want Action
	}{
		{"the cover it was made on", buckley, Drop},
		{"the original", cohen, Keep},
		{"the original artist's live take", cohenLive, Keep},
		{"another cover", cale, Drop},
	} {
		if got, _ := r.Decide(tc.t); got != tc.want {
			t.Errorf("noCovers from a cover: %s: %v, want %v", tc.name, got, tc.want)
		}
	}
	if _, err := NewEntry(ModeNoCovers, buckley, track("9", "Suzanne", "10", "Leonard Cohen", "Leonard Cohen")); err == nil {
		t.Error("a recording of another song is refused")
	}

	// Same-artist tier only: an entry made where Deezer files no songwriter.
	nin := track("40", "Hurt", "4", "Nine Inch Nails")
	ninLive := track("41", "Hurt (Live)", "4", "Nine Inch Nails")
	cash := track("50", "Hurt", "5", "Johnny Cash")
	e, _ := NewEntry(ModePrefer, ninLive, nin)
	e.Enabled = true
	r = RulesFor(e)
	if got, _ := r.Decide(ninLive); got != Swap {
		t.Error("the live take is swapped for the studio one")
	}
	if got, _ := r.Decide(cash); got != Keep {
		t.Error("without songwriters a cover is not recognised")
	}
	// A switched-off entry does nothing.
	e.Enabled = false
	if got, _ := RulesFor(e).Decide(ninLive); got != Keep {
		t.Error("switched off")
	}
	// Generic titles link by songwriter only.
	g, _ := NewEntry(ModePrefer, track("a", "Intro (Live)", "1", "A"), track("b", "Intro", "1", "A"))
	g.Enabled = true
	if got, _ := RulesFor(g).Decide(track("c", "Intro", "1", "A")); got != Keep {
		t.Error("a generic title by the same artist is not linked")
	}
}

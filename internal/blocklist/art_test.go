package blocklist

import (
	"os"
	"path/filepath"
	"testing"
)

const (
	coverURL  = "https://cdn-images.dzcdn.net/images/cover/abc/250x250-000000-80-0-0.jpg"
	artistURL = "https://e-cdns-images.dzcdn.net/images/artist/def/250x250-000000-80-0-0.jpg"
)

func TestCleanImage(t *testing.T) {
	for in, want := range map[string]string{
		coverURL:                                  coverURL,
		artistURL:                                 artistURL,
		"https://api.deezer.com/genre/116/image":  "https://api.deezer.com/genre/116/image",
		"  " + coverURL + " ":                     coverURL,
		"http://cdn-images.dzcdn.net/x.jpg":       "",
		"https://evil.example/x.jpg":              "",
		"https://dzcdn.net.evil.example/x.jpg":    "",
		"https://notdzcdn.net/x.jpg":              "",
		"https://user@cdn-images.dzcdn.net/x.jpg": "",
		"https://cdn-images.dzcdn.net:8443/x.jpg": "",
		"javascript:alert(1)":                     "",
		"":                                        "",
		"https://cdn-images.dzcdn.net/" + string(make([]byte, MaxImageLen)): "",
	} {
		if got := CleanImage(in); got != want {
			t.Errorf("CleanImage(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestArtIsStoredAndFilledIn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "blocklist-1.json")
	s := mustOpen(t, path)

	// Added with its artwork: nothing to look up later.
	e, err := s.AddWithArt(KindTrack, "9", "One", Art{Subtitle: " Daft Punk ", Image: coverURL})
	if err != nil || e.Subtitle != "Daft Punk" || e.Image != coverURL || e.NeedsArt() {
		t.Fatalf("track with art: %+v, %v", e, err)
	}
	// Added without, or with an image that is not Deezer's: looked up later.
	if e, _ := s.AddWithArt(KindArtist, "27", "Daft Punk", Art{Image: "https://evil.example/x.jpg"}); e.Image != "" || !e.NeedsArt() {
		t.Fatalf("artist with a foreign image: %+v", e)
	}
	_, _ = s.Add(KindGenre, "116", "Rap/Hip Hop")
	_, _ = s.Add(KindGenre, "152", "Rock")
	if miss := s.MissingArt(0); len(miss) != 3 || miss[0].ID != "27" {
		t.Fatalf("missing art = %+v", miss)
	}
	if miss := s.MissingArt(1); len(miss) != 1 {
		t.Fatalf("MissingArt(1) = %+v", miss)
	}

	// Adding again without art keeps what is held.
	if e, _ := s.Add(KindTrack, "9", ""); e.Image != coverURL || e.Subtitle != "Daft Punk" {
		t.Fatalf("re-added track lost its art: %+v", e)
	}

	v := s.Version()
	n, err := s.SetArt([]ArtFill{
		{Kind: KindArtist, ID: "27", Art: Art{Image: artistURL}},
		{Kind: KindGenre, ID: "116"},                             // answered, nothing to show
		{Kind: KindTrack, ID: "9", Art: Art{Image: artistURL}},   // has an image already
		{Kind: KindGenre, ID: "999", Art: Art{Image: artistURL}}, // not on the list
	})
	if err != nil || n != 2 || s.Version() == v {
		t.Fatalf("SetArt = %d, %v (version %d -> %d)", n, err, v, s.Version())
	}
	if miss := s.MissingArt(0); len(miss) != 1 || miss[0].ID != "152" {
		t.Fatalf("still missing = %+v, want only genre 152", miss)
	}
	if n, _ := s.SetArt(nil); n != 0 {
		t.Fatal("an empty fill changed something")
	}

	// All of it survives a reload.
	got := map[string]Entry{}
	for _, e := range mustOpen(t, path).List() {
		got[key(e.Kind, e.ID)] = e
	}
	if e := got["track:9"]; e.Image != coverURL || e.Subtitle != "Daft Punk" {
		t.Errorf("reloaded track: %+v", e)
	}
	if e := got["artist:27"]; e.Image != artistURL || e.NeedsArt() {
		t.Errorf("reloaded artist: %+v", e)
	}
	if e := got["genre:116"]; e.Image != "" || e.NeedsArt() {
		t.Errorf("reloaded genre 116: %+v (looked up, nothing found: not to be asked again)", e)
	}
	if e := got["genre:152"]; !e.NeedsArt() {
		t.Errorf("reloaded genre 152: %+v", e)
	}
}

// A file written before entries had artwork loads as it is, and an image that
// was edited in by hand is dropped unless it is Deezer's.
func TestOldFilesLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "blocklist-1.json")
	old := `{"version":1,"entries":[
		{"kind":"artist","id":"27","name":"Daft Punk","enabled":true,"addedAt":"2026-11-01T10:00:00Z"},
		{"kind":"genre","id":"116","name":"Rap","enabled":false,"addedAt":"2026-11-01T10:00:00Z","image":"https://evil.example/x.jpg"}]}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	es := mustOpen(t, path).List()
	if len(es) != 2 || es[0].Name != "Daft Punk" || !es[0].Enabled || es[0].Image != "" || !es[0].NeedsArt() {
		t.Fatalf("old entry = %+v", es)
	}
	if es[1].Image != "" || es[1].Enabled {
		t.Fatalf("hand-edited image kept: %+v", es[1])
	}
}

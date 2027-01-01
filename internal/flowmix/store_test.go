package flowmix

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func validMix() Mix {
	return Mix{
		Name:  "  Metal + Techno ",
		Learn: true,
		Lanes: []Lane{
			{Kind: KindFlow},
			{Kind: KindProfile, ProfileID: "111", Label: "Techno", Weight: 2},
			{Kind: KindSeeds, Label: "Metal", Artists: []Seed{{ID: "27", Name: "Metallica"}, {ID: "27"}}, Tracks: []Seed{{ID: "3135556"}}},
		},
	}
}

func TestStoreCRUDPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flowmixes-42.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	v0 := s.Version()
	m, err := s.Create(validMix())
	if err != nil {
		t.Fatal(err)
	}
	if m.ID == "" || m.Name != "Metal + Techno" || m.Lanes[0].Label != "My Flow" || m.Lanes[0].ID != "l1" {
		t.Fatalf("created %+v", m)
	}
	if len(m.Lanes[2].Artists) != 1 { // duplicate seed dropped
		t.Fatalf("seeds %+v", m.Lanes[2].Artists)
	}
	if s.Version() == v0 {
		t.Fatal("version did not change")
	}
	m.Name = "Renamed"
	m.Learn = false
	if _, err := s.Update(m.ID, m); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update("nope", m); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update unknown: %v", err)
	}

	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := again.Get(m.ID)
	if !ok || got.Name != "Renamed" || got.Learn || len(got.Lanes) != 3 || got.Lanes[1].Weight != 2 {
		t.Fatalf("reloaded %+v", got)
	}
	if err := again.Delete(m.ID); err != nil {
		t.Fatal(err)
	}
	if err := again.Delete(m.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete twice: %v", err)
	}
	if len(again.List()) != 0 {
		t.Fatal("not deleted")
	}
	// No temp files left behind by the atomic writes.
	entries, _ := os.ReadDir(filepath.Dir(path))
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp") {
			t.Fatalf("temp file left: %s", e.Name())
		}
	}
}

func TestStoreSetModeChangesOnlyTheMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flowmixes-42.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.Create(validMix())
	if err != nil {
		t.Fatal(err)
	}
	v := s.Version()
	saved, before, err := s.SetMode(m.ID, ModeComfy)
	if err != nil || before != ModeDiscover || saved.EffectiveMode() != ModeComfy {
		t.Fatalf("set comfy: %+v before %q err %v", saved, before, err)
	}
	if saved.Name != m.Name || saved.Learn != m.Learn || len(saved.Lanes) != len(m.Lanes) || !saved.CreatedAt.Equal(m.CreatedAt) {
		t.Fatalf("more than the mode changed: %+v, was %+v", saved, m)
	}
	if s.Version() == v {
		t.Fatal("version did not change")
	}
	// The same mode again saves nothing.
	v = s.Version()
	if _, before, err := s.SetMode(m.ID, ModeComfy); err != nil || before != ModeComfy || s.Version() != v {
		t.Fatalf("same mode: before %q err %v version moved %v", before, err, s.Version() != v)
	}
	if _, _, err := s.SetMode(m.ID, "loud"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown mode: %v", err)
	}
	if _, _, err := s.SetMode("nope", ModeComfy); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown mix: %v", err)
	}
	// It is on disk.
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := again.Get(m.ID); !ok || got.EffectiveMode() != ModeComfy || len(got.Lanes) != len(m.Lanes) {
		t.Fatalf("reopened: %+v", got)
	}
	if back, before, err := s.SetMode(m.ID, ModeDiscover); err != nil || before != ModeComfy || back.Mode != "" {
		t.Fatalf("back to discover: %+v before %q err %v", back, before, err)
	}
}

func TestValidateRejects(t *testing.T) {
	cases := map[string]Mix{
		"no name":        {Lanes: []Lane{{Kind: KindFlow}}},
		"no lanes":       {Name: "x"},
		"two flows":      {Name: "x", Lanes: []Lane{{Kind: KindFlow}, {Kind: KindFlow}}},
		"bad profile":    {Name: "x", Lanes: []Lane{{Kind: KindProfile, ProfileID: "abc"}}},
		"dup profile":    {Name: "x", Lanes: []Lane{{Kind: KindProfile, ProfileID: "1"}, {Kind: KindProfile, ProfileID: "1"}}},
		"empty seeds":    {Name: "x", Lanes: []Lane{{Kind: KindSeeds}}},
		"bad seed id":    {Name: "x", Lanes: []Lane{{Kind: KindSeeds, Artists: []Seed{{ID: "../x"}}}}},
		"unknown kind":   {Name: "x", Lanes: []Lane{{Kind: "radio"}}},
		"weight too big": {Name: "x", Lanes: []Lane{{Kind: KindFlow, Weight: MaxWeight + 1}}},
	}
	for name, m := range cases {
		if err := Validate(&m); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	many := Mix{Name: "x"}
	for i := 0; i <= MaxLanes; i++ {
		many.Lanes = append(many.Lanes, Lane{Kind: KindSeeds, Artists: []Seed{{ID: "1"}}})
	}
	if err := Validate(&many); !errors.Is(err, ErrInvalid) {
		t.Errorf("too many lanes: %v", err)
	}
}

func TestStoreDropsBadEntriesOnLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flowmixes-1.json")
	body := `{"version":1,"mixes":[
		{"id":"m1","name":"ok","lanes":[{"kind":"flow"}],"learn":true},
		{"id":"m1","name":"dup","lanes":[{"kind":"flow"}]},
		{"id":"m2","name":"","lanes":[{"kind":"flow"}]},
		{"id":"../m3","name":"bad id","lanes":[{"kind":"flow"}]}
	],"profiles":[{"id":"5","label":"Techno"},{"id":"x"}]}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if l := s.List(); len(l) != 1 || l[0].ID != "m1" {
		t.Fatalf("mixes %+v", l)
	}
	if p := s.Profiles(); len(p) != 1 || p[0].Label != "Techno" {
		t.Fatalf("profiles %+v", p)
	}
}

func TestStoreUnreadableFileStartsEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flowmixes-1.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err == nil {
		t.Fatal("want a parse error")
	}
	if len(s.List()) != 0 {
		t.Fatal("not empty")
	}
}

func TestStoreFailedSaveIsUndone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permissions do not stop writes on Windows")
	}
	dir := t.TempDir()
	s, _ := Open(filepath.Join(dir, "sub", "flowmixes-1.json"))
	if err := os.WriteFile(filepath.Join(dir, "sub"), nil, 0o600); err != nil { // a file where the dir should be
		t.Fatal(err)
	}
	if _, err := s.Create(validMix()); err == nil {
		t.Fatal("want a save error")
	}
	if len(s.List()) != 0 {
		t.Fatal("failed create was kept")
	}
}

func TestResolveDefaultsByNameThenID(t *testing.T) {
	s, _ := Open("")
	profiles := []ProfileRef{
		{ID: "1", Name: "Andrés", Self: true},
		{ID: "2", Name: "bot"},
		{ID: "3", Name: "Andrés 2"},
		{ID: "4", Name: "Mercurio"},
		{ID: "5", Name: "zayda"},
		{ID: "6", Name: "Someone"},
	}
	styles := s.Resolve(profiles)
	if len(styles) != 5 {
		t.Fatalf("styles %+v", styles)
	}
	want := map[string]ProfileStyle{
		"2": {Label: "Techno", Suggest: true},
		"3": {Label: "Classical"},
		"4": {Label: "Chill", Suggest: true},
		"5": {Hidden: true},
		"6": {},
	}
	for _, st := range styles {
		w := want[st.ID]
		if st.Label != w.Label || st.Hidden != w.Hidden || st.Suggest != w.Suggest {
			t.Errorf("profile %s: %+v, want %+v", st.ID, st, w)
		}
	}
	// The listener relabels a profile; a rename on Deezer does not undo it.
	if _, err := s.SetProfileStyle(ProfileStyle{ID: "2", Name: "bot", Label: "Hard techno", Suggest: true}); err != nil {
		t.Fatal(err)
	}
	profiles[1].Name = "zayda"
	for _, st := range s.Resolve(profiles) {
		if st.ID == "2" && (st.Label != "Hard techno" || st.Hidden) {
			t.Fatalf("matched by name again: %+v", st)
		}
	}

	m, ok := Suggestion(styles)
	if !ok || m.Name != "Metal + Techno + Chill" || len(m.Lanes) != 3 ||
		m.Lanes[1].ProfileID != "2" || m.Lanes[2].ProfileID != "4" {
		t.Fatalf("suggestion %+v", m)
	}
}

func TestImportLanesCleaned(t *testing.T) {
	s, _ := Open("")
	err := s.SetImport(Import{Source: "spotify", Lanes: []Lane{
		{Kind: KindSeeds, Label: "Metal", Artists: []Seed{{ID: "27", Name: "Metallica"}}},
		{Kind: KindSeeds, Label: "empty"},
		{Kind: KindFlow},
	}})
	if err != nil {
		t.Fatal(err)
	}
	imp := s.Import()
	if imp == nil || len(imp.Lanes) != 1 || imp.Lanes[0].ID != "s1" || imp.At.IsZero() {
		t.Fatalf("import %+v", imp)
	}
}

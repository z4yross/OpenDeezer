package podmarks

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestListened(t *testing.T) {
	for _, c := range []struct {
		pos, dur int64
		want     bool
	}{
		{0, 3_600_000, false},
		{1_000, 0, false},
		// A 30 s clip: not on its first second, only in its last 1.5 s.
		{1_000, 30_000, false},
		{28_000, 30_000, false},
		{28_500, 30_000, true},
		// Two minutes: not halfway, only in the last 6 s.
		{60_000, 120_000, false},
		{113_000, 120_000, false},
		{114_000, 120_000, true},
		// An hour: 95% is three minutes before the end.
		{1_800_000, 3_600_000, false},
		{3_419_000, 3_600_000, false},
		{3_420_000, 3_600_000, true},
		// Three hours: never more than three minutes before the end.
		{10_000_000, 10_800_000, false},
		{10_619_000, 10_800_000, false},
		{10_620_000, 10_800_000, true},
	} {
		if got := Listened(c.pos, c.dur); got != c.want {
			t.Errorf("Listened(%d, %d) = %v, want %v", c.pos, c.dur, got, c.want)
		}
	}
}

func TestValidIDAndFileName(t *testing.T) {
	if !ValidID("600202232") || ValidID("") || ValidID("12a") || ValidID("../x") || ValidID("123456789012345678901234567890123") {
		t.Fatal("ValidID accepts digits only, 1 to 32")
	}
	if name, ok := FileName("42"); !ok || name != "podcast-marks-42.json" {
		t.Fatalf("FileName: %q %v", name, ok)
	}
	if _, ok := FileName("a/b"); ok {
		t.Fatal("a user id that is not digits names no file")
	}
}

func TestRecordMarksPlayedAtTheEndAndKeepsIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "podcast-marks-1.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Record("10", 60_000, 600_000); err != nil {
		t.Fatal(err)
	}
	if m, _ := s.Get("10"); m.Played || m.PositionMS != 60_000 || m.DurationMS != 600_000 || m.Override {
		t.Fatalf("started: %+v", m)
	}
	_ = s.Record("10", 590_000, 0) // length unknown this time: the stored one counts
	if m, _ := s.Get("10"); !m.Played || m.DurationMS != 600_000 {
		t.Fatalf("the last seconds mark it played: %+v", m)
	}
	_ = s.Record("10", 5_000, 600_000) // played again from the start
	if m, _ := s.Get("10"); !m.Played || m.PositionMS != 5_000 {
		t.Fatalf("played stays set: %+v", m)
	}
	if err := s.Record("x", 1, 1); err != ErrInvalid {
		t.Fatalf("bad id: %v", err)
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if m, ok := again.Get("10"); !ok || !m.Played || m.PositionMS != 5_000 {
		t.Fatalf("reloaded: %+v %v", m, ok)
	}
}

func TestSetPlayedOverridesAndUnplayedStartsOver(t *testing.T) {
	path := filepath.Join(t.TempDir(), "podcast-marks-1.json")
	s, _ := Open(path)
	_ = s.Record("7", 300_000, 600_000)
	if err := s.SetPlayed("7", true); err != nil {
		t.Fatal(err)
	}
	if m, _ := s.Get("7"); !m.Played || !m.Override || m.PositionMS != 300_000 {
		t.Fatalf("played: %+v", m)
	}
	if err := s.SetPlayed("7", false); err != nil {
		t.Fatal(err)
	}
	if m, _ := s.Get("7"); m.Played || !m.Override || m.PositionMS != 0 {
		t.Fatalf("unplayed: %+v", m)
	}
	_ = s.Record("7", 20_000, 600_000)
	if m, _ := s.Get("7"); m.Played || !m.Override {
		t.Fatalf("listening after unplayed keeps the override: %+v", m)
	}
	if err := s.SetPlayed("", true); err != ErrInvalid {
		t.Fatalf("empty id: %v", err)
	}
	// SetPlayed writes at once.
	again, _ := Open(path)
	if m, ok := again.Get("7"); !ok || m.Played {
		t.Fatalf("on disk: %+v %v", m, ok)
	}
}

func TestSmallStepsWaitForFlush(t *testing.T) {
	path := filepath.Join(t.TempDir(), "podcast-marks-1.json")
	s, _ := Open(path)
	_ = s.Record("3", 10_000, 600_000) // new: written
	_ = s.Record("3", 15_000, 600_000) // 5 s on: memory only
	disk, _ := Open(path)
	if m, _ := disk.Get("3"); m.PositionMS != 10_000 {
		t.Fatalf("a small step is not written on its own: %+v", m)
	}
	_ = s.Flush()
	disk, _ = Open(path)
	if m, _ := disk.Get("3"); m.PositionMS != 15_000 {
		t.Fatalf("flushed: %+v", m)
	}
}

func TestListIsNewestFirstAndBounded(t *testing.T) {
	s, _ := Open("")
	at := time.Unix(1_700_000_000, 0)
	s.now = func() time.Time { at = at.Add(time.Second); return at }
	for i := 1; i <= MaxEntries+5; i++ {
		_ = s.Record(strconv.Itoa(i), 1_000, 600_000)
	}
	list := s.List()
	if len(list) != MaxEntries {
		t.Fatalf("bounded: %d", len(list))
	}
	if list[0].EpisodeID != strconv.Itoa(MaxEntries+5) {
		t.Fatalf("newest first: %s", list[0].EpisodeID)
	}
	if _, ok := s.Get("1"); ok {
		t.Fatal("the oldest mark goes first")
	}
}

func TestMergeAndStart(t *testing.T) {
	if _, ok := Merge(nil, nil); ok {
		t.Fatal("nothing known")
	}
	if w, _ := Merge(&Where{PositionMS: 900_000}, &Where{PositionMS: 60_000}); w.PositionMS != 900_000 || w.Played {
		t.Fatalf("the further position: %+v", w)
	}
	if w, _ := Merge(&Where{PositionMS: 900_000, Played: true}, &Where{PositionMS: 60_000}); !w.Played {
		t.Fatalf("played by either: %+v", w)
	}
	if w, _ := Merge(&Where{PositionMS: 900_000, Played: true}, &Where{Override: true}); w.Played || w.PositionMS != 0 {
		t.Fatalf("a mark by hand wins: %+v", w)
	}
	if w, _ := Merge(nil, &Where{PositionMS: 70_000}); w.PositionMS != 70_000 {
		t.Fatalf("local only: %+v", w)
	}

	for _, c := range []struct {
		w    Where
		dur  int64
		want int64
	}{
		{Where{PositionMS: 900_000}, 3_600_000, 895_000}, // 5 s of context
		{Where{PositionMS: 900_000, Played: true}, 3_600_000, 0},
		{Where{PositionMS: 3_500_000}, 3_600_000, 0}, // at the end: heard
		{Where{PositionMS: 8_000}, 3_600_000, 0},     // barely started
		{Where{PositionMS: 900_000}, 0, 895_000},     // length unknown
		{Where{}, 3_600_000, 0},
	} {
		if got := StartMS(c.w, c.dur); got != c.want {
			t.Errorf("StartMS(%+v, %d) = %d, want %d", c.w, c.dur, got, c.want)
		}
	}
}

func TestBrokenFileStartsEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "podcast-marks-1.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err == nil || len(s.List()) != 0 {
		t.Fatalf("broken file: %v %d", err, len(s.List()))
	}
	if err := s.SetPlayed("1", true); err != nil {
		t.Fatal(err)
	}
	if again, err := Open(path); err != nil || len(again.List()) != 1 {
		t.Fatalf("replaced by the next change: %v", err)
	}
}

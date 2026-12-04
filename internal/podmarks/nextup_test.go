package podmarks

import "testing"

// StandingVersion moves when an episode's standing changes, not when its
// position only moves on.
func TestStandingVersion(t *testing.T) {
	s, _ := Open("")
	v := s.StandingVersion()
	step := func(what string, change bool, f func() error) {
		t.Helper()
		if err := f(); err != nil {
			t.Fatal(err)
		}
		if got := s.StandingVersion() != v; got != change {
			t.Fatalf("%s: changed=%v, want %v", what, got, change)
		}
		v = s.StandingVersion()
	}
	step("new episode", true, func() error { return s.Record("1", 60_000, 3_600_000) })
	step("position moves on", false, func() error { return s.Record("1", 120_000, 3_600_000) })
	step("heard to the end", true, func() error { return s.Record("1", 3_599_000, 3_600_000) })
	step("marked unplayed", true, func() error { return s.SetPlayed("1", false) })
	step("marked unplayed again", false, func() error { return s.SetPlayed("1", false) })
}

func TestNextUp(t *testing.T) {
	const hour = 3_600_000
	var (
		fresh   = Standing{DurationMS: hour}
		heard   = Standing{Known: true, Where: Where{Played: true}, DurationMS: hour}
		atEnd   = Standing{Known: true, Where: Where{PositionMS: hour - 60_000}, DurationMS: hour} // within the tail
		half    = Standing{Known: true, Where: Where{PositionMS: hour / 2}, DurationMS: hour}
		unheard = Standing{Known: true, Where: Where{PositionMS: 0, Played: false, Override: true}, DurationMS: hour}
	)
	for _, c := range []struct {
		name  string
		list  []Standing // newest first
		index int
		state string
	}{
		{"empty", nil, -1, ""},
		{"nothing touched", []Standing{fresh, fresh, fresh}, 0, NextLatest},
		{"marked unplayed counts as untouched", []Standing{fresh, unheard}, 0, NextLatest},
		{"in progress", []Standing{fresh, half, heard}, 1, NextResume},
		{"next after the last heard", []Standing{fresh, fresh, heard, fresh}, 1, NextEpisode},
		{"heard by position", []Standing{fresh, atEnd}, 0, NextEpisode},
		{"a skipped newer one is not jumped", []Standing{fresh, heard, fresh, heard}, 0, NextEpisode},
		{"an older half-heard one is left behind", []Standing{fresh, heard, half}, 0, NextEpisode},
		{"all heard: waiting on the newest", []Standing{heard, atEnd, fresh}, 0, NextWaiting},
		{"newest in progress", []Standing{half, heard}, 0, NextResume},
	} {
		i, s := NextUp(c.list)
		if i != c.index || s != c.state {
			t.Errorf("%s: NextUp = %d %q, want %d %q", c.name, i, s, c.index, c.state)
		}
	}
}

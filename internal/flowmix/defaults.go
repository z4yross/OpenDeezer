package flowmix

import (
	"strings"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/impex"
)

// DefaultStyle is the first label of a Family profile, picked by its name
// until the listener sets one. Once a profile's style is stored it is matched
// by id; the name is only for the first defaults.
type DefaultStyle struct {
	Label   string
	Hidden  bool // never offered, never played
	Suggest bool // part of the suggested first mix
}

// DefaultStyles are the built-in first labels, by normalised profile name
// (see impex.Normalize). A variable so a build or a test can replace it.
var DefaultStyles = map[string]DefaultStyle{
	"bot":      {Label: "Techno", Suggest: true},
	"andres 2": {Label: "Classical"},
	"mercurio": {Label: "Chill", Suggest: true},
	"zayda":    {Hidden: true},
}

// ProfileRef is a Family profile as the session lists it. Self is the
// session's own user: its Flow is the "flow" lane, not a profile lane.
type ProfileRef struct {
	ID   string
	Name string
	Self bool
}

// Resolve merges the stored styles with the session's profiles: a profile
// with a stored style keeps it; one without gets its default by name (stored,
// so later renames do not move it), or an empty label. The session's own
// user is the listener's own Flow and is left out. It returns the styles
// of the listed profiles, in their order.
func (s *Store) Resolve(profiles []ProfileRef) []ProfileStyle {
	stored := map[string]ProfileStyle{}
	for _, p := range s.Profiles() {
		stored[p.ID] = p
	}
	out := make([]ProfileStyle, 0, len(profiles))
	for _, p := range profiles {
		if p.Self || !validProfileID(p.ID) {
			continue
		}
		if st, ok := stored[p.ID]; ok {
			out = append(out, st)
			continue
		}
		st := ProfileStyle{ID: p.ID, Name: p.Name}
		if d, ok := DefaultStyles[impex.Normalize(p.Name)]; ok {
			st.Label, st.Hidden, st.Suggest = d.Label, d.Hidden, d.Suggest
		}
		if saved, err := s.SetProfileStyle(st); err == nil {
			st = saved
		}
		out = append(out, st)
	}
	return out
}

// Suggestion is the suggested first mix: the listener's own Flow and every
// profile marked Suggest that is not hidden. ok is false when no profile is
// suggested (a mix of one Flow is just Flow).
func Suggestion(styles []ProfileStyle) (Mix, bool) {
	m := Mix{Learn: true, Lanes: []Lane{{Kind: KindFlow, Label: "My Flow"}}}
	names := []string{"Metal"}
	for _, st := range styles {
		if !st.Suggest || st.Hidden {
			continue
		}
		label := st.Label
		if label == "" {
			label = st.Name
		}
		m.Lanes = append(m.Lanes, Lane{Kind: KindProfile, ProfileID: st.ID, Label: label})
		names = append(names, label)
	}
	if len(m.Lanes) < 2 {
		return Mix{}, false
	}
	m.Name = strings.Join(names, " + ")
	if Validate(&m) != nil {
		return Mix{}, false
	}
	return m, true
}

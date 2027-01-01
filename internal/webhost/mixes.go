package webhost

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/websession"
)

// Saved mixes for a device that joined with the link. Joined devices include
// party guests, so a device gets playback control and no more:
//
//   - GET /api/mixes: the saved mixes with their name, mode and lane labels,
//     enough to pick one and start it (POST /api/player/play {"mixId"}). The
//     Family profiles, the seeds of the lanes, the suggestion, the Spotify
//     import and the lane diagnostics are left out, and the name of a Family
//     profile is taken out of the labels and names that carry it.
//   - PUT /api/mixes/{id}/mode: Comfy or Discover, for the mix the queue
//     plays.
//
// The playing-mix condition is about where the switch applies, not a lock on
// the other mixes: a device may start any saved mix and then set its mode, so
// it can change the mode of every one of them.
//
// Creating, editing and deleting mixes, and the profile labels, stay in
// localOnlyRoutes: the desktop UI only.
//
// While a mix plays, every track of the queue says which lane sent it (the
// "lane" of the track wire shape), in the queue, the player state, the polled
// state and the event stream. A device reads there what it reads of that
// label in GET /api/mixes (deviceBody).

// sourceFlowLanes is QueueSource.Kind while the queue plays a saved mix
// (queue.SourceFlowLanes).
const sourceFlowLanes = "flow_lanes"

// mixesForDevices serves a device with its own handler and everybody else
// (the desktop UI: RequireRole lets nobody else in) with host.
func (s *Server) mixesForDevices(host http.Handler, device http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, _ := websession.FromContext(r.Context()); id.Role == websession.RoleDevice {
			device(w, r)
			return
		}
		host.ServeHTTP(w, r)
	})
}

// profileLaneLabel is what a device reads where a label would name a Family
// member (a lane's label is the profile's name until the owner writes a style
// for it, in the editor and in the suggested mix).
const profileLaneLabel = "Profile"

// withoutNames takes the Family profile names out of a text, as whole words
// and whatever their case.
func withoutNames(text string, names []string) string {
	for _, name := range names {
		text = replaceWord(text, name, profileLaneLabel)
	}
	return text
}

// replaceWord replaces every occurrence of word in text that is not part of a
// longer word, ignoring case.
func replaceWord(text, word, with string) string {
	t, w := []rune(text), []rune(strings.ToLower(word))
	if len(w) == 0 {
		return text
	}
	wordRune := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	var out []rune
	for i := 0; i < len(t); {
		match := i+len(w) <= len(t) && (i == 0 || !wordRune(t[i-1])) && (i+len(w) == len(t) || !wordRune(t[i+len(w)]))
		for j := 0; match && j < len(w); j++ {
			match = unicode.ToLower(t[i+j]) == w[j]
		}
		if match {
			out = append(out, []rune(with)...)
			i += len(w)
			continue
		}
		out = append(out, t[i])
		i++
	}
	return string(out)
}

// deviceMixes is what a device sees of the saved mixes. No Family member's
// name is in it: a profile lane keeps its label only when that is the style
// the owner wrote for the profile, and a name inside any other label or in
// the name of a mix (the suggested mix is named after its lanes) is replaced.
func deviceMixes(all webapi.Mixes) webapi.Mixes {
	var names []string
	styles := map[string]webapi.MixProfile{}
	for _, p := range all.Profiles {
		styles[p.ID] = p
		if name := strings.TrimSpace(p.Name); name != "" {
			names = append(names, name)
		}
	}
	out := webapi.Mixes{Version: all.Version, Mixes: make([]webapi.Mix, 0, len(all.Mixes)), Profiles: []webapi.MixProfile{}}
	for _, m := range all.Mixes {
		lanes := make([]webapi.MixLane, len(m.Lanes))
		for i, l := range m.Lanes {
			label := withoutNames(l.Label, names)
			if l.Kind == "profile" {
				// Only the owner's style for that profile is known not to be a
				// name; anything else (the name, a label typed in the editor, a
				// profile that could not be read) is not sent.
				style := strings.TrimSpace(styles[l.ProfileID].Label)
				if style == "" || !strings.EqualFold(strings.TrimSpace(l.Label), style) {
					label = profileLaneLabel
				} else {
					label = withoutNames(style, names)
				}
			}
			lanes[i] = webapi.MixLane{ID: l.ID, Kind: l.Kind, Label: label, Weight: l.Weight}
		}
		out.Mixes = append(out.Mixes, webapi.Mix{ID: m.ID, Name: withoutNames(m.Name, names), Lanes: lanes, Learn: m.Learn, Mode: m.Mode})
	}
	if p := all.Playing; p != nil {
		out.Playing = &webapi.MixPlaying{MixID: p.MixID, Mode: p.Mode, Lanes: []webapi.MixLaneStatus{}}
	}
	return out
}

// handleDeviceMixes answers a device's GET /api/mixes.
func (s *Server) handleDeviceMixes(w http.ResponseWriter, r *http.Request) {
	f, ok := s.eng.(webapi.FlowMixes)
	if !ok {
		writeError(w, http.StatusNotImplemented, "mixes are not available")
		return
	}
	all, err := f.Mixes()
	var se *webapi.StatusError
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, deviceMixes(all))
	case errors.Is(err, webapi.ErrNotLoggedIn):
		writeError(w, http.StatusUnauthorized, webapi.ErrNotLoggedIn.Error())
	case errors.As(err, &se):
		writeError(w, se.Code, se.Error())
	default:
		s.writeErr(w, r, err)
	}
}

// handleDeviceMixMode lets a device set Comfy or Discover on the mix the
// queue plays; the engine API checks the body and answers. For a mix that
// does not play it is 409 mix_not_playing: the switch belongs to what is
// heard. That protects no mix, since a device can start any of them first.
func (s *Server) handleDeviceMixMode(w http.ResponseWriter, r *http.Request) {
	src := s.eng.PlayerState().QueueSource
	if src.Kind != sourceFlowLanes || src.ID == "" || src.ID != r.PathValue("id") {
		s.writeErr(w, r, conflict("mix_not_playing"))
		return
	}
	s.api.ServeHTTP(w, r)
}

// laneKey is how a track that says its lane starts to say it in JSON.
var laneKey = []byte(`"lane":`)

// deviceBody is webapi.Options.BodyFor: the answers and events of the engine
// API reach a joined device without the name of a Family member in the lane
// of a track. Everybody else reads them as they are.
func (s *Server) deviceBody(r *http.Request) func([]byte) []byte {
	if id, _ := websession.FromContext(r.Context()); id.Role != websession.RoleDevice {
		return nil
	}
	return func(body []byte) []byte {
		if !bytes.Contains(body, laneKey) {
			return body
		}
		var labels map[string]string
		if f, ok := s.eng.(webapi.FlowMixes); ok {
			if all, err := f.Mixes(); err == nil {
				labels = deviceLaneLabels(all)
			}
		}
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber() // numbers go out as they came
		var v any
		if err := dec.Decode(&v); err != nil {
			return []byte("null")
		}
		relabelLanes(v, labels)
		out, err := json.Marshal(v)
		if err != nil {
			return []byte("null")
		}
		return out
	}
}

// deviceLaneLabels maps the label of every lane of the saved mixes to what a
// device reads of it in GET /api/mixes (deviceMixes). Where lanes share a
// label and one of them is not sent as it is, that reading is the one kept.
func deviceLaneLabels(all webapi.Mixes) map[string]string {
	shown := deviceMixes(all)
	out := map[string]string{}
	for i, m := range all.Mixes {
		for j, l := range m.Lanes {
			if prev, ok := out[l.Label]; ok && prev != l.Label {
				continue
			}
			out[l.Label] = shown.Mixes[i].Lanes[j].Label
		}
	}
	return out
}

// relabelLanes rewrites the "lane" of every object in v, a decoded JSON
// value. A label that no saved mix has (the mix was edited or deleted while
// its tracks stayed queued, or the mixes could not be read) is left out: it
// may be the name the lane had before.
func relabelLanes(v any, labels map[string]string) {
	switch t := v.(type) {
	case map[string]any:
		if lane, ok := t["lane"].(string); ok {
			if shown, ok := labels[lane]; ok {
				t["lane"] = shown
			} else {
				delete(t, "lane")
			}
		}
		for _, child := range t {
			relabelLanes(child, labels)
		}
	case []any:
		for _, child := range t {
			relabelLanes(child, labels)
		}
	}
}

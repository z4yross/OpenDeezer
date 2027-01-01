package webhost

import (
	"errors"
	"net/http"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/websession"
)

// Saved mixes for a device that joined with the link. Joined devices include
// party guests, so a device gets playback control and no more:
//
//   - GET /api/mixes: the saved mixes with their name, mode and lane labels,
//     enough to pick one and start it (POST /api/player/play {"mixId"}). The
//     Family profiles, the seeds of the lanes, the suggestion, the Spotify
//     import and the lane diagnostics are left out.
//   - PUT /api/mixes/{id}/mode: Comfy or Discover, for the mix the queue
//     plays only.
//
// Creating, editing and deleting mixes, and the profile labels, stay in
// localOnlyRoutes: the desktop UI only.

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

// deviceMixes is what a device sees of the saved mixes.
func deviceMixes(all webapi.Mixes) webapi.Mixes {
	out := webapi.Mixes{Version: all.Version, Mixes: make([]webapi.Mix, 0, len(all.Mixes)), Profiles: []webapi.MixProfile{}}
	for _, m := range all.Mixes {
		lanes := make([]webapi.MixLane, len(m.Lanes))
		for i, l := range m.Lanes {
			lanes[i] = webapi.MixLane{ID: l.ID, Kind: l.Kind, Label: l.Label, Weight: l.Weight}
		}
		out.Mixes = append(out.Mixes, webapi.Mix{ID: m.ID, Name: m.Name, Lanes: lanes, Learn: m.Learn, Mode: m.Mode})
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
// queue plays; the engine API checks the body and answers. Any other mix is
// the owner's to change: 409 mix_not_playing.
func (s *Server) handleDeviceMixMode(w http.ResponseWriter, r *http.Request) {
	src := s.eng.PlayerState().QueueSource
	if src.Kind != sourceFlowLanes || src.ID == "" || src.ID != r.PathValue("id") {
		s.writeErr(w, r, conflict("mix_not_playing"))
		return
	}
	s.api.ServeHTTP(w, r)
}

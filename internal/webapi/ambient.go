package webapi

import (
	"errors"
	"net/http"
)

// Ambient is the "ambient lights" switch: while it is on, the engine
// publishes the colours of the playing cover (the inks the web UI tints its
// background with) for a home automation integration to put on the owner's
// lights. An engine that has it implements this interface next to Engine;
// without it both /api/ambient routes answer 501 and the event stream and
// GET /api/state carry no "ambient".
type Ambient interface {
	// AmbientStatus is the body of GET /api/ambient and of the "ambient"
	// event. Cheap: it is read on every event stream tick.
	AmbientStatus() AmbientStatus
	// SetAmbientEnabled persists the switch.
	SetAmbientEnabled(on bool) error
}

// AmbientStatus is the body of GET and PATCH /api/ambient.
type AmbientStatus struct {
	// Enabled is the owner's switch (persisted; off by default).
	Enabled bool `json:"enabled"`
	// TrackID is the track the inks belong to ("" while idle). On a track
	// change it stays on the previous track until the new cover has been
	// read (at most 1.5 s), so the colours change once per track.
	TrackID string `json:"trackId"`
	// Inks are three "#rrggbb" colours, the most present first. Empty while
	// Enabled is false, and until the first cover has been read.
	Inks []string `json:"inks"`
}

// AmbientPatch is the body of PATCH /api/ambient.
type AmbientPatch struct {
	Enabled *bool `json:"enabled"`
}

func (h *Handler) ambient() (Ambient, error) {
	a, ok := h.eng.(Ambient)
	if !ok {
		return nil, &StatusError{Code: http.StatusNotImplemented, Err: errors.New("ambient lights are not available")}
	}
	return a, nil
}

// ambientStatus is the status for the event stream and GET /api/state, nil
// for an engine without the switch.
func (h *Handler) ambientStatus() *AmbientStatus {
	a, ok := h.eng.(Ambient)
	if !ok {
		return nil
	}
	st := a.AmbientStatus()
	if st.Inks == nil {
		st.Inks = []string{}
	}
	return &st
}

func (h *Handler) ambientGet(*http.Request) (any, error) {
	if _, err := h.ambient(); err != nil {
		return nil, err
	}
	return h.ambientStatus(), nil
}

func (h *Handler) ambientPatch(r *http.Request) (any, error) {
	a, err := h.ambient()
	if err != nil {
		return nil, err
	}
	var p AmbientPatch
	if err := decode(r, &p); err != nil {
		return nil, err
	}
	if p.Enabled == nil {
		return nil, BadRequestf("enabled is required")
	}
	if err := a.SetAmbientEnabled(*p.Enabled); err != nil {
		return nil, err
	}
	h.Notify()
	return h.ambientStatus(), nil
}

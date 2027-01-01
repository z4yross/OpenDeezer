package webapi

import (
	"errors"
	"html"
	"net/http"
	"strings"
)

// ---- varied Flow: saved mixes ----

// FlowMixes is the varied Flow: named mixes of lanes (the listener's Flow, a
// Deezer Family profile's Flow, radios from seed artists and tracks) that
// play interleaved as one endless queue (POST /api/player/play {"mixId"}).
// An engine that has it implements this interface next to Engine; without
// it the /api/mixes routes answer 501. The web host serves them to the
// computer's own UI; a joined device gets a reduced list and the mode of the
// mix that plays, nothing else (webhost/mixes.go).
type FlowMixes interface {
	Mixes() (Mixes, error)
	MixCreate(m Mix) (Mix, error)
	MixUpdate(id string, m Mix) (Mix, error)
	MixDelete(id string) error
	// MixSetMode changes only the mode ("comfy" or "discover") of a saved
	// mix. A mix that plays is refilled in the new mode.
	MixSetMode(id, mode string) (Mix, error)
	// MixProfileSet stores the style label of a Family profile and whether it
	// is hidden from the lanes. Unknown profiles are a 404.
	MixProfileSet(id string, p MixProfilePatch) (Mixes, error)
}

// MixSeed is one seed artist or track of a seeds lane.
type MixSeed struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// MixLane is one lane of a mix. Kind is "flow" (the listener's own Flow),
// "profile" (the Flow of the Family profile ProfileID) or "seeds" (radios
// from Artists and Tracks, one seed after the other). Weight 1..10 is the
// lane's share; 0 or absent is 1.
type MixLane struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Label     string    `json:"label"`
	ProfileID string    `json:"profileId,omitempty"`
	Artists   []MixSeed `json:"artists,omitempty"`
	Tracks    []MixSeed `json:"tracks,omitempty"`
	Weight    int       `json:"weight,omitempty"`
}

// Mix is one saved varied Flow. Learn false means playing it is not reported
// to Deezer nor written to the local history (see PrivateState). Mode is
// "comfy" or "discover" (docs/flow-modes.md); absent from a request it is
// "discover", and answers always carry it.
type Mix struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Lanes     []MixLane `json:"lanes"`
	Learn     bool      `json:"learn"`
	Mode      string    `json:"mode,omitempty"`
	CreatedAt string    `json:"createdAt,omitempty"` // RFC 3339, UTC
	UpdatedAt string    `json:"updatedAt,omitempty"`
}

// MixProfile is a Family profile that can be a lane, with the listener's
// style label. Hidden profiles are listed (so they can be shown again) but
// cannot be a lane.
type MixProfile struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Picture string `json:"picture"`
	Label   string `json:"label"`
	Hidden  bool   `json:"hidden"`
}

// MixImport is what the last taste import suggested.
type MixImport struct {
	Source    string    `json:"source"`
	At        string    `json:"at"`
	Lanes     []MixLane `json:"lanes"`
	Artists   int       `json:"artists"`
	Tracks    int       `json:"tracks"`
	Unmatched int       `json:"unmatched"`
}

// Mixes is the body of GET /api/mixes.
type Mixes struct {
	Version  uint64       `json:"version"`
	Mixes    []Mix        `json:"mixes"`
	Profiles []MixProfile `json:"profiles"`
	// Suggestion is a first mix to offer while none is saved; null then.
	Suggestion *Mix       `json:"suggestion"`
	Import     *MixImport `json:"import"`
	// Playing is how the lanes of the mix the queue plays are doing; null
	// when the queue plays no mix.
	Playing *MixPlaying `json:"playing"`
}

// States of a lane of the playing mix (MixLaneStatus.State).
const (
	LaneIdle     = "idle"     // not fetched yet
	LaneLoading  = "loading"  // a fetch is in flight
	LaneOK       = "ok"       // the last fetch brought new tracks
	LaneEmpty    = "empty"    // the source returned no tracks
	LaneFiltered = "filtered" // every track was dropped by "not for me" or the versions preference
	LaneRepeats  = "repeats"  // only tracks the mix already had
	LaneFailed   = "failed"   // the fetch failed; retried later
)

// MixPlaying is the state of each lane of the mix the queue plays.
type MixPlaying struct {
	MixID string `json:"mixId"`
	// Mode is the mode the lanes play in ("comfy" or "discover").
	Mode  string          `json:"mode"`
	Lanes []MixLaneStatus `json:"lanes"`
}

// MixLaneStatus is one lane's last fetch: what the source returned
// (Fetched), what the filters kept (Kept), what was new to the mix (Added),
// and how many tracks wait in the lane for the next refills (Waiting).
type MixLaneStatus struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	State   string `json:"state"`
	Fetched int    `json:"fetched"`
	Kept    int    `json:"kept"`
	Added   int    `json:"added"`
	Waiting int    `json:"waiting"`
	// Relax is the lane's relaxation level, 0 (strict) to 3: how far the
	// mode's rules gave way because the lane had too little.
	Relax int    `json:"relax"`
	Error string `json:"error,omitempty"`
	At    string `json:"at,omitempty"` // RFC 3339, UTC: when the last fetch ended
}

// MixProfilePatch is the body of PATCH /api/mixes/profiles/{id}.
type MixProfilePatch struct {
	Label  *string `json:"label"`
	Hidden *bool   `json:"hidden"`
}

// Limits of the mix routes (the engine applies the rest).
const maxMixBody = 256 << 10

func (h *Handler) flowMixes() (FlowMixes, error) {
	f, ok := h.eng.(FlowMixes)
	if !ok {
		return nil, &StatusError{Code: http.StatusNotImplemented, Err: errors.New("mixes are not available")}
	}
	return f, nil
}

func decodeMix(r *http.Request) (Mix, error) {
	if r.ContentLength > maxMixBody {
		return Mix{}, BadRequestf("request body too large")
	}
	var m Mix
	if err := decode(r, &m); err != nil {
		return Mix{}, err
	}
	for _, l := range m.Lanes {
		if l.ProfileID != "" && !validID(l.ProfileID) {
			return Mix{}, BadRequestf("invalid profileId")
		}
		for _, s := range append(append([]MixSeed(nil), l.Artists...), l.Tracks...) {
			if !validID(s.ID) {
				return Mix{}, BadRequestf("invalid seed id")
			}
		}
	}
	return m, nil
}

func (h *Handler) mixRoutes() {
	h.handle("GET /api/mixes", func(*http.Request) (any, error) {
		f, err := h.flowMixes()
		if err != nil {
			return nil, err
		}
		return f.Mixes()
	})
	h.handle("POST /api/mixes", func(r *http.Request) (any, error) {
		f, err := h.flowMixes()
		if err != nil {
			return nil, err
		}
		m, err := decodeMix(r)
		if err != nil {
			return nil, err
		}
		return f.MixCreate(m)
	})
	h.handle("PUT /api/mixes/{id}", func(r *http.Request) (any, error) {
		f, err := h.flowMixes()
		if err != nil {
			return nil, err
		}
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		m, err := decodeMix(r)
		if err != nil {
			return nil, err
		}
		return f.MixUpdate(id, m)
	})
	// The mode alone, answered with the id and the mode alone: the one change
	// to a mix the web host also lets a joined device make.
	h.handle("PUT /api/mixes/{id}/mode", func(r *http.Request) (any, error) {
		f, err := h.flowMixes()
		if err != nil {
			return nil, err
		}
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		var req struct {
			Mode string `json:"mode"`
		}
		if err := decode(r, &req); err != nil {
			return nil, err
		}
		if req.Mode != "comfy" && req.Mode != "discover" {
			return nil, BadRequestf("mode is comfy or discover")
		}
		saved, err := f.MixSetMode(id, req.Mode)
		if err != nil {
			return nil, err
		}
		return map[string]string{"id": saved.ID, "mode": saved.Mode}, nil
	})
	h.handle("DELETE /api/mixes/{id}", func(r *http.Request) (any, error) {
		f, err := h.flowMixes()
		if err != nil {
			return nil, err
		}
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		return nil, f.MixDelete(id)
	})
	h.handle("PATCH /api/mixes/profiles/{id}", func(r *http.Request) (any, error) {
		f, err := h.flowMixes()
		if err != nil {
			return nil, err
		}
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		var p MixProfilePatch
		if err := decode(r, &p); err != nil {
			return nil, err
		}
		if p.Label == nil && p.Hidden == nil {
			return nil, BadRequestf("label or hidden is required")
		}
		if p.Label != nil && len(*p.Label) > 200 {
			return nil, BadRequestf("label too long")
		}
		return f.MixProfileSet(id, p)
	})

	h.handle("GET /api/private", func(*http.Request) (any, error) {
		p, err := h.private()
		if err != nil {
			return nil, err
		}
		return p.PrivateStatus(), nil
	})
	h.handle("PUT /api/private", func(r *http.Request) (any, error) {
		p, err := h.private()
		if err != nil {
			return nil, err
		}
		var req struct {
			On *bool `json:"on"`
		}
		if err := decode(r, &req); err != nil {
			return nil, err
		}
		if req.On == nil {
			return nil, BadRequestf("on is required")
		}
		return p.SetPrivate(*req.On), nil
	})

	h.handle("GET /api/spotify/import", func(*http.Request) (any, error) {
		s, err := h.spotify()
		if err != nil {
			return nil, err
		}
		return s.SpotifyStatus(), nil
	})
	h.handle("POST /api/spotify/import", func(*http.Request) (any, error) {
		s, err := h.spotify()
		if err != nil {
			return nil, err
		}
		return s.SpotifyStart()
	})
	h.handle("DELETE /api/spotify/import", func(*http.Request) (any, error) {
		s, err := h.spotify()
		if err != nil {
			return nil, err
		}
		s.SpotifyCancel()
		return s.SpotifyStatus(), nil
	})
	h.mux.HandleFunc("GET /api/spotify/callback", h.spotifyCallback)
}

// ---- private mode ----

// Private is the private-listening switch: while it is on, plays are not
// reported to Deezer (log.listen) and not written to the local history, so
// neither Flow nor the statistics learn from them. Likes still count. It is
// held in memory only: it ends after PrivateMaxHours or with the engine.
type Private interface {
	PrivateStatus() PrivateState
	SetPrivate(on bool) PrivateState
}

// PrivateMaxHours is how long private mode stays on.
const PrivateMaxHours = 6

// PrivateState is the body of GET/PUT /api/private and PlayerState.Private.
type PrivateState struct {
	// On: private mode is on.
	On bool `json:"on"`
	// EndsAt is when it switches itself off (Unix ms; 0 while off).
	EndsAt int64 `json:"endsAt"`
	// NoLearn: the queue is a mix saved with learn off, so plays are not
	// reported either, whatever On says.
	NoLearn bool `json:"noLearn"`
}

func (h *Handler) private() (Private, error) {
	p, ok := h.eng.(Private)
	if !ok {
		return nil, &StatusError{Code: http.StatusNotImplemented, Err: errors.New("private mode is not available")}
	}
	return p, nil
}

// ---- Spotify taste import ----

// SpotifyImport reads the listener's Spotify taste once (OAuth with PKCE) and
// turns it into suggested seeds lanes (Mixes.Import). Tokens stay inside the
// engine, are dropped when the import ends, and never appear in an answer.
type SpotifyImport interface {
	SpotifyStatus() SpotifyStatus
	// SpotifyStart begins a sign-in and returns the page to open. It fails
	// with a 409 StatusError when the engine does not listen on the port the
	// Spotify app's redirect URI names.
	SpotifyStart() (SpotifyStart, error)
	// SpotifyCallback finishes the sign-in Spotify redirected back from and
	// starts the import. It returns a short message for the browser tab.
	SpotifyCallback(code, state, errCode string) (string, error)
	SpotifyCancel()
}

// SpotifyStatus is the body of GET/DELETE /api/spotify/import.
type SpotifyStatus struct {
	// Configured: a Spotify client id is known.
	Configured bool `json:"configured"`
	// State: "idle", "waiting" (sign-in page open), "running" (reading and
	// matching), "done" or "error".
	State string `json:"state"`
	// Done and Total count the items matched so far (running).
	Done  int `json:"done"`
	Total int `json:"total"`
	// Error is a short reason when State is "error".
	Error string `json:"error,omitempty"`
	// RedirectURI is the address Spotify sends the browser back to.
	RedirectURI string `json:"redirectUri"`
}

// SpotifyStart is the body of POST /api/spotify/import.
type SpotifyStart struct {
	AuthorizeURL string `json:"authorizeUrl"`
}

func (h *Handler) spotify() (SpotifyImport, error) {
	s, ok := h.eng.(SpotifyImport)
	if !ok {
		return nil, &StatusError{Code: http.StatusNotImplemented, Err: errors.New("the Spotify import is not available")}
	}
	return s, nil
}

// spotifyCallback answers the browser tab Spotify redirects to with a small
// HTML page. The code and state never appear in it.
func (h *Handler) spotifyCallback(w http.ResponseWriter, r *http.Request) {
	s, err := h.spotify()
	msg := ""
	status := http.StatusOK
	if err == nil {
		q := r.URL.Query()
		msg, err = s.SpotifyCallback(q.Get("code"), q.Get("state"), q.Get("error"))
	}
	if err != nil {
		status = http.StatusBadRequest
		var se *StatusError
		if errors.As(err, &se) {
			status, msg = se.Code, se.Error()
		} else {
			h.logf("web api: spotify callback: %s", Redact(err.Error()))
			msg = "The import could not start."
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`<!doctype html><html><head><meta charset="utf-8"><title>OpenDeezer</title>` +
		`<style>body{font:16px system-ui,sans-serif;background:#121216;color:#eee;display:grid;place-items:center;height:100vh;margin:0}` +
		`main{max-width:28rem;text-align:center}</style></head><body><main><h1>OpenDeezer</h1><p>` +
		html.EscapeString(strings.TrimSpace(msg)) + `</p><p>You can close this tab.</p></main></body></html>`))
}

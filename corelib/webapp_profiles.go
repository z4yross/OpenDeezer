//go:build webapp

package main

// Deezer Family profiles for the web API: list them, switch between them.
//
// A switch is an account change. It logs a second client in for the same ARL
// (deezer.Client.WithProfile: the ARL's session, rebound to the profile) and
// swaps it in through adoptClient, the last step of every login, after the
// same reset an account change gets: playback stops, the queue and its
// endless source are dropped, the Connect link is closed. Everything keyed by
// the user id (stream keys, the control server) then follows the new user.
// A profile has no credential of its own, so there is none to store or leak:
// profile.txt holds two user ids.

import (
	"errors"
	"net/http"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

// adoptSession is adoptClient; a test replaces it so that no engine service
// (control server, Discord) starts.
var adoptSession = adoptClient

// Profiles answers GET /api/auth/profiles: {"profiles":[...]}, empty for an
// account without profiles.
func (e *webEngine) Profiles() (any, error) {
	c := curClient()
	if c == nil {
		return nil, webapi.ErrNotLoggedIn
	}
	return map[string]any{"profiles": c.Profiles()}, nil
}

// SwitchProfile makes the profile with the given user id the engine's session
// and remembers it for the next start. Only an id Profiles lists is accepted.
// On failure the current session is left exactly as it was.
func (e *webEngine) SwitchProfile(id string) error {
	e.loginMu.Lock()
	defer e.loginMu.Unlock()
	cur := curClient()
	if cur == nil {
		return webapi.ErrNotLoggedIn
	}
	known := false
	for _, p := range cur.Profiles() {
		if p.ID != id {
			continue
		}
		if p.Current {
			return nil
		}
		known = true
	}
	if !known {
		return &webapi.StatusError{Code: http.StatusNotFound, Err: errors.New("unknown profile")}
	}
	next, err := cur.WithProfile(id)
	if err != nil {
		return &webapi.StatusError{Code: http.StatusNotFound, Err: errors.New("unknown profile")}
	}
	if err := next.Login(); err != nil {
		le := &webapi.LoginError{Kind: webapi.LoginOther, Msg: "the profile could not be opened"}
		switch {
		case deezer.IsNoNetwork(err):
			le.Kind, le.Msg = webapi.LoginNetwork, "Deezer is unreachable"
		case deezer.IsARLExpired(err):
			le.Kind, le.Msg = webapi.LoginExpired, "the session has expired"
		}
		odlog.Warn("web api: profile switch failed (%s)", le.Kind)
		return le
	}
	if next.UserID() != cur.UserID() {
		DZDisconnectDevice() // before resetPlayback: DZStop forwards to a routed device
		resetPlayback()
	}
	adoptSession(next)
	e.loginErr.Store("")
	if err := config.SaveProfile(next.ProfileSelection()); err != nil {
		odlog.Warn("web api: could not remember the profile: %v", err)
	}
	notifyWebState()
	return nil
}

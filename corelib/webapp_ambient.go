//go:build webapp

package main

// Ambient lights (GET/PATCH /api/ambient, the "ambient" event): while the
// owner's switch is on, the engine reads the inks of the playing cover, the
// same three colours the web UI tints its background with (internal/ambient
// is a port of gui/web/src/cover/inks.ts), and publishes them for the Home
// Assistant integration to put on the owner's lights.
//
// The inks are worked out here rather than posted by the UI so that they do
// not depend on a window being open, on which of several windows wins, or on
// a throttled background tab: the engine knows the track, so it knows the
// colours.

import (
	"sync"
	"sync/atomic"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/ambient"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

var _ webapi.Ambient = (*webEngine)(nil)

var (
	// ambientMu orders the first load of ambient.json against PATCHes.
	ambientMu     sync.Mutex
	ambientLoaded bool
	ambientOn     atomic.Bool

	// ambientSampler fetches covers only while the switch is on: it is only
	// asked then. A read cover wakes the event streams.
	ambientSampler = ambient.NewSampler(ambient.HTTPFetch(nil, ambient.DeezerImage), func() {
		if h := webHandler.Load(); h != nil {
			h.Notify()
		}
	})
)

// ambientEnabled is the persisted switch, read from the file once.
func ambientEnabled() bool {
	ambientMu.Lock()
	defer ambientMu.Unlock()
	if !ambientLoaded {
		ambientOn.Store(config.LoadAmbientSettings().Enabled)
		ambientLoaded = true
	}
	return ambientOn.Load()
}

// AmbientStatus reports the switch and, while it is on, the inks of the
// playing cover (the previous track's while a new cover is being read).
func (e *webEngine) AmbientStatus() webapi.AmbientStatus {
	if !ambientEnabled() {
		return webapi.AmbientStatus{Inks: []string{}}
	}
	cur, _ := currentTrackSnapshot()
	st := webapi.AmbientStatus{Enabled: true, Inks: []string{}}
	if inks, id, ok := ambientSampler.Settled(cur.ID, cur.ArtworkURL); ok {
		st.TrackID = id
		st.Inks = inks[:]
	}
	return st
}

// SetAmbientEnabled persists the switch; the handler wakes the event streams.
func (e *webEngine) SetAmbientEnabled(on bool) error {
	ambientMu.Lock()
	defer ambientMu.Unlock()
	if err := config.SaveAmbientSettings(config.AmbientSettings{Enabled: on}); err != nil {
		return err
	}
	ambientOn.Store(on)
	ambientLoaded = true
	odlog.Info("ambient lights: switched %s", map[bool]string{true: "on", false: "off"}[on])
	return nil
}

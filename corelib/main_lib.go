//go:build !webapp

package main

import "github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"

func main() {} // required for buildmode=c-archive / c-shared

// notifyWebState is the web API's state-change hook (see webapp_engine.go). The
// library build has no web API, so it is a no-op here.
func notifyWebState() {}

// engineTrackStarted is the web API's hook for a track the engine queue just
// started (see webapp_engine.go). The library build's frontends report plays
// and preload the next track themselves, so it is a no-op here.
func engineTrackStarted(deezer.Track) {}

// engineTrackFailed is the web API's hook for a track the engine queue could
// not start (see webapp_engine.go). No-op here.
func engineTrackFailed(deezer.Track) {}

// engineResumePending and engineSeekPending are the web build's session
// resume hooks (webapp_resume.go): play and seek for a queue restored after a
// restart. The library build restores nothing, so both decline.
func engineResumePending() bool { return false }

func engineSeekPending(int64) bool { return false }

//go:build webapp

package main

// Private mode (GET/PUT /api/private): while it is on, the tracks that play
// are neither reported to Deezer (log.listen, which is what Flow learns from)
// nor written to the local listening history. Likes still go to Deezer: the
// listener asked for them. A mix saved with learn off (webapp_flowlanes.go)
// gets the same treatment while it is the queue's source.
//
// The switch lives in memory only. It turns itself off PrivateMaxHours after
// it was turned on, and a restart starts with it off. It is not the
// adsDisabled setting, which also stops the reports but is a lasting choice
// about ads.

import (
	"sync"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

var _ webapi.Private = (*webEngine)(nil)

var (
	privateMu    sync.Mutex
	privateUntil time.Time // zero while off
	privateTimer *time.Timer

	// privateNow is the clock (tests replace it).
	privateNow = time.Now
)

func init() {
	// recordListen (services.go) asks this before it writes the history.
	listenPrivate = playsPrivate
}

// privateOn reports whether private mode is on now.
func privateOn() bool {
	privateMu.Lock()
	defer privateMu.Unlock()
	return privateOnLocked()
}

func privateOnLocked() bool {
	if privateUntil.IsZero() {
		return false
	}
	if !privateNow().Before(privateUntil) {
		privateUntil = time.Time{}
		return false
	}
	return true
}

// playsPrivate reports whether a play now must not be reported or recorded:
// private mode is on, or the queue plays a mix that does not learn.
func playsPrivate() bool {
	if privateOn() {
		return true
	}
	return queueNoLearn()
}

// queueNoLearn: the queue's source is a saved mix with learn off.
func queueNoLearn() bool {
	queueMu.Lock()
	src := engineQ.Source()
	queueMu.Unlock()
	if src.Kind != queue.SourceFlowLanes {
		return false
	}
	return mixNoLearn(src.ID)
}

func privateState() webapi.PrivateState {
	privateMu.Lock()
	st := webapi.PrivateState{On: privateOnLocked()}
	if st.On {
		st.EndsAt = privateUntil.UnixMilli()
	}
	privateMu.Unlock()
	st.NoLearn = queueNoLearn()
	return st
}

// PrivateStatus answers GET /api/private.
func (e *webEngine) PrivateStatus() webapi.PrivateState { return privateState() }

// SetPrivate answers PUT /api/private. Turning it on again restarts the
// PrivateMaxHours.
func (e *webEngine) SetPrivate(on bool) webapi.PrivateState {
	setPrivate(on)
	notifyWebState()
	return privateState()
}

func setPrivate(on bool) {
	privateMu.Lock()
	defer privateMu.Unlock()
	if privateTimer != nil {
		privateTimer.Stop()
		privateTimer = nil
	}
	if !on {
		privateUntil = time.Time{}
		return
	}
	d := webapi.PrivateMaxHours * time.Hour
	privateUntil = privateNow().Add(d)
	// The state is read lazily; the timer only tells the clients it ended.
	privateTimer = time.AfterFunc(d, notifyWebState)
}

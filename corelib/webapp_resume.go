//go:build webapp

package main

// Session resume: the queue survives a restart.
//
// The engine queue (tracks, cursor, endless source, shuffle, repeat), the
// now-playing item and its position are written to
// <config dir>/resume-<user id>.json, one file per Deezer user, so the
// profiles of a Family plan never mix. After a login, when the engine queue is
// empty and that user has a file, it is loaded again PAUSED at the saved track
// and position. No stream is opened then: the first play/toggle opens it and
// seeks (engineResumePending).
//
// When it is written:
//   - about a second after any engine state change (queue edits, track
//     changes, pause, stop, seek, shuffle/repeat);
//   - every resumePeriod while something plays, so a killed process loses at
//     most that much of the position;
//   - at once on a clean shutdown and before the queue is reset
//     (resumeFlush, resumeRelease).
//
// Ownership: the queue in memory belongs to one user id (resumeOwner). It is
// taken when a session appears while nobody owns the queue, and given up when
// the queue is reset (logout, account change, profile switch). Saves only
// ever go to the owner's file, so a queue is never written under another
// user's name. Logout deletes the file.
//
// Nothing is saved while playback is routed to a Connect device, and nothing
// is restored then either. The shuffle order itself is not kept: a restored
// shuffled queue starts a new cycle at the saved track.

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/audio"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/history"
	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
)

const (
	// resumeVersion is the file format. A file with another version is ignored.
	resumeVersion = 1
	// resumeMaxTracks bounds the saved queue: the rows around the cursor are
	// kept, played rows are dropped first.
	resumeMaxTracks = endlessMaxQueue
	// resumeMaxBytes bounds what is read back.
	resumeMaxBytes = 8 << 20
)

// Timing of the saver (variables so tests do not wait).
var (
	resumeDebounce = time.Second
	resumePeriod   = 10 * time.Second
)

// resumeState is the saved session. Tracks are stored as the queue holds them
// (deezer.Track), so nothing a row needs is fetched again.
type resumeState struct {
	Version int    `json:"version"`
	UserID  string `json:"userId"`

	Tracks     []deezer.Track `json:"tracks"`
	Index      int            `json:"index"` // queue cursor, -1 when the queue is empty
	SourceKind string         `json:"sourceKind,omitempty"`
	SourceID   string         `json:"sourceId,omitempty"`
	Shuffle    bool           `json:"shuffle"`
	Repeat     string         `json:"repeat"` // off | all | one

	// Current is the now-playing item: usually the row at Index (a podcast
	// episode too, when its show is the queue; one started by a native shell
	// plays outside it). Kind is "track" or "episode".
	Current    *deezer.Track `json:"current,omitempty"`
	Kind       string        `json:"kind,omitempty"`
	PositionMS int64         `json:"positionMs"`
}

// resumePending is a restored item that has not been started yet: the UI is
// shown "paused at PositionMS" although the player holds no stream.
type resumePending struct {
	track   deezer.Track
	kind    string // "" = song, history.KindEpisode
	pos     int64
	seq     uint64 // playSeq when it was set: any later play drops it
	inQueue bool   // the item is the queue's current row
}

var (
	// resumeMu serialises ownership changes, restores and file writes. Lock
	// order: resumeMu before queueMu, curMu, mu and pendMu.
	resumeMu sync.Mutex
	// resumeOwner is the user id the queue in memory belongs to ("" = nobody).
	resumeOwner string
	// resumeLeft is the client that was active when the owner gave the queue
	// up. The saver does not adopt for it again: between a reset and the
	// client swap of a profile switch it is still the current client.
	resumeLeft *deezer.Client
	// resumeLast is what the owner's file holds (skip identical writes).
	resumeLast []byte
	// resumeClosed stops the saver after the final flush of a shutdown.
	resumeClosed bool
	// resumeDir is the config directory the web server was started with.
	// Sessions are read and written there only: if the directory is changed
	// afterwards, nothing is written to the new one under an old owner.
	resumeDir string

	pendMu  sync.Mutex
	pending *resumePending

	resumeKick = make(chan struct{}, 1)
	resumeOnce sync.Once
)

// resumeUserID is the id a session is saved under: the ACTIVE user, which is
// the selected profile on a Family plan. A variable so tests need no login.
var resumeUserID = func(c *deezer.Client) string { return c.UserID() }

// resumeStartPlayback opens the stream of a restored item and seeks to pos. A
// variable so tests need no audio device.
var resumeStartPlayback = func(pr resumePending) bool {
	c, p := curClient(), curPlayer()
	if c == nil || p == nil {
		return false
	}
	if pr.kind == history.KindEpisode {
		plan, err := c.PodcastEpisodeStream(pr.track.ID)
		if err != nil {
			return false
		}
		noteTrackTransition(p)
		if p.Play(plan, pr.track.DurationMS) != nil {
			return false
		}
		clearPreloadedTrack()
		setCurrentEpisode(pr.track)
	} else if !enginePlayResolved(c, p, pr.track) {
		return false
	}
	// The decoder serves a seek requested before it produced anything first,
	// for every format, so playback starts at the saved position.
	if pr.pos > 0 && (pr.track.DurationMS <= 0 || pr.pos < pr.track.DurationMS-2000) {
		p.SeekMS(pr.pos)
	}
	notifyControlState()
	return true
}

// kickResume asks the saver to write soon. Non-blocking and coalescing.
func kickResume() {
	select {
	case resumeKick <- struct{}{}:
	default:
	}
}

// startResume starts the single saver goroutine. Called for every web server
// that is started: ownership starts over with it, so the next session to
// appear takes the queue (and gets its saved one when the engine is empty).
func startResume() {
	resumeMu.Lock()
	resumeClosed = false
	resumeOwner, resumeLast, resumeLeft = "", nil, nil
	resumeDir, _ = config.Dir()
	resumeMu.Unlock()
	pendMu.Lock()
	pending = nil
	pendMu.Unlock()
	resumeOnce.Do(func() {
		go func() {
			tick := time.NewTicker(resumePeriod)
			defer tick.Stop()
			var due <-chan time.Time
			for {
				select {
				case <-resumeKick:
					if due == nil {
						due = time.After(resumeDebounce)
					}
				case <-due:
					due = nil
					resumeSync()
				case <-tick.C:
					if p := curPlayer(); p != nil && p.State() == audio.Playing {
						resumeSync()
					}
				}
			}
		}()
	})
}

// resumeSync is one saver step: take the queue for a session that just
// appeared (restoring its saved one), then write.
func resumeSync() {
	resumeMu.Lock()
	defer resumeMu.Unlock()
	if resumeClosed {
		return
	}
	if c := curClient(); c != nil && c != resumeLeft {
		resumeAdoptLocked(c)
	}
	resumeSaveLocked()
}

// resumeAdopt is called when a login completed: the queue now belongs to c's
// user, and that user's saved session is restored into an empty engine.
func resumeAdopt(c *deezer.Client) {
	if c == nil {
		return
	}
	resumeMu.Lock()
	defer resumeMu.Unlock()
	resumeLeft = nil
	resumeAdoptLocked(c)
}

func resumeAdoptLocked(c *deezer.Client) {
	uid := resumeUserID(c)
	if !validResumeUID(uid) || resumeOwner != "" {
		// Not logged in; or the queue still belongs to someone (the same user
		// after a re-login, or the previous user until the reset that follows
		// an account change).
		return
	}
	resumeOwner, resumeLast = uid, nil
	if routedRemote() != nil {
		return
	}
	st, ok := loadResume(uid)
	if !ok {
		return
	}
	if !resumeApply(st) {
		return
	}
	odlog.Info("session resume: restored %d queued tracks", len(st.Tracks))
	notifyControlState()
}

// resumeApply loads st into the engine when it is empty. Nothing is played.
func resumeApply(st resumeState) bool {
	src := queue.Source{}
	switch st.SourceKind {
	case queue.SourceFlow:
		src = queue.Source{Kind: st.SourceKind}
	case queue.SourceMixTrack, queue.SourceMixArtist, queue.SourceFlowLanes:
		if st.SourceID != "" {
			src = queue.Source{Kind: st.SourceKind, ID: st.SourceID}
		}
	}
	rep := queue.RepeatOff
	switch st.Repeat {
	case "all":
		rep = queue.RepeatAll
	case "one":
		rep = queue.RepeatOne
	}
	if cur := currentTrack(); cur.ID != "" {
		return false // something was started meanwhile
	}
	seq := playSeq.Load()
	queueMu.Lock()
	if engineQ.Len() != 0 {
		queueMu.Unlock()
		return false
	}
	engineQ.SetShuffle(st.Shuffle)
	engineQ.SetRepeat(rep)
	inQueue := false
	if len(st.Tracks) > 0 {
		engineQ.Set(st.Tracks, st.Index)
		engineQ.SetSource(src)
		if qc, ok := engineQ.Current(); ok && st.Current != nil && (st.Kind != "episode" || qc.Episode) && qc.ID == st.Current.ID {
			inQueue = true
		}
	}
	queueMu.Unlock()

	if st.Current == nil {
		return len(st.Tracks) > 0
	}
	pr := &resumePending{track: *st.Current, pos: st.PositionMS, seq: seq, inQueue: inQueue}
	if st.Kind == "episode" {
		pr.kind = history.KindEpisode
	}
	pendMu.Lock()
	pending = pr
	pendMu.Unlock()
	if pr.kind == history.KindEpisode {
		setCurrentEpisode(pr.track)
	} else {
		setCurrentTrack(pr.track)
	}
	return true
}

// pendingResume returns the restored item while it is still what a play
// would start: no play was issued since, and it is still the now-playing item
// (and the queue's current row, when it came from the queue).
func pendingResume() (resumePending, bool) {
	pendMu.Lock()
	pr := pending
	pendMu.Unlock()
	if pr == nil {
		return resumePending{}, false
	}
	valid := playSeq.Load() == pr.seq && currentTrack().ID == pr.track.ID
	if valid && pr.inQueue {
		queueMu.Lock()
		qc, ok := engineQ.Current()
		queueMu.Unlock()
		valid = ok && qc.ID == pr.track.ID
	}
	if valid {
		if p := curPlayer(); p != nil {
			switch p.State() {
			case audio.Playing, audio.Paused, audio.Loading:
				valid = false // something is loaded on the player
			}
		}
	}
	if !valid {
		pendMu.Lock()
		if pending == pr {
			pending = nil
		}
		pendMu.Unlock()
		return resumePending{}, false
	}
	return *pr, true
}

// dropPendingResume forgets the restored item; it reports whether there was
// one.
func dropPendingResume() bool {
	_, ok := pendingResume()
	pendMu.Lock()
	pending = nil
	pendMu.Unlock()
	return ok
}

// engineResumePending starts the restored item at its saved position. It is
// the play/resume/toggle path of a restored session; false means there was
// nothing restored to start, and the caller goes on as usual.
func engineResumePending() bool {
	pr, ok := pendingResume()
	if !ok || routedRemote() != nil {
		return false
	}
	pendMu.Lock()
	pending = nil
	pendMu.Unlock()
	seq := playSeq.Add(1) // like any user play: supersedes an auto-advance
	if resumeStartPlayback(pr) {
		return true
	}
	// Could not start (offline, for example): stay "paused at the position" so
	// that the next play tries again, unless something else was played.
	if playSeq.Load() == seq && currentTrack().ID == pr.track.ID {
		pr.seq = seq
		pendMu.Lock()
		pending = &pr
		pendMu.Unlock()
	}
	notifyControlState()
	return true
}

// engineSeekPending moves the position of the restored item, which has no
// stream to seek in yet. False: nothing restored, the caller seeks the player.
func engineSeekPending(ms int64) bool {
	if _, ok := pendingResume(); !ok {
		return false
	}
	if ms < 0 {
		ms = 0
	}
	pendMu.Lock()
	if pending != nil {
		if d := pending.track.DurationMS; d > 0 && ms > d {
			ms = d
		}
		pending.pos = ms
	}
	pendMu.Unlock()
	notifyControlState()
	return true
}

// resumeStop is "stop" from outside the UI (the Android media session, a task
// swiped away): playback ends, but the item stays resumable at its position,
// in this process and after a restart.
func resumeStop() {
	cur, kind := currentTrackSnapshot()
	pos, live := int64(0), false
	if pr, ok := pendingResume(); ok {
		pos, live = pr.pos, true
	} else if p := curPlayer(); p != nil && routedRemote() == nil {
		switch p.State() {
		case audio.Playing, audio.Paused, audio.Loading:
			pos, live = p.PositionMS(), true
		}
	}
	DZStop()
	if !live || cur.ID == "" || routedRemote() != nil {
		return
	}
	queueMu.Lock()
	qc, ok := engineQ.Current()
	queueMu.Unlock()
	pendMu.Lock()
	pending = &resumePending{
		track: cur, kind: kind, pos: pos, seq: playSeq.Load(),
		inQueue: ok && (kind != history.KindEpisode || qc.Episode) && qc.ID == cur.ID,
	}
	pendMu.Unlock()
	notifyControlState()
}

// resumeFlush writes the session now. Shells call it when they may be killed
// soon (window closed, app in the background).
func resumeFlush() {
	podMarksFlushAll() // where the episodes stand, too
	resumeMu.Lock()
	defer resumeMu.Unlock()
	if resumeClosed {
		return
	}
	resumeSaveLocked()
}

// resumeShutdown is the final flush of a clean shutdown. Call it before the
// player is stopped; nothing is written afterwards.
func resumeShutdown() {
	podMarksFlushAll()
	resumeMu.Lock()
	defer resumeMu.Unlock()
	if resumeClosed {
		return
	}
	resumeSaveLocked()
	resumeClosed = true
}

// resumeRelease is called before the queue is reset (logout, account change,
// profile switch): the owner's session is written one last time and the queue
// then belongs to nobody, so the reset is not saved as that user's queue.
func resumeRelease() {
	podMarksFlushAll() // before the client changes: the marks are per user
	resumeMu.Lock()
	defer resumeMu.Unlock()
	if resumeOwner != "" && !resumeClosed && routedRemote() == nil {
		// The queue is still the owner's, whoever the current client is (an
		// account change swaps the client before it resets).
		resumeSaveAs(resumeOwner)
	}
	resumeOwner, resumeLast = "", nil
	resumeLeft = curClient()
	pendMu.Lock()
	pending = nil
	pendMu.Unlock()
}

// resumeForget deletes a user's saved session (logout).
func resumeForget(uid string) {
	if !validResumeUID(uid) {
		return
	}
	resumeMu.Lock()
	defer resumeMu.Unlock()
	if path, err := resumePath(uid); err == nil {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			odlog.Warn("session resume: could not delete the saved session: %v", err)
		}
	}
	if resumeOwner == uid {
		resumeLast = nil
	}
}

// resumeSaveLocked writes the owner's session if it changed. Callers hold
// resumeMu.
func resumeSaveLocked() {
	uid := resumeOwner
	if uid == "" || routedRemote() != nil {
		return
	}
	// Another session is active and the reset has not come yet: leave the
	// file to resumeRelease.
	if c := curClient(); c == nil || resumeUserID(c) != uid {
		return
	}
	resumeSaveAs(uid)
}

// resumeSaveAs writes the engine's state as uid's session if it changed.
// Callers hold resumeMu.
func resumeSaveAs(uid string) {
	st := resumeSnapshot(uid)
	path, err := resumePath(uid)
	if err != nil {
		return
	}
	if len(st.Tracks) == 0 && st.Current == nil {
		// An emptied queue is a state too: the app opens empty.
		if resumeLast == nil || len(resumeLast) > 0 {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				odlog.Warn("session resume: %v", err)
				return
			}
			resumeLast = []byte{}
		}
		return
	}
	b, err := json.Marshal(st)
	if err != nil || bytes.Equal(b, resumeLast) {
		return
	}
	if err := writeResume(path, b); err != nil {
		odlog.Warn("session resume: could not save: %v", err)
		return
	}
	resumeLast = b
}

// resumeSnapshot reads the engine into a resumeState.
func resumeSnapshot(uid string) resumeState {
	st := resumeState{Version: resumeVersion, UserID: uid, Index: -1}
	queueMu.Lock()
	ts := engineQ.Tracks()
	idx := engineQ.Index()
	src := engineQ.Source()
	st.Shuffle, st.Repeat = engineQ.Shuffle(), engineQ.Repeat().String()
	// Bound the list: drop played rows first, then the far end.
	from, to := 0, len(ts)
	if to-from > resumeMaxTracks {
		from = min(max(idx-resumeMaxTracks/4, 0), to-resumeMaxTracks)
		to = from + resumeMaxTracks
	}
	st.Tracks = append([]deezer.Track(nil), ts[from:to]...)
	if idx >= 0 {
		st.Index = idx - from
	}
	queueMu.Unlock()
	st.SourceKind, st.SourceID = src.Kind, src.ID

	cur, kind := currentTrackSnapshot()
	if cur.ID == "" {
		return st
	}
	st.Current, st.Kind = &cur, "track"
	if kind == history.KindEpisode {
		st.Kind = "episode"
	}
	if pr, ok := pendingResume(); ok {
		st.PositionMS = pr.pos
	} else if p := curPlayer(); p != nil {
		switch p.State() {
		case audio.Playing, audio.Paused, audio.Loading, audio.Errored:
			st.PositionMS = p.PositionMS()
		}
	}
	return st
}

// validResumeUID accepts the ids Deezer hands out (digits) and nothing that
// could name another file.
func validResumeUID(uid string) bool {
	if uid == "" || uid == "0" || len(uid) > 32 {
		return false
	}
	for _, r := range uid {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func resumePath(uid string) (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	if dir != resumeDir {
		return "", errors.New("the config directory changed")
	}
	return filepath.Join(dir, "resume-"+uid+".json"), nil
}

// loadResume reads uid's saved session. A missing, unreadable, corrupt,
// other-version or other-user file is no session.
func loadResume(uid string) (resumeState, bool) {
	path, err := resumePath(uid)
	if err != nil {
		return resumeState{}, false
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Size() > resumeMaxBytes {
		return resumeState{}, false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return resumeState{}, false
	}
	var st resumeState
	if json.Unmarshal(b, &st) != nil || st.Version != resumeVersion || st.UserID != uid {
		odlog.Warn("session resume: ignoring an unusable saved session")
		return resumeState{}, false
	}
	return cleanResume(st)
}

// cleanResume checks a session read from a file or received from another
// device (webapp_connect.go) and drops what cannot be played.
func cleanResume(st resumeState) (resumeState, bool) {
	// Rows without an id cannot be played; keep the cursor on its track.
	kept := st.Tracks[:0]
	idx := -1
	for i, t := range st.Tracks {
		if t.ID == "" {
			continue
		}
		if i == st.Index {
			idx = len(kept)
		}
		kept = append(kept, t)
	}
	if len(kept) > resumeMaxTracks {
		return resumeState{}, false
	}
	st.Tracks = kept
	if idx < 0 && len(kept) > 0 {
		idx = 0
	}
	st.Index = idx
	if st.Current != nil && st.Current.ID == "" {
		st.Current = nil
	}
	if st.Current != nil {
		if d := st.Current.DurationMS; st.PositionMS < 0 || (d > 0 && st.PositionMS >= d) {
			st.PositionMS = 0
		}
	}
	if len(st.Tracks) == 0 && st.Current == nil {
		return resumeState{}, false
	}
	return st, true
}

// writeResume writes atomically: a temp file in the same directory, synced,
// then renamed, so a kill never leaves a truncated session.
func writeResume(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp*") // created 0600
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	_, werr := tmp.Write(b)
	if werr == nil {
		werr = tmp.Sync()
	}
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmpName, path)
	}
	if werr != nil {
		_ = os.Remove(tmpName)
	}
	return werr
}

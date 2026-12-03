//go:build webapp

package main

// Engine side of the party coordinator (internal/webhost.Playback): the
// party's next entry is kept as the row right after the engine queue's cursor,
// so the existing preloader arms it and a gapless/crossfade promote walks onto
// it like onto any other queue row. Nothing here replaces the queue.

import (
	"errors"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/audio"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/party"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

// partyTrack converts an engine track to the party's display metadata.
func partyTrack(t deezer.Track) party.Track {
	return party.Track{
		ID: t.ID, Title: t.Name, Artist: t.ArtistLine(), Album: t.AlbumName,
		CoverURL: t.ArtworkURL, DurationSec: int(t.DurationMS / 1000),
	}
}

// engineTrackFromParty rebuilds a queue row from party metadata, for when the
// full track cannot be fetched (no session, Deezer unreachable).
func engineTrackFromParty(t party.Track) deezer.Track {
	out := deezer.Track{
		ID: t.ID, Name: t.Title, AlbumName: t.Album, ArtworkURL: t.CoverURL,
		DurationMS: int64(t.DurationSec) * 1000,
	}
	if t.Artist != "" {
		out.Artists = []deezer.Artist{{Name: t.Artist}}
	}
	return out
}

// queuedNext reports whether id is where the party's next entry belongs: the
// row after the cursor, or the cursor's own row while that row has not started
// yet. The second case is the window of an advance: the cursor moves first and
// the stream is resolved after (engineNext, engineAdvanceOnFinish), and an
// insert during it would leave a second copy of the entry behind the first.
// Callers hold queueMu.
func queuedNext(id string) bool {
	ts, i := engineQ.Tracks(), engineQ.Index()
	if i >= 0 && i < len(ts) && ts[i].ID == id && currentTrack().ID != id {
		return true
	}
	return i+1 < len(ts) && ts[i+1].ID == id
}

// EnsureNext makes t the row after the cursor and the order linear, so that
// row is what plays next (and what the preloader arms). It notifies only when
// it changed something, which is what lets the coordinator call it on every
// engine notification without looping.
func (e *webEngine) EnsureNext(t party.Track) error {
	if t.ID == "" {
		return errors.New("party entry without a track id")
	}
	if routedRemote() != nil {
		return errors.New("playback is routed to another device")
	}
	queueMu.Lock()
	changed := false
	if engineQ.Source().Endless() { // the party takes the queue over
		engineQ.SetSource(queue.Source{})
		changed = true
	}
	if engineQ.Shuffle() {
		engineQ.SetShuffle(false)
		changed = true
	}
	if engineQ.Repeat() == queue.RepeatOne {
		engineQ.SetRepeat(queue.RepeatOff)
		changed = true
	}
	present := queuedNext(t.ID)
	queueMu.Unlock()

	if !present {
		// Full metadata (exact duration, artist ids) when the session can
		// provide it; the party's own copy otherwise.
		full := engineTrackFromParty(t)
		if c := curClient(); c != nil {
			if ft, err := c.Track(t.ID); err == nil && ft.ID == t.ID {
				full = ft
			}
		}
		queueMu.Lock()
		if !queuedNext(t.ID) { // the queue may have moved during the lookup
			engineQ.InsertAfterCurrent(full)
			changed = true
		}
		queueMu.Unlock()
	}
	if changed {
		clearEnginePreload()
		notifyControlState()
	}
	return nil
}

// Unqueue removes the first upcoming row holding trackID.
func (e *webEngine) Unqueue(trackID string) {
	queueMu.Lock()
	removed := false
	ts := engineQ.Tracks()
	for i := engineQ.Index() + 1; i < len(ts); i++ {
		if ts[i].ID == trackID {
			removed = engineQ.Remove(i)
			break
		}
	}
	queueMu.Unlock()
	if removed {
		clearEnginePreload()
		notifyControlState()
	}
}

// HasNext reports whether a row follows the cursor.
func (e *webEngine) HasNext() bool {
	queueMu.Lock()
	defer queueMu.Unlock()
	return engineQ.Index()+1 < engineQ.Len()
}

// Idle reports that nothing is playing, paused or loading.
func (e *webEngine) Idle() bool {
	p := curPlayer()
	if p == nil {
		return true
	}
	switch p.State() {
	case audio.Playing, audio.Paused, audio.Loading:
		return false
	}
	return true
}

// AppendFlow appends a batch of Flow tracks and returns their ids. It is the
// party's fill, and it ends the queue's own endless source: from here on the
// party decides what is appended. It shares the lock and the dedupe of the
// endless refiller (webapp_endless.go), so the two never append together and
// a batch does not repeat rows of the queue; when Flow has nothing new, only
// the playing and upcoming rows are excluded so the party does not stall.
func (e *webEngine) AppendFlow() ([]string, error) {
	endlessMu.Lock()
	defer endlessMu.Unlock()
	c := curClient()
	if c == nil {
		return nil, webapi.ErrNotLoggedIn
	}
	cleared := clearEndlessSource()
	ts, err := endlessFetch(c, queue.Source{Kind: queue.SourceFlow}, "")
	if err != nil || len(ts) == 0 {
		if cleared {
			notifyControlState()
		}
		return nil, err
	}
	fresh, _ := endlessAppend(c, 0, ts, false)
	if len(fresh) == 0 {
		fresh, _ = endlessAppend(c, 0, ts, true)
	}
	if len(fresh) == 0 && cleared {
		notifyControlState()
	}
	ids := make([]string, len(fresh))
	for i, t := range fresh {
		ids[i] = t.ID
	}
	return ids, nil
}

// TrackInfo resolves the display metadata of a track for a proposal.
func (e *webEngine) TrackInfo(id string) (party.Track, error) {
	c := curClient()
	if c == nil {
		return party.Track{}, webapi.ErrNotLoggedIn
	}
	t, err := c.Track(id)
	if err != nil {
		return party.Track{}, err
	}
	if t.ID == "" {
		return party.Track{}, errors.New("track not found")
	}
	return partyTrack(t), nil
}

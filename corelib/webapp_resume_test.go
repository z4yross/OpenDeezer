//go:build webapp

package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/history"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
)

// resumeRig is an engine without a player whose clients have user ids, and a
// recorder in place of the stream start.
type resumeRig struct {
	t   *testing.T
	eng *webEngine
	mu  sync.Mutex
	// uids maps a client to the user id it is logged in as.
	uids    map[*deezer.Client]string
	started []resumePending
	startOK bool
}

func newResumeRig(t *testing.T) *resumeRig {
	t.Helper()
	_, eng := webTestEngine(t)
	r := &resumeRig{t: t, eng: eng, uids: map[*deezer.Client]string{}, startOK: true}
	prevUID, prevStart := resumeUserID, resumeStartPlayback
	resumeMu.Lock()
	resumeUserID = func(c *deezer.Client) string {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.uids[c]
	}
	resumeMu.Unlock()
	resumeStartPlayback = func(pr resumePending) bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.started = append(r.started, pr)
		return r.startOK
	}
	t.Cleanup(func() {
		// Stop the saver before the helpers put the real config dir back.
		resumeMu.Lock()
		resumeClosed, resumeOwner = true, ""
		resumeUserID = prevUID
		resumeMu.Unlock()
		resumeStartPlayback = prevStart
		pendMu.Lock()
		pending = nil
		pendMu.Unlock()
	})
	return r
}

// signIn makes a new client for uid the session, like a completed login.
func (r *resumeRig) signIn(uid string) *deezer.Client {
	c := deezer.New("not-a-real-arl")
	r.mu.Lock()
	r.uids[c] = uid
	r.mu.Unlock()
	setTestClient(c)
	resumeAdopt(c)
	return c
}

// restart drops everything the process holds in memory, as closing the app
// does, after its final flush.
func (r *resumeRig) restart() {
	resumeShutdown()
	setTestClient(nil)
	resetEngineQueue()
	setCurrentTrack(deezer.Track{})
	playSeq.Add(1)
	startResume()
}

func (r *resumeRig) file(uid string) string {
	dir, err := config.Dir()
	if err != nil {
		r.t.Fatal(err)
	}
	return filepath.Join(dir, "resume-"+uid+".json")
}

func (r *resumeRig) starts() []resumePending {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]resumePending(nil), r.started...)
}

func richTracks(n int) []deezer.Track {
	out := make([]deezer.Track, n)
	for i := range out {
		id := seqIDs("t", n)[i]
		out[i] = deezer.Track{
			ID: id, Name: "Song " + id, DurationMS: 200000 + int64(i),
			Artists: []deezer.Artist{{ID: "a" + id, Name: "Artist " + id}}, AlbumName: "Album " + id,
			ArtworkURL: "https://img.example/" + id + ".jpg", Explicit: i%2 == 0, AlbumID: "al" + id,
		}
	}
	return out
}

// loadPlaying puts ts in the queue from src with the cursor on index, and
// makes that row the now-playing track.
func loadPlaying(ts []deezer.Track, index int, src queue.Source) {
	queueMu.Lock()
	engineQ.Set(ts, index)
	engineQ.SetSource(src)
	queueMu.Unlock()
	setCurrentTrack(ts[index])
}

// The owner's case: close the app mid-song, open it again. The queue, the
// cursor, the source, shuffle/repeat and the position are back, paused, and
// play starts the stream at the saved position.
func TestResumeRoundTripPausedAtPosition(t *testing.T) {
	r := newResumeRig(t)
	r.signIn("42")
	ts := richTracks(5)
	loadPlaying(ts, 2, flowSrc)
	engineSetRepeat("all")
	r.restart()

	// Nothing before the login; everything right after it.
	if ids := queueIDs(); ids != "" {
		t.Fatalf("restored without a session: %s", ids)
	}
	r.signIn("42")
	got, idx, _ := engineQueueSnapshot()
	if !reflect.DeepEqual(got, ts) || idx != 2 {
		t.Fatalf("queue after restart: index %d, %+v", idx, got)
	}
	st := r.eng.PlayerState()
	if st.State != "paused" || st.PositionMS != 0 || st.DurationMS != ts[2].DurationMS || st.Kind != "track" {
		t.Fatalf("state after restart: %+v", st)
	}
	if st.QueueIndex != 2 || st.QueueLength != 5 || !st.QueueSource.Endless || st.QueueSource.Kind != queue.SourceFlow || st.Repeat != "all" {
		t.Fatalf("queue state after restart: %+v", st)
	}
	if n := len(r.starts()); n != 0 {
		t.Fatalf("playback started by itself (%d)", n)
	}

	// The position survives too (a seek on the restored item moves it).
	if !engineSeekPending(73000) {
		t.Fatal("seek on a restored item was not taken")
	}
	r.restart()
	r.signIn("42")
	if st := r.eng.PlayerState(); st.State != "paused" || st.PositionMS != 73000 {
		t.Fatalf("position after the second restart: %+v", st)
	}

	// A failed start keeps it resumable; a good one starts at the position.
	r.mu.Lock()
	r.startOK = false
	r.mu.Unlock()
	DZTogglePause()
	if st := r.eng.PlayerState(); st.State != "paused" || st.PositionMS != 73000 {
		t.Fatalf("after a failed start: %+v", st)
	}
	r.mu.Lock()
	r.startOK = true
	r.mu.Unlock()
	DZResume()
	s := r.starts()
	if len(s) != 2 || s[1].track.ID != ts[2].ID || s[1].pos != 73000 || s[1].kind != "" {
		t.Fatalf("starts: %+v", s)
	}
	DZTogglePause() // nothing restored is left: must not start it again
	if n := len(r.starts()); n != 2 {
		t.Fatalf("started again: %d", n)
	}
}

func TestResumeIgnoresUnusableFiles(t *testing.T) {
	r := newResumeRig(t)
	for name, body := range map[string]string{
		"corrupt":     `{"version":1,"userId":"42","tracks":[{"ID":"1"`,
		"old version": `{"version":0,"userId":"42","tracks":[{"ID":"1"}],"index":0}`,
		"other user":  `{"version":1,"userId":"43","tracks":[{"ID":"1"}],"index":0}`,
		"empty":       `{"version":1,"userId":"42","tracks":[],"index":-1}`,
		"not json":    "\x00\x01garbage",
	} {
		if err := os.WriteFile(r.file("42"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		r.signIn("42")
		if ids := queueIDs(); ids != "" || currentTrack().ID != "" {
			t.Fatalf("%s: restored %q", name, ids)
		}
		if st := r.eng.PlayerState(); st.State != "stopped" {
			t.Fatalf("%s: state %s", name, st.State)
		}
		r.restart()
	}
	// A usable file with the cursor out of range is clamped, not refused.
	body := `{"version":1,"userId":"42","tracks":[{"ID":"1"},{"ID":""},{"ID":"2"}],"index":9,"repeat":"one"}`
	if err := os.WriteFile(r.file("42"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	r.signIn("42")
	if ids, idx, _, _ := queueState(); ids != "1,2" || idx != 0 {
		t.Fatalf("clamped restore: %q at %d", ids, idx)
	}
}

// Sessions are per user id: another user (another account, or another Family
// profile) never gets this one's queue, and each finds their own again.
func TestResumeIsPerUser(t *testing.T) {
	r := newResumeRig(t)
	r.signIn("42")
	loadPlaying(richTracks(3), 1, queue.Source{})
	r.restart()

	r.signIn("43")
	if ids := queueIDs(); ids != "" {
		t.Fatalf("user 43 got user 42's queue: %s", ids)
	}
	loadPlaying(tracksOf("x", "y"), 0, queue.Source{})

	// A profile switch: the reset, then the new client, then a notification.
	// The saver must not hand the old client its queue back in between, nor
	// save the reset as that user's (empty) queue.
	resetPlayback()
	resumeSync()
	if ids := queueIDs(); ids != "" {
		t.Fatalf("the queue came back for the session that is being left: %s", ids)
	}
	c := deezer.New("not-a-real-arl")
	r.mu.Lock()
	r.uids[c] = "42"
	r.mu.Unlock()
	setTestClient(c)
	resumeSync() // what the switch's notification runs
	if ids, idx, _, _ := queueState(); ids != "t1,t2,t3" || idx != 1 {
		t.Fatalf("user 42 after switching back: %q at %d", ids, idx)
	}
	resetPlayback()
	r.signIn("43")
	if ids := queueIDs(); ids != "x,y" {
		t.Fatalf("user 43 after switching back: %q", ids)
	}
}

func TestResumeLogoutClears(t *testing.T) {
	r := newResumeRig(t)
	r.signIn("42")
	loadPlaying(richTracks(3), 1, flowSrc)
	resumeFlush()
	if _, err := os.Stat(r.file("42")); err != nil {
		t.Fatalf("no saved session: %v", err)
	}
	if err := r.eng.Logout(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.file("42")); !os.IsNotExist(err) {
		t.Fatalf("the saved session survived a logout: %v", err)
	}
	resumeSync() // a late saver step must not bring it back
	if _, err := os.Stat(r.file("42")); !os.IsNotExist(err) {
		t.Fatalf("the saved session came back after the logout: %v", err)
	}
	r.signIn("42")
	if ids := queueIDs(); ids != "" || currentTrack().ID != "" {
		t.Fatalf("restored after a logout: %q", ids)
	}
}

// A restored Flow queue is a live endless queue: the refiller tops it up and
// does not bring back the restored rows.
func TestResumeEndlessSourceContinues(t *testing.T) {
	r := newResumeRig(t)
	prevFetch, prevNow := endlessFetch, endlessNow
	// Every batch offers two restored rows again, next to new tracks.
	f := &fakeSource{next: 1000, size: 4}
	endlessMu.Lock()
	endlessFetch = func(c *deezer.Client, src queue.Source, seed string) ([]deezer.Track, error) {
		b, err := f.fetch(c, src, seed)
		return append(tracksOf("t1", "t3"), b...), err
	}
	endless = endlessState{}
	endlessMu.Unlock()
	t.Cleanup(func() {
		endlessMu.Lock()
		endlessFetch, endlessNow = prevFetch, prevNow
		endless = endlessState{}
		endlessMu.Unlock()
	})

	r.signIn("42")
	loadPlaying(richTracks(3), 1, flowSrc)
	r.restart()
	r.signIn("42")
	if _, _, src, _ := queueState(); src != flowSrc {
		t.Fatalf("source after restart: %+v", src)
	}
	// The refiller goroutine may have taken the step already; either way one
	// batch is in by the time this returns.
	endlessStep()
	ids, idx, src, _ := queueState()
	if !strings.HasPrefix(ids, "t1,t2,t3,10") || idx != 1 || src != flowSrc {
		t.Fatalf("after the refill: %q at %d from %+v (fetches: %v)", ids, idx, src, f.calls)
	}
	if strings.Count(ids, "t1") != 1 || strings.Count(ids, "t3") != 1 {
		t.Fatalf("restored rows were appended again: %q", ids)
	}
	if st := r.eng.PlayerState(); st.State != "paused" {
		t.Fatalf("the refill changed the restored state: %+v", st)
	}
}

// A podcast episode plays outside the queue; it is restored as an episode.
func TestResumeEpisode(t *testing.T) {
	r := newResumeRig(t)
	r.signIn("42")
	loadPlaying(richTracks(2), 0, queue.Source{})
	ep := deezer.Track{ID: "ep9", Name: "Episode", DurationMS: 3600000, Artists: []deezer.Artist{{Name: "Show"}}}
	setCurrentEpisode(ep)
	r.restart()
	r.signIn("42")
	st := r.eng.PlayerState()
	if st.Kind != "episode" || st.State != "paused" || st.DurationMS != ep.DurationMS {
		t.Fatalf("episode after restart: %+v", st)
	}
	if ids := queueIDs(); ids != "t1,t2" {
		t.Fatalf("queue after restart: %q", ids)
	}
	engineSeekPending(1234000)
	DZResume()
	s := r.starts()
	if len(s) != 1 || s[0].kind != history.KindEpisode || s[0].track.ID != "ep9" || s[0].pos != 1234000 {
		t.Fatalf("starts: %+v", s)
	}
}

// Whatever replaces the restored item ends "paused where I left off".
func TestResumePendingEndsWithANewPlay(t *testing.T) {
	r := newResumeRig(t)
	r.signIn("42")
	loadPlaying(richTracks(3), 1, queue.Source{})
	r.restart()
	r.signIn("42")
	if _, ok := pendingResume(); !ok {
		t.Fatal("nothing restored")
	}
	playSeq.Add(1) // any user play (play, next, prev, jump)
	if _, ok := pendingResume(); ok {
		t.Fatal("still pending after a play")
	}
	if st := r.eng.PlayerState(); st.State != "stopped" {
		t.Fatalf("state: %+v", st)
	}

	// Clearing the queue clears the restored item with it.
	r.restart()
	r.signIn("42")
	if err := r.eng.QueueClear(); err != nil {
		t.Fatal(err)
	}
	if st := r.eng.PlayerState(); st.State != "stopped" || st.Track != nil || st.QueueLength != 0 {
		t.Fatalf("after clear: %+v", st)
	}
	r.restart()
	r.signIn("42")
	if ids := queueIDs(); ids != "" {
		t.Fatalf("a cleared queue was restored: %q", ids)
	}
}

func TestResumeBoundsTheSavedQueue(t *testing.T) {
	r := newResumeRig(t)
	r.signIn("42")
	ts := tracksOf(seqIDs("b", resumeMaxTracks+250)...)
	at := resumeMaxTracks + 100
	loadPlaying(ts, at, queue.Source{})
	r.restart()
	r.signIn("42")
	got, idx, _ := engineQueueSnapshot()
	if len(got) != resumeMaxTracks || idx < 0 || got[idx].ID != ts[at].ID {
		t.Fatalf("restored %d rows, cursor %d", len(got), idx)
	}
	if got[len(got)-1].ID != ts[len(ts)-1].ID {
		t.Fatalf("upcoming rows were dropped before played ones")
	}
}

// The saver itself: an engine notification is enough, no explicit flush.
func TestResumeSavesAfterANotification(t *testing.T) {
	r := newResumeRig(t)
	r.signIn("42")
	loadPlaying(richTracks(2), 0, queue.Source{}) // setCurrentTrack notifies
	deadline := time.Now().Add(10 * time.Second)
	for {
		if st, ok := func() (resumeState, bool) {
			resumeMu.Lock()
			defer resumeMu.Unlock()
			return loadResume("42")
		}(); ok && len(st.Tracks) == 2 && st.Current != nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the session was not saved")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

//go:build webapp

package main

// webEngine adapts the corelib engine to webapi.Engine so the web UI drives the
// exact code the native GUIs do. Read-only browse calls go through the same
// exported DZ*JSON functions the c-shared library exposes (their JSON is passed
// through untouched); playback and queue calls use the engine* helpers that
// back the control API, so the engine queue owns auto-advance.

/*
#include <stdlib.h>
*/
import "C"

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/audio"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/bridge"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/control"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/history"
	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/update"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webhost"
)

// webHandler is the live web server; notifyWebState pokes its SSE clients.
var webHandler atomic.Pointer[webhost.Server]

// notifyWebState is called by notifyControlState on every engine state change
// (track change, play/pause/seek/volume, queue edits, natural finish).
func notifyWebState() {
	if h := webHandler.Load(); h != nil {
		h.Notify()
	}
	// Queue edits, repeat/shuffle toggles and settings changes all drop the
	// armed preload and then notify: re-arm for the (possibly new) next track.
	kickPreload()
	kickAutomix() // a beat-matched transition is planned or dropped (webapp_automix.go)
	kickEndless() // an endless source tops the queue up when it runs low
	kickResume()  // the session is saved for the next start (webapp_resume.go)
	connectKick() // the other devices see the change (webapp_connect.go)
}

// newWebHandler builds the web server (API, sessions, static bundle)
// around the engine with default settings; allow holds --allow-origin entries.
func newWebHandler(allow []string) (*webhost.Server, *webEngine) {
	hosts, origins := webhost.SplitAllow(allow)
	return newWebServer(webhost.Config{LocalHosts: hosts, LocalOrigins: origins})
}

// newWebServer builds the web server from cfg (Engine and Logf are filled in)
// and registers it for state notifications. A server it replaces is closed.
func newWebServer(cfg webhost.Config) (*webhost.Server, *webEngine) {
	eng := &webEngine{}
	cfg.Engine = eng
	if cfg.Logf == nil {
		cfg.Logf = odlog.Warn
	}
	if cfg.StateDir == "" {
		// Integration tokens (hashed) and the keep-LAN setting live next to
		// arl.txt. Without a config dir they stay in memory.
		if dir, err := config.Dir(); err == nil {
			cfg.StateDir = dir
		}
	}
	servePort.Store(int32(cfg.Port))
	h := webhost.New(cfg)
	if old := webHandler.Swap(h); old != nil {
		old.Close()
	}
	startPreloader()
	startAutomix()
	startEndless()
	startResume()
	startPodMarks()
	startConnect()
	return h, eng
}

type webEngine struct {
	loginMu   sync.Mutex   // serializes logins/logouts
	loggingIn atomic.Bool  // a login is in flight
	loginErr  atomic.Value // string: kind of the last failed login ("" = none)

	// ctrlResume remembers the control server Logout closed (its config, with
	// the bound address, and whether pairing was on) so the next login can
	// bring it back around the new session. Guarded by loginMu.
	ctrlResume *suspendedControl
}

type suspendedControl struct {
	cfg     control.Config
	pairing bool
}

var _ webhost.Engine = (*webEngine)(nil)

// ---- C-string plumbing for the exported DZ* functions ----

// goJSON takes ownership of a DZ*JSON result: copies it to Go, frees it, and
// turns the engine's {"error":"..."} convention into a Go error.
func goJSON(cs *C.char) (any, error) {
	b := []byte(C.GoString(cs))
	C.free(unsafe.Pointer(cs))
	if msg, isErr := soleError(b); isErr {
		if msg == errNotReady.Error() {
			return nil, webapi.ErrNotLoggedIn
		}
		// Unclassified on purpose: the text comes from an underlying error and
		// may hold a Deezer URL with its api_token. The handler answers a
		// generic 500 and logs the redacted detail.
		return nil, errors.New(msg)
	}
	return json.RawMessage(b), nil
}

// soleError reports whether b is exactly {"error":"<non-empty>"} — the shape
// jsonStr emits on failure. Payloads that merely contain an "error" field next
// to others (download batch summaries) are not errors.
func soleError(b []byte) (string, bool) {
	if !bytes.HasPrefix(b, []byte(`{"error":`)) {
		return "", false
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(b, &m) != nil || len(m) != 1 {
		return "", false
	}
	var msg string
	if json.Unmarshal(m["error"], &msg) != nil || msg == "" {
		return "", false
	}
	return msg, true
}

// withC calls fn with s as a temporary C string.
func withC[T any](s string, fn func(*C.char) T) T {
	cs := C.CString(s)
	defer C.free(unsafe.Pointer(cs))
	return fn(cs)
}

func cJSON(s string, fn func(*C.char) *C.char) (any, error) { return goJSON(withC(s, fn)) }

func cBool(on bool) C.int {
	if on {
		return 1
	}
	return 0
}

// ---- auth ----

// arlPath is where the TUI and the native GUIs already keep the session
// cookie: <config dir>/arl.txt. The web API reads and writes only that file.
func arlPath() (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "arl.txt"), nil
}

// storedARL resolves the saved ARL like the TUI: $DEEZER_ARL, then arl.txt.
func storedARL() string {
	if v := strings.TrimSpace(os.Getenv("DEEZER_ARL")); v != "" {
		return v
	}
	path, err := arlPath()
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// saveStoredARL writes the ARL atomically: a temp file in the same directory
// (0600 from creation), synced, then renamed over arl.txt, so a crash or a
// concurrent reader never sees a truncated session file. The ARL is never
// logged, and errors returned here carry paths only.
func saveStoredARL(arl string) error {
	path, err := arlPath()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "arl.txt.tmp*") // created 0600
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	_, werr := tmp.WriteString(arl + "\n")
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

func clearStoredARL() error {
	path, err := arlPath()
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (e *webEngine) AuthStatus() webapi.AuthStatus {
	st := webapi.AuthStatus{LoggingIn: e.loggingIn.Load()}
	st.LoginError, _ = e.loginErr.Load().(string)
	if c := curClient(); c != nil {
		st.LoggedIn = true
		st.Account = c.Account()
	}
	return st
}

func (e *webEngine) Login(arl string) error { return e.login(arl, true) }

// autoLogin restores the stored session at startup, if there is one. It marks
// the login as in flight before it returns and runs the login itself in the
// background, so a UI that asks right after the server starts sees
// "logging in" instead of a signed-out engine and does not flash the sign-in
// screen.
func (e *webEngine) autoLogin() {
	arl := storedARL()
	if arl == "" {
		return
	}
	e.loggingIn.Store(true)
	go func() { _ = e.login(arl, false) }()
}

// login runs DZInit (player setup + Deezer login + engine services). On
// success with persist set, the ARL is saved to arl.txt. The ARL is never
// logged and never appears in the returned error.
func (e *webEngine) login(arl string, persist bool) error {
	e.loginMu.Lock()
	defer e.loginMu.Unlock()
	e.loggingIn.Store(true)
	notifyWebState()
	defer func() {
		e.loggingIn.Store(false)
		notifyWebState()
	}()

	prevUser := ""
	if c := curClient(); c != nil {
		prevUser = c.UserID()
	}
	// DZInit only writes lastLoginKind once it reaches the Deezer login, so a
	// value left by an earlier attempt would be misread as this one's when it
	// bails out earlier (audio player creation). Clear it first.
	atomic.StoreInt32(&lastLoginKind, 0)
	if withC(arl, func(cs *C.char) C.int { return DZInit(cs) }) != 1 {
		le := &webapi.LoginError{Kind: webapi.LoginOther, Msg: "login failed"}
		switch atomic.LoadInt32(&lastLoginKind) {
		case 1:
			le.Kind, le.Msg = webapi.LoginExpired, "the ARL is invalid or expired"
		case 2:
			le.Kind, le.Msg = webapi.LoginNetwork, "Deezer is unreachable"
		case 0: // DZInit bailed out before the login: the player could not start
			le.Msg = "the audio output could not be initialized"
		}
		e.loginErr.Store(failedLoginStatus(le.Kind, curClient() != nil))
		return le
	}
	e.loginErr.Store("")
	// An account switch must not keep playing the previous account's queue.
	if c := curClient(); prevUser != "" && c != nil && c.UserID() != prevUser {
		resetPlayback()
	}
	// Bring back the control server a previous Logout closed, bound to the new
	// session (DZInit's own startServices runs once per process).
	if c := curClient(); c != nil {
		e.resumeControl(c)
	}
	// An empty engine gets this user's saved queue back, paused where it was
	// (webapp_resume.go). Before the deferred notify, so the first state the UI
	// reads after the login already shows it.
	resumeAdopt(curClient())
	if persist {
		if err := saveStoredARL(arl); err != nil {
			odlog.Warn("web api: could not persist the session: %v", err)
		}
	}
	return nil
}

// failedLoginStatus is what AuthStatus.LoginError becomes after a failed login
// of the given kind. A failed re-login leaves the existing session untouched
// (DZInit only replaces the client on success), so while one is still active
// the status must not claim a login problem: the failure is reported by the
// login call itself only.
func failedLoginStatus(kind string, sessionActive bool) string {
	if sessionActive {
		return ""
	}
	return kind
}

// resetPlayback stops audio and empties the queue and now-playing.
func resetPlayback() {
	resumeRelease() // first: the saved session keeps the position, not this reset
	playSeq.Add(1)
	DZStop()
	queueMu.Lock()
	engineQ.Set(nil, 0)
	queueMu.Unlock()
	clearEnginePreload()
	setCurrentTrack(deezer.Track{})
	lanesForget() // a varied Flow's state and profile sessions go with the session
}

// Logout ends the session everywhere in the process: playback, the queue, the
// Connect link to another device, and the control server (remote control / MCP
// / phone remote), which holds the session's client for its browse endpoints
// and would otherwise keep serving the account after logout. Discord presence
// clears on its next tick because nothing is playing. The next login restarts
// the control server (resumeControl).
func (e *webEngine) Logout() error {
	e.loginMu.Lock()
	defer e.loginMu.Unlock()
	uid := ""
	if c := curClient(); c != nil {
		uid = resumeUserID(c)
	}
	DZDisconnectDevice() // before resetPlayback: DZStop forwards to a routed device
	resetPlayback()
	resumeForget(uid) // an explicit logout does not come back with its queue
	e.suspendControl()
	mu.Lock()
	client = nil
	mu.Unlock()
	e.loginErr.Store("")
	notifyWebState()
	_ = config.SaveProfile("", "") // the next sign-in starts on the account's own user
	return clearStoredARL()
}

// suspendControl closes the control server and its LAN advertiser, remembering
// how it was configured. Call with loginMu held.
func (e *webEngine) suspendControl() {
	mu.Lock()
	srv, cfg := ctrlSrv, ctrlCfg
	ctrlSrv, ctrlSrvUserID = nil, ""
	mu.Unlock()
	if srv == nil {
		return
	}
	cfg.Addr = srv.Addr() // the actual bound host:port (cfg may have said :0)
	e.ctrlResume = &suspendedControl{cfg: cfg, pairing: srv.PairingActive()}
	srv.Close() // drops every pairing session with it
	refreshAdvertiser()
}

// resumeControl restarts the control server suspendControl closed, around the
// freshly logged-in client. No-op when Logout closed nothing or a server is
// already running. Call with loginMu held.
func (e *webEngine) resumeControl(c *deezer.Client) {
	sus := e.ctrlResume
	if sus == nil {
		return
	}
	e.ctrlResume = nil
	if getCtrlSrv() != nil {
		return
	}
	id, dev := clientInfo()
	srv := control.New(sus.cfg, engineState, engineAccount, engineCommands(), c)
	srv.SetVersion(coreVersion)
	srv.SetClientInfo(id, dev)
	srv.SetEQ(engineEQ())
	if err := srv.Start(); err != nil {
		odlog.Warn("control api restart after login: %v", err)
		return
	}
	if sus.pairing {
		srv.EnablePairing() // fresh code: old sessions must not survive a logout
	}
	mu.Lock()
	if ctrlSrv != nil { // someone else started one meanwhile
		mu.Unlock()
		srv.Close()
		return
	}
	ctrlSrv, ctrlCfg, ctrlSrvUserID = srv, sus.cfg, c.Account().UserID
	mu.Unlock()
	refreshAdvertiser()
}

// ---- browse ----

func (e *webEngine) Home() (any, error)   { return goJSON(DZHomeJSON()) }
func (e *webEngine) Charts() (any, error) { return goJSON(DZChartsJSON()) }

// Flow and the two mixes are what Deezer recommends: the listener's "not for
// me" list is applied to them (webapp_blocklist.go). The body is the one
// DZFlowJSON builds, {"tracks":[...]}.
func (e *webEngine) Flow() (any, error) {
	return recommended(queue.Source{Kind: queue.SourceFlow})
}

func (e *webEngine) Search(q string) (any, error) {
	return cJSON(q, func(c *C.char) *C.char { return DZSearchJSON(c) })
}

func (e *webEngine) AlbumTracks(id string) (any, error) {
	return cJSON(id, func(c *C.char) *C.char { return DZAlbumTracksJSON(c) })
}

func (e *webEngine) PlaylistTracks(id string) (any, error) {
	return cJSON(id, func(c *C.char) *C.char { return DZPlaylistTracksJSON(c) })
}

func (e *webEngine) Artist(id string) (any, error) {
	return cJSON(id, func(c *C.char) *C.char { return DZArtistProfileJSON(c) })
}

func (e *webEngine) ArtistTop(id string) (any, error) {
	return cJSON(id, func(c *C.char) *C.char { return DZArtistTopJSON(c) })
}

// TrackMix keeps its seed track whatever is blocked: the listener picked it.
func (e *webEngine) TrackMix(id string) (any, error) {
	return recommended(queue.Source{Kind: queue.SourceMixTrack, ID: id})
}

func (e *webEngine) ArtistMix(id string) (any, error) {
	return recommended(queue.Source{Kind: queue.SourceMixArtist, ID: id})
}

func (e *webEngine) PodcastEpisodes(id string) (any, error) {
	return cJSON(id, func(c *C.char) *C.char { return DZPodcastEpisodesJSON(c) })
}

func (e *webEngine) Lyrics(trackID string) (any, error) {
	return cJSON(trackID, func(c *C.char) *C.char { return DZLyricsJSON(c) })
}

// ---- library ----

func (e *webEngine) Favorites() (any, error) { return goJSON(DZFavoritesJSON()) }
func (e *webEngine) Playlists() (any, error) { return goJSON(DZPlaylistsJSON()) }

func (e *webEngine) FavoriteIDs() (any, error) {
	ids, err := goJSON(DZFavoriteIDsJSON())
	if err != nil {
		return nil, err
	}
	return map[string]any{"ids": ids}, nil
}

// session returns the logged-in client or ErrNotLoggedIn.
func session() (*deezer.Client, error) {
	if c := curClient(); c != nil {
		return c, nil
	}
	return nil, webapi.ErrNotLoggedIn
}

func (e *webEngine) SetFavorite(trackID string, liked bool) error {
	c, err := session()
	if err != nil {
		return err
	}
	if liked {
		err = c.AddFavoriteTrack(trackID)
	} else {
		err = c.RemoveFavoriteTrack(trackID)
	}
	if err == nil {
		// The mixes' Comfy and Discover modes follow at once.
		tasteKept(c, blockKnownTrack(trackID), liked)
	}
	return err
}

func (e *webEngine) CreatePlaylist(title string) (any, error) {
	return cJSON(title, func(c *C.char) *C.char { return DZCreatePlaylist(c) })
}

func (e *webEngine) RenamePlaylist(id, title string) error {
	c, err := session()
	if err != nil {
		return err
	}
	return c.RenamePlaylist(id, title)
}

func (e *webEngine) DeletePlaylist(id string) error {
	c, err := session()
	if err != nil {
		return err
	}
	return c.DeletePlaylist(id)
}

func (e *webEngine) SetPlaylistTrack(playlistID, trackID string, present bool) error {
	c, err := session()
	if err != nil {
		return err
	}
	if present {
		return c.AddToPlaylist(playlistID, trackID)
	}
	return c.RemoveFromPlaylist(playlistID, trackID)
}

// ---- history ----

func (e *webEngine) HistoryRecent(limit int) (any, error) {
	entries := []history.Entry{}
	if st := historyStore(); st != nil {
		if got, err := st.Recent(limit); err == nil && got != nil {
			entries = got
		}
	}
	return map[string]any{"entries": entries}, nil
}

func (e *webEngine) HistoryStats(sinceDays int) (any, error) { return historyStats(sinceDays), nil }

// ---- downloads ----

func (e *webEngine) Download(kind, id string) (any, error) {
	switch kind {
	case "track":
		return cJSON(id, func(c *C.char) *C.char {
			return withC("", func(dir *C.char) *C.char { return DZDownloadTrack(c, dir) })
		})
	case "album":
		return redactSummary(cJSON(id, func(c *C.char) *C.char { return DZDownloadAlbum(c) }))
	case "playlist":
		return redactSummary(cJSON(id, func(c *C.char) *C.char { return DZDownloadPlaylist(c) }))
	case "offline":
		return cJSON(id, func(c *C.char) *C.char { return DZDownloadForOffline(c) })
	}
	return nil, webapi.BadRequestf("unknown download kind %q", kind)
}

// redactSummary strips URLs' query strings (they can carry the api_token) from
// the free-text "error" field of a download batch summary, which is passed to
// the client as part of a 200 body.
func redactSummary(v any, err error) (any, error) {
	raw, isRaw := v.(json.RawMessage)
	if err != nil || !isRaw {
		return v, err
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return v, nil
	}
	msg, _ := m["error"].(string)
	if msg == "" {
		return v, nil
	}
	m["error"] = webapi.Redact(msg)
	return m, nil
}

// ---- player ----

func (e *webEngine) PlayerState() webapi.PlayerState {
	st := webapi.PlayerState{State: "stopped", Volume: 1}
	queueMu.Lock()
	st.Repeat = engineQ.Repeat().String()
	st.Shuffle = engineQ.Shuffle()
	st.QueueIndex, st.QueueLength, st.QueueVersion = engineQ.Index(), engineQ.Len(), engineQ.Version()
	st.QueueSource = queueSource(engineQ.Source())
	queueMu.Unlock()
	st.BlocklistVersion = blockVersion()
	st.Private = privateState()
	st.MixesVersion = mixesVersion()

	if cur, kind := currentTrackSnapshot(); cur.ID != "" {
		t := bridge.FromTrack(cur)
		st.Track = &t
		st.Kind = "track"
		if kind == history.KindEpisode {
			st.Kind = "episode"
		}
	}
	// A queue restored after a restart is shown paused at its saved position;
	// the stream is opened by the first play (webapp_resume.go).
	restored, isRestored := pendingResume()
	if isRestored && routedRemote() == nil {
		st.State, st.PositionMS, st.DurationMS = "paused", restored.pos, restored.track.DurationMS
	}
	p := curPlayer()
	if p == nil {
		return st
	}
	if !isRestored {
		st.PositionMS, st.DurationMS = p.PositionMS(), p.DurationMS()
	}
	st.Volume, st.Format = p.Volume(), p.Format()
	st.FormatLabel = deezer.FormatLabel(st.Format)
	st.IsPreview = p.IsPreview()
	st.Sleep = webapi.SleepState{
		Active: p.SleepActive(), EndOfTrack: p.SleepEndOfTrack(), RemainingMS: p.SleepRemainingMS(),
	}
	switch p.State() {
	case audio.Playing:
		st.State = "playing"
	case audio.Paused:
		st.State = "paused"
	case audio.Loading:
		st.State = "loading"
	case audio.Errored:
		st.State = "error"
		st.Error = webapi.Redact(p.LastError()) // may quote a stream URL
	}
	if isRestored && routedRemote() == nil && st.State == "stopped" {
		st.State = "paused"
	}
	return st
}

func (e *webEngine) Play(req webapi.PlayRequest) error {
	c, p := curClient(), curPlayer()
	if c == nil || p == nil {
		return webapi.ErrNotLoggedIn
	}
	if req.EpisodeID != "" {
		// The show becomes the queue (webapp_podcastqueue.go).
		if req.QueueOnly { // the episode plays as its video: no audio here
			engineQueueEpisode(c, req.EpisodeID, req.DurationMS)
			return nil
		}
		if !enginePlayEpisode(c, p, req.EpisodeID, req.DurationMS) {
			return webapi.Upstreamf("could not start the episode")
		}
		return nil
	}

	var (
		ts  []deezer.Track
		err error
		src queue.Source
	)
	switch {
	case len(req.Tracks) > 0:
		if ts, err = queueTracksFromJSON(string(req.Tracks)); err != nil {
			return webapi.BadRequestf("tracks must be an array of track objects")
		}
	case req.TrackID != "":
		var t deezer.Track
		if t, err = c.Track(req.TrackID); err == nil && t.ID != "" {
			ts = []deezer.Track{t}
		}
	case req.AlbumID != "":
		ts, err = c.AlbumTracks(req.AlbumID)
	case req.PlaylistID != "":
		ts, err = c.PlaylistTracks(req.PlaylistID)
	case req.MixTrackID != "":
		src = queue.Source{Kind: queue.SourceMixTrack, ID: req.MixTrackID}
	case req.MixArtistID != "":
		src = queue.Source{Kind: queue.SourceMixArtist, ID: req.MixArtistID}
	case req.Flow:
		src = queue.Source{Kind: queue.SourceFlow}
	case req.MixID != "":
		// A varied Flow (webapp_flowlanes.go): its lanes start from scratch.
		if err := lanesStart(c, req.MixID); err != nil {
			return err
		}
		src = queue.Source{Kind: queue.SourceFlowLanes, ID: req.MixID}
	}
	// Flow and the mixes are endless: the source is remembered on the queue
	// and the refiller keeps it topped up (webapp_endless.go).
	// What the listener blocked is filtered out before the queue is built
	// (webapp_blocklist.go). When a whole batch is blocked the source is asked
	// again a few times: Flow answers with a new batch each time.
	if src.Endless() {
		ts, err = endlessStart(c, src)
	}
	if err != nil {
		return err
	}
	if len(ts) == 0 {
		return webapi.BadRequestf("nothing playable in the requested source")
	}
	if req.Index >= len(ts) {
		return webapi.BadRequestf("index %d out of range (%d tracks)", req.Index, len(ts))
	}
	// A user play supersedes any in-flight auto-advance resolve, like DZPlay.
	playSeq.Add(1)
	if !engineLoadAndPlayFrom(c, p, ts, req.Index, src) {
		return webapi.Upstreamf("could not start playback of track %s", ts[req.Index].ID)
	}
	return nil
}

// withAudio runs a player command, or reports ErrNotLoggedIn while the audio
// player does not exist yet (DZInit creates it on the first login). Without
// the check these commands would answer 200 and do nothing.
func withAudio(fn func()) error {
	if curPlayer() == nil {
		return webapi.ErrNotLoggedIn
	}
	fn()
	return nil
}

func (e *webEngine) Pause() error { return withAudio(func() { DZPause() }) }

// Resume and TogglePause act on the group's session where it is when another
// Connect device holds it (connectResume).
func (e *webEngine) Resume() error      { return withAudio(func() { connectResume(false) }) }
func (e *webEngine) TogglePause() error { return withAudio(func() { connectResume(true) }) }
func (e *webEngine) Stop() error {
	return withAudio(func() {
		dropPendingResume() // stop also ends "paused where I left off"
		DZStop()
	})
}

// Next and Prev resolve a stream, so they need the session as well as the
// player; without either they would move the queue cursor and play nothing.
func (e *webEngine) Next() error {
	if curClient() == nil {
		return webapi.ErrNotLoggedIn
	}
	return withAudio(func() {
		playSeq.Add(1)
		engineNext()
	})
}

func (e *webEngine) Prev() error {
	if curClient() == nil {
		return webapi.ErrNotLoggedIn
	}
	return withAudio(func() {
		playSeq.Add(1)
		enginePrev()
	})
}

func (e *webEngine) SeekTo(positionMS int64) error {
	return withAudio(func() { DZSeek(C.longlong(positionMS)) })
}

func (e *webEngine) SetVolume(v float64) error {
	return withAudio(func() { DZSetVolume(C.double(v)) })
}

// Shuffle and repeat are queue state: they apply (and are reported by
// PlayerState) with or without a player.
func (e *webEngine) SetShuffle(on bool)    { DZSetShuffle(cBool(on)) }
func (e *webEngine) SetRepeat(mode string) { engineSetRepeat(mode) }

func (e *webEngine) SetSleepTimer(minutes int, endOfTrack bool) error {
	return withAudio(func() { DZSetSleepTimer(C.int(minutes), cBool(endOfTrack)) })
}

func (e *webEngine) CancelSleepTimer() error { return withAudio(func() { DZCancelSleepTimer() }) }

// ---- queue ----

func (e *webEngine) Queue() (any, error) {
	queueMu.Lock()
	ts := append([]deezer.Track(nil), engineQ.Tracks()...)
	idx, ver, src := engineQ.Index(), engineQ.Version(), engineQ.Source()
	queueMu.Unlock()
	return map[string]any{
		"version": ver, "index": idx, "tracks": bridge.FromTracks(ts), "source": queueSource(src),
	}, nil
}

func (e *webEngine) QueueSet(tracks json.RawMessage, index int) error {
	if !strings.HasPrefix(strings.TrimSpace(string(tracks)), "[") {
		return webapi.BadRequestf("tracks must be an array of track objects") // null would wipe the queue
	}
	ts, err := queueTracksFromJSON(string(tracks))
	if err != nil {
		return webapi.BadRequestf("tracks must be an array of track objects")
	}
	// queue.Set clamps the cursor; reject instead so a bad index is not hidden.
	if (len(ts) == 0 && index != 0) || (len(ts) > 0 && (index < 0 || index >= len(ts))) {
		return webapi.BadRequestf("index %d out of range (%d tracks)", index, len(ts))
	}
	queueMu.Lock()
	engineQ.Set(ts, index)
	queueMu.Unlock()
	clearEnginePreload()
	notifyControlState()
	return nil
}

// QueueAdd is an addition from this device's API (its UI, a phone that joined
// it): it goes to the device holding the group's session when that is
// another one (connectQueueAdd), else to this queue.
func (e *webEngine) QueueAdd(req webapi.QueueAddRequest) error {
	if forwarded, err := connectQueueAdd(req); forwarded {
		return err
	}
	return e.queueAddHere(req)
}

// queueAddHere adds to this device's queue.
func (e *webEngine) queueAddHere(req webapi.QueueAddRequest) error {
	if req.Request {
		if routedRemote() != nil {
			return e.queueRequestRouted(req)
		}
		return e.queueRequestHere(req)
	}
	if req.TrackID != "" {
		err := engineQueueAdd(req.TrackID, req.Next)
		if errors.Is(err, errNotReady) {
			return webapi.ErrNotLoggedIn
		}
		return err
	}
	ts := tracksFromInsertJSON(string(req.Tracks))
	if len(ts) == 0 {
		return webapi.BadRequestf("tracks must be a track object or an array of them, each with an id")
	}
	if req.Next {
		engineQueueInsertNext(ts)
		return nil
	}
	queueMu.Lock()
	engineQ.Append(ts...)
	queueMu.Unlock()
	clearEnginePreload()
	notifyControlState()
	return nil
}

// requestMu makes the decision of a request one step: seeing the player idle,
// queueing, and claiming the start (startsInFlight) do not interleave with
// another request. The player stays stopped while a stream resolves, so
// without it two requests made within that second would both start, and the
// first would be skipped. It is not held while the stream resolves: requests
// made meanwhile see the start under way and queue.
var requestMu sync.Mutex

// queueRequestHere queues what a listener asked for (QueueAddRequest.Request)
// behind the earlier requests, and starts the music when nothing is loaded
// here: the first request of an idle player plays, every later one waits its
// turn instead of cutting off what plays.
func (e *webEngine) queueRequestHere(req webapi.QueueAddRequest) error {
	var ts []deezer.Track
	if req.TrackID != "" {
		c := curClient()
		if c == nil {
			return webapi.ErrNotLoggedIn
		}
		t, err := c.Track(req.TrackID)
		if err != nil {
			return err
		}
		if t.ID == "" {
			return webapi.BadRequestf("track %s not found", req.TrackID)
		}
		ts = []deezer.Track{t}
	} else if ts = tracksFromInsertJSON(string(req.Tracks)); len(ts) == 0 {
		return webapi.BadRequestf("tracks must be a track object or an array of them, each with an id")
	}
	// Idle is: stopped, and no row on its way (between two tracks the player
	// is stopped too, while the next one resolves; so it is during a jump).
	// engineQueueRequest checks the second half and claims the start.
	t, start := func() (deezer.Track, bool) {
		requestMu.Lock()
		defer requestMu.Unlock() // also when the queue code panics
		return engineQueueRequest(ts, requestStartsPlayback())
	}()
	if !start {
		return nil
	}
	defer startsInFlight.Add(-1) // the claim, held until the start is over
	err := requestPlay(t)
	// The start failed, and requests made meanwhile only queued, because a
	// start was under way: nobody else will start them. Play the one that
	// waits next instead, a few rows at most, so that a run of requests that
	// cannot be played ends. Whoever asked for the failed one gets its error.
	for skipped, failed := 0, err != nil; failed && skipped < maxRequestSkips; skipped++ {
		next, ok := engineRequestAfterFailedStart(requestStartsPlayback())
		if !ok {
			break
		}
		failed = requestPlay(next) != nil
	}
	return err
}

// maxRequestSkips bounds how many waiting requests are tried in a row after
// a request's start failed.
const maxRequestSkips = 3

// queueRequestRouted is a request while playback is routed to a Connect
// device of the older remote control: the queue that plays is that device's,
// so the request is added there (at its end: that API has no requests), never
// to the local queue, which nobody hears.
func (e *webEngine) queueRequestRouted(req webapi.QueueAddRequest) error {
	ids := []string{req.TrackID}
	if req.TrackID == "" {
		ids = ids[:0]
		for _, t := range tracksFromInsertJSON(string(req.Tracks)) {
			ids = append(ids, t.ID)
		}
		if len(ids) == 0 {
			return webapi.BadRequestf("tracks must be a track object or an array of them, each with an id")
		}
	}
	for _, id := range ids {
		if err := engineQueueAdd(id, false); err != nil {
			if errors.Is(err, errNotReady) {
				return webapi.ErrNotLoggedIn
			}
			return err
		}
	}
	return nil
}

// requestStartsPlayback reports whether the player allows a request to be
// played at once: this device has a player and it is stopped (nothing loaded,
// or the queue ran out). A paused player stays paused; tests replace it. The
// caller also wants no start under way (startsInFlight).
var requestStartsPlayback = func() bool {
	p := curPlayer()
	// A track held back by a pause (autoAdvanceHold) is a paused player too.
	return p != nil && p.State() == audio.Stopped && !autoAdvanceHasHeld()
}

// requestPlay plays the row the cursor was moved onto for a request, as
// QueueJump plays the row it selects; tests replace it. It returns once the
// player has the stream (it is no longer stopped) or the start failed.
var requestPlay = func(t deezer.Track) error {
	c, p := curClient(), curPlayer()
	if c == nil || p == nil {
		return webapi.ErrNotLoggedIn
	}
	playSeq.Add(1)
	if !enginePlayResolved(c, p, t) {
		return webapi.Upstreamf("could not start track %s", t.ID)
	}
	return nil
}

func (e *webEngine) QueueRemove(index int) error {
	if err := engineQueueRemove(index); err != nil {
		return webapi.BadRequest(err) // out of range, or the playing row
	}
	return nil
}

func (e *webEngine) QueueMove(from, to int) error {
	if err := engineQueueMove(from, to); err != nil {
		return webapi.BadRequest(err) // out of range
	}
	return nil
}

func (e *webEngine) QueueJump(index int) error {
	c, p := curClient(), curPlayer()
	if c == nil || p == nil {
		return webapi.ErrNotLoggedIn
	}
	playSeq.Add(1)
	if routedRemote() != nil { // playback is on a Connect device: its queue, its errors
		return engineQueueJump(index)
	}
	startsInFlight.Add(1) // before the cursor moves (see engineAdvanceOnFinish)
	defer startsInFlight.Add(-1)
	t, err := engineQueueSelect(index)
	if err != nil {
		return webapi.BadRequest(err) // out of range
	}
	if !enginePlayResolved(c, p, t) {
		return webapi.Upstreamf("could not start track %s", t.ID)
	}
	return nil
}

// QueueStep moves the queue cursor without playing (webapp_podcastqueue.go).
func (e *webEngine) QueueStep(to string) (webapi.QueueStepResult, error) {
	t, index, moved := engineQueueStep(to)
	res := webapi.QueueStepResult{Moved: moved, Index: index, Track: json.RawMessage("null")}
	if t.ID != "" {
		b, err := json.Marshal(bridge.FromTrack(t))
		if err != nil {
			return res, err
		}
		res.Track = b
	}
	return res, nil
}

// QueueMore asks the queue's endless source for its next batch now (see
// webapp_endless.go). It waits for the fetch; the outcome says what happened.
func (e *webEngine) QueueMore() (webapi.QueueMoreResult, error) {
	if curClient() == nil {
		return webapi.QueueMoreResult{}, webapi.ErrNotLoggedIn
	}
	return endlessMore(), nil
}

// QueueClear empties the queue. While something from the queue is audible its
// row is kept (as the only entry), so the queue never disagrees with playback.
func (e *webEngine) QueueClear() error {
	audible := false
	if p := curPlayer(); p != nil {
		switch p.State() {
		case audio.Playing, audio.Paused, audio.Loading:
			audible = true
		}
	}
	restored := dropPendingResume() // a queue restored after a restart, not started
	queueMu.Lock()
	cur, ok := engineQ.Current()
	if audible && ok && cur.ID != "" && cur.ID == currentTrack().ID {
		engineQ.Set([]deezer.Track{cur}, 0)
	} else {
		engineQ.Set(nil, 0)
	}
	queueMu.Unlock()
	if restored {
		// The restored item was only waiting in the cleared queue.
		setCurrentTrack(deezer.Track{})
	}
	clearEnginePreload()
	notifyControlState()
	return nil
}

// ---- audio + settings ----

func (e *webEngine) AudioDevices() (any, error) {
	p := curPlayer()
	if p == nil {
		return nil, webapi.ErrNotLoggedIn // the player starts with the first login
	}
	ds, err := p.Devices()
	if err != nil {
		return nil, err
	}
	type device struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		IsDefault bool   `json:"isDefault"`
	}
	out := make([]device, len(ds))
	for i, d := range ds {
		out[i] = device{ID: d.ID, Name: d.Name, IsDefault: d.IsDefault}
	}
	return map[string]any{"devices": out, "current": p.CurrentDevice()}, nil
}

func (e *webEngine) Settings() webapi.Settings {
	s := webapi.Settings{
		AdsDisabled:    config.LoadAdsDisabled(),
		MediaCacheMB:   config.LoadMedia().MediaCacheMB,
		DownloadDir:    config.LoadDownloadDir(),
		LyricsFallback: config.LoadLyricsFallback(),

		Automix:          automixEnabled(),
		AutomixAvailable: automixSupported(),
	}
	if c := curClient(); c != nil {
		s.Quality, s.AdsDisabled = c.Quality(), c.AdsDisabled()
	}
	if p := curPlayer(); p != nil {
		s.ReplayGain, s.Gapless, s.CrossfadeMS = p.ReplayGain(), p.Gapless(), p.CrossfadeMS()
		s.AudioDevice = p.CurrentDevice()
	}
	return s
}

// UpdateSettings applies a settings patch as a unit. Everything is checked
// first (session, values, the audio device exists); then the steps that can
// fail run in an order that lets each failure undo the ones before it; the
// in-memory setters, which cannot fail, run last. Either the whole patch is
// applied or none of it is.
func (e *webEngine) UpdateSettings(patch webapi.SettingsPatch) error {
	c, err := session() // settings belong to a session; no changes while logged out
	if err != nil {
		return err
	}
	p := curPlayer()
	if p == nil {
		return webapi.ErrNotLoggedIn
	}
	if err := patch.Validate(); err != nil { // the handler did this too; keep the adapter safe on its own
		return err
	}
	if patch.Automix != nil && *patch.Automix && !automixSupported() {
		return webapi.BadRequestf("automix is not available on this device")
	}
	if patch.AudioDevice != nil && *patch.AudioDevice != "" {
		ds, err := p.Devices()
		if err != nil {
			return err
		}
		known := false
		for _, d := range ds {
			known = known || d.ID == *patch.AudioDevice
		}
		if !known {
			return webapi.BadRequestf("unknown audioDevice")
		}
	}

	// Fallible steps, each with an undo for the ones already done.
	var undo []func()
	fail := func(err error) error {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
		return err
	}
	if patch.AudioDevice != nil {
		prev := p.CurrentDevice()
		if err := p.SetDevice(*patch.AudioDevice); err != nil {
			return fail(webapi.BadRequest(err))
		}
		undo = append(undo, func() { _ = p.SetDevice(prev) })
	}
	if patch.AdsDisabled != nil {
		prev := config.LoadAdsDisabled()
		if err := config.SaveAdsDisabled(*patch.AdsDisabled); err != nil {
			return fail(err)
		}
		undo = append(undo, func() { _ = config.SaveAdsDisabled(prev) })
	}
	if patch.Quality != nil {
		prev, had := config.LoadQuality()
		if err := config.SaveQuality(*patch.Quality); err != nil {
			return fail(err)
		}
		if had {
			undo = append(undo, func() { _ = config.SaveQuality(prev) })
		}
	}
	if patch.MediaCacheMB != nil {
		prev := config.LoadMedia()
		m := prev
		m.MediaCacheMB = *patch.MediaCacheMB
		if err := config.SaveMedia(m); err != nil {
			return fail(err)
		}
		undo = append(undo, func() { _ = config.SaveMedia(prev) })
	}
	if patch.LyricsFallback != nil {
		prev := config.LoadLyricsFallback()
		if err := config.SaveLyricsFallback(*patch.LyricsFallback); err != nil {
			return fail(err)
		}
		undo = append(undo, func() { _ = config.SaveLyricsFallback(prev) })
	}
	if patch.Automix != nil {
		prev := config.LoadAutomix()
		if err := config.SaveAutomix(*patch.Automix); err != nil {
			return fail(err)
		}
		undo = append(undo, func() { _ = config.SaveAutomix(prev) })
	}
	if patch.DownloadDir != nil { // last fallible step: nothing after it needs undoing
		if err := config.SaveDownloadDir(*patch.DownloadDir); err != nil {
			return fail(err)
		}
	}

	// Infallible in-memory setters.
	if patch.Quality != nil {
		c.SetQuality(*patch.Quality)
	}
	if patch.AdsDisabled != nil {
		c.SetAdsDisabled(*patch.AdsDisabled)
	}
	if patch.ReplayGain != nil {
		p.SetReplayGain(*patch.ReplayGain)
	}
	if patch.Gapless != nil {
		p.SetGapless(*patch.Gapless)
	}
	if patch.CrossfadeMS != nil {
		p.SetCrossfadeMS(*patch.CrossfadeMS)
	}
	if patch.Automix != nil {
		setAutomix(*patch.Automix) // off: drops the job in flight and its plan at once
	}
	if !p.Gapless() && p.CrossfadeMS() == 0 {
		clearEnginePreload() // transitions are off: a track armed earlier must not be swapped in
	}
	notifyWebState() // also re-evaluates the next-track preload
	return nil
}

func (e *webEngine) EQ() (any, error) {
	if curPlayer() == nil {
		return nil, webapi.ErrNotLoggedIn // the player starts with the first login
	}
	return goJSON(DZEQJSON())
}

func (e *webEngine) SetEQ(patch json.RawMessage) error {
	if curPlayer() == nil {
		return webapi.ErrNotLoggedIn
	}
	if withC(string(patch), func(c *C.char) C.int { return DZSetEQJSON(c) }) != 1 {
		return webapi.BadRequestf("invalid equalizer update (unknown preset, bad band index or gain count)")
	}
	return nil
}

// ---- misc ----

func (e *webEngine) Version() string { return coreVersion }

func (e *webEngine) CheckUpdate() (any, error) {
	info, _ := update.Check(coreVersion) // network failure -> hasUpdate:false
	return info, nil
}

// ---- engine-queue playback: play reporting + next-track preload ----
//
// The native frontends start tracks with DZPlay, which reports the play to
// Deezer (log.listen), and call DZPreload for the upcoming track so the player
// can make a gapless/crossfaded transition. Playback through this API runs on
// the engine queue instead (enginePlayResolved and the auto-advance), which
// does neither. The two hooks below add both for this build only; the library
// build compiles them out (main_lib.go), so those frontends are unaffected and
// nothing is reported or preloaded twice.

// reportPlay reports a started track to Deezer. A variable so tests can
// observe it without a network.
var reportPlay = func(c *deezer.Client, id string) { _ = c.NowPlaying(id) }

// engineTrackStarted is called by the engine queue whenever it starts a track:
// an explicit play, next/prev, a queue jump, the auto-advance after a natural
// finish, and a gapless/crossfade promote. Nothing in this build goes through
// DZPlay, so this is the only report for the play. NowPlaying honours the
// user's adsDisabled opt-out itself.
func engineTrackStarted(t deezer.Track) {
	// Private mode and mixes that do not learn are not reported
	// (webapp_private.go); likes are separate and still go out. The decision
	// is taken now and kept for the track's history entry.
	private := stampPrivate(t)
	// The Comfy and Discover feedback counts from here (webapp_flowtaste.go).
	feedbackStampTrack(t)
	// An episode is no track for Deezer's listen log (DZPlayEpisode reports
	// none either).
	if c := curClient(); c != nil && t.ID != "" && !private && !t.Episode {
		go reportPlay(c, t.ID) // best-effort, off the play path (like DZPlay)
	}
	kickPreload()
}

// engineTrackFailed is called by the engine queue when it could not start a
// track (no stream, or the player refused it). Nothing in this build needs to
// know.
func engineTrackFailed(deezer.Track) {}

var (
	preloadKick = make(chan struct{}, 1)
	preloadOnce sync.Once
	// preloadFailedID is the last track whose stream could not be resolved for
	// a preload; it is not retried until the candidate changes. Only the
	// preloader goroutine touches it.
	preloadFailedID string
)

// kickPreload asks the preloader to re-evaluate. Non-blocking and coalescing.
func kickPreload() {
	select {
	case preloadKick <- struct{}{}:
	default:
	}
}

// startPreloader starts the single goroutine that keeps the next track armed.
func startPreloader() {
	preloadOnce.Do(func() {
		go func() {
			for range preloadKick {
				ensurePreload()
			}
		}()
	})
}

// preloadCandidate returns the track to arm on the player: the engine queue's
// deterministic next (queue.PeekNext: linear order incl. a repeat-all wrap;
// nothing under shuffle or repeat-one), and only while the now-playing item is
// a song sitting on the queue's current row. That is exactly the track
// engineSyncOnGaplessPromote moves the cursor to after a promote.
func preloadCandidate() (deezer.Track, bool) {
	cur, kind := currentTrackSnapshot()
	if cur.ID == "" || kind == history.KindEpisode {
		return deezer.Track{}, false
	}
	queueMu.Lock()
	defer queueMu.Unlock()
	if qc, ok := engineQ.Current(); !ok || qc.ID != cur.ID {
		return deezer.Track{}, false
	}
	next, ok := engineQ.PeekNext()
	if !ok || next.ID == "" || next.Episode { // an episode is never preloaded either
		return deezer.Track{}, false
	}
	return next, true
}

// armedPreload reads the identity of the stream currently armed on the player.
func armedPreload() deezer.Track {
	preloadMu.Lock()
	defer preloadMu.Unlock()
	return preloadedTrack
}

// ensurePreload arms the player with the queue's next track when gapless or
// crossfade is on and it is not armed already. The stream resolve is a network
// round-trip, so the candidate is re-checked before arming and once more
// after: every path that changes the upcoming track mutates the queue first
// and calls clearEnginePreload afterwards, so a change is either seen by one
// of these checks or its clear runs after the arm. Either way a stale track
// never stays armed, and the change's notification re-runs this.
func ensurePreload() {
	c, p := curClient(), curPlayer()
	if c == nil || p == nil || routedRemote() != nil {
		return
	}
	if !p.Gapless() && p.CrossfadeMS() == 0 {
		return
	}
	switch p.State() {
	case audio.Playing, audio.Paused, audio.Loading:
	default:
		return
	}
	want, ok := preloadCandidate()
	if !ok || armedPreload().ID == want.ID || preloadFailedID == want.ID {
		return
	}
	plan, err := preparePlan(c, want.ID)
	if err != nil {
		preloadFailedID = want.ID
		return
	}
	preloadFailedID = ""
	if again, ok := preloadCandidate(); !ok || again.ID != want.ID {
		return
	}
	p.Preload(plan, want.DurationMS)
	setPreloadedTrack(want)
	if again, ok := preloadCandidate(); !ok || again.ID != want.ID {
		clearEnginePreload()
	}
}

// engineRequestAfterFailedStart is for the request whose start just failed
// while the caller still holds the claim on startsInFlight: when the player is
// still the caller's to start (stopped, no other row on its way) and another
// request waits right behind the failed one, the cursor moves onto it and it
// is returned to be played instead.
func engineRequestAfterFailedStart(stopped bool) (play deezer.Track, ok bool) {
	queueMu.Lock()
	if stopped && startsInFlight.Load() == 1 { // 1: the caller's own claim
		play, ok = engineQ.AdvanceToRequest()
	}
	queueMu.Unlock()
	if ok {
		clearEnginePreload()
		notifyControlState()
	}
	return play, ok
}

// autoAdvanceHasHeld reports whether a pause or the sleep timer holds a track
// back: the player is stopped, but as a paused one, not an idle one.
func autoAdvanceHasHeld() bool {
	autoAdvanceRetry.Lock()
	defer autoAdvanceRetry.Unlock()
	return autoAdvanceRetry.hasHeld && !playSuperseded(autoAdvanceRetry.heldSeq)
}

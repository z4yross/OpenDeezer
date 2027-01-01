//go:build webapp && !desktop

package main

// The engine side of a native shell that shows the web UI in its own web view
// with the engine in the same process (the Android app in gui/android-web).
// It starts the same loopback server as `--serve` and the desktop app, behind
// webshell.Guard, and gives the shell the little it needs outside the web UI:
// a small now-playing state and the transport commands for the media
// notification, and the sign-in hand-over. webapp_android.go binds it to JNI.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/audio"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/connect"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/history"
	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webhost"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webshell"
)

// shellInfo is what the shell needs to open the UI.
type shellInfo struct {
	// URL is the page to load, on 127.0.0.1.
	URL string `json:"url"`
	// Cookie and Secret are the cookie the web view must present on every
	// request (see webshell.Guard).
	Cookie string `json:"cookie"`
	Secret string `json:"secret"`
}

// shellHost is the running server. There is one per process: a second
// shellStart returns the first one's info.
type shellHost struct {
	info    shellInfo
	srv     *http.Server
	handler *webhost.Server
	login   *webshell.LoginBroker
	logFile *os.File
}

// shellOptions configures shellStart.
type shellOptions struct {
	// DataDir is the app-private directory everything is kept in.
	DataDir string
	// Port is the loopback port; a free one is used when it is taken, and 0
	// always picks one.
	Port int
	// Static is the web bundle.
	Static fs.FS
	// NoAutoLogin leaves the stored session alone at startup.
	NoAutoLogin bool
}

var (
	shellMu  sync.Mutex
	shellCur *shellHost
)

// shellLogin adapts the broker to the web server's sign-in window.
type shellLogin struct{ b *webshell.LoginBroker }

func (l shellLogin) Run(ctx context.Context) (string, error) {
	arl, err := l.b.Run(ctx)
	if errors.Is(err, webshell.ErrLoginClosed) {
		err = webhost.ErrWebLoginClosed
	}
	return arl, err
}

// shellStart starts the loopback server and the engine behind it, or returns
// the running one.
func shellStart(opt shellOptions) (shellInfo, error) {
	shellMu.Lock()
	defer shellMu.Unlock()
	if shellCur != nil {
		return shellCur.info, nil
	}
	if opt.DataDir == "" {
		return shellInfo{}, errors.New("no data directory")
	}
	if opt.Static == nil {
		return shellInfo{}, errors.New("no web bundle")
	}
	// The platform's config directory is not usable inside an app sandbox.
	dir := filepath.Join(opt.DataDir, "opendeezer")
	config.SetBaseDir(dir)
	logFile, err := odlog.OpenFile(dir)
	if err == nil {
		log.SetOutput(logFile)
	}
	started := false
	defer func() {
		if !started && logFile != nil {
			odlog.SetOutput(io.Discard)
			log.SetOutput(os.Stderr)
			logFile.Close()
		}
	}()

	secret, err := webshell.NewSecret()
	if err != nil {
		return shellInfo{}, err
	}
	ln, err := webshell.ListenLoopback(opt.Port)
	if err != nil {
		return shellInfo{}, err
	}
	broker := webshell.NewLoginBroker()
	handler, eng := newWebServer(webhost.Config{
		Static:   opt.Static,
		Port:     ln.Addr().(*net.TCPAddr).Port,
		WebLogin: shellLogin{broker},
	})
	h := &shellHost{
		info:    shellInfo{URL: "http://" + ln.Addr().String() + "/", Cookie: webshell.CookieName, Secret: secret},
		srv:     &http.Server{Handler: webshell.Guard(handler, secret), ReadHeaderTimeout: 10 * time.Second},
		handler: handler,
		login:   broker,
		logFile: logFile,
	}
	// Mark the stored session's login as in flight before the first request.
	if !opt.NoAutoLogin {
		eng.autoLogin()
	}
	go func() {
		if err := h.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			odlog.Error("shell: serve: %v", err)
		}
	}()
	odlog.Info("shell: web UI on %s", h.info.URL)
	shellCur, started = h, true
	return h.info, nil
}

// shellStop ends playback and closes the server. The shell does not need it
// in normal use (the process ends with the app); tests do.
func shellStop() {
	shellMu.Lock()
	h := shellCur
	shellCur = nil
	shellMu.Unlock()
	if h == nil {
		return
	}
	h.login.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := h.srv.Shutdown(ctx); err != nil {
		_ = h.srv.Close() // open event streams never go idle
	}
	if webHandler.CompareAndSwap(h.handler, nil) {
		h.handler.Close()
	}
	stopConnect() // no sync and no Node once the server is gone
	resumeShutdown() // before the stop: the saved session keeps the position
	DZStop()
	if h.logFile != nil {
		odlog.SetOutput(io.Discard)
		log.SetOutput(os.Stderr)
		h.logFile.Close()
	}
}

// shellBroker is the running server's sign-in broker, or nil.
func shellBroker() *webshell.LoginBroker {
	shellMu.Lock()
	defer shellMu.Unlock()
	if shellCur == nil {
		return nil
	}
	return shellCur.login
}

// shellLoginAwait blocks until the UI asks for the sign-in screen and returns
// the request's id, or 0 when there is no server (any more).
func shellLoginAwait(after int64) int64 {
	b := shellBroker()
	if b == nil {
		return 0
	}
	return b.Await(context.Background(), after)
}

func shellLoginPending(id int64) bool {
	b := shellBroker()
	return b != nil && b.Pending(id)
}

// shellLoginFinish answers sign-in request id: with the captured ARL, or with
// "" when the screen was closed. The ARL goes to the web server's login and
// nowhere else.
func shellLoginFinish(id int64, arl string) bool {
	b := shellBroker()
	return b != nil && b.Complete(id, arl)
}

// shellNowPlaying is the state behind the shell's media notification.
type shellNowPlaying struct {
	State      string `json:"state"` // playing | paused | loading | stopped | error
	ID         string `json:"id"`
	Title      string `json:"title"`
	Artist     string `json:"artist"`
	Album      string `json:"album"`
	ArtworkURL string `json:"artworkUrl"`
	PositionMS int64  `json:"positionMs"`
	DurationMS int64  `json:"durationMs"`
	// Kind is "episode" for a podcast episode (the notification then offers
	// skips of a few seconds), absent for a song.
	Kind string `json:"kind,omitempty"`
	// Remote is the Connect device that holds the group's session when it is
	// another one (shellRemoteState), absent otherwise.
	Remote *shellRemote `json:"remote,omitempty"`
}

// shellRemote is what another Connect device plays while it holds the
// group's session. The shell's media session shows it, so that the phone's
// volume keys and media controls act on that device.
type shellRemote struct {
	shellNowPlaying
	// Device is the holder's name; Volume its player's volume, 0..100.
	Device string `json:"device"`
	Volume int    `json:"volume"`
}

func shellState() shellNowPlaying {
	st := shellLocalState()
	st.Remote = shellRemoteState()
	return st
}

func shellLocalState() shellNowPlaying {
	st := shellNowPlaying{State: "stopped"}
	p := curPlayer()
	if p == nil {
		return st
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
	}
	st.PositionMS, st.DurationMS = p.PositionMS(), p.DurationMS()
	if t, kind := currentTrackSnapshot(); t.ID != "" {
		st.ID, st.Title, st.Artist = t.ID, t.Name, t.ArtistLine()
		if kind == history.KindEpisode {
			st.Kind = "episode"
		}
		st.Album, st.ArtworkURL = t.AlbumName, t.ArtworkURL
		if st.DurationMS <= 0 {
			st.DurationMS = t.DurationMS
		}
	}
	// A queue restored after a restart: paused at its saved position.
	if pr, ok := pendingResume(); ok && st.State == "stopped" {
		st.State, st.PositionMS = "paused", pr.pos
	}
	return st
}

// shellRemoteState is the device holding the group's session when it is
// another one, online, and nothing plays here (connectSessionElsewhere); nil
// otherwise, or before that device sent its player state.
func shellRemoteState() *shellRemote {
	n, holder, ok := connectSessionElsewhere()
	if !ok {
		return nil
	}
	id := holder.String()
	for _, p := range n.Peers() {
		if p.ID != id || p.State == nil {
			continue
		}
		st := p.State
		r := &shellRemote{
			shellNowPlaying: shellNowPlaying{State: st.Status, PositionMS: st.PositionMS, DurationMS: st.DurationMS},
			Device:          p.Name,
			Volume:          int(math.Round(math.Max(0, math.Min(1, st.Volume)) * 100)),
		}
		if v, ok := shellVolumeInFlight(); ok {
			r.Volume = v
		}
		switch r.State {
		case "playing", "paused", "loading", "error":
		default:
			r.State = "stopped"
		}
		if len(st.Track) > 0 {
			var t struct {
				ID         string `json:"id"`
				Name       string `json:"name"`
				ArtistLine string `json:"artistLine"`
				AlbumName  string `json:"albumName"`
				ArtworkURL string `json:"artworkUrl"`
				DurationMS int64  `json:"durationMs"`
			}
			if json.Unmarshal(st.Track, &t) == nil {
				r.ID, r.Title, r.Artist, r.Album, r.ArtworkURL = t.ID, t.Name, t.ArtistLine, t.AlbumName, t.ArtworkURL
				if r.DurationMS <= 0 {
					r.DurationMS = t.DurationMS
				}
			}
		}
		return r
	}
	return nil
}

// shellRemoteWait bounds one command sent to the device holding the session.
const shellRemoteWait = 8 * time.Second

// shellRemoteCommand sends a command from the media session to the device
// holding the group's session. It is dropped when no other device holds it
// any more: what the session showed is gone.
func shellRemoteCommand(c connect.Command) error {
	n, holder, ok := connectSessionElsewhere()
	if !ok {
		return errors.New("no other device holds the session")
	}
	ctx, cancel := context.WithTimeout(context.Background(), shellRemoteWait)
	defer cancel()
	return n.Command(ctx, holder, c)
}

// shellRemoteTransport is the Connect command for a remote-* transport
// command of the media session: remote-resume, remote-pause, remote-next,
// remote-prev, or remote-seek with the position in arg.
func shellRemoteTransport(name string, arg int64) connect.Command {
	var c connect.Command
	switch name {
	case "remote-resume":
		c.Name = connect.CmdResume
	case "remote-pause":
		c.Name = connect.CmdPause
	case "remote-next":
		c.Name = connect.CmdNext
	case "remote-prev":
		c.Name = connect.CmdPrev
	case "remote-seek":
		if arg < 0 {
			arg = 0
		}
		c.Name = connect.CmdSeek
		c.Args, _ = json.Marshal(map[string]int64{"positionMs": arg})
	}
	return c
}

// shellVolumeSettle is how long after the last volume sent the volume asked
// here still stands for the device's: its answer carries its new state, but
// a state message read before it may still be on its way.
const shellVolumeSettle = time.Second

// The volume asked for the device holding the session. Volume keys come
// faster than a command's round trip: one command is on its way at a time,
// and it carries the latest volume asked for; the ones in between are
// skipped.
var (
	shellVolumeMu      sync.Mutex
	shellVolumeTarget  = -1 // 0..100, -1 when nothing waits
	shellVolumeSending bool
	shellVolumeAsked   int       // the latest volume asked for, 0..100
	shellVolumeDone    time.Time // when the sender last went idle
	// shellVolumeSend sends one volume (0..1); tests replace it.
	shellVolumeSend = func(v float64) error {
		args, _ := json.Marshal(map[string]float64{"volume": v})
		return shellRemoteCommand(connect.Command{Name: connect.CmdVolume, Args: args})
	}
)

// shellRemoteVolume sets the volume (0..100) of the device holding the
// group's session, without waiting for it.
func shellRemoteVolume(v int64) {
	if v < 0 {
		v = 0
	} else if v > 100 {
		v = 100
	}
	shellVolumeMu.Lock()
	shellVolumeTarget = int(v)
	shellVolumeAsked = int(v)
	if shellVolumeSending {
		shellVolumeMu.Unlock()
		return
	}
	shellVolumeSending = true
	send := shellVolumeSend
	shellVolumeMu.Unlock()
	go func() {
		for {
			shellVolumeMu.Lock()
			v := shellVolumeTarget
			shellVolumeTarget = -1
			if v < 0 {
				shellVolumeSending = false
				shellVolumeDone = time.Now()
				shellVolumeMu.Unlock()
				return
			}
			shellVolumeMu.Unlock()
			if err := send(float64(v) / 100); err != nil {
				odlog.Info("shell: volume of the device holding the session: %v", err)
			}
		}
	}()
}

// shellVolumeInFlight is the volume asked for the device holding the session
// while it is on its way (and for shellVolumeSettle after): the device's
// reports until then are older than the keys pressed here.
func shellVolumeInFlight() (int, bool) {
	shellVolumeMu.Lock()
	defer shellVolumeMu.Unlock()
	if shellVolumeSending || (!shellVolumeDone.IsZero() && time.Since(shellVolumeDone) < shellVolumeSettle) {
		return shellVolumeAsked, true
	}
	return 0, false
}

// shellStateJSON is shellState as ASCII-only JSON (see webshell.ASCIIJSON).
func shellStateJSON() string {
	b, err := json.Marshal(shellState())
	if err != nil {
		return `{"state":"stopped"}`
	}
	return webshell.ASCIIJSON(string(b))
}

// shellCommand runs one transport command from the media notification, the
// lock screen or a headset button. It reports whether the name was known.
func shellCommand(name string, arg int64) bool {
	switch name {
	case "play", "toggle":
		if _, _, elsewhere := connectSessionElsewhere(); elsewhere {
			// Another device holds the session: bring it here and play it.
			// A hand-over takes seconds; the media session does not wait.
			go connectSystemResume(name == "toggle")
		} else if name == "play" {
			DZResume()
		} else {
			DZTogglePause()
		}
	case "pause":
		DZPause()
	case "next":
		engineNext()
	case "prev":
		enginePrev()
	case "stop":
		// From the media session or a task swiped away: playback ends, the
		// item stays resumable at its position (webapp_resume.go).
		resumeStop()
		resumeFlush()
	case "flush":
		// The app went to the background and may be killed without notice.
		resumeFlush()
	case "seek":
		if arg < 0 {
			arg = 0
		}
		if !engineSeekPending(arg) {
			withPlayerNotify(func(p *audio.Player) { seekPlayer(p, arg) })
		}
	// From the media session while it shows another device's player
	// (shellNowPlaying.Remote): to that device. A resume there plays the
	// session where it is (as the app's own play button, connectResume),
	// instead of the hand-over of "play".
	case "remote-resume", "remote-pause", "remote-next", "remote-prev", "remote-seek":
		c := shellRemoteTransport(name, arg)
		go func() {
			if err := shellRemoteCommand(c); err != nil {
				odlog.Info("shell: %s on the device holding the session: %v", c.Name, err)
			}
		}()
	case "remote-volume":
		// A volume key or the system's volume slider: arg is 0..100.
		shellRemoteVolume(arg)
	case "suspend-output":
		// Give the audio device back to the system (a phone call), or take it
		// again. Playback state is left alone.
		if p := curPlayer(); p != nil {
			if err := p.SetOutputSuspended(arg != 0); err != nil {
				odlog.Warn("shell: audio output: %v", err)
			}
		}
	default:
		return false
	}
	return true
}

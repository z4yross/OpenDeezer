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
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/audio"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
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
}

func shellState() shellNowPlaying {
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
	if t := currentTrack(); t.ID != "" {
		st.ID, st.Title, st.Artist = t.ID, t.Name, t.ArtistLine()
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
			withPlayerNotify(func(p *audio.Player) { p.SeekMS(arg) })
		}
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

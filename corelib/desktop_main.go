//go:build webapp && desktop

package main

// Desktop entry point: the web UI in a native window (Wails v2), with the
// engine in the same process. Built by gui/desktop/build.ps1 with
// `-tags webapp,desktop,production`.
//
// The window does not get the UI through the Wails asset server. That server
// cannot stream a response body on Windows (WebView2 hands the page a complete
// response), and the UI reads /api/events as a stream. So this starts the same
// loopback HTTP server as `--serve` (webapp_main.go) and the asset server only
// answers with a page that sends the webview to it. The UI then runs on
// http://127.0.0.1:<port>, exactly like in a browser: same origin, same Host
// and Origin rules, and the phones that join find the listeners
// they need.
//
// The window is frameless: the UI draws its own window controls and drag
// handle (gui/web/src/desktop). For that, and only that, the Wails IPC also
// accepts messages from the loopback origin; nothing is bound to it (no Bind),
// so what it reaches is the window runtime: move, resize, minimise, maximise,
// quit. The origin is exact, port included, which is why the listener is
// opened before the window (see main).

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/logger"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
	"github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/Cycl0o0/OpenDeezer/v3/gui/desktop/webui"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezerlogin"
	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webhost"
)

const (
	// desktopDefaultPort is the port `--serve` uses too. A stable port keeps
	// the UI's origin, and with it its localStorage, across launches.
	desktopDefaultPort = 7655
	// startupWait is how long the bootstrap page waits for the server before
	// it answers with a page that asks again.
	startupWait = 10 * time.Second
)

// Variables, so that a test build can be told apart from the real app and run
// next to it: build.ps1 -Variant sets both with -ldflags -X.
var (
	// desktopTitle is the title of the main window.
	desktopTitle = "OpenDeezer"
	// desktopInstanceID names the single-instance lock.
	desktopInstanceID = "opendeezer-desktop-6f0b1d0e-7c1b-4f5e-9a55-2f1f5d0c9a31"
)

// desktopBG is the colour the window and the bootstrap page show until the UI
// has painted: the tile of the logo, which the UI's start-up splash
// (gui/web/index.html) is drawn on. It is also the webview's own ground, which
// the UI clears while its transparent mode is on (see main).
var desktopBG = [3]uint8{0x0b, 0x0a, 0x16}

// splashStart and splashEnd mark the UI's start-up splash in its index.html
// (gui/web/index.html): a self-contained block of style, markup and script,
// font included.
const (
	splashStart = "<!-- splash:start -->"
	splashEnd   = "<!-- splash:end -->"
)

var (
	splashOnce sync.Once
	splashHTML string
)

// desktopSplash is the UI's start-up splash, taken from the embedded UI. The
// bootstrap page shows it, so the window shows the same poster from its first
// frame until the UI has its first data, across the hand-over to the loopback
// server. Empty when the bundle has none: the page is then just desktopBG.
func desktopSplash() string {
	splashOnce.Do(func() {
		static, err := webui.FS()
		if err != nil {
			return
		}
		page, err := fs.ReadFile(static, "index.html")
		if err != nil {
			return
		}
		splashHTML = splashBlock(string(page))
	})
	return splashHTML
}

// splashBlock returns the splash block of an index.html, markers included, or
// "" when there is none.
func splashBlock(page string) string {
	start := strings.Index(page, splashStart)
	if start < 0 {
		return ""
	}
	end := strings.Index(page[start:], splashEnd)
	if end < 0 {
		return ""
	}
	return page[start : start+end+len(splashEnd)]
}

// desktopApp owns what main starts and the window callbacks stop.
type desktopApp struct {
	port        int
	lanAddr     string
	noAutoLogin bool

	// loginDir is where the sign-in window keeps its throwaway web profiles;
	// empty when there is no config directory (and then no sign-in window).
	loginDir string

	// ln is the loopback listener, opened before the window so that its
	// origin can be given to the Wails IPC; serve takes it over. lnNote says
	// why it is not on the asked port, for the log once startup runs.
	ln     net.Listener
	lnNote string

	// seeThrough: the window was made able to show through, so the UI may
	// offer its transparent mode (see main).
	seeThrough bool

	ctx      atomic.Value  // context.Context of the running window
	target   atomic.Value  // string: URL of the loopback server
	startErr atomic.Value  // string: why the app could not start
	ready    chan struct{} // closed when startup is over, whatever the outcome

	mu       sync.Mutex // guards srv and handler: startup writes them, stop reads them
	srv      *http.Server
	handler  *webhost.Server
	stopOnce sync.Once
}

// parseFlags reads the command line into a. A GUI build has no console, so
// nothing is printed and nothing exits: the error (with the usage text) is
// returned for the log and the window.
func (a *desktopApp) parseFlags(args []string) error {
	fs := flag.NewFlagSet("OpenDeezer", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // Parse would print the error and the usage itself
	fs.IntVar(&a.port, "port", desktopDefaultPort, "loopback TCP port of the UI and its API (a free one is picked if it is taken; 0 always picks one)")
	fs.StringVar(&a.lanAddr, "lan-addr", "", "address the LAN listener binds when remote access is turned on, IP or IP:port")
	fs.BoolVar(&a.noAutoLogin, "no-auto-login", false, "do not restore the stored session at startup")
	err := fs.Parse(args)
	if err == nil && fs.NArg() > 0 {
		err = fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err == nil && (a.port < 0 || a.port > 65535) {
		err = fmt.Errorf("invalid port %d", a.port)
	}
	if err == nil {
		err = webhost.ValidateLANAddr(a.lanAddr)
	}
	if err == nil {
		return nil
	}
	var usage bytes.Buffer
	fs.SetOutput(&usage)
	fs.PrintDefaults()
	return fmt.Errorf("%w\n\nOptions:\n%s", err, usage.String())
}

func main() {
	app := &desktopApp{ready: make(chan struct{})}

	// A GUI build has no console: everything goes to opendeezer.log in the
	// config directory, like the other frontends. The log is opened before
	// the command line is read, so that a bad flag leaves a trace.
	userData := ""
	if dir, err := config.Dir(); err == nil {
		if f, err := odlog.OpenFile(dir); err == nil {
			log.SetOutput(f)
		}
		userData = filepath.Join(dir, "webview")
		app.loginDir = filepath.Join(dir, "webview-login")
	}
	// A bad command line does not exit: the window opens and says so.
	if err := app.parseFlags(os.Args[1:]); err != nil {
		odlog.Error("desktop: command line: %v", err)
		app.startErr.Store("Invalid command line: " + err.Error())
	}
	// The UI's origin must be known before the window exists: the Wails IPC
	// takes its allowed origins once, when it is created.
	allowedOrigin := ""
	if msg, _ := app.startErr.Load().(string); msg == "" {
		ln, note, err := listenLoopback(app.port)
		if err != nil {
			odlog.Error("desktop: %v", err)
			app.startErr.Store(err.Error())
		} else {
			app.ln, app.lnNote = ln, note
			allowedOrigin = uiOrigin(ln)
		}
	}

	seeThrough := seeThroughSupported()
	app.seeThrough = seeThrough

	err := wails.Run(&options.App{
		Title:              desktopTitle,
		Width:              1280, // the desktop layout starts at 1100
		Height:             820,
		MinWidth:           400, // the mobile layout (up to 700) is usable down to here
		MinHeight:          600,
		BackgroundColour:   options.NewRGB(desktopBG[0], desktopBG[1], desktopBG[2]),
		AssetServer:        &assetserver.Options{Handler: http.HandlerFunc(app.bootstrap)},
		Logger:             wailsLog{},
		LogLevelProduction: logger.WARNING,
		// No Windows title bar: the UI draws the controls and the drag handle.
		// The frame keeps its shadow, rounded corners and edge resizing
		// (DisableFramelessWindowDecorations stays false).
		Frameless:              true,
		BindingsAllowedOrigins: allowedOrigin,
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId:               desktopInstanceID,
			OnSecondInstanceLaunch: app.secondInstance,
		},
		OnStartup:  app.startup,
		OnShutdown: func(context.Context) { app.stop() },
		Windows: &windows.Options{
			Theme: windows.Dark,
			// The UI's transparent mode (gui/web/src/desktop/seeThrough.ts).
			// A webview's clear pixels only reach the desktop when the window
			// has no redirection surface (WS_EX_NOREDIRECTIONBITMAP, which is
			// what WindowIsTranslucent sets), and Windows takes that only when
			// the window is created. So where the mode is offered the window
			// is always made that way, and made to look opaque while the mode
			// is off: the webview's own ground is desktopBG (BackgroundColour),
			// which covers the first frames, and Mica sits behind everything,
			// which covers what the webview has not reached yet (the strips a
			// resize uncovers). The UI says when the mode turns on and off
			// (seeThroughEvent); the app then clears or restores both. Before
			// Windows 11 22H2 the window would carry a blur behind it at all
			// times and has no backdrop to switch, so there it is not made
			// translucent and the UI does not offer the mode.
			WindowIsTranslucent: seeThrough,
			BackdropType:        windows.Mica,
			// Empty would be %APPDATA%\<exe name>; keep it with the rest.
			WebviewUserDataPath: userData,
		},
	})
	app.stop()
	if err != nil {
		log.Fatalf("desktop: %v", err)
	}
}

// startup runs once the window exists and before it loads its first page. It
// is not reached by a second instance, which exits on the single-instance
// lock first, so only one process ever starts an engine.
//
// Wails navigates the webview to the bootstrap page before it calls this, so
// that page waits for ready (see bootstrap).
func (a *desktopApp) startup(ctx context.Context) {
	defer close(a.ready)
	a.ctx.Store(ctx)
	if msg, _ := a.startErr.Load().(string); msg != "" {
		return // the command line was refused: start nothing
	}
	// Profiles a crash or a kill left behind. Only here, behind the
	// single-instance lock: a second instance must not touch them.
	if err := deezerlogin.Sweep(a.loginDir); err != nil {
		odlog.Warn("desktop: sign-in profiles: %v", err)
	}
	if a.lnNote != "" {
		odlog.Warn("desktop: %s", a.lnNote)
	}
	if a.ln != nil {
		// The window buttons and the drag handle only work for this origin.
		// Wails logs what it refuses ("Blocked request from unauthorized
		// origin") as an error, through wailsLog.
		odlog.Info("desktop: window messages accepted from %s", uiOrigin(a.ln))
	}
	if a.seeThrough {
		runtime.EventsOn(ctx, seeThroughEvent, func(data ...interface{}) {
			if len(data) == 1 {
				if on, ok := data[0].(bool); ok {
					a.setSeeThrough(ctx, on)
				}
			}
		})
	}
	if err := a.serve(); err != nil {
		odlog.Error("desktop: %v", err)
		a.startErr.Store(err.Error())
	}
}

// seeThroughEvent is the window event the UI sends with true when its
// transparent mode turns on and false when it turns off (and once at start).
const seeThroughEvent = "opendeezer:seeThrough"

// setSeeThrough clears the window's own grounds for the transparent mode, or
// puts them back: the webview's ground (desktopBG, opaque or clear) and the
// system backdrop behind the window (Mica, or none).
func (a *desktopApp) setSeeThrough(ctx context.Context, on bool) {
	alpha := uint8(255)
	if on {
		alpha = 0
	}
	runtime.WindowSetBackgroundColour(ctx, desktopBG[0], desktopBG[1], desktopBG[2], alpha)
	setSystemBackdrop(on)
}

// signInWindow adapts the Deezer sign-in window to the web server.
type signInWindow struct{ cfg deezerlogin.Config }

func (w signInWindow) Run(ctx context.Context) (string, error) {
	arl, err := w.cfg.Run(ctx)
	if errors.Is(err, deezerlogin.ErrClosed) {
		err = webhost.ErrWebLoginClosed
	}
	return arl, err
}

// webLogin is the sign-in window the UI may open, or nil where there is none.
func (a *desktopApp) webLogin() webhost.WebLogin {
	if !deezerlogin.Supported() || a.loginDir == "" {
		return nil
	}
	return signInWindow{deezerlogin.Config{
		Dir:   a.loginDir,
		Title: "Sign in to Deezer - " + desktopTitle,
		Owner: deezerlogin.MainWindow,
		Logf:  odlog.Info,
	}}
}

// serve starts the loopback server on a.ln and the engine behind it.
func (a *desktopApp) serve() error {
	static, err := webui.FS()
	if err != nil {
		return err
	}
	ln := a.ln
	port := ln.Addr().(*net.TCPAddr).Port
	handler, eng := newWebServer(webhost.Config{Static: static, Port: port, LANAddr: a.lanAddr, WebLogin: a.webLogin()})
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	a.mu.Lock()
	a.handler, a.srv = handler, srv
	a.mu.Unlock()
	// Mark the stored session's login as in flight before the first request.
	if !a.noAutoLogin {
		eng.autoLogin()
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			odlog.Error("desktop: serve: %v", err)
		}
	}()
	url := uiOrigin(ln) + "/"
	odlog.Info("desktop: web UI on %s", url)
	a.target.Store(windowURL(url, a.seeThrough))
	return nil
}

// windowURL is the address the window opens the UI at. The UI cannot ask the
// window what it can do (nothing is bound), so it is told on the address
// whether the window can show through (gui/web/src/desktop/shell.ts).
func windowURL(url string, seeThrough bool) string {
	if seeThrough {
		return url + "?seeThrough=1"
	}
	return url
}

// uiOrigin is the origin of the UI on ln: what the webview reports as the
// source of the page's messages, in the form Wails compares
// BindingsAllowedOrigins with (scheme://host:port, no trailing slash).
func uiOrigin(ln net.Listener) string {
	return "http://" + ln.Addr().String()
}

// listenLoopback binds 127.0.0.1:port, or a free port when that one is taken
// (another OpenDeezer build running `--serve`, for example). note says so then;
// it is logged by startup, not here: a second instance that is about to exit
// on the single-instance lock also gets here, and always finds the port taken.
func listenLoopback(port int) (ln net.Listener, note string, err error) {
	ln, err = net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err == nil || port == 0 {
		return ln, "", err
	}
	note = fmt.Sprintf("port %d is not available (%v); using a free one", port, err)
	ln, err = net.Listen("tcp", "127.0.0.1:0")
	return ln, note, err
}

// stop ends playback and closes the server. It runs when the window is gone
// (OnShutdown) and again, as a no-op, when wails.Run returns.
func (a *desktopApp) stop() {
	a.stopOnce.Do(func() {
		// First, while the player still holds the position: the queue comes
		// back paused there at the next start (webapp_resume.go).
		resumeShutdown()
		a.mu.Lock()
		srv, handler := a.srv, a.handler
		a.mu.Unlock()
		if srv == nil && a.ln != nil {
			_ = a.ln.Close() // opened by main, never served (second instance, failed start)
		}
		if srv != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if err := srv.Shutdown(ctx); err != nil {
				_ = srv.Close() // open event streams never go idle
			}
		}
		if handler != nil {
			handler.Close() // LAN listener, sessions, sign-in window
		}
		// Nothing of a Deezer web session may outlive the app. What is still
		// locked by an exiting browser process is swept at the next start.
		deezerlogin.Wait(3 * time.Second)
		if a.loginDir != "" {
			if err := deezerlogin.Sweep(a.loginDir); err != nil {
				odlog.Warn("desktop: sign-in profiles: %v", err)
			}
		}
		DZStop()
		odlog.Info("desktop: stopped")
	})
}

// secondInstance brings the window of the running instance to the front when
// the app is launched again.
func (a *desktopApp) secondInstance(options.SecondInstanceData) {
	ctx, ok := a.ctx.Load().(context.Context)
	if !ok {
		return
	}
	runtime.WindowUnminimise(ctx)
	runtime.Show(ctx)
	// Windows only lets the foreground process raise a window. Topmost on and
	// off raises it regardless, without stealing keyboard focus from a
	// full-screen app.
	runtime.WindowSetAlwaysOnTop(ctx, true)
	runtime.WindowSetAlwaysOnTop(ctx, false)
}

// bootstrap is the only page the Wails asset server has: it sends the webview
// to the loopback server, or says why there is none.
//
// Wails loads this page before it calls OnStartup, so the request waits for
// startup to finish. Should that take longer than startupWait, the answer is a
// page that asks again a second later, never a dead end.
func (a *desktopApp) bootstrap(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	select {
	case <-a.ready:
	case <-r.Context().Done():
		return
	case <-time.After(startupWait):
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprint(w, a.bootstrapPage())
}

// bootstrapPage is the page for the current state: the error, the redirect to
// the UI, or a "starting" page that reloads itself.
func (a *desktopApp) bootstrapPage() string {
	// Starting: the splash, and another try a second later.
	head, body := `<meta http-equiv="refresh" content="1">`, desktopSplash()
	if msg, _ := a.startErr.Load().(string); msg != "" {
		head = ""
		// The window has no title bar: the page can be dragged (the Wails
		// runtime is injected into it) and has its own way out.
		body = `<h1>OpenDeezer could not start</h1><pre>` + html.EscapeString(msg) + `</pre>` +
			`<button type="button" onclick="window.runtime.Quit()">Close</button>`
	} else if url, _ := a.target.Load().(string); url != "" {
		// %q of a URL made of digits, dots and a fixed query is a valid JS string literal.
		head = ""
		body = desktopSplash() + fmt.Sprintf(`<script>location.replace(%q)</script>`, url)
	}
	return fmt.Sprintf(`<!doctype html><html lang="en"><head><meta charset="utf-8">%s<title>%s</title>`+
		`<style>html{background:#%02x%02x%02x;color:#fff;font:16px system-ui,sans-serif;min-height:100%%;--wails-draggable:drag}`+
		`body{margin:2rem}h1{font-size:1.25rem}p,pre{opacity:.8}pre{font:13px ui-monospace,Consolas,monospace;white-space:pre-wrap}`+
		`button{--wails-draggable:no-drag;font:inherit;color:inherit;background:#ffffff1f;border:0;border-radius:999px;padding:8px 18px;cursor:pointer}`+
		`button:hover{background:#c42b1c}</style>`+
		`</head><body>%s</body></html>`,
		head, html.EscapeString(desktopTitle), desktopBG[0], desktopBG[1], desktopBG[2], body)
}

// wailsLog sends the Wails runtime's own log lines to opendeezer.log.
type wailsLog struct{}

func (wailsLog) Print(m string)   { odlog.Info("wails: %s", m) }
func (wailsLog) Trace(m string)   { odlog.Debug("wails: %s", m) }
func (wailsLog) Debug(m string)   { odlog.Debug("wails: %s", m) }
func (wailsLog) Info(m string)    { odlog.Info("wails: %s", m) }
func (wailsLog) Warning(m string) { odlog.Warn("wails: %s", m) }
func (wailsLog) Error(m string)   { odlog.Error("wails: %s", m) }
func (wailsLog) Fatal(m string)   { odlog.Error("wails: %s", m) }

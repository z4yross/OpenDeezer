//go:build webapp && desktop

package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestDesktopFlagsNeverExit(t *testing.T) {
	a := &desktopApp{}
	if err := a.parseFlags([]string{"--port", "17680", "--no-auto-login", "--lan-addr", "192.168.1.20:8080"}); err != nil {
		t.Fatalf("valid command line: %v", err)
	}
	if a.port != 17680 || !a.noAutoLogin || a.lanAddr != "192.168.1.20:8080" {
		t.Fatalf("parsed %+v", a)
	}
	if err := (&desktopApp{}).parseFlags(nil); err != nil {
		t.Fatalf("empty command line: %v", err)
	}
	for _, args := range [][]string{
		{"--nope"},
		{"--port", "x"},
		{"--port", "70000"},
		{"--lan-addr", "not an address"},
		{"stray"},
		{"-h"},
	} {
		err := (&desktopApp{}).parseFlags(args)
		if err == nil {
			t.Fatalf("%q was accepted", args)
		}
		if !strings.Contains(err.Error(), "-no-auto-login") {
			t.Fatalf("%q: the error must carry the usage text: %v", args, err)
		}
	}
}

func TestBootstrapWaitsForStartup(t *testing.T) {
	get := func(a *desktopApp, ctx context.Context) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		a.bootstrap(rr, httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx))
		return rr
	}

	// The page is requested before startup has run: the answer waits for it.
	a := &desktopApp{ready: make(chan struct{})}
	got := make(chan string, 1)
	go func() { got <- get(a, context.Background()).Body.String() }()
	select {
	case body := <-got:
		t.Fatalf("bootstrap answered before startup was over: %s", body)
	case <-time.After(100 * time.Millisecond):
	}
	a.target.Store("http://127.0.0.1:7655/")
	close(a.ready)
	select {
	case body := <-got:
		if !strings.Contains(body, `location.replace("http://127.0.0.1:7655/")`) || strings.Contains(body, "http-equiv") || !strings.Contains(body, `id="splash"`) {
			t.Fatalf("page after startup: %s", body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("bootstrap did not answer after startup")
	}

	// A request that goes away does not wait for the timeout.
	b := &desktopApp{ready: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if rr := get(b, ctx); rr.Body.Len() != 0 {
		t.Fatalf("answer to a cancelled request: %s", rr.Body.String())
	}

	// Still starting (the wait timed out): the page asks again by itself.
	if page := b.bootstrapPage(); !strings.Contains(page, `http-equiv="refresh"`) || !strings.Contains(page, "Starting") || !strings.Contains(page, `id="splash"`) {
		t.Fatalf("page while starting: %s", page)
	}
	// An error is shown, escaped, and does not reload.
	b.startErr.Store("Invalid command line: <b>bad</b>")
	if page := b.bootstrapPage(); strings.Contains(page, "http-equiv") || !strings.Contains(page, "&lt;b&gt;bad&lt;/b&gt;") || strings.Contains(page, `id="splash"`) {
		t.Fatalf("error page: %s", page)
	}

	c := &desktopApp{ready: make(chan struct{})}
	close(c.ready)
	rr := httptest.NewRecorder()
	c.bootstrap(rr, httptest.NewRequest(http.MethodGet, "/other", nil))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("other paths: %d", rr.Code)
	}
}

// The UI learns on its address whether the window can show through, and the
// bootstrap page carries that address into the window as it is.
func TestWindowURLTellsTheUIAboutSeeThrough(t *testing.T) {
	if got := windowURL("http://127.0.0.1:7655/", false); got != "http://127.0.0.1:7655/" {
		t.Fatalf("without see-through: %s", got)
	}
	got := windowURL("http://127.0.0.1:7655/", true)
	if got != "http://127.0.0.1:7655/?seeThrough=1" {
		t.Fatalf("with see-through: %s", got)
	}
	a := &desktopApp{ready: make(chan struct{})}
	a.target.Store(got)
	close(a.ready)
	if page := a.bootstrapPage(); !strings.Contains(page, `location.replace("http://127.0.0.1:7655/?seeThrough=1")`) {
		t.Fatalf("page: %s", page)
	}
}

// The origin handed to the Wails IPC must be exactly what Wails derives from
// the page's address (scheme + "://" + host, see its originvalidator), or the
// window buttons and the drag handle are silently ignored.
func TestUIOriginMatchesThePage(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	origin := uiOrigin(ln)
	if strings.HasSuffix(origin, "/") || !strings.HasPrefix(origin, "http://127.0.0.1:") {
		t.Fatalf("origin %q", origin)
	}
	for _, page := range []string{origin + "/", origin + "/#/flow", origin + "/?x=1#/search?q=a"} {
		u, err := url.Parse(page)
		if err != nil {
			t.Fatal(err)
		}
		if got := u.Scheme + "://" + u.Host; got != origin {
			t.Fatalf("page %s has origin %s, allowed is %s", page, got, origin)
		}
	}
}

// The bootstrap page shows the UI's own splash, cut from its index.html.
func TestSplashBlock(t *testing.T) {
	page := `<html><body><!-- about splash:start --><p>` + splashStart + `<div id="splash"></div>` + splashEnd + `<div id="root"></div></body></html>`
	if got, want := splashBlock(page), splashStart+`<div id="splash"></div>`+splashEnd; got != want {
		t.Fatalf("splashBlock = %q, want %q", got, want)
	}
	if got := splashBlock(`<html></html>`); got != "" {
		t.Fatalf("no markers: %q", got)
	}
	if got := splashBlock(splashStart + `<div>`); got != "" {
		t.Fatalf("no end marker: %q", got)
	}
	// The embedded UI has one, with its font inside: the page needs nothing from the loopback server.
	if b := desktopSplash(); !strings.Contains(b, `id="splash"`) || !strings.Contains(b, "data:font/woff2;base64,") {
		t.Fatalf("embedded splash: %.200q", b)
	}
}

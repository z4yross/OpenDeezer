//go:build webapp && desktop

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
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
		if !strings.Contains(body, `location.replace("http://127.0.0.1:7655/")`) || strings.Contains(body, "http-equiv") {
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
	if page := b.bootstrapPage(); !strings.Contains(page, `http-equiv="refresh"`) || !strings.Contains(page, "Starting") {
		t.Fatalf("page while starting: %s", page)
	}
	// An error is shown, escaped, and does not reload.
	b.startErr.Store("Invalid command line: <b>bad</b>")
	if page := b.bootstrapPage(); strings.Contains(page, "http-equiv") || !strings.Contains(page, "&lt;b&gt;bad&lt;/b&gt;") {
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

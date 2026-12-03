//go:build windows && (amd64 || arm64)

package deezerlogin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// TestLiveWindow opens a real window, so it only runs when asked to:
//
//	OPENDEEZER_LIVE_WINDOW=1 go test -run TestLiveWindow ./internal/deezerlogin
//
// It needs a desktop session and the WebView2 runtime. It never loads Deezer:
// the window starts on a page outside the allowlist, which must be refused.
func TestLiveWindow(t *testing.T) {
	if os.Getenv("OPENDEEZER_LIVE_WINDOW") == "" {
		t.Skip("set OPENDEEZER_LIVE_WINDOW=1 to open a real window")
	}
	saved := startURL
	startURL = "https://example.com/some/path?secret=1"
	defer func() { startURL = saved }()

	var mu sync.Mutex
	var logs []string
	logged := func(sub string) bool {
		mu.Lock()
		defer mu.Unlock()
		for _, l := range logs {
			if strings.Contains(l, sub) {
				return true
			}
		}
		return false
	}
	parent := filepath.Join(t.TempDir(), "webview-login")
	cfg := Config{Dir: parent, Title: "OpenDeezer sign-in window test", Logf: func(f string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		logs = append(logs, fmt.Sprintf(f, a...))
	}}
	type result struct {
		arl string
		err error
	}
	run := func(ctx context.Context) chan result {
		ch := make(chan result, 1)
		go func() {
			arl, err := cfg.Run(ctx)
			ch <- result{arl, err}
		}()
		return ch
	}
	wait := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	profiles := func() int {
		entries, _ := os.ReadDir(parent)
		return len(entries)
	}

	// 0. A session cookie in the store ends the window with its value. The
	// cookie is a made-up one, put into the throwaway profile; nothing is
	// sent to Deezer.
	const fake = "not-a-real-session-0123456789"
	testHook = func(w *window) {
		args := make([]uintptr, 0, 5)
		var keep []*uint16
		for _, v := range []string{CookieName, fake, ".deezer.com", "/"} {
			p, _ := windows.UTF16PtrFromString(v)
			keep = append(keep, p)
			args = append(args, uintptr(unsafe.Pointer(p)))
		}
		c := new(*comObject)
		args = append(args, uintptr(unsafe.Pointer(c)))
		if hr := w.cookies.call(3, args...); failed(hr) || *c == nil { // CreateCookie
			t.Errorf("CreateCookie: 0x%08x", uint32(hr))
			return
		}
		if hr := w.cookies.call(6, uintptr(unsafe.Pointer(*c))); failed(hr) { // AddOrUpdateCookie
			t.Errorf("AddOrUpdateCookie: 0x%08x", uint32(hr))
		}
		(*c).release()
		runtime.KeepAlive(keep)
	}
	defer func() { testHook = nil }()
	zeroth := run(context.Background())
	wait("the web view", func() bool { return logged("blocked navigation") })
	pPostMessage.Call(current.Load().hwnd, wmHook, 0, 0)
	select {
	case r := <-zeroth:
		if r.arl != fake || r.err != nil {
			t.Fatalf("Run with a session cookie returned (%d chars, %v)", len(r.arl), r.err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the session cookie was not picked up")
	}
	if !Wait(20*time.Second) || profiles() != 0 {
		t.Fatalf("the profile was not removed after a sign-in (%d left)", profiles())
	}
	mu.Lock()
	logs = nil
	mu.Unlock()

	// 1. The navigation filter refuses the start page; cancelling closes the window.
	ctx, cancel := context.WithCancel(context.Background())
	first := run(ctx)
	wait("the navigation to be blocked", func() bool { return logged("blocked navigation to https://example.com") })
	if logged("secret") || logged("/some/path") {
		t.Fatal("a blocked URL was logged with its path or query")
	}
	if profiles() != 1 {
		t.Fatalf("%d profiles while the window is open, want 1", profiles())
	}
	// 2. A second window is refused while one is open.
	if _, err := cfg.Run(context.Background()); !errors.Is(err, ErrBusy) {
		t.Fatalf("second Run: %v, want ErrBusy", err)
	}
	// Let a few cookie polls run against the (empty) store.
	time.Sleep(2 * time.Second)
	cancel()
	select {
	case r := <-first:
		if r.arl != "" || !errors.Is(r.err, context.Canceled) {
			t.Fatalf("cancelled Run returned (%d chars, %v)", len(r.arl), r.err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return after its context was cancelled")
	}
	if !Wait(20*time.Second) || profiles() != 0 {
		t.Fatalf("the profile was not removed (%d left)", profiles())
	}

	// 3. The user closes the window.
	second := run(context.Background())
	wait("the second window", func() bool { w := current.Load(); return w != nil && w.hwnd != 0 })
	wait("the second window's web view", func() bool { return logged("blocked navigation") })
	pPostMessage.Call(current.Load().hwnd, wmClose, 0, 0)
	select {
	case r := <-second:
		if r.arl != "" || !errors.Is(r.err, ErrClosed) {
			t.Fatalf("closed window returned (%d chars, %v)", len(r.arl), r.err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return after the window was closed")
	}

	// 4. Closed while the web view is still being created.
	third := run(context.Background())
	wait("the third window", func() bool { w := current.Load(); return w != nil && w.hwnd != 0 })
	pPostMessage.Call(current.Load().hwnd, wmClose, 0, 0)
	select {
	case r := <-third:
		if !errors.Is(r.err, ErrClosed) {
			t.Fatalf("window closed early returned %v", r.err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return after the window was closed early")
	}
	if !Wait(20*time.Second) || profiles() != 0 {
		t.Fatalf("profiles were not removed (%d left)", profiles())
	}
}

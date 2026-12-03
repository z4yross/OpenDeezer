// Package deezerlogin shows Deezer's own sign-in page in a window and reads
// the session cookie (the ARL) once the user is signed in, the way the native
// frontends do. The password is typed into Deezer's page and seen by nobody
// else.
//
// The window uses a web profile of its own, created for one sign-in and
// deleted afterwards, so nothing of the Deezer web session stays on disk. The
// ARL is returned to the caller and never logged.
//
// Only Windows (WebView2) has a window so far; see Supported.
package deezerlogin

import (
	"errors"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	// LoginURL is the page the window opens, the same one the native
	// frontends use.
	LoginURL = "https://www.deezer.com/login"
	// CookieURL is the URL whose cookies are read, and CookieName the cookie
	// that holds the session. It is HttpOnly: page scripts cannot read it,
	// the web view's cookie store can.
	CookieURL  = "https://www.deezer.com"
	CookieName = "arl"

	deezerDomain = "deezer.com"
)

var (
	// ErrClosed is returned by Run when the user closed the window.
	ErrClosed = errors.New("sign-in window closed")
	// ErrBusy is returned by Run while another window is open.
	ErrBusy = errors.New("a sign-in window is already open")
	// ErrUnsupported is returned by Run where there is no window (see
	// Supported).
	ErrUnsupported = errors.New("the sign-in window is not available on this platform")
)

// Allowed reports whether the window may navigate its top-level page to raw.
//
// Only https pages on deezer.com and its subdomains are allowed (the sign-in
// page lives on www.deezer.com and Deezer moves between its own hosts, such as
// account.deezer.com, while signing in). Everything else is cancelled, and no
// second window is ever opened. Frames inside the page are not restricted:
// Deezer's captcha runs in one.
//
// The identity providers behind "Continue with Google / Apple / Facebook" are
// deliberately not on the list. Those flows open a pop-up that talks to the
// page that opened it, which this single window does not offer, and Google
// refuses embedded web views anyway. An account that only has a social login
// uses the ARL field instead.
func Allowed(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" {
		return false
	}
	if p := u.Port(); p != "" && p != "443" {
		return false
	}
	return deezerHost(u.Hostname())
}

func deezerHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	return host == deezerDomain || strings.HasSuffix(host, "."+deezerDomain)
}

// sessionCookie reports whether a cookie of the web view is a Deezer session.
func sessionCookie(name, domain, value string) bool {
	return name == CookieName && value != "" && deezerHost(strings.TrimPrefix(domain, "."))
}

// hostOf is what a blocked URL is logged as: the host only, never the path or
// the query.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "(not a web address)"
	}
	return u.Scheme + "://" + u.Hostname()
}

// ---- throwaway profiles ----

var removals sync.WaitGroup

// removeProfile deletes a profile directory in the background. The browser
// processes of the web view exit shortly after the window is gone and hold
// files until then, hence the retries.
func removeProfile(dir string) {
	removals.Add(1)
	go func() {
		defer removals.Done()
		deadline := time.Now().Add(15 * time.Second)
		for {
			if err := os.RemoveAll(dir); err == nil || time.Now().After(deadline) {
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
	}()
}

// Wait blocks until the profiles of closed windows are deleted, for at most
// timeout. It reports whether they all are.
func Wait(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() { removals.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

// Sweep deletes dir, the parent of the profiles: what a crash or a kill left
// behind. Call it at startup and at shutdown, never while a window is open.
func Sweep(dir string) error {
	if dir == "" {
		return nil
	}
	return os.RemoveAll(dir)
}

// Config describes the window.
type Config struct {
	// Dir is the directory the throwaway profile is created in. It is made
	// if missing; the profile inside it is deleted when Run returns.
	Dir string
	// Title is the window title.
	Title string
	// Owner returns the native handle of the window the sign-in window
	// belongs to (it stays above it and is centred on it), or 0.
	Owner func() uintptr
	// Logf receives diagnostics. They never contain the ARL, a page URL or
	// anything typed into the page.
	Logf func(format string, args ...any)
}

func (c Config) logf(format string, args ...any) {
	if c.Logf != nil {
		c.Logf(format, args...)
	}
}

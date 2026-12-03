package webhost

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/websession"
)

// Sign-in through Deezer's own page. The desktop app can show Deezer's sign-in
// page in a window of its own and read the session cookie (the ARL) once the
// user is signed in; the password is only ever typed into Deezer's page. That
// window is the WebLogin the entry point injects. Without one (`--serve`) the
// routes below answer 404 and the UI offers the ARL field only.
//
// Only the implicit local host may start or cancel it: a paired phone is a
// host too, but it must not be able to pop a window open on the computer.

// WebLogin shows Deezer's sign-in page to the person at the computer.
type WebLogin interface {
	// Run shows the page and blocks until the user is signed in (the ARL is
	// returned), closes the window (ErrWebLoginClosed) or ctx is done
	// (ctx.Err()). It must leave nothing of the web session behind, and must
	// never log the ARL or put it in an error.
	Run(ctx context.Context) (arl string, err error)
}

// ErrWebLoginClosed is returned by WebLogin.Run when the user closed the
// sign-in window without signing in.
var ErrWebLoginClosed = errors.New("sign-in window closed")

// Web login states (WebLoginStatus.State).
const (
	WebLoginIdle      = "idle"
	WebLoginOpen      = "open"       // the sign-in window is showing
	WebLoginSigningIn = "signing_in" // the cookie was captured, the engine is logging in
)

// Reasons the last web login ended without a session (WebLoginStatus.Error),
// next to the login failure kinds of webapi ("expired", "network", "other").
const (
	WebLoginTimeout = "timeout" // nobody signed in before the window timed out
	WebLoginFailed  = "failed"  // the window could not be shown
)

const (
	defaultWebLoginTimeout = 10 * time.Minute
	webLoginCloseWait      = 5 * time.Second
)

// WebLoginStatus is the body of the /api/auth/web-login routes. It never
// carries the ARL.
type WebLoginStatus struct {
	// Available is true when this caller may start a web login: the server
	// has a sign-in window to show and the caller is the desktop UI itself.
	Available bool   `json:"available"`
	State     string `json:"state"`
	// Error says why the last attempt ended without a session; "" when it was
	// cancelled, when it succeeded and while one is running.
	Error string `json:"error"`
}

type webLoginState struct {
	mu      sync.Mutex
	active  bool
	signing bool
	cancel  context.CancelFunc
	done    chan struct{}
	lastErr string
}

func (s *Server) webLoginStatus(id websession.Identity) WebLoginStatus {
	st := WebLoginStatus{State: WebLoginIdle}
	if s.cfg.WebLogin == nil || !id.Local {
		return st
	}
	st.Available = true
	w := &s.weblogin
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case w.signing:
		st.State = WebLoginSigningIn
	case w.active:
		st.State = WebLoginOpen
	}
	st.Error = w.lastErr
	return st
}

// webLoginGate refuses everybody but the desktop UI, and everybody when there
// is no window to show.
func (s *Server) webLoginGate(id websession.Identity) error {
	if s.cfg.WebLogin == nil {
		return notFound("web_login_unavailable")
	}
	if !id.Local {
		return &apiErr{status: http.StatusForbidden, code: "local_only"}
	}
	return nil
}

func (s *Server) handleWebLoginStart(_ *http.Request, id websession.Identity) (any, error) {
	if err := s.webLoginGate(id); err != nil {
		return nil, err
	}
	w := &s.weblogin
	w.mu.Lock()
	if s.isClosed() {
		w.mu.Unlock()
		return nil, &apiErr{status: http.StatusServiceUnavailable, code: "closed"}
	}
	if w.active {
		w.mu.Unlock()
		return nil, conflict("web_login_active")
	}
	timeout := s.cfg.WebLoginTimeout
	if timeout <= 0 {
		timeout = defaultWebLoginTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	w.active, w.signing, w.lastErr = true, false, ""
	w.cancel, w.done = cancel, make(chan struct{})
	done := w.done
	w.mu.Unlock()

	go s.runWebLogin(ctx, cancel, done)
	return s.webLoginStatus(id), nil
}

func (s *Server) runWebLogin(ctx context.Context, cancel context.CancelFunc, done chan struct{}) {
	w := &s.weblogin
	reason := ""
	defer func() {
		cancel()
		w.mu.Lock()
		w.active, w.signing, w.cancel, w.lastErr = false, false, nil, reason
		w.mu.Unlock()
		close(done)
	}()

	arl, err := s.cfg.WebLogin.Run(ctx)
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		reason = WebLoginTimeout
		return
	case ctx.Err() != nil || errors.Is(err, ErrWebLoginClosed):
		return // cancelled: nothing to report, and a late cookie is dropped
	case err != nil:
		s.logf("web login: %s", webapi.Redact(err.Error()))
		reason = WebLoginFailed
		return
	case arl == "":
		reason = WebLoginFailed
		return
	}

	w.mu.Lock()
	w.signing = true
	w.mu.Unlock()
	if err := s.eng.Login(arl); err != nil {
		reason = webapi.LoginOther
		var le *webapi.LoginError
		if errors.As(err, &le) && le.Kind != "" {
			reason = le.Kind
		}
	}
}

// handleWebLoginCancel closes the sign-in window. It is a no-op when none is
// open, and cannot stop a login the engine has already started.
func (s *Server) handleWebLoginCancel(_ *http.Request, id websession.Identity) (any, error) {
	if err := s.webLoginGate(id); err != nil {
		return nil, err
	}
	s.stopWebLogin(webLoginCloseWait)
	return s.webLoginStatus(id), nil
}

// stopWebLogin cancels a running web login and waits, up to wait, for its
// window to be gone.
func (s *Server) stopWebLogin(wait time.Duration) {
	w := &s.weblogin
	w.mu.Lock()
	cancel, done, signing := w.cancel, w.done, w.signing
	w.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	if signing {
		return // the window is gone already; the engine login runs to its end
	}
	select {
	case <-done:
	case <-time.After(wait):
	}
}

package webhost

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

const testARL = "arl-secret-0123456789abcdef"

// fakeWebLogin is a sign-in window the test drives: Run blocks until the test
// sends a result or the context ends.
type fakeWebLogin struct {
	mu      sync.Mutex
	runs    int
	results chan fakeWebLoginResult
}

type fakeWebLoginResult struct {
	arl string
	err error
}

func newFakeWebLogin() *fakeWebLogin {
	return &fakeWebLogin{results: make(chan fakeWebLoginResult, 1)}
}

func (f *fakeWebLogin) Run(ctx context.Context) (string, error) {
	f.mu.Lock()
	f.runs++
	f.mu.Unlock()
	select {
	case r := <-f.results:
		return r.arl, r.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (f *fakeWebLogin) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runs
}

// loginEngine adds Login to the fake engine.
type loginEngine struct {
	*fakeEngine
	mu     sync.Mutex
	logins []string
	err    error
	gate   chan struct{} // when set, Login blocks until it is closed
}

func (e *loginEngine) Login(arl string) error {
	if e.gate != nil {
		<-e.gate
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.logins = append(e.logins, arl)
	return e.err
}

func (e *loginEngine) seen() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string{}, e.logins...)
}

func newWebLoginServer(t *testing.T, mut func(*Config)) (*Server, *fakeWebLogin, *loginEngine) {
	t.Helper()
	win := newFakeWebLogin()
	var eng *loginEngine
	s, _ := newTestServer(t, func(c *Config) {
		eng = &loginEngine{fakeEngine: c.Engine.(*fakeEngine)}
		c.Engine = eng
		c.WebLogin = win
		if mut != nil {
			mut(c)
		}
	})
	return s, win, eng
}

const webLoginPath = "/api/auth/web-login"

func getWebLogin(t *testing.T, s *Server) reply {
	t.Helper()
	r := exec(t, s, local("GET", webLoginPath, ""))
	want(t, r, 200, "web login status")
	return r
}

func waitWebLoginIdle(t *testing.T, s *Server) reply {
	t.Helper()
	var r reply
	waitFor(t, "the web login to end", func() bool {
		r = getWebLogin(t, s)
		return r.str("state") == WebLoginIdle
	})
	return r
}

func TestWebLoginUnavailableWithoutAWindow(t *testing.T) {
	s, _ := newTestServer(t, nil) // like `--serve`: no WebLogin

	r := exec(t, s, local("GET", webLoginPath, ""))
	want(t, r, 200, "status without a window")
	if r.body["available"] != false || r.str("state") != WebLoginIdle {
		t.Fatalf("status without a window: %s", r.raw)
	}
	r = exec(t, s, local("POST", webLoginPath, ""))
	want(t, r, 404, "start without a window")
	if r.str("error") != "web_login_unavailable" {
		t.Fatalf("start without a window: %s", r.raw)
	}
	want(t, exec(t, s, local("DELETE", webLoginPath, "")), 404, "cancel without a window")
}

func TestWebLoginIsForTheDesktopUIOnly(t *testing.T) {
	s, win, _ := newWebLoginServer(t, nil)

	// Anonymous callers never get past the session layer.
	for _, c := range []call{
		phone(lanPhone, "", "POST", webLoginPath, ""),
		{method: "POST", path: webLoginPath}, // loopback without the client header
	} {
		if r := exec(t, s, c); r.code != 401 && r.code != 403 {
			t.Fatalf("anonymous start: %d %s", r.code, r.raw)
		}
	}

	// A paired phone is a host, and still may not open a window on the PC.
	want(t, exec(t, s, local("POST", "/api/remote/lan", `{"enabled":true}`)), 200, "enable LAN")
	r := exec(t, s, local("POST", "/api/remote/pairing", ""))
	want(t, r, 200, "start pairing")
	code := r.body["pairing"].(map[string]any)["code"].(string)
	r = exec(t, s, phone(lanPhone, "", "POST", "/api/pair", fmt.Sprintf(`{"code":%q}`, code)))
	want(t, r, 200, "pair")
	paired := r.str("token")

	r = exec(t, s, phone(lanPhone, paired, "GET", webLoginPath, ""))
	want(t, r, 200, "status for a paired phone")
	if r.body["available"] != false {
		t.Fatalf("a paired phone must not be offered the web login: %s", r.raw)
	}
	r = exec(t, s, phone(lanPhone, paired, "POST", webLoginPath, ""))
	want(t, r, 403, "start from a paired phone")
	if r.str("error") != "local_only" {
		t.Fatalf("start from a paired phone: %s", r.raw)
	}
	want(t, exec(t, s, phone(lanPhone, paired, "DELETE", webLoginPath, "")), 403, "cancel from a paired phone")

	// A party guest is stopped by the guest allowlist.
	join := startParty(t, s, `{"name":"p"}`)
	guest := joinParty(t, s, "192.168.1.60", join, "ana")
	for _, m := range []string{"GET", "POST", "DELETE"} {
		want(t, exec(t, s, phone("192.168.1.60", guest, m, webLoginPath, "")), 403, m+" from a guest")
	}

	if n := win.count(); n != 0 {
		t.Fatalf("the window was opened %d times by callers that may not", n)
	}
	if st := getWebLogin(t, s); st.body["available"] != true || st.str("state") != WebLoginIdle {
		t.Fatalf("status for the desktop UI: %s", st.raw)
	}
}

func TestWebLoginSignsIn(t *testing.T) {
	s, win, eng := newWebLoginServer(t, nil)
	eng.gate = make(chan struct{})

	r := exec(t, s, local("POST", webLoginPath, ""))
	want(t, r, 200, "start")
	if r.str("state") != WebLoginOpen || r.body["available"] != true {
		t.Fatalf("start: %s", r.raw)
	}

	// A second start while the window is open is refused, and opens nothing.
	r = exec(t, s, local("POST", webLoginPath, ""))
	want(t, r, 409, "double start")
	if r.str("error") != "web_login_active" {
		t.Fatalf("double start: %s", r.raw)
	}
	waitFor(t, "the window to open", func() bool { return win.count() == 1 })

	win.results <- fakeWebLoginResult{arl: testARL}
	waitFor(t, "signing_in", func() bool { return getWebLogin(t, s).str("state") == WebLoginSigningIn })
	want(t, exec(t, s, local("POST", webLoginPath, "")), 409, "start while the engine logs in")
	// Cancel cannot stop the engine login and must not hang on it.
	r = exec(t, s, local("DELETE", webLoginPath, ""))
	want(t, r, 200, "cancel while the engine logs in")
	close(eng.gate)

	st := waitWebLoginIdle(t, s)
	if st.str("error") != "" {
		t.Fatalf("a successful web login left an error: %s", st.raw)
	}
	if got := eng.seen(); len(got) != 1 || got[0] != testARL {
		t.Fatalf("the engine was not logged in with the captured cookie exactly once (%d logins)", len(got))
	}
	if win.count() != 1 {
		t.Fatalf("the window was opened %d times", win.count())
	}

	// And it can be started again afterwards.
	want(t, exec(t, s, local("POST", webLoginPath, "")), 200, "start again")
	want(t, exec(t, s, local("DELETE", webLoginPath, "")), 200, "cancel")
}

func TestWebLoginNeverShowsTheARL(t *testing.T) {
	var logs strings.Builder
	var logMu sync.Mutex
	s, win, eng := newWebLoginServer(t, func(c *Config) {
		c.Logf = func(format string, args ...any) {
			logMu.Lock()
			defer logMu.Unlock()
			fmt.Fprintf(&logs, format+"\n", args...)
		}
	})
	eng.err = &webapi.LoginError{Kind: webapi.LoginExpired, Msg: "the ARL is invalid or expired"}

	r := exec(t, s, local("POST", webLoginPath, ""))
	want(t, r, 200, "start")
	bodies := r.raw
	win.results <- fakeWebLoginResult{arl: testARL}
	waitFor(t, "the engine login", func() bool { return len(eng.seen()) == 1 })
	st := waitWebLoginIdle(t, s)
	if st.str("error") != webapi.LoginExpired {
		t.Fatalf("a refused cookie must be reported by kind: %s", st.raw)
	}
	bodies += st.raw + exec(t, s, local("DELETE", webLoginPath, "")).raw

	logMu.Lock()
	defer logMu.Unlock()
	if strings.Contains(bodies, testARL) || strings.Contains(logs.String(), testARL) {
		t.Fatal("the ARL leaked into a response or the log")
	}
}

func TestWebLoginCancelAndClose(t *testing.T) {
	s, win, eng := newWebLoginServer(t, nil)

	// Cancel with nothing open is a no-op.
	r := exec(t, s, local("DELETE", webLoginPath, ""))
	want(t, r, 200, "cancel while idle")
	if r.str("state") != WebLoginIdle {
		t.Fatalf("cancel while idle: %s", r.raw)
	}

	// Cancel from the UI.
	want(t, exec(t, s, local("POST", webLoginPath, "")), 200, "start")
	waitFor(t, "the window to open", func() bool { return win.count() == 1 })
	r = exec(t, s, local("DELETE", webLoginPath, ""))
	want(t, r, 200, "cancel")
	if r.str("state") != WebLoginIdle || r.str("error") != "" {
		t.Fatalf("cancel must leave the idle state behind, without an error: %s", r.raw)
	}

	// The user closes the window.
	want(t, exec(t, s, local("POST", webLoginPath, "")), 200, "start")
	win.results <- fakeWebLoginResult{err: ErrWebLoginClosed}
	if st := waitWebLoginIdle(t, s); st.str("error") != "" {
		t.Fatalf("closing the window is not an error: %s", st.raw)
	}

	// The window cannot be shown.
	want(t, exec(t, s, local("POST", webLoginPath, "")), 200, "start")
	win.results <- fakeWebLoginResult{err: errors.New("no webview runtime")}
	if st := waitWebLoginIdle(t, s); st.str("error") != WebLoginFailed {
		t.Fatalf("a window that cannot be shown: %s", st.raw)
	}
	// A new start clears the error.
	r = exec(t, s, local("POST", webLoginPath, ""))
	want(t, r, 200, "start")
	if r.str("error") != "" {
		t.Fatalf("a new attempt must clear the last error: %s", r.raw)
	}

	// Closing the server closes the window, and nothing opens afterwards.
	s.Close()
	if st := webLoginStatusOf(s); st.State != WebLoginIdle {
		t.Fatalf("Close left the web login %q", st.State)
	}
	if got := eng.seen(); len(got) != 0 {
		t.Fatalf("a cancelled web login reached the engine %d times", len(got))
	}
	if win.count() != 4 {
		t.Fatalf("the window was opened %d times, want 4", win.count())
	}
}

func TestWebLoginTimesOut(t *testing.T) {
	s, _, eng := newWebLoginServer(t, func(c *Config) { c.WebLoginTimeout = 30 * time.Millisecond })

	want(t, exec(t, s, local("POST", webLoginPath, "")), 200, "start")
	if st := waitWebLoginIdle(t, s); st.str("error") != WebLoginTimeout {
		t.Fatalf("a window nobody used: %s", st.raw)
	}
	if len(eng.seen()) != 0 {
		t.Fatal("a timed out web login reached the engine")
	}
}

// webLoginStatusOf reads the state without going through the (closed) API.
func webLoginStatusOf(s *Server) WebLoginStatus {
	w := &s.weblogin
	w.mu.Lock()
	defer w.mu.Unlock()
	st := WebLoginStatus{State: WebLoginIdle}
	if w.active {
		st.State = WebLoginOpen
	}
	return st
}

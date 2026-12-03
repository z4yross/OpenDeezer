//go:build webapp && !desktop

package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webshell"
)

// startTestShell starts the shell server on a free port with a tiny bundle, a
// throwaway data directory and no stored session.
func startTestShell(t *testing.T) shellInfo {
	t.Helper()
	dataDir := t.TempDir() // before the cleanup below: the log file in it must be closed first
	t.Setenv("DEEZER_ARL", "")
	mu.Lock()
	prevClient := client
	client = nil
	mu.Unlock()
	resetEngineQueue()
	setCurrentTrack(deezer.Track{})
	t.Cleanup(func() {
		shellStop()
		config.SetBaseDir("")
		mu.Lock()
		client = prevClient
		mu.Unlock()
		resetEngineQueue()
	})
	info, err := shellStart(shellOptions{
		DataDir:     dataDir,
		Static:      fstest.MapFS{"index.html": {Data: []byte("<!doctype html><title>shell test</title>")}},
		NoAutoLogin: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return info
}

// shellDo sends one request to the shell server, with the shell cookie when
// secret is not empty, and returns the status and the body.
func shellDo(t *testing.T, method, url, secret string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-OpenDeezer-Client", "1")
	if secret != "" {
		req.AddCookie(&http.Cookie{Name: webshell.CookieName, Value: secret})
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func webLoginState(t *testing.T, info shellInfo) (available bool, state string) {
	t.Helper()
	code, body := shellDo(t, http.MethodGet, info.URL+"api/auth/web-login", info.Secret)
	if code != http.StatusOK {
		t.Fatalf("GET web-login: %d %s", code, body)
	}
	var st struct {
		Available bool   `json:"available"`
		State     string `json:"state"`
	}
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatalf("GET web-login: %v: %s", err, body)
	}
	return st.Available, st.State
}

func TestShellServesOnlyTheShellWebView(t *testing.T) {
	info := startTestShell(t)
	if !strings.HasPrefix(info.URL, "http://127.0.0.1:") || info.Cookie != webshell.CookieName || len(info.Secret) < 32 {
		t.Fatalf("unexpected shell info: url %q, cookie %q, secret of %d chars", info.URL, info.Cookie, len(info.Secret))
	}

	// Another app on the device: loopback, the client header, but no cookie.
	for _, path := range []string{"", "api/auth/status", "api/auth/web-login"} {
		if code, _ := shellDo(t, http.MethodGet, info.URL+path, ""); code != http.StatusForbidden {
			t.Errorf("GET /%s without the shell cookie: %d, want 403", path, code)
		}
	}
	if code, _ := shellDo(t, http.MethodGet, info.URL+"api/auth/status", "0000"); code != http.StatusForbidden {
		t.Errorf("GET /api/auth/status with a wrong cookie: %d, want 403", code)
	}

	// The shell's web view.
	if code, body := shellDo(t, http.MethodGet, info.URL, info.Secret); code != http.StatusOK || !strings.Contains(body, "shell test") {
		t.Errorf("GET / with the shell cookie: %d %q", code, body)
	}
	if code, body := shellDo(t, http.MethodGet, info.URL+"api/auth/status", info.Secret); code != http.StatusOK {
		t.Errorf("GET /api/auth/status with the shell cookie: %d %s", code, body)
	}

	// One server per process: a second start returns the same one.
	again, err := shellStart(shellOptions{DataDir: t.TempDir(), Static: fstest.MapFS{}, NoAutoLogin: true})
	if err != nil || again != info {
		t.Errorf("second shellStart = %+v, %v; want the running server", again.URL, err)
	}
}

func TestShellStartNeedsItsInputs(t *testing.T) {
	t.Cleanup(shellStop)
	if _, err := shellStart(shellOptions{Static: fstest.MapFS{}}); err == nil {
		t.Error("shellStart without a data directory succeeded")
	}
	if _, err := shellStart(shellOptions{DataDir: t.TempDir()}); err == nil {
		t.Error("shellStart without a web bundle succeeded")
	}
}

func TestShellSignInHandOver(t *testing.T) {
	info := startTestShell(t)
	if available, state := webLoginState(t, info); !available || state != "idle" {
		t.Fatalf("web login: available=%v state=%q, want an idle, available sign-in screen", available, state)
	}
	if shellLoginPending(1) {
		t.Fatal("a sign-in request is pending before the UI asked for one")
	}

	// The UI asks for the sign-in screen; the shell's waiting thread gets it.
	if code, body := shellDo(t, http.MethodPost, info.URL+"api/auth/web-login", info.Secret); code != http.StatusOK {
		t.Fatalf("POST web-login: %d %s", code, body)
	}
	got := make(chan int64, 1)
	go func() { got <- shellLoginAwait(0) }()
	var id int64
	select {
	case id = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("the shell never saw the sign-in request")
	}
	if id <= 0 || !shellLoginPending(id) {
		t.Fatalf("sign-in request id %d, pending=%v", id, shellLoginPending(id))
	}
	if _, state := webLoginState(t, info); state != "open" {
		t.Errorf("web login state %q while the screen is showing, want open", state)
	}

	// The user closes the screen without signing in.
	if !shellLoginFinish(id, "") {
		t.Fatal("closing the sign-in screen was refused")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, state := webLoginState(t, info); state == "idle" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("web login did not go back to idle")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if shellLoginPending(id) || shellLoginFinish(id, "") {
		t.Error("the closed request is still open")
	}
}

func TestShellStateAndCommands(t *testing.T) {
	startTestShell(t)
	var st shellNowPlaying
	if err := json.Unmarshal([]byte(shellStateJSON()), &st); err != nil {
		t.Fatal(err)
	}
	if st.State == "playing" || st.State == "" {
		t.Errorf("state %q with nothing playing", st.State)
	}
	if st.ID != "" || st.Title != "" {
		t.Errorf("a track is reported with nothing playing: %+v", st)
	}

	setCurrentTrack(deezer.Track{ID: "42", Name: "Café \U0001F3B5", AlbumName: "Album", ArtworkURL: "https://example.invalid/a.jpg", DurationMS: 1000})
	js := shellStateJSON()
	for i := 0; i < len(js); i++ {
		if js[i] >= 0x80 {
			t.Fatalf("state JSON is not ASCII: %q", js)
		}
	}
	if err := json.Unmarshal([]byte(js), &st); err != nil {
		t.Fatal(err)
	}
	if curPlayer() != nil && (st.ID != "42" || st.Title != "Café \U0001F3B5" || st.Album != "Album") {
		t.Errorf("track not reported: %+v", st)
	}

	if shellCommand("no-such-command", 0) {
		t.Error("an unknown command was accepted")
	}
	// Known commands are safe with nothing playing.
	for _, name := range []string{"pause", "stop", "suspend-output"} {
		if !shellCommand(name, 0) {
			t.Errorf("command %q was refused", name)
		}
	}
}

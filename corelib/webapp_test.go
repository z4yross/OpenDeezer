//go:build webapp

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

// webTestHandler wires the real engine adapter with no session, an empty queue
// and a throwaway config dir (so no test can touch the user's arl.txt).
func webTestHandler(t *testing.T) http.Handler {
	t.Helper()
	config.SetBaseDir(t.TempDir())
	t.Setenv("DEEZER_ARL", "")
	mu.Lock()
	prevClient := client
	client = nil
	mu.Unlock()
	resetEngineQueue()
	setCurrentTrack(deezer.Track{})
	h, _ := newWebHandler(nil)
	t.Cleanup(func() {
		if old := webHandler.Swap(nil); old != nil {
			old.Close()
		}
		// The Connect sync is asked for with every server and runs a moment
		// later: stopped here, or it would open its store (connect.json) in
		// the config directory of whichever test runs by then.
		stopConnect()
		config.SetBaseDir("")
		mu.Lock()
		client = prevClient
		mu.Unlock()
		resetEngineQueue()
	})
	return h
}

func webDo(t *testing.T, h http.Handler, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, "http://127.0.0.1:7655"+path, strings.NewReader(body))
	// The desktop UI: a loopback socket and the client header (implicit host).
	req.RemoteAddr = "127.0.0.1:50000"
	req.Header.Set("X-OpenDeezer-Client", "1")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	var m map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &m); err != nil {
		t.Fatalf("%s %s: non-JSON body %q", method, path, rr.Body.String())
	}
	return rr.Code, m
}

func TestSoleError(t *testing.T) {
	cases := []struct {
		in    string
		msg   string
		isErr bool
	}{
		{`{"error":"not logged in"}`, "not logged in", true},
		{`{"error":""}`, "", false},                                       // DZLastErrorJSON with no error
		{`{"error":"","saved":3,"failed":0,"dir":"x"}`, "", false},        // batch summary
		{`{"error":"partial","saved":1,"failed":2,"dir":"x"}`, "", false}, // batch summary with a message
		{`{"tracks":[]}`, "", false},
		{`[]`, "", false},
	}
	for _, tc := range cases {
		if msg, isErr := soleError([]byte(tc.in)); msg != tc.msg || isErr != tc.isErr {
			t.Errorf("soleError(%s) = %q, %v; want %q, %v", tc.in, msg, isErr, tc.msg, tc.isErr)
		}
	}
}

func TestWebAPILoggedOut(t *testing.T) {
	h := webTestHandler(t)

	code, body := webDo(t, h, "GET", "/api/auth/status", "")
	if code != 200 || body["loggedIn"] != false || body["account"] != nil {
		t.Fatalf("auth status: %d %v", code, body)
	}
	// Everything that needs a Deezer session answers 401 through the real DZ* path.
	for _, path := range []string{
		"/api/home", "/api/flow", "/api/charts", "/api/search?q=x", "/api/search/podcasts?q=x",
		"/api/album/1", "/api/playlist/1", "/api/artist/1", "/api/artist/1/top", "/api/mix/track/1",
		"/api/mix/artist/1", "/api/podcast/1/episodes", "/api/lyrics/1",
		"/api/library/tracks", "/api/library/track-ids", "/api/library/playlists",
	} {
		if code, body := webDo(t, h, "GET", path, ""); code != 401 || body["error"] != "not logged in" {
			t.Errorf("GET %s: %d %v, want 401 not logged in", path, code, body)
		}
	}
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/api/player/play", `{"trackId":"1"}`},
		{"POST", "/api/player/play", `{"episodeId":"1"}`},
		{"PUT", "/api/library/tracks/1", ""},
		{"POST", "/api/playlists", `{"title":"x"}`},
		{"POST", "/api/downloads/track/1", ""},
		{"POST", "/api/queue/add", `{"trackId":"1"}`},
		{"POST", "/api/queue/jump", `{"index":0}`},
		{"PATCH", "/api/settings", `{"quality":1}`},
	} {
		if code, body := webDo(t, h, tc.method, tc.path, tc.body); code != 401 {
			t.Errorf("%s %s: %d %v, want 401", tc.method, tc.path, code, body)
		}
	}

	code, body = webDo(t, h, "GET", "/api/player", "")
	if code != 200 || body["state"] != "stopped" || body["track"] != nil || body["queueIndex"] != float64(-1) {
		t.Fatalf("player state: %d %v", code, body)
	}
	if code, body = webDo(t, h, "GET", "/api/settings", ""); code != 200 || body["downloadDir"] == "" {
		t.Fatalf("settings: %d %v", code, body)
	}
	if code, body = webDo(t, h, "GET", "/api/version", ""); code != 200 || body["version"] != coreVersion {
		t.Fatalf("version: %d %v", code, body)
	}
}

func TestWebAPIQueueOnRealEngine(t *testing.T) {
	h := webTestHandler(t)
	ids := func(body map[string]any) string {
		var out []string
		for _, tr := range body["tracks"].([]any) {
			out = append(out, tr.(map[string]any)["id"].(string))
		}
		return strings.Join(out, ",")
	}

	code, body := webDo(t, h, "PUT", "/api/queue",
		`{"tracks":[{"id":"1","name":"One","durationMs":1000},{"id":"2"},{"id":"3"}],"index":1}`)
	if code != 200 || ids(body) != "1,2,3" || body["index"] != float64(1) {
		t.Fatalf("set queue: %d %v", code, body)
	}
	first := body["tracks"].([]any)[0].(map[string]any)
	for _, key := range []string{"id", "name", "durationMs", "artists", "artistLine", "albumName", "artworkUrl", "explicit"} {
		if _, ok := first[key]; !ok {
			t.Errorf("queue track missing wire key %q: %v", key, first)
		}
	}

	if code, body = webDo(t, h, "POST", "/api/queue/add", `{"tracks":{"id":"9"},"next":true}`); code != 200 || ids(body) != "1,2,9,3" {
		t.Fatalf("add next: %d %v", code, body)
	}
	if code, body = webDo(t, h, "POST", "/api/queue/add", `{"tracks":[{"id":"7"},{"id":"8"}]}`); code != 200 || ids(body) != "1,2,9,3,7,8" {
		t.Fatalf("append: %d %v", code, body)
	}
	if code, body = webDo(t, h, "POST", "/api/queue/move", `{"from":0,"to":5}`); code != 200 || ids(body) != "2,9,3,7,8,1" || body["index"] != float64(0) {
		t.Fatalf("move: %d %v", code, body)
	}
	if code, body = webDo(t, h, "POST", "/api/queue/remove", `{"index":0}`); code != 400 {
		t.Fatalf("removing the playing row: %d %v, want 400", code, body)
	}
	if code, body = webDo(t, h, "POST", "/api/queue/remove", `{"index":99}`); code != 400 {
		t.Fatalf("remove out of range: %d %v, want 400", code, body)
	}
	if code, body = webDo(t, h, "POST", "/api/queue/remove", `{"index":1}`); code != 200 || ids(body) != "2,3,7,8,1" {
		t.Fatalf("remove: %d %v", code, body)
	}
	if code, body = webDo(t, h, "POST", "/api/queue/add", `{"tracks":[{"name":"no id"}]}`); code != 400 {
		t.Fatalf("add without ids: %d %v, want 400", code, body)
	}

	if code, body = webDo(t, h, "POST", "/api/player/repeat", `{"mode":"all"}`); code != 200 || body["repeat"] != "all" {
		t.Fatalf("repeat: %d %v", code, body)
	}
	if code, body = webDo(t, h, "POST", "/api/player/shuffle", `{"on":true}`); code != 200 || body["shuffle"] != true || body["queueLength"] != float64(5) {
		t.Fatalf("shuffle: %d %v", code, body)
	}
	webDo(t, h, "POST", "/api/player/shuffle", `{"on":false}`)
	webDo(t, h, "POST", "/api/player/repeat", `{"mode":"off"}`)

	// Nothing is audible, so clear empties the queue entirely.
	if code, body = webDo(t, h, "DELETE", "/api/queue", ""); code != 200 || ids(body) != "" || body["index"] != float64(-1) {
		t.Fatalf("clear: %d %v", code, body)
	}
}

func TestWebAPILogoutRemovesStoredSession(t *testing.T) {
	h := webTestHandler(t)
	path, err := arlPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not-a-real-arl\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(path) == "" || storedARL() != "not-a-real-arl" {
		t.Fatalf("storedARL() did not read %s", path)
	}
	code, body := webDo(t, h, "POST", "/api/auth/logout", "")
	if code != 200 || body["loggedIn"] != false {
		t.Fatalf("logout: %d %v", code, body)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("arl.txt still present after logout (err=%v)", err)
	}
	if storedARL() != "" {
		t.Fatal("storedARL() still returns a session after logout")
	}
}

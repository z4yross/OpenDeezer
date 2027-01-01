package webapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// getHTML fetches a page route and returns its status and body.
func getHTML(t *testing.T, h http.Handler, path string) (int, string) {
	t.Helper()
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest("GET", "http://127.0.0.1:7655"+path, nil))
	if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("GET %s: Content-Type %q", path, ct)
	}
	return rr.Code, rr.Body.String()
}

type mixEngine struct {
	*fakeEngine
	created  []Mix
	modes    []string
	private  bool
	callback []string
	cbErr    error
}

func (m *mixEngine) Mixes() (Mixes, error) { return Mixes{Mixes: m.created}, nil }
func (m *mixEngine) MixCreate(x Mix) (Mix, error) {
	x.ID = "m1"
	m.created = append(m.created, x)
	return x, nil
}
func (m *mixEngine) MixUpdate(id string, x Mix) (Mix, error) { x.ID = id; return x, nil }
func (m *mixEngine) MixDelete(string) error                  { return nil }
func (m *mixEngine) MixSetMode(id, mode string) (Mix, error) {
	m.modes = append(m.modes, id+"="+mode)
	return Mix{ID: id, Name: "x", Mode: mode, Lanes: []MixLane{{Kind: "profile", ProfileID: "5"}}}, nil
}
func (m *mixEngine) MixProfileSet(string, MixProfilePatch) (Mixes, error) {
	return Mixes{}, nil
}
func (m *mixEngine) PrivateStatus() PrivateState { return PrivateState{On: m.private} }
func (m *mixEngine) SetPrivate(on bool) PrivateState {
	m.private = on
	return PrivateState{On: on}
}
func (m *mixEngine) SpotifyStatus() SpotifyStatus { return SpotifyStatus{State: "idle"} }
func (m *mixEngine) SpotifyStart() (SpotifyStart, error) {
	return SpotifyStart{AuthorizeURL: "https://accounts.spotify.com/authorize"}, nil
}
func (m *mixEngine) SpotifyCallback(code, state, errCode string) (string, error) {
	m.callback = []string{code, state, errCode}
	return "Connected <b>now</b>", m.cbErr
}
func (m *mixEngine) SpotifyCancel() {}

func TestMixRoutes(t *testing.T) {
	m := &mixEngine{fakeEngine: &fakeEngine{}}
	h := New(m, Options{})
	code, _, raw := doWith(t, h, "POST", "/api/mixes", `{"name":"x","lanes":[{"kind":"seeds","artists":[{"id":"27"}]}],"learn":true}`, nil)
	if code != 200 || !strings.Contains(raw, `"id":"m1"`) || len(m.created) != 1 {
		t.Fatalf("create: %d %s", code, raw)
	}
	for _, body := range []string{
		`{"name":"x","lanes":[{"kind":"seeds","artists":[{"id":"../27"}]}]}`,
		`{"name":"x","lanes":[{"kind":"profile","profileId":"1 2"}]}`,
		`nope`,
	} {
		if code, _, raw := doWith(t, h, "POST", "/api/mixes", body, nil); code != 400 {
			t.Errorf("create %s: %d %s, want 400", body, code, raw)
		}
	}
	if len(m.created) != 1 {
		t.Fatal("a bad mix reached the engine")
	}
	if code, _, _ := doWith(t, h, "PATCH", "/api/mixes/profiles/5", `{}`, nil); code != 400 {
		t.Errorf("profile patch without fields: %d", code)
	}

	code, _, raw = doWith(t, h, "PUT", "/api/private", `{"on":true}`, nil)
	if code != 200 || !m.private || !strings.Contains(raw, `"on":true`) {
		t.Fatalf("private on: %d %s", code, raw)
	}
	if code, _, _ := doWith(t, h, "PUT", "/api/private", `{}`, nil); code != 400 {
		t.Errorf("private without on: %d", code)
	}

	// The callback page escapes the engine's message and never echoes the
	// sign-in parameters.
	code, raw = getHTML(t, h, "/api/spotify/callback?code=secret-code&state=st")
	if code != 200 || strings.Contains(raw, "<b>") || strings.Contains(raw, "secret-code") || m.callback[0] != "secret-code" {
		t.Fatalf("callback: %d %s", code, raw)
	}
	m.cbErr = BadRequestf("This sign-in is not valid any more.")
	if code, raw := getHTML(t, h, "/api/spotify/callback?state=x"); code != 400 || !strings.Contains(raw, "not valid") {
		t.Fatalf("bad callback: %d %s", code, raw)
	}

	// An engine without the features answers 501.
	plain := New(&fakeEngine{}, Options{})
	for _, r := range [][2]string{{"GET", "/api/mixes"}, {"GET", "/api/private"}, {"POST", "/api/spotify/import"}} {
		if code, _, raw := doWith(t, plain, r[0], r[1], "", nil); code != 501 {
			t.Errorf("%s %s without the feature: %d %s", r[0], r[1], code, raw)
		}
	}
}

// The mode route changes the mode and answers with the id and the mode only.
func TestMixModeRoute(t *testing.T) {
	m := &mixEngine{fakeEngine: &fakeEngine{}}
	h := New(m, Options{})
	code, _, raw := doWith(t, h, "PUT", "/api/mixes/m1/mode", `{"mode":"comfy"}`, nil)
	if code != 200 || strings.TrimSpace(raw) != `{"id":"m1","mode":"comfy"}` || len(m.modes) != 1 || m.modes[0] != "m1=comfy" {
		t.Fatalf("set mode: %d %q %v", code, raw, m.modes)
	}
	for _, body := range []string{`{}`, `{"mode":""}`, `{"mode":"loud"}`, `{"mode":"Comfy"}`, `nope`} {
		if code, _, raw := doWith(t, h, "PUT", "/api/mixes/m1/mode", body, nil); code != 400 {
			t.Errorf("mode %s: %d %s, want 400", body, code, raw)
		}
	}
	if code, _, raw := doWith(t, h, "PUT", "/api/mixes/..%2Fm1/mode", `{"mode":"comfy"}`, nil); code != 400 {
		t.Errorf("bad id: %d %s, want 400", code, raw)
	}
	if len(m.modes) != 1 {
		t.Fatalf("a bad request reached the engine: %v", m.modes)
	}
	if code, _, raw := doWith(t, New(&fakeEngine{}, Options{}), "PUT", "/api/mixes/m1/mode", `{"mode":"comfy"}`, nil); code != 501 {
		t.Errorf("without the feature: %d %s", code, raw)
	}
}

func TestPlayMix(t *testing.T) {
	f := &fakeEngine{}
	if code, _, _ := do(t, f, "POST", "/api/player/play", `{"mixId":"m0123"}`); code != 200 || f.gotPlay.MixID != "m0123" {
		t.Fatalf("play mix: %d %+v", code, f.gotPlay)
	}
	for _, body := range []string{`{"mixId":"m1","flow":true}`, `{"mixId":"../m1"}`} {
		if code, _, _ := do(t, &fakeEngine{}, "POST", "/api/player/play", body); code != 400 {
			t.Errorf("play %s: %d, want 400", body, code)
		}
	}
}

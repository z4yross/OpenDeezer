package webhost

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

// mixEngine counts what reaches the varied-Flow, private-mode and Spotify
// methods of the engine.
type mixEngine struct {
	*fakeEngine
	calls     atomic.Int32
	callbacks atomic.Int32
}

func (m *mixEngine) Mixes() (webapi.Mixes, error) {
	m.calls.Add(1)
	return webapi.Mixes{Mixes: []webapi.Mix{}, Profiles: []webapi.MixProfile{}}, nil
}
func (m *mixEngine) MixCreate(x webapi.Mix) (webapi.Mix, error) { m.calls.Add(1); return x, nil }
func (m *mixEngine) MixUpdate(id string, x webapi.Mix) (webapi.Mix, error) {
	m.calls.Add(1)
	return x, nil
}
func (m *mixEngine) MixDelete(string) error { m.calls.Add(1); return nil }
func (m *mixEngine) MixProfileSet(string, webapi.MixProfilePatch) (webapi.Mixes, error) {
	m.calls.Add(1)
	return webapi.Mixes{}, nil
}
func (m *mixEngine) PrivateStatus() webapi.PrivateState { m.calls.Add(1); return webapi.PrivateState{} }
func (m *mixEngine) SetPrivate(on bool) webapi.PrivateState {
	m.calls.Add(1)
	return webapi.PrivateState{On: on}
}
func (m *mixEngine) SpotifyStatus() webapi.SpotifyStatus {
	m.calls.Add(1)
	return webapi.SpotifyStatus{State: "idle"}
}
func (m *mixEngine) SpotifyStart() (webapi.SpotifyStart, error) {
	m.calls.Add(1)
	return webapi.SpotifyStart{AuthorizeURL: "https://accounts.spotify.com/authorize?x=1"}, nil
}
func (m *mixEngine) SpotifyCallback(code, state, errCode string) (string, error) {
	m.callbacks.Add(1)
	return "ok", nil
}
func (m *mixEngine) SpotifyCancel() { m.calls.Add(1) }

var mixCalls = []call{
	{method: "GET", path: "/api/mixes"},
	{method: "POST", path: "/api/mixes", body: `{"name":"x","lanes":[{"kind":"flow"}],"learn":true}`},
	{method: "PUT", path: "/api/mixes/m1", body: `{"name":"x","lanes":[{"kind":"flow"}],"learn":true}`},
	{method: "DELETE", path: "/api/mixes/m1"},
	{method: "PATCH", path: "/api/mixes/profiles/5", body: `{"label":"Techno"}`},
	{method: "GET", path: "/api/private"},
	{method: "PUT", path: "/api/private", body: `{"on":true}`},
	{method: "GET", path: "/api/spotify/import"},
	{method: "POST", path: "/api/spotify/import"},
	{method: "DELETE", path: "/api/spotify/import"},
}

// The mixes name the owner's Family profiles and taste, private mode is the
// owner's record, the import holds Spotify tokens: the desktop UI only.
func TestFlowMixRoutesAreForTheDesktopUIOnly(t *testing.T) {
	var eng *mixEngine
	s, _ := newTestServer(t, func(c *Config) {
		eng = &mixEngine{fakeEngine: c.Engine.(*fakeEngine)}
		c.Engine = eng
	})
	for _, c := range mixCalls {
		c.client = true
		want(t, exec(t, s, c), 200, "desktop UI: "+c.method+" "+c.path)
	}
	reached := eng.calls.Load()
	// DELETE /api/spotify/import cancels and then reads the status.
	if int(reached) != len(mixCalls)+1 {
		t.Fatalf("engine calls from the desktop UI: %d, want %d", reached, len(mixCalls)+1)
	}

	device := joinDevice(t, s, lanPhone)
	_, token := mintToken(t, s, "everything", "control", "stream")
	for _, who := range []struct {
		name, ip, token string
		loopback        bool
		code            int
	}{
		{name: "a joined device", ip: lanPhone, token: device, code: 403},
		{name: "a joined device on loopback", token: device, loopback: true, code: 403},
		{name: "an integration token", ip: "192.168.1.70", token: token, code: 403},
		{name: "nobody", ip: "192.168.1.80", code: 401},
		{name: "a loopback page without the client header", code: 403},
	} {
		for _, c := range mixCalls {
			c.lan, c.token, c.client = who.ip, who.token, who.loopback
			if r := exec(t, s, c); r.code != who.code {
				t.Errorf("%s: %s %s: %d %s, want %d", who.name, c.method, c.path, r.code, r.raw, who.code)
			}
		}
	}
	if eng.calls.Load() != reached {
		t.Fatalf("a refused caller reached the engine (%d calls)", eng.calls.Load()-reached)
	}
}

// Spotify's redirect is a navigation of the owner's browser: on loopback it
// reaches the engine without the client header; from the LAN, or as a
// cross-site subresource, it does not.
func TestSpotifyCallbackIsALoopbackNavigation(t *testing.T) {
	var eng *mixEngine
	s, _ := newTestServer(t, func(c *Config) {
		eng = &mixEngine{fakeEngine: c.Engine.(*fakeEngine)}
		c.Engine = eng
	})
	do := func(host, remote string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "http://"+host+"/api/spotify/callback?code=c&state=s", nil)
		req.RemoteAddr = remote
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rr := httptest.NewRecorder()
		s.ServeHTTP(rr, req)
		return rr
	}
	nav := map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate"}
	rr := do("127.0.0.1:7655", "127.0.0.1:50000", nav)
	if rr.Code != http.StatusOK || !strings.HasPrefix(rr.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("loopback navigation: %d %s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "code=") || strings.Contains(rr.Body.String(), "state=") {
		t.Fatal("the page echoes the sign-in parameters")
	}
	if eng.callbacks.Load() != 1 {
		t.Fatalf("callbacks = %d", eng.callbacks.Load())
	}
	if rr := do(lanHost, lanPhone+":40000", nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("LAN caller: %d", rr.Code)
	}
	if rr := do("127.0.0.1:7655", "127.0.0.1:50000", map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "no-cors"}); rr.Code != http.StatusForbidden {
		t.Fatalf("cross-site subresource: %d", rr.Code)
	}
	if eng.callbacks.Load() != 1 {
		t.Fatalf("a refused caller reached the callback (%d)", eng.callbacks.Load())
	}
	// The exemption is for this route only: other API routes still need the header.
	if r := exec(t, s, call{method: "GET", path: "/api/player"}); r.code != http.StatusForbidden {
		t.Fatalf("GET /api/player without the header: %d", r.code)
	}
}

package webhost

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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
	// playing is the saved mix the queue plays ("" for none); modes are the
	// MixSetMode calls ("id=mode"); saved is what Mixes answers with.
	playing atomic.Value
	played  atomic.Value // the mixId of the last Play
	modeMu  sync.Mutex
	modes   []string
	saved   *webapi.Mixes
}

func (m *mixEngine) Mixes() (webapi.Mixes, error) {
	m.calls.Add(1)
	if m.saved != nil {
		return *m.saved, nil
	}
	return webapi.Mixes{Mixes: []webapi.Mix{}, Profiles: []webapi.MixProfile{}}, nil
}
func (m *mixEngine) MixSetMode(id, mode string) (webapi.Mix, error) {
	m.calls.Add(1)
	m.modeMu.Lock()
	m.modes = append(m.modes, id+"="+mode)
	m.modeMu.Unlock()
	return webapi.Mix{ID: id, Mode: mode}, nil
}
func (m *mixEngine) Play(req webapi.PlayRequest) error {
	m.played.Store(req.MixID)
	return nil
}
func (m *mixEngine) PlayerState() webapi.PlayerState {
	st := m.fakeEngine.PlayerState()
	if id, _ := m.playing.Load().(string); id != "" {
		st.QueueSource = webapi.QueueSource{Kind: "flow_lanes", ID: id, Endless: true}
	}
	return st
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

// mixCalls are the routes of the desktop UI only. GET /api/mixes and PUT
// /api/mixes/{id}/mode are not among them: a joined device has those, reduced
// (TestDeviceMixes*).
var mixCalls = []call{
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

// ownerMixes is what the engine holds: a mix with a Family profile lane and a
// seeds lane, the profiles, a suggestion, an import and lane diagnostics.
func ownerMixes() *webapi.Mixes {
	lanes := []webapi.MixLane{
		{ID: "l1", Kind: "profile", Label: "Techno", ProfileID: "5551234", Weight: 2},
		// no style written for this profile: the lane is labelled with the member's name
		{ID: "l3", Kind: "profile", Label: "Mercurio", ProfileID: "5559999"},
		// a label typed in the editor for a profile that has a style
		{ID: "l4", Kind: "profile", Label: "Kid Profile's techno", ProfileID: "5551234"},
		{ID: "l5", Kind: "seeds", Label: "Songs mercurio likes"},
		{ID: "l2", Kind: "seeds", Label: "Guilty pleasures", Artists: []webapi.MixSeed{{ID: "27", Name: "Secret Artist"}},
			Tracks: []webapi.MixSeed{{ID: "3135556", Name: "Secret Song"}}},
	}
	return &webapi.Mixes{
		Version: 7,
		Mixes: []webapi.Mix{
			{ID: "m1", Name: "Evening", Lanes: lanes, Learn: true, Mode: "comfy", CreatedAt: "2026-01-02T03:04:05Z", UpdatedAt: "2026-01-02T03:04:05Z"},
			{ID: "m2", Name: "Work", Lanes: lanes[:1], Mode: "discover"},
			{ID: "m3", Name: "Metal + Mercurio", Lanes: lanes[1:2], Mode: "discover"}, // named like the suggested mix
		},
		Profiles: []webapi.MixProfile{
			{ID: "5551234", Name: "Kid Profile", Picture: "https://cdn.example/kid.jpg", Label: "Techno"},
			{ID: "5559999", Name: "Mercurio"},
		},
		Suggestion: &webapi.Mix{Name: "Suggested Secret", Lanes: lanes},
		Import:     &webapi.MixImport{Source: "spotify", At: "2026-01-02T03:04:05Z", Lanes: lanes, Artists: 40},
		Playing: &webapi.MixPlaying{MixID: "m1", Mode: "comfy", Lanes: []webapi.MixLaneStatus{
			{ID: "l1", Label: "Techno", State: "failed", Error: "profile 5551234: gateway said no"},
		}},
	}
}

func newMixServer(t *testing.T) (*Server, *mixEngine) {
	t.Helper()
	var eng *mixEngine
	s, _ := newTestServer(t, func(c *Config) {
		eng = &mixEngine{fakeEngine: c.Engine.(*fakeEngine), saved: ownerMixes()}
		c.Engine = eng
	})
	return s, eng
}

// A joined device lists the saved mixes to start one: names, modes and lane
// labels. The Family profiles, the seeds, the suggestion, the import and the
// lane diagnostics stay with the computer, which still gets all of it.
func TestDeviceMixesListIsReduced(t *testing.T) {
	s, _ := newMixServer(t)
	device := joinDevice(t, s, lanPhone)

	full := exec(t, s, call{method: "GET", path: "/api/mixes", client: true})
	want(t, full, 200, "desktop UI: the mixes")
	for _, owned := range []string{"Kid Profile", "Mercurio", "5551234", "Secret Artist", "Secret Song", "Suggested Secret", "spotify", "gateway said no"} {
		if !strings.Contains(full.raw, owned) {
			t.Errorf("desktop UI: the mixes lack %q: %s", owned, full.raw)
		}
	}

	for _, c := range []call{
		{method: "GET", path: "/api/mixes", lan: lanPhone, token: device},
		{method: "GET", path: "/api/mixes", token: device, client: true}, // a device token on loopback is a device still
	} {
		r := exec(t, s, c)
		want(t, r, 200, "device: the mixes")
		if strings.Contains(strings.ToLower(r.raw), "mercurio") || strings.Contains(strings.ToLower(r.raw), "kid profile") {
			t.Errorf("device: the mixes name a Family member: %s", r.raw)
		}
		for _, owned := range []string{"Kid Profile", "5551234", "5559999", "kid.jpg", "Secret", "27", "3135556", "spotify", "gateway", "profileId", "artists", "tracks", "createdAt"} {
			if strings.Contains(r.raw, owned) {
				t.Errorf("device: the mixes name %q: %s", owned, r.raw)
			}
		}
		for _, shown := range []string{`"id":"m1"`, `"name":"Evening"`, `"mode":"comfy"`, `"id":"m2"`, `"name":"Work"`, `"mode":"discover"`,
			`"label":"Techno"`, `"label":"Guilty pleasures"`, `{"id":"l3","kind":"profile","label":"Profile"}`,
			`{"id":"l4","kind":"profile","label":"Profile"}`, `"label":"Songs Profile likes"`, `"name":"Metal + Profile"`, `"version":7`, `"suggestion":null`, `"import":null`, `"profiles":[]`,
			`"playing":{"mixId":"m1","mode":"comfy","lanes":[]}`} {
			if !strings.Contains(r.raw, shown) {
				t.Errorf("device: the mixes lack %s: %s", shown, r.raw)
			}
		}
	}

	// An integration token and a caller without a session get nothing.
	_, token := mintToken(t, s, "everything", "control", "stream")
	want(t, exec(t, s, call{method: "GET", path: "/api/mixes", lan: "192.168.1.70", token: token}), 403, "integration token: the mixes")
	want(t, exec(t, s, call{method: "GET", path: "/api/mixes", lan: "192.168.1.80"}), 401, "nobody: the mixes")
}

// A joined device starts a saved mix like any other source: the play request
// reaches the engine with the id of the mix.
func TestDevicePlaysAMix(t *testing.T) {
	s, eng := newMixServer(t)
	device := joinDevice(t, s, lanPhone)
	r := exec(t, s, call{method: "POST", path: "/api/player/play", body: `{"mixId":"m2"}`, lan: lanPhone, token: device})
	want(t, r, 200, "device: play a mix")
	if got, _ := eng.played.Load().(string); got != "m2" {
		t.Fatalf("the engine was asked to play mix %q, want m2", got)
	}
}

// Whatever Family profile names are, none reaches a device: as the label of a
// profile lane, inside another label, or in the name of a mix.
func TestDeviceMixesNeverNameAFamilyMember(t *testing.T) {
	all := webapi.Mixes{
		Profiles: []webapi.MixProfile{{ID: "1", Name: "Ana", Label: "Jazz"}, {ID: "2", Name: "José María"}, {ID: "3", Name: "Al", Label: "Al"}},
		Mixes: []webapi.Mix{{ID: "m1", Name: "Metal + ANA + José María", Lanes: []webapi.MixLane{
			{ID: "l1", Kind: "profile", ProfileID: "1", Label: "Jazz"},
			{ID: "l2", Kind: "profile", ProfileID: "1", Label: "Ana"},
			{ID: "l3", Kind: "profile", ProfileID: "2", Label: "José María"},
			{ID: "l4", Kind: "profile", ProfileID: "3", Label: "Al"},           // the style is the name itself
			{ID: "l5", Kind: "profile", ProfileID: "9", Label: "Someone gone"}, // a profile that is not listed
			{ID: "l6", Kind: "seeds", Label: "ana's bananas, Metal"},
			{ID: "l7", Kind: "flow", Label: "My Flow"},
		}}},
	}
	got := deviceMixes(all).Mixes[0]
	if got.Name != "Metal + Profile + Profile" {
		t.Errorf("name %q", got.Name)
	}
	for i, label := range []string{"Jazz", "Profile", "Profile", "Profile", "Profile", "Profile's bananas, Metal", "My Flow"} {
		if got.Lanes[i].Label != label {
			t.Errorf("lane %s: label %q, want %q", got.Lanes[i].ID, got.Lanes[i].Label, label)
		}
	}
}

// A joined device sets Comfy or Discover on the mix the queue plays, and on
// no other; it cannot create, edit or delete a mix, whatever plays.
func TestDeviceMixModeOnlyForThePlayingMix(t *testing.T) {
	s, eng := newMixServer(t)
	device := joinDevice(t, s, lanPhone)
	set := func(id, body string) reply {
		return exec(t, s, call{method: "PUT", path: "/api/mixes/" + id + "/mode", body: body, lan: lanPhone, token: device})
	}
	modes := func() string {
		eng.modeMu.Lock()
		defer eng.modeMu.Unlock()
		return strings.Join(eng.modes, ",")
	}

	// Nothing plays a mix: refused.
	if r := set("m1", `{"mode":"discover"}`); r.code != 409 || r.str("error") != "mix_not_playing" {
		t.Fatalf("no mix playing: %d %s, want 409 mix_not_playing", r.code, r.raw)
	}
	eng.playing.Store("m1")
	// Another mix than the playing one: refused.
	if r := set("m2", `{"mode":"comfy"}`); r.code != 409 || r.str("error") != "mix_not_playing" {
		t.Fatalf("another mix: %d %s, want 409 mix_not_playing", r.code, r.raw)
	}
	if got := modes(); got != "" {
		t.Fatalf("a refused mode change reached the engine: %s", got)
	}
	// The playing mix: set, and answered with the id and the mode only.
	r := set("m1", `{"mode":"discover"}`)
	if r.code != 200 || strings.TrimSpace(r.raw) != `{"id":"m1","mode":"discover"}` {
		t.Fatalf("the playing mix: %d %s", r.code, r.raw)
	}
	// A body that carries more than the mode changes the mode only.
	want(t, set("m1", `{"mode":"comfy","name":"Mine now","lanes":[],"learn":false}`), 200, "mode with extra fields")
	if got := modes(); got != "m1=discover,m1=comfy" {
		t.Fatalf("mode changes that reached the engine: %s", got)
	}
	// The same device on loopback is a device still: the same rules.
	loop := func(id string) reply {
		return exec(t, s, call{method: "PUT", path: "/api/mixes/" + id + "/mode", body: `{"mode":"discover"}`, token: device, client: true})
	}
	if r := loop("m2"); r.code != 409 || r.str("error") != "mix_not_playing" {
		t.Fatalf("device on loopback, another mix: %d %s, want 409 mix_not_playing", r.code, r.raw)
	}
	want(t, loop("m1"), 200, "device on loopback, the playing mix")
	want(t, set("m1", `{"mode":"comfy"}`), 200, "back to comfy")
	// An encoded id is the same id: the playing mix is set, another is refused.
	want(t, set("%6d1", `{"mode":"discover"}`), 200, "the playing mix, its id percent-encoded")
	want(t, set("m1", `{"mode":"comfy"}`), 200, "back to comfy")
	if r := set("%6d2", `{"mode":"comfy"}`); r.code != 409 {
		t.Fatalf("another mix, percent-encoded: %d %s, want 409", r.code, r.raw)
	}
	// A trailing slash is another path, which no device may call; an encoded
	// slash is refused before that (400 bad_path).
	before := modes()
	for _, path := range []string{"/api/mixes/m1/mode/", "/api/mixes/m1/", "/api/mixes/m1%2Fmode", "/api/mixes//mode"} {
		r := exec(t, s, call{method: "PUT", path: path, body: `{"mode":"discover","name":"x","lanes":[{"kind":"flow"}]}`, lan: lanPhone, token: device})
		refused := r.code == 403 && r.str("error") == "forbidden_for_devices"
		if strings.Contains(path, "%2F") {
			refused = r.code == 400 && r.str("error") == "bad_path"
		}
		if !refused {
			t.Errorf("device: PUT %s: %d %s, want it refused", path, r.code, r.raw)
		}
	}
	if got := modes(); got != before {
		t.Fatalf("a refused path changed a mode: %s", got)
	}
	want(t, set("m1", `{"mode":"loud"}`), 400, "an unknown mode")
	want(t, set("m1", `{"name":"x"}`), 400, "no mode")

	// While its mix plays, the rest is still the owner's.
	reached := eng.calls.Load()
	for _, c := range []call{
		{method: "POST", path: "/api/mixes", body: `{"name":"x","lanes":[{"kind":"flow"}],"learn":true}`},
		{method: "PUT", path: "/api/mixes/m1", body: `{"name":"x","lanes":[{"kind":"flow"}],"learn":true,"mode":"comfy"}`},
		{method: "PATCH", path: "/api/mixes/m1", body: `{"mode":"comfy"}`},
		{method: "DELETE", path: "/api/mixes/m1"},
		{method: "DELETE", path: "/api/mixes/m1/mode"},
		{method: "POST", path: "/api/mixes/m1/mode", body: `{"mode":"comfy"}`},
		{method: "PATCH", path: "/api/mixes/profiles/5", body: `{"label":"Techno"}`},
	} {
		c.lan, c.token = lanPhone, device
		if r := exec(t, s, c); r.code != 403 || r.str("error") != "forbidden_for_devices" {
			t.Errorf("device: %s %s: %d %s, want 403 forbidden_for_devices", c.method, c.path, r.code, r.raw)
		}
	}
	if eng.calls.Load() != reached {
		t.Fatalf("a refused call reached the engine (%d calls)", eng.calls.Load()-reached)
	}

	// The desktop UI sets the mode of any mix, playing or not.
	want(t, exec(t, s, call{method: "PUT", path: "/api/mixes/m2/mode", body: `{"mode":"comfy"}`, client: true}), 200, "desktop UI: mode of a mix that does not play")
	// An integration token and a caller without a session: never.
	_, token := mintToken(t, s, "everything", "control", "stream")
	want(t, exec(t, s, call{method: "PUT", path: "/api/mixes/m1/mode", body: `{"mode":"comfy"}`, lan: "192.168.1.70", token: token}), 403, "integration token: mode")
	want(t, exec(t, s, call{method: "PUT", path: "/api/mixes/m1/mode", body: `{"mode":"comfy"}`, lan: "192.168.1.80"}), 401, "nobody: mode")
	want(t, exec(t, s, call{method: "PUT", path: "/api/mixes/m1/mode", body: `{"mode":"comfy"}`}), 403, "a loopback page without the client header: mode")
	if got := modes(); got != "m1=discover,m1=comfy,m1=discover,m1=comfy,m1=discover,m1=comfy,m2=comfy" {
		t.Fatalf("mode changes that reached the engine: %s", got)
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

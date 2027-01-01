package webhost

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/websession"
)

// laneEngine plays the mix m1 of ownerMixes: every queued row says which lane
// sent it, as the engine does (the "lane" of the track wire shape).
type laneEngine struct {
	*mixEngine
	// single is an account that says it has no Family profiles.
	single atomic.Bool
	sentMu sync.Mutex
	sent   []string // the tracks the engine was handed, as JSON
}

func (e *laneEngine) got(tracks json.RawMessage) error {
	e.sentMu.Lock()
	e.sent = append(e.sent, string(tracks))
	e.sentMu.Unlock()
	return nil
}
func (e *laneEngine) lastSent() string {
	e.sentMu.Lock()
	defer e.sentMu.Unlock()
	if len(e.sent) == 0 {
		return ""
	}
	return e.sent[len(e.sent)-1]
}
func (e *laneEngine) QueueSet(tracks json.RawMessage, _ int) error { return e.got(tracks) }
func (e *laneEngine) QueueAdd(req webapi.QueueAddRequest) error    { return e.got(req.Tracks) }
func (e *laneEngine) Play(req webapi.PlayRequest) error            { return e.got(req.Tracks) }

// The account is the active Family profile's: its name is a member's.
func (e *laneEngine) AuthStatus() webapi.AuthStatus {
	return webapi.AuthStatus{LoggedIn: true, Account: map[string]any{
		"userId": "5559999", "name": "Mercurio", "offer": "Deezer Family", "premium": true, "family": !e.single.Load(),
	}}
}

func laneTracks() []map[string]any {
	return []map[string]any{
		{"id": "1", "name": "One", "lane": "Mercurio"},               // a profile lane without a style: the member's name
		{"id": "2", "name": "Two", "lane": "Techno"},                 // the style the owner wrote for a profile
		{"id": "3", "name": "Three", "lane": "Kid Profile's techno"}, // typed in the editor for a profile lane
		{"id": "4", "name": "Four", "lane": "Songs mercurio likes"},  // a seeds lane that names a member
		{"id": "5", "name": "Five", "lane": "Guilty pleasures"},
		{"id": "6", "name": "Six", "lane": "Old Name"}, // a label no saved mix has any more
		{"id": "7", "name": "Seven"},
		{"id": "8", "name": "Eight", "lane": []string{"Mercurio"}}, // not a label at all
	}
}

func (e *laneEngine) Queue() (any, error) {
	return map[string]any{"version": 3, "index": 0, "tracks": laneTracks(), "source": webapi.QueueSource{Kind: "flow_lanes", ID: "m1", Endless: true}}, nil
}
func (e *laneEngine) PlayerState() webapi.PlayerState {
	return webapi.PlayerState{
		State: "playing", Track: laneTracks()[0], Kind: "track", QueueLength: 7, QueueVersion: 3, DurationMS: 181500,
		QueueSource: webapi.QueueSource{Kind: "flow_lanes", ID: "m1", Endless: true},
	}
}
func (e *laneEngine) Pause() error          { return nil }
func (e *laneEngine) QueueRemove(int) error { return nil }
func (e *laneEngine) QueueMore() (webapi.QueueMoreResult, error) {
	return webapi.QueueMoreResult{Added: 2, Reason: "added"}, nil
}

func newLaneServer(t *testing.T) (*Server, *laneEngine) {
	t.Helper()
	var eng *laneEngine
	s, _ := newTestServer(t, func(c *Config) {
		eng = &laneEngine{mixEngine: &mixEngine{fakeEngine: c.Engine.(*fakeEngine), saved: ownerMixes()}}
		c.Engine = eng
	})
	return s, eng
}

// namesAMember fails when a body a device reads carries a Family member's
// name or a lane label nobody can vouch for.
func namesAMember(t *testing.T, what, raw string) {
	t.Helper()
	low := strings.ToLower(raw)
	for _, name := range []string{"mercurio", "kid profile", "old name"} {
		if strings.Contains(low, name) {
			t.Errorf("%s: a device reads %q: %s", what, name, raw)
		}
	}
}

// While a saved mix plays, every queued row says which lane sent it, and the
// label of a lane can be the name of a Family member. A joined device reads
// "Profile" there, in every answer that carries tracks; the computer keeps
// reading the labels as they are.
func TestDeviceQueueNeverNamesAFamilyMember(t *testing.T) {
	s, _ := newLaneServer(t)
	device := joinDevice(t, s, lanPhone)
	_, token := mintToken(t, s, "remote", "control")

	queue := []string{`"lane":"Profile"`, `"lane":"Techno"`, `"lane":"Songs Profile likes"`, `"lane":"Guilty pleasures"`, `"name":"Six"`, `"name":"Seven"`}
	playing := []string{`"lane":"Profile"`, `"name":"One"`, `"durationMs":181500`}
	for _, c := range []struct {
		method, path, body string
		shown              []string
	}{
		{"GET", "/api/queue", "", queue},
		{"GET", "/api/player", "", playing},
		{"GET", "/api/state", "", append(append([]string{`"name":"Profile"`, `"userId":"5559999"`, `"offer":"Deezer Family"`}, queue...), playing...)},
		{"POST", "/api/player/pause", "", playing},
		{"POST", "/api/queue/remove", `{"index":3}`, queue},
		{"POST", "/api/queue/more", "", append([]string{`"added":2`}, queue...)},
	} {
		what := c.method + " " + c.path
		for _, dev := range []call{
			{method: c.method, path: c.path, body: c.body, lan: lanPhone, token: device},
			{method: c.method, path: c.path, body: c.body, token: device, client: true}, // a device token on loopback is a device still
		} {
			r := exec(t, s, dev)
			want(t, r, 200, "device: "+what)
			namesAMember(t, what, r.raw)
			for _, shown := range c.shown {
				if !strings.Contains(r.raw, shown) {
					t.Errorf("device: %s lacks %s: %s", what, shown, r.raw)
				}
			}
			if n := strings.Count(r.raw, `"lane":`); c.path != "/api/state" && strings.Contains(r.raw, `"tracks"`) && n != 5 {
				t.Errorf("device: %s has %d lanes, want the five a saved mix has: %s", what, n, r.raw)
			}
		}
		// An integration token is no more the desktop UI than a device is.
		tok := exec(t, s, call{method: c.method, path: c.path, body: c.body, lan: "192.168.1.70", token: token})
		want(t, tok, 200, "integration token: "+what)
		namesAMember(t, "integration token: "+what, tok.raw)
		for _, shown := range c.shown {
			if !strings.Contains(tok.raw, shown) {
				t.Errorf("integration token: %s lacks %s: %s", what, shown, tok.raw)
			}
		}
		full := exec(t, s, local(c.method, c.path, c.body))
		want(t, full, 200, "desktop UI: "+what)
		if !strings.Contains(full.raw, `"lane":"Mercurio"`) {
			t.Errorf("desktop UI: %s lacks the lane label as it is: %s", what, full.raw)
		}
		if strings.Contains(full.raw, `"tracks"`) {
			for _, label := range []string{`"lane":"Kid Profile's techno"`, `"lane":"Songs mercurio likes"`, `"lane":"Old Name"`} {
				if !strings.Contains(full.raw, label) {
					t.Errorf("desktop UI: %s lacks %s: %s", what, label, full.raw)
				}
			}
		}
	}

	// The polled state still answers 304 to the ETag of what the device read.
	first := exec(t, s, phone(lanPhone, device, "GET", "/api/state", ""))
	req := httptest.NewRequest("GET", "http://"+lanHost+"/api/state", nil)
	req.RemoteAddr = lanPhone + ":40000"
	req.Header.Set(websession.SessionHeader, device)
	req.Header.Set("If-None-Match", first.header.Get("ETag"))
	rr := httptest.NewRecorder()
	s.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotModified {
		t.Errorf("device: GET /api/state with its ETag: %d", rr.Code)
	}

	// What the lock screen reads has no lane at all.
	namesAMember(t, "GET /api/now-playing", exec(t, s, phone(lanPhone, device, "GET", "/api/now-playing", "")).raw)
}

// The event stream carries the same queue and state as the routes.
func TestDeviceEventStreamNeverNamesAFamilyMember(t *testing.T) {
	s, _ := newLaneServer(t)
	device := joinDevice(t, s, lanPhone)
	ts := httptest.NewServer(s)
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// events reads the stream up to its first queue and state events.
	events := func(who string, header map[string]string) map[string]string {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+"/api/events", nil)
		for k, v := range header {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("%s: event stream: %d", who, resp.StatusCode)
		}
		got, name := map[string]string{}, ""
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 1<<16), 1<<20)
		for (got["queue"] == "" || got["state"] == "") && sc.Scan() {
			line := sc.Text()
			if v, ok := strings.CutPrefix(line, "event: "); ok {
				name = v
			} else if v, ok := strings.CutPrefix(line, "data: "); ok {
				got[name] = v
			}
		}
		if got["queue"] == "" || got["state"] == "" {
			t.Fatalf("%s: the stream ended without a queue and a state event: %v", who, sc.Err())
		}
		return got
	}

	dev := events("device", map[string]string{websession.SessionHeader: device})
	for name, data := range dev {
		namesAMember(t, "event "+name, data)
	}
	for _, shown := range []string{`"lane":"Profile"`, `"lane":"Techno"`, `"lane":"Songs Profile likes"`, `"lane":"Guilty pleasures"`} {
		if !strings.Contains(dev["queue"], shown) {
			t.Errorf("device: the queue event lacks %s: %s", shown, dev["queue"])
		}
	}
	if !strings.Contains(dev["state"], `"lane":"Profile"`) {
		t.Errorf("device: the state event lacks the lane: %s", dev["state"])
	}
	if !strings.Contains(dev["auth"], `"name":"Profile"`) || !strings.Contains(dev["auth"], `"userId":"5559999"`) {
		t.Errorf("device: the auth event: %s", dev["auth"])
	}

	full := events("desktop UI", asLocal)
	for _, name := range []string{"queue", "state"} {
		if !strings.Contains(full[name], `"lane":"Mercurio"`) {
			t.Errorf("desktop UI: the %s event lacks the lane label as it is: %s", name, full[name])
		}
	}
	if !strings.Contains(full["auth"], `"name":"Mercurio"`) {
		t.Errorf("desktop UI: the auth event lacks the account's name: %s", full["auth"])
	}
	if !strings.Contains(full["queue"], `"lane":"Old Name"`) {
		t.Errorf("desktop UI: the queue event lacks a label: %s", full["queue"])
	}
}

// Without the list of the mixes nobody can tell a style from a name: a device
// then reads no lane.
func TestDeviceQueueWithoutMixesHasNoLanes(t *testing.T) {
	s, eng := newLaneServer(t)
	eng.saved = &webapi.Mixes{}
	device := joinDevice(t, s, lanPhone)
	r := exec(t, s, phone(lanPhone, device, "GET", "/api/queue", ""))
	want(t, r, 200, "device: the queue")
	if strings.Contains(r.raw, `"lane"`) || !strings.Contains(r.raw, `"name":"Seven"`) || !strings.Contains(r.raw, `"version":3`) {
		t.Errorf("device: the queue: %s", r.raw)
	}
}

// A label is what a device may read of it in the list of the mixes, and the
// replaced reading wins when two lanes share a label.
func TestDeviceLaneLabels(t *testing.T) {
	got := deviceLaneLabels(webapi.Mixes{
		Profiles: []webapi.MixProfile{{ID: "1", Name: "Ana", Label: "Jazz"}, {ID: "2", Name: "José María"}},
		Mixes: []webapi.Mix{
			{ID: "m1", Lanes: []webapi.MixLane{
				{ID: "l1", Kind: "profile", ProfileID: "1", Label: "Jazz"},
				{ID: "l2", Kind: "profile", ProfileID: "2", Label: "José María"},
				{ID: "l3", Kind: "seeds", Label: "Rock"},
				{ID: "l4", Kind: "flow", Label: "My Flow"},
			}},
			{ID: "m2", Lanes: []webapi.MixLane{
				{ID: "l1", Kind: "profile", ProfileID: "2", Label: "Rock"}, // typed for a profile without a style
				{ID: "l2", Kind: "seeds", Label: "ana's bananas"},
			}},
			{ID: "m3", Lanes: []webapi.MixLane{{ID: "l1", Kind: "seeds", Label: "Rock"}}},
		},
	})
	want := map[string]string{"Jazz": "Jazz", "José María": "Profile", "Rock": "Profile", "My Flow": "My Flow", "ana's bananas": "Profile's bananas"}
	if len(got) != len(want) {
		t.Errorf("labels %v, want %v", got, want)
	}
	for label, shown := range want {
		if got[label] != shown {
			t.Errorf("label %q reads %q, want %q", label, got[label], shown)
		}
	}
}

// The auth status names the account, which can be the active Family profile.
// Everybody but the desktop UI reads "Profile" there, also when the account
// says it has no profiles: it says so too when they could not be listed.
func TestGuestsNeverReadTheActiveProfileName(t *testing.T) {
	s, eng := newLaneServer(t)
	device := joinDevice(t, s, lanPhone)
	_, token := mintToken(t, s, "remote", "control")
	guests := map[string]call{
		"device":            phone(lanPhone, device, "GET", "/api/auth/status", ""),
		"integration token": phone("192.168.1.70", token, "GET", "/api/auth/status", ""),
	}
	for who, c := range guests {
		r := exec(t, s, c)
		want(t, r, 200, who+": the auth status")
		namesAMember(t, who+": GET /api/auth/status", r.raw)
		for _, shown := range []string{`"name":"Profile"`, `"userId":"5559999"`, `"offer":"Deezer Family"`, `"family":true`, `"loggedIn":true`} {
			if !strings.Contains(r.raw, shown) {
				t.Errorf("%s: the auth status lacks %s: %s", who, shown, r.raw)
			}
		}
	}
	full := exec(t, s, local("GET", "/api/auth/status", ""))
	if !strings.Contains(full.raw, `"name":"Mercurio"`) {
		t.Errorf("desktop UI: the auth status: %s", full.raw)
	}

	eng.single.Store(true)
	for who, c := range guests {
		r := exec(t, s, c)
		namesAMember(t, who+": GET /api/auth/status without profiles", r.raw)
		if !strings.Contains(r.raw, `"name":"Profile"`) || !strings.Contains(r.raw, `"family":false`) {
			t.Errorf("%s: the auth status of an account without profiles: %s", who, r.raw)
		}
	}
	if full := exec(t, s, local("GET", "/api/auth/status", "")); !strings.Contains(full.raw, `"name":"Mercurio"`) {
		t.Errorf("desktop UI: the auth status of an account without profiles: %s", full.raw)
	}
}

// The engine keeps the lane a client sends back with a queue. From anybody
// but the desktop UI it is dropped on the way in: the answer would otherwise
// tell a guessed name (read back as "Profile") from any other text (left out).
func TestGuestsCannotSendALane(t *testing.T) {
	s, eng := newLaneServer(t)
	device := joinDevice(t, s, lanPhone)
	_, token := mintToken(t, s, "remote", "control")
	// The engine's decoder takes the key in any case and escaped.
	const tracks = `[{"id":"1","name":"One","lane":"Mercurio","durationMs":181500},{"id":"2","LANE":"Techno"},{"id":"3","l\u0061ne":"Old Name"},{"id":"4","Lane":["x"]}]`
	for _, c := range []struct{ method, path, body string }{
		{"PUT", "/api/queue", `{"tracks":` + tracks + `,"index":1}`},
		{"POST", "/api/queue/add", `{"tracks":` + tracks + `}`},
		{"POST", "/api/player/play", `{"tracks":` + tracks + `,"index":1}`},
	} {
		what := c.method + " " + c.path
		for who, guest := range map[string]call{
			"device":            phone(lanPhone, device, c.method, c.path, c.body),
			"integration token": phone("192.168.1.70", token, c.method, c.path, c.body),
		} {
			want(t, exec(t, s, guest), 200, who+": "+what)
			got := eng.lastSent()
			if low := strings.ToLower(got); strings.Contains(low, "lane") || strings.Contains(low, "mercurio") || strings.Contains(low, "old name") {
				t.Errorf("%s: %s hands the engine a lane: %s", who, what, got)
			}
			for _, kept := range []string{`"id":"1"`, `"name":"One"`, `"durationMs":181500`, `"id":"2"`, `"id":"3"`, `"id":"4"`} {
				if !strings.Contains(got, kept) {
					t.Errorf("%s: %s: the engine's tracks lack %s: %s", who, what, kept, got)
				}
			}
		}
		want(t, exec(t, s, local(c.method, c.path, c.body)), 200, "desktop UI: "+what)
		if got := eng.lastSent(); !strings.Contains(got, `"lane":"Mercurio"`) || !strings.Contains(got, `"LANE":"Techno"`) {
			t.Errorf("desktop UI: %s: the engine's tracks: %s", what, got)
		}
	}
	// What is not JSON is still the engine API's to refuse.
	want(t, exec(t, s, phone(lanPhone, device, "PUT", "/api/queue", `{"tracks":[`)), 400, "device: a broken body")
}

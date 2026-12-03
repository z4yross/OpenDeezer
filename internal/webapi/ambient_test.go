package webapi

import (
	"bufio"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type ambientEngine struct {
	*fakeEngine
	amu     sync.Mutex
	enabled bool
	inks    []string
	fail    error
	calls   []bool
}

func (a *ambientEngine) AmbientStatus() AmbientStatus {
	a.amu.Lock()
	defer a.amu.Unlock()
	if !a.enabled {
		return AmbientStatus{}
	}
	return AmbientStatus{Enabled: true, TrackID: "101", Inks: a.inks}
}

func (a *ambientEngine) SetAmbientEnabled(on bool) error {
	a.amu.Lock()
	defer a.amu.Unlock()
	a.calls = append(a.calls, on)
	if a.fail != nil {
		return a.fail
	}
	a.enabled = on
	return nil
}

func TestAmbientRoutes(t *testing.T) {
	a := &ambientEngine{fakeEngine: &fakeEngine{}, inks: []string{"#ff5a36", "#3d39e0", "#ffb347"}}
	h := New(a, Options{})
	status := func(raw string) AmbientStatus {
		t.Helper()
		var s AmbientStatus
		if err := json.Unmarshal([]byte(raw), &s); err != nil {
			t.Fatalf("decode %q: %v", raw, err)
		}
		return s
	}

	code, _, raw := doWith(t, h, "GET", "/api/ambient", "", nil)
	if code != 200 || status(raw).Enabled || !strings.Contains(raw, `"inks":[]`) {
		t.Fatalf("GET: %d %s (inks must be [] while off, never null)", code, raw)
	}
	code, _, raw = doWith(t, h, "PATCH", "/api/ambient", `{"enabled":true}`, nil)
	if s := status(raw); code != 200 || !s.Enabled || len(s.Inks) != 3 || s.TrackID != "101" {
		t.Fatalf("PATCH on: %d %s", code, raw)
	}
	n := len(a.calls)
	for _, body := range []string{`{}`, `{"enabled":1}`, `[]`} {
		if code, _, raw := doWith(t, h, "PATCH", "/api/ambient", body, nil); code != 400 {
			t.Errorf("PATCH %s: %d %s, want 400", body, code, raw)
		}
	}
	if len(a.calls) != n {
		t.Errorf("a bad request reached the engine: %v", a.calls[n:])
	}
	a.fail = errors.New("disk full")
	if code, _, raw := doWith(t, h, "PATCH", "/api/ambient", `{"enabled":false}`, nil); code < 400 {
		t.Errorf("failing save: %d %s", code, raw)
	}

	plain := New(&fakeEngine{}, Options{})
	for _, m := range []string{"GET", "PATCH"} {
		if code, _, raw := doWith(t, plain, m, "/api/ambient", `{"enabled":true}`, nil); code != 501 {
			t.Errorf("%s without ambient: %d %s", m, code, raw)
		}
	}
}

// TestAmbientInStateAndEvents: GET /api/state and the event stream carry the
// status of an engine that has the switch, and nothing for one that has not.
func TestAmbientInStateAndEvents(t *testing.T) {
	a := &ambientEngine{fakeEngine: &fakeEngine{}, enabled: true, inks: []string{"#111111", "#222222", "#333333"}}
	for _, eng := range []Engine{a, &fakeEngine{}} {
		_, has := eng.(Ambient)
		_, _, raw := doWith(t, New(eng, Options{}), "GET", "/api/state", "", nil)
		if got := strings.Contains(raw, `"ambient":{"enabled":true,"trackId":"101","inks":["#111111","#222222","#333333"]}`); got != has {
			t.Errorf("state with ambient=%v: %s", has, raw)
		}
	}

	h := New(a, Options{})
	srv := httptest.NewServer(h)
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	ambient := make(chan string, 16)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		next := false
		for sc.Scan() {
			line := sc.Text()
			if line == "event: ambient" {
				next = true
				continue
			}
			if next && strings.HasPrefix(line, "data: ") {
				ambient <- strings.TrimPrefix(line, "data: ")
				next = false
			}
		}
	}()
	wait := func() string {
		t.Helper()
		select {
		case s := <-ambient:
			return s
		case <-time.After(3 * time.Second):
			t.Fatal("no ambient event")
			return ""
		}
	}
	if s := wait(); !strings.Contains(s, `"enabled":true`) {
		t.Fatalf("first ambient event: %s", s)
	}
	// Switching off through the route is pushed at once.
	if code, _, raw := doWith(t, h, "PATCH", "/api/ambient", `{"enabled":false}`, nil); code != 200 {
		t.Fatalf("PATCH: %d %s", code, raw)
	}
	if s := wait(); s != `{"enabled":false,"trackId":"","inks":[]}` {
		t.Fatalf("after off: %s", s)
	}
}

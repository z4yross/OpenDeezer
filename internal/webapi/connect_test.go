package webapi

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type connectEngine struct {
	*fakeEngine
	calls []string
}

func (c *connectEngine) ConnectStatus() ConnectStatus {
	return ConnectStatus{Available: true, Enabled: true, Running: true, Devices: []any{}, Requests: []any{}}
}
func (c *connectEngine) ConnectUpdate(p ConnectPatch) error {
	c.calls = append(c.calls, "update")
	return nil
}
func (c *connectEngine) ConnectReset() error { c.calls = append(c.calls, "reset"); return nil }
func (c *connectEngine) ConnectJoin() error  { c.calls = append(c.calls, "join"); return nil }
func (c *connectEngine) ConnectJoinCancel()  { c.calls = append(c.calls, "cancel") }
func (c *connectEngine) ConnectApprove(id, code string) error {
	c.calls = append(c.calls, "approve "+id+" "+code)
	return nil
}
func (c *connectEngine) ConnectReject(id string) error {
	c.calls = append(c.calls, "reject "+id)
	return nil
}
func (c *connectEngine) ConnectCommand(id, name string, args json.RawMessage) error {
	c.calls = append(c.calls, "command "+id+" "+name+" "+string(args))
	return nil
}
func (c *connectEngine) ConnectQueue(id string) (any, error) {
	return map[string]any{"version": 1, "index": 0, "tracks": []any{}}, nil
}
func (c *connectEngine) ConnectTransfer(from, to string) error {
	c.calls = append(c.calls, "transfer "+from+" "+to)
	return nil
}

func (c *connectEngine) ConnectInvite(id string) (ConnectInvite, error) {
	c.calls = append(c.calls, "invite "+id)
	return ConnectInvite{Enabled: true, URL: "http://192.168.1.20:8080/join#k=x", QR: "data:image/png;base64,AA", Opened: true}, nil
}
func (c *connectEngine) ConnectInviteStatus(id string) (ConnectInvite, error) {
	c.calls = append(c.calls, "invite status "+id)
	return ConnectInvite{}, nil
}
func (c *connectEngine) ConnectInviteClose(id string) (ConnectInvite, error) {
	c.calls = append(c.calls, "invite close "+id)
	return ConnectInvite{}, nil
}

func TestConnectRoutes(t *testing.T) {
	const dev = "0123456789abcdef"
	c := &connectEngine{fakeEngine: &fakeEngine{}}
	h := New(c, Options{})
	call := func(method, path, body string) (int, string) {
		t.Helper()
		code, _, raw := doWith(t, h, method, path, body, nil)
		return code, raw
	}
	ok := []struct{ method, path, body, want string }{
		{"GET", "/api/connect", "", ""},
		{"PATCH", "/api/connect", `{"enabled":true,"name":"PC"}`, "update"},
		{"POST", "/api/connect/reset", `{}`, "reset"},
		{"POST", "/api/connect/join", `{}`, "join"},
		{"DELETE", "/api/connect/join", "", "cancel"},
		{"POST", "/api/connect/requests/" + dev, `{"code":"012345"}`, "approve " + dev + " 012345"},
		{"DELETE", "/api/connect/requests/" + dev, "", "reject " + dev},
		{"POST", "/api/connect/devices/" + dev + "/command", `{"name":"seek","args":{"positionMs":5}}`, `command ` + dev + ` seek {"positionMs":5}`},
		{"POST", "/api/connect/devices/" + dev + "/command", `{"name":"pause"}`, "command " + dev + " pause "},
		{"GET", "/api/connect/devices/" + dev + "/queue", "", ""},
		{"POST", "/api/connect/transfer", `{"from":"` + dev + `","to":"fedcba9876543210"}`, "transfer " + dev + " fedcba9876543210"},
		{"POST", "/api/connect/devices/" + dev + "/invite", "", "invite " + dev},
		{"DELETE", "/api/connect/devices/" + dev + "/invite", "", "invite close " + dev},
		{"GET", "/api/connect/devices/" + dev + "/invite", "", "invite status " + dev},
	}
	for _, tc := range ok {
		before := len(c.calls)
		code, raw := call(tc.method, tc.path, tc.body)
		if code != 200 {
			t.Errorf("%s %s: %d %s", tc.method, tc.path, code, raw)
			continue
		}
		if tc.want != "" && (len(c.calls) != before+1 || c.calls[before] != tc.want) {
			t.Errorf("%s %s: engine got %v, want %q", tc.method, tc.path, c.calls[before:], tc.want)
		}
	}

	bad := []struct{ method, path, body string }{
		{"POST", "/api/connect/requests/0123", `{"code":"012345"}`},
		{"POST", "/api/connect/requests/0123456789ABCDEF", `{"code":"012345"}`},
		{"POST", "/api/connect/requests/" + dev, `{"code":"12345"}`},
		{"POST", "/api/connect/requests/" + dev, `{"code":"12345a"}`},
		{"POST", "/api/connect/devices/" + dev + "/command", `{"name":"take_over","args":{}}`},
		{"POST", "/api/connect/devices/" + dev + "/command", `{"name":"format_disk"}`},
		{"POST", "/api/connect/devices/" + dev + "/command", `{"name":"seek","args":[1]}`},
		{"POST", "/api/connect/transfer", `{"from":"` + dev + `","to":"` + dev + `"}`},
		{"POST", "/api/connect/transfer", `{"from":"` + dev + `"}`},
		{"POST", "/api/connect/devices/0123/invite", ""},
		// The invite has its own route: never a command.
		{"POST", "/api/connect/devices/" + dev + "/command", `{"name":"invite_get"}`},
		{"POST", "/api/connect/devices/" + dev + "/command", `{"name":"invite_close"}`},
		{"POST", "/api/connect/devices/" + dev + "/command", `{"name":"invite_status"}`},
	}
	n := len(c.calls)
	for _, tc := range bad {
		if code, raw := call(tc.method, tc.path, tc.body); code != 400 {
			t.Errorf("%s %s %s: %d %s, want 400", tc.method, tc.path, tc.body, code, raw)
		}
	}
	if len(c.calls) != n {
		t.Errorf("a bad request reached the engine: %v", c.calls[n:])
	}

	// An engine without Connect answers 501.
	plain := New(&fakeEngine{}, Options{})
	if code, _, raw := doWith(t, plain, "GET", "/api/connect", "", nil); code != 501 {
		t.Errorf("without Connect: %d %s", code, raw)
	}
}

func TestConnectInviteBody(t *testing.T) {
	const dev = "0123456789abcdef"
	h := New(&connectEngine{fakeEngine: &fakeEngine{}}, Options{})
	code, _, raw := doWith(t, h, "POST", "/api/connect/devices/"+dev+"/invite", "", nil)
	if code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	var got ConnectInvite
	if err := json.Unmarshal([]byte(raw), &got); err != nil || !got.Enabled || !got.Opened || got.URL == "" || got.QR == "" {
		t.Fatalf("body %s (%v)", raw, err)
	}
	// Connect without invites (an engine of an older shape) answers 501.
	type connectOnly struct{ Connect }
	old := New(struct {
		*fakeEngine
		connectOnly
	}{&fakeEngine{}, connectOnly{&connectEngine{fakeEngine: &fakeEngine{}}}}, Options{})
	if code, _, raw := doWith(t, old, "POST", "/api/connect/devices/"+dev+"/invite", "", nil); code != 501 {
		t.Errorf("without invites: %d %s", code, raw)
	}
}

// TestEventsConnect: the stream carries the devices only to a caller the
// host lets read them.
func TestEventsConnect(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		c := &connectEngine{fakeEngine: &fakeEngine{}}
		h := New(c, Options{ConnectEvents: func(*http.Request) bool { return allowed }})
		srv := httptest.NewServer(h)
		resp, err := http.Get(srv.URL + "/api/events")
		if err != nil {
			t.Fatal(err)
		}
		names := make(chan string, 16)
		go func() {
			defer close(names)
			sc := bufio.NewScanner(resp.Body)
			for sc.Scan() {
				if line := sc.Text(); strings.HasPrefix(line, "event: ") {
					names <- strings.TrimPrefix(line, "event: ")
				}
			}
		}()
		got := map[string]bool{}
		timeout := time.After(1500 * time.Millisecond)
	read:
		for {
			select {
			case n, ok := <-names:
				if !ok {
					break read
				}
				got[n] = true
			case <-timeout:
				break read
			}
		}
		resp.Body.Close()
		srv.Close()
		if got["connect"] != allowed || !got["state"] {
			t.Fatalf("allowed=%v: events %v", allowed, got)
		}
	}
}

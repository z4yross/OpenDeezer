package webhost

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/websession"
)

// Device labels: the name a joined device is listed under.

func TestDeviceLabels(t *testing.T) {
	for _, tc := range []struct{ name, ua, want string }{
		{"Juli's phone", "whatever", "Juli's phone"},
		{"  Kitchen\ttablet \n", "", "Kitchen tablet"},
		{"evil\x00\x1b[31m\u202ename\u200b", "", "evil[31mname"},
		{strings.Repeat("é", 100), "", strings.Repeat("é", 40)},
		{"\x00\x01 \t", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_4 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.4 Mobile/15E148 Safari/604.1", "Safari on iPhone"},
		{"", "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Mobile Safari/537.36", "Chrome on Android"},
		{"", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36 Edg/124.0.0.0", "Edge on Windows"},
		{"", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:125.0) Gecko/20100101 Firefox/125.0", "Firefox on Mac"},
		{"", "Mozilla/5.0 (iPad; CPU OS 17_4 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/124.0 Mobile/15E148 Safari/604.1", "Chrome on iPad"},
		{"", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0.0.0 Safari/537.36", "Chrome on Linux"},
		{"", "curl/8.7.1", "Unknown device"},
		{"", "", "Unknown device"},
		{"", "<script>alert(1)</script> Android", "Android"},
	} {
		got := deviceLabel(tc.name, tc.ua)
		if got != tc.want {
			t.Errorf("deviceLabel(%q, %q) = %q, want %q", tc.name, tc.ua, got, tc.want)
		}
		if len([]rune(got)) > maxDeviceLabel {
			t.Errorf("label too long: %q", got)
		}
	}

	s, _ := newTestServer(t, nil)
	key := syncOn(t, s)
	pair := func(body, ua string) reply {
		req := httptest.NewRequest("POST", "http://"+lanHost+"/api/sync/join", strings.NewReader(fmt.Sprintf(body, key)))
		req.RemoteAddr = lanPhone + ":40000"
		if ua != "" {
			req.Header.Set("User-Agent", ua)
		}
		rr := httptest.NewRecorder()
		s.ServeHTTP(rr, req)
		out := reply{code: rr.Code, raw: rr.Body.String()}
		_ = jsonUnmarshal(rr.Body.Bytes(), &out.body)
		return out
	}
	named := pair(`{"key":%q,"name":"  Juli's\u0007 phone  "}`, "Mozilla/5.0 (iPhone) Safari/604.1")
	want(t, named, 200, "join with a name")
	if named.str("label") != "Juli's phone" {
		t.Fatalf("join answer: label %q", named.str("label"))
	}
	if r := exec(t, s, phone(lanPhone, named.str("token"), "GET", "/api/session", "")); r.str("label") != "Juli's phone" {
		t.Fatalf("whoami of a named device: %s", r.raw)
	}
	derived := pair(`{"key":%q}`, "Mozilla/5.0 (Linux; Android 14) Chrome/124.0 Mobile Safari/537.36")
	if derived.str("label") != "Chrome on Android" {
		t.Fatalf("join answer without a name: label %q", derived.str("label"))
	}
	want(t, pair(`{"key":%q,"name":42}`, ""), 400, "a name that is not a string")

	before := time.Now().Add(-time.Second)
	want(t, exec(t, s, phone(lanPhone, derived.str("token"), "GET", "/api/player", "")), 200, "a request from the second device")
	r := exec(t, s, local("GET", "/api/remote/sessions", ""))
	rows := r.body["sessions"].([]any)
	if len(rows) != 2 {
		t.Fatalf("sessions: %s", r.raw)
	}
	labels := map[string]bool{}
	for _, row := range rows {
		row := row.(map[string]any)
		labels[row["label"].(string)] = true
		seen, err := time.Parse(time.RFC3339Nano, row["lastSeen"].(string))
		if err != nil || seen.Before(before) {
			t.Fatalf("lastSeen of %v: %v", row["label"], row["lastSeen"])
		}
		if row["role"] != "device" || row["remoteIp"] != lanPhone || row["id"] == "" {
			t.Fatalf("session row: %v", row)
		}
		if _, old := row["nick"]; old {
			t.Fatalf("a session row still has a nickname: %v", row)
		}
	}
	if !labels["Juli's phone"] || !labels["Chrome on Android"] {
		t.Fatalf("labels in the device list: %v", labels)
	}
	// Labels go with their sessions.
	s.Sessions().RevokeRole(websession.RoleDevice)
	s.mu.Lock()
	left := len(s.labels)
	s.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d labels outlived their sessions", left)
	}
}

var _ = http.MethodGet

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

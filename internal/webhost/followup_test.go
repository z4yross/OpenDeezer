package webhost

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/websession"
)

// Tests for the follow-ups found while building the party UI: end reasons,
// unban, device labels.

type liveGuest struct {
	token, sid string
	// rest reads the stream to its end and returns what was left on it.
	rest func() string
}

// openPartyStream opens a party event stream with the given session token over
// a real connection, waits for the first snapshot and returns a reader for the
// remainder.
func openPartyStream(t *testing.T, ts *httptest.Server, token string) func() string {
	t.Helper()
	ticket := postJSON(t, ts.URL+"/api/sse-ticket", token, "").str("ticket")
	resp, br := openStream(t, context.Background(), ts.URL+"/api/party/events?ticket="+ticket, "")
	if resp.StatusCode != 200 {
		t.Fatalf("party stream: %d", resp.StatusCode)
	}
	if ev, _ := nextEvent(br); ev != "party" {
		t.Fatalf("first event %q", ev)
	}
	return func() string {
		out := make(chan string, 1)
		go func() { b, _ := io.ReadAll(br); out <- string(b) }()
		select {
		case v := <-out:
			return v
		case <-time.After(3 * time.Second):
			t.Fatal("the stream stayed open")
			return ""
		}
	}
}

func liveJoin(t *testing.T, s *Server, ts *httptest.Server, code, nick string) liveGuest {
	t.Helper()
	r := postJSON(t, ts.URL+"/api/party/join", "", fmt.Sprintf(`{"code":%q,"nick":%q}`, code, nick))
	want(t, r, 200, "join as "+nick)
	g := liveGuest{token: r.str("token")}
	for _, sess := range s.Sessions().Sessions() {
		if sess.Nick == r.str("nick") {
			g.sid = sess.ID
		}
	}
	g.rest = openPartyStream(t, ts, g.token)
	return g
}

func wantEnd(t *testing.T, tail, reason, what string) {
	t.Helper()
	line := `data: {"reason":"` + reason + `"}`
	if !strings.Contains(tail, "event: end\n"+line+"\n") {
		t.Fatalf("%s: want an end event with reason %q, got %q", what, reason, tail)
	}
	if strings.Count(tail, "event: end") != 1 {
		t.Fatalf("%s: more than one end event: %q", what, tail)
	}
}

func TestPartyStreamEndReasons(t *testing.T) {
	now := time.Now()
	var clockMu sync.Mutex
	clock := func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return now }
	s, _ := newTestServer(t, func(c *Config) {
		c.Sessions.Clock = clock
		c.Sessions.JoinBurstPerIP = 100 // every guest here comes from 127.0.0.1
	})
	ts := httptest.NewServer(s)
	defer ts.Close()
	code := startParty(t, s, "")
	pub := func(sid string) string {
		id, ok := s.currentParty().PublicID(sid)
		if !ok {
			t.Fatalf("no public id for a live guest")
		}
		return id
	}

	// kicked
	g := liveJoin(t, s, ts, code, "Kay")
	want(t, exec(t, s, local("POST", "/api/party/guests/"+pub(g.sid)+"/kick", "")), 200, "kick")
	wantEnd(t, g.rest(), EndKicked, "kicked guest")

	// left: the guest signs out (from another tab, say)
	g = liveJoin(t, s, ts, code, "Lea")
	r := exec(t, s, call{method: "DELETE", path: "/api/session", token: g.token})
	want(t, r, 200, "sign out")
	wantEnd(t, g.rest(), EndLeft, "guest who left")

	// revoked: the host removes the session from the device list
	g = liveJoin(t, s, ts, code, "Rex")
	want(t, exec(t, s, local("DELETE", "/api/remote/sessions/"+g.sid, "")), 200, "revoke")
	wantEnd(t, g.rest(), EndRevoked, "revoked guest")

	// replaced: an address holds two sessions; a third join ends the oldest
	first := liveJoin(t, s, ts, code, "One")
	second := liveJoin(t, s, ts, code, "Two")
	third := liveJoin(t, s, ts, code, "Three")
	wantEnd(t, first.rest(), EndReplaced, "session replaced by a newer join")

	// expired: the session's lifetime runs out
	clockMu.Lock()
	now = now.Add(25 * time.Hour)
	clockMu.Unlock()
	s.Sessions().Reap()
	wantEnd(t, second.rest(), EndExpired, "expired session")
	wantEnd(t, third.rest(), EndExpired, "expired session")

	// A paired device watching the party is told when it is revoked.
	pairCode := exec(t, s, local("POST", "/api/remote/pairing", "")).body["pairing"].(map[string]any)["code"].(string)
	hostToken := postJSON(t, ts.URL+"/api/pair", "", `{"code":"`+pairCode+`"}`).str("token")
	hostRest := openPartyStream(t, ts, hostToken)
	if n := exec(t, s, local("DELETE", "/api/remote/sessions", "")).body["revoked"]; n != float64(1) {
		t.Fatalf("revoked %v devices", n)
	}
	wantEnd(t, hostRest(), EndRevoked, "revoked device")
}

func TestBannedGuestIsToldSo(t *testing.T) {
	s, _ := newTestServer(t, nil)
	ts := httptest.NewServer(s)
	defer ts.Close()
	code := startParty(t, s, "")
	// A ban needs a non-loopback address, which a test connection does not
	// have: join through the handler, stream over the socket with the token.
	token := joinParty(t, s, "192.168.1.66", code, "Eve")
	rest := openPartyStream(t, ts, token)
	sid := s.Sessions().Sessions()[0].ID
	pub, _ := s.currentParty().PublicID(sid)
	want(t, exec(t, s, local("POST", "/api/party/guests/"+pub+"/ban", "")), 200, "ban")
	wantEnd(t, rest(), EndBanned, "banned guest")

	// From loopback a ban is only a kick, and says so.
	g := liveJoin(t, s, ts, code, "Lou")
	pub, _ = s.currentParty().PublicID(g.sid)
	want(t, exec(t, s, local("POST", "/api/party/guests/"+pub+"/ban", "")), 200, "ban a loopback guest")
	wantEnd(t, g.rest(), EndKicked, "loopback guest")
}

// Ending the party reaches every guest stream with the final snapshot and the
// reason, before the sessions go.
func TestEndingThePartyTellsEveryGuest(t *testing.T) {
	for round := 0; round < 10; round++ {
		s, _ := newTestServer(t, func(c *Config) { c.Sessions.JoinBurstPerIP = 100; c.Sessions.MaxGuestsPerIP = 10 })
		ts := httptest.NewServer(s)
		code := startParty(t, s, "")
		var guests []liveGuest
		for i := 0; i < 4; i++ {
			guests = append(guests, liveJoin(t, s, ts, code, fmt.Sprintf("G%d", i)))
		}
		// The host watches too (desktop UI: a local ticket).
		ticket := exec(t, s, local("POST", "/api/sse-ticket", "")).str("ticket")
		resp, br := openStream(t, context.Background(), ts.URL+"/api/party/events?ticket="+ticket, "")
		if resp.StatusCode != 200 {
			t.Fatalf("host stream: %d", resp.StatusCode)
		}
		want(t, exec(t, s, local("DELETE", "/api/party", "")), 200, "end the party")
		for _, g := range guests {
			tail := g.rest()
			wantEnd(t, tail, EndEnded, "guest of an ended party")
			if !strings.Contains(tail, `"ended":true`) {
				t.Fatalf("round %d: no final snapshot before the end event: %q", round, tail)
			}
			if r := postJSON(t, ts.URL+"/api/party/snapshot", g.token, ""); r.code != 401 {
				t.Fatalf("guest token after the party: %d", r.code)
			}
		}
		b, _ := io.ReadAll(br)
		wantEnd(t, string(b), EndEnded, "host stream of an ended party")
		ts.Close()
	}
}

func TestUnban(t *testing.T) {
	s, _ := newTestServer(t, nil)
	code := startParty(t, s, "")
	const ip = "192.168.1.66"
	eve := joinParty(t, s, ip, code, "Eve")
	ana := joinParty(t, s, lanPhone, code, "Ana")
	_ = eve
	var evePub string
	for _, g := range exec(t, s, local("GET", "/api/party/snapshot", "")).body["guests"].([]any) {
		if g := g.(map[string]any); g["nick"] == "Eve" {
			evePub = g["id"].(string)
		}
	}
	want(t, exec(t, s, local("POST", "/api/party/guests/"+evePub+"/ban", "")), 200, "ban")

	r := exec(t, s, local("GET", "/api/party", ""))
	bans := r.body["banned"].([]any)
	if len(bans) != 1 {
		t.Fatalf("ban list: %s", r.raw)
	}
	ban := bans[0].(map[string]any)
	id, _ := ban["id"].(string)
	if ban["address"] != ip || ban["nick"] != "Eve" || len(ban) != 3 {
		t.Fatalf("ban entry: %v", ban)
	}
	if len(id) != 17 || id[0] != 'b' || strings.Contains(id, "192") || strings.Contains(id, ".") {
		t.Fatalf("the ban id must be opaque: %q", id)
	}
	// Guests learn nothing about bans: not the list, not the id, not the address.
	snap := exec(t, s, phone(lanPhone, ana, "GET", "/api/party/snapshot", "")).raw
	if strings.Contains(snap, id) || strings.Contains(snap, ip) || strings.Contains(snap, "banned") {
		t.Fatalf("ban details in a guest snapshot: %s", snap)
	}
	want(t, exec(t, s, phone(lanPhone, ana, "DELETE", "/api/party/bans/"+id, "")), 403, "guest lifting a ban")
	want(t, exec(t, s, phone(lanPhone, "", "DELETE", "/api/party/bans/"+id, "")), 401, "anonymous lifting a ban")
	want(t, exec(t, s, phone(ip, "", "POST", "/api/party/join", `{"code":"`+code+`","nick":"Eve"}`)), 403, "banned address")

	want(t, exec(t, s, local("DELETE", "/api/party/bans/b0000000000000000", "")), 404, "unknown ban id")
	want(t, exec(t, s, local("DELETE", "/api/party/bans/"+ip, "")), 404, "the address is not an id")
	r = exec(t, s, local("DELETE", "/api/party/bans/"+id, ""))
	want(t, r, 200, "unban")
	if len(r.body["banned"].([]any)) != 0 || r.body["active"] != true {
		t.Fatalf("party info after the unban: %s", r.raw)
	}
	want(t, exec(t, s, local("DELETE", "/api/party/bans/"+id, "")), 404, "unban twice")
	// Lifting the ban lets the address join again; it does not restore a session.
	want(t, exec(t, s, phone(ip, eve, "GET", "/api/party/snapshot", "")), 401, "old token after the unban")
	joinParty(t, s, ip, code, "Eve")

	// Ids are per party: the same address in another party gets another id.
	if banID("p1", ip) == banID("p2", ip) || banID("p1", ip) != banID("p1", ip) {
		t.Fatal("ban ids must be stable within a party and differ between parties")
	}
	want(t, exec(t, s, local("DELETE", "/api/party", "")), 200, "end")
	want(t, exec(t, s, local("DELETE", "/api/party/bans/"+id, "")), 404, "unban without a party")
}

func TestDeviceLabels(t *testing.T) {
	for _, tc := range []struct{ name, ua, want string }{
		{"Juli's phone", "whatever", "Juli's phone"},
		{"  Kitchen\ttablet \n", "", "Kitchen tablet"},
		{"evil\x00\x1b[31m‮name​", "", "evil[31mname"},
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
	pair := func(body, ua string) reply {
		code := exec(t, s, local("POST", "/api/remote/pairing", "")).body["pairing"].(map[string]any)["code"].(string)
		req := httptest.NewRequest("POST", "http://"+lanHost+"/api/pair", strings.NewReader(fmt.Sprintf(body, code)))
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
	named := pair(`{"code":%q,"name":"  Juli's\u0007 phone  "}`, "Mozilla/5.0 (iPhone) Safari/604.1")
	want(t, named, 200, "pair with a name")
	if named.str("label") != "Juli's phone" {
		t.Fatalf("pair answer: %s", named.raw)
	}
	derived := pair(`{"code":%q}`, "Mozilla/5.0 (Linux; Android 14) Chrome/124.0 Mobile Safari/537.36")
	if derived.str("label") != "Chrome on Android" {
		t.Fatalf("pair answer without a name: %s", derived.raw)
	}
	want(t, pair(`{"code":%q,"name":42}`, ""), 400, "a name that is not a string")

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
		if row["role"] != "host" || row["remoteIp"] != lanPhone || row["id"] == "" {
			t.Fatalf("session row: %v", row)
		}
	}
	if !labels["Juli's phone"] || !labels["Chrome on Android"] {
		t.Fatalf("labels in the device list: %v", labels)
	}
	// A guest row has a nickname and no label.
	code := startParty(t, s, "")
	joinParty(t, s, "192.168.1.77", code, "Ana")
	for _, row := range exec(t, s, local("GET", "/api/remote/sessions", "")).body["sessions"].([]any) {
		if row := row.(map[string]any); row["role"] == "guest" && (row["label"] != "" || row["nick"] != "Ana") {
			t.Fatalf("guest row: %v", row)
		}
	}
	// Labels go with their sessions.
	s.Sessions().RevokeRole(websession.RoleHost)
	s.mu.Lock()
	left := len(s.labels)
	s.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d labels outlived their sessions", left)
	}
}

var _ = http.MethodGet

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

// The index of a move is the entry's final position in the snapshot's
// entries, the pinned entry included and immovable.
func TestMoveIndexSemantics(t *testing.T) {
	s, _ := newTestServer(t, nil)
	code := startParty(t, s, `{"rules":{"takeTurns":false,"votes":false,"maxPendingPerGuest":0}}`)
	_ = code
	ids := map[string]string{}
	for _, tid := range []string{"1", "2", "3", "4"} {
		// The host proposes: guests are limited to a few lookups in a row.
		r := exec(t, s, local("POST", "/api/party/proposals", `{"trackId":"`+tid+`"}`))
		want(t, r, 200, "propose "+tid)
		ids[tid] = r.str("entryId")
	}
	type row struct {
		track    string
		position float64
		pinned   bool
	}
	entries := func() (out []row, order string) {
		var parts []string
		for _, e := range exec(t, s, local("GET", "/api/party/snapshot", "")).body["entries"].([]any) {
			e := e.(map[string]any)
			r := row{e["track"].(map[string]any)["id"].(string), e["position"].(float64), e["pinned"] == true}
			out = append(out, r)
			parts = append(parts, r.track)
		}
		return out, strings.Join(parts, ",")
	}
	// The coordinator pins the first entry as soon as it exists.
	waitFor(t, "the first entry to be pinned", func() bool { rows, _ := entries(); return len(rows) == 4 && rows[0].pinned })
	rows, order := entries()
	if order != "1,2,3,4" {
		t.Fatalf("initial order: %s", order)
	}
	for i, r := range rows {
		if r.position != float64(i) {
			t.Fatalf("position of entries[%d] is %v", i, r.position)
		}
	}
	move := func(track string, index int) reply {
		return exec(t, s, local("POST", "/api/party/entries/"+ids[track]+"/move", fmt.Sprintf(`{"index":%d}`, index)))
	}
	want(t, move("4", 2), 200, "move to index 2")
	if _, order := entries(); order != "1,2,4,3" {
		t.Fatalf("after moving 4 to index 2: %s", order)
	}
	want(t, move("3", 0), 200, "move to index 0 with a pinned entry")
	if _, order := entries(); order != "1,3,2,4" {
		t.Fatalf("index 0 must mean right after the pinned entry: %s", order)
	}
	want(t, move("3", 99), 200, "move past the end")
	if _, order := entries(); order != "1,2,4,3" {
		t.Fatalf("an index past the end must mean last: %s", order)
	}
	r := move("1", 2)
	if r.code != 403 || r.str("error") != "not_allowed" || r.str("reason") != "pinned" {
		t.Fatalf("moving the pinned entry: %d %s", r.code, r.raw)
	}
	want(t, move("2", -1), 400, "negative index")
	want(t, exec(t, s, local("POST", "/api/party/entries/e999/move", `{"index":0}`)), 404, "unknown entry")
}

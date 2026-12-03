//go:build webapp

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
)

const famTestARL = "not-a-real-arl"

// familyGateway stands in for gw-light: each sid is bound to a member and
// user.loginMulti rebinds it, as on Deezer. Shapes as recorded from a live
// Family account, values invented.
type familyGateway struct {
	mu      sync.Mutex
	n       int
	sidUser map[string]string
	multi   []string // account ids user.loginMulti was asked for
	down    bool     // answer 500 with no body
}

var famTestNames = map[string]string{"1001": "Admin", "1002": "Kid", "1003": "Teen"}

func (g *familyGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.down {
		http.Error(w, "", http.StatusInternalServerError)
		return
	}
	body, _ := io.ReadAll(r.Body)
	sid := ""
	if ck, err := r.Cookie("sid"); err == nil {
		sid = ck.Value
	}
	if ck, err := r.Cookie("arl"); err != nil || ck.Value != famTestARL {
		fmt.Fprint(w, `{"error":[],"results":{"checkForm":"","USER":{"USER_ID":0}}}`)
		return
	}
	switch r.URL.Query().Get("method") {
	case "deezer.getUserData":
		if sid == "" {
			g.n++
			sid = fmt.Sprintf("sid-%d", g.n)
			g.sidUser[sid] = "1001"
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: sid})
		}
		u := g.sidUser[sid]
		fmt.Fprintf(w, `{"error":[],"results":{"checkForm":"tok-%s","USER":{"USER_ID":%s,"BLOG_NAME":%q,"OPTIONS":{"license_token":"lic","web_hq":true},"MULTI_ACCOUNT":{"ENABLED":true,"ACTIVE":true,"CHILD_COUNT":%d,"MAX_CHILDREN":5,"IS_KID":false,"IS_SUB_ACCOUNT":%v,"PARENT":null}}}}`,
			u, u, famTestNames[u], map[bool]int{true: 2, false: 0}[u == "1001"], u != "1001")
	case "deezer.getChildAccounts":
		fmt.Fprint(w, `{"error":[],"results":[
 {"USER_ID":"1001","BLOG_NAME":"Admin","USER_PICTURE":"","IS_KID":false,"PARENT_ID":null,"EXTRA_FAMILY":{"IS_LOGGABLE_AS":true}},
 {"USER_ID":"1002","BLOG_NAME":"Kid","USER_PICTURE":"","IS_KID":true,"PARENT_ID":1001,"EXTRA_FAMILY":{"IS_LOGGABLE_AS":true}},
 {"USER_ID":"1003","BLOG_NAME":"Teen","USER_PICTURE":"","IS_KID":false,"PARENT_ID":1001,"EXTRA_FAMILY":{"IS_LOGGABLE_AS":true}}]}`)
	case "user.loginMulti":
		var in struct {
			AccountID json.Number `json:"account_id"`
		}
		_ = json.Unmarshal(body, &in)
		g.multi = append(g.multi, in.AccountID.String())
		g.sidUser[sid] = in.AccountID.String()
		fmt.Fprint(w, `{"error":[],"results":true}`)
	default:
		fmt.Fprint(w, `{"error":[],"results":{}}`)
	}
}

// redirectDeezer sends every request for www.deezer.com to the test server, so
// the engine's real login code runs against the fake gateway. Anything else is
// refused: these tests must never reach the network.
type redirectDeezer struct{ to *url.URL }

func (rt redirectDeezer) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "www.deezer.com" {
		return nil, fmt.Errorf("unexpected request to %s", r.URL.Host)
	}
	r2 := r.Clone(r.Context())
	r2.URL.Scheme, r2.URL.Host = rt.to.Scheme, rt.to.Host
	return (&http.Transport{}).RoundTrip(r2)
}

func familyTest(t *testing.T) (http.Handler, *familyGateway) {
	t.Helper()
	h := webTestHandler(t)
	g := &familyGateway{sidUser: map[string]string{}}
	ts := httptest.NewServer(g)
	to, _ := url.Parse(ts.URL)
	prevRT, prevAdopt := http.DefaultTransport, adoptSession
	http.DefaultTransport = redirectDeezer{to}
	adoptSession = setTestClient
	t.Cleanup(func() {
		http.DefaultTransport, adoptSession = prevRT, prevAdopt
		ts.Close()
	})
	c := deezer.New(famTestARL)
	if err := c.Login(); err != nil {
		t.Fatalf("login against the fake gateway: %v", err)
	}
	setTestClient(c)
	return h, g
}

func profileIDs(t *testing.T, body map[string]any) (all []string, current string) {
	t.Helper()
	list, _ := body["profiles"].([]any)
	for _, p := range list {
		m := p.(map[string]any)
		for k := range m {
			switch k {
			case "id", "name", "picture", "kid", "admin", "current":
			default:
				t.Errorf("unexpected profile field %q", k)
			}
		}
		all = append(all, m["id"].(string))
		if m["current"] == true {
			current = m["id"].(string)
		}
	}
	return all, current
}

func TestWebAPIProfileSwitchIsAnAccountChange(t *testing.T) {
	h, g := familyTest(t)

	code, body := webDo(t, h, "GET", "/api/auth/status", "")
	account, _ := body["account"].(map[string]any)
	if code != 200 || account["userId"] != "1001" || account["family"] != true {
		t.Fatalf("status before: %d %v", code, body)
	}
	code, body = webDo(t, h, "GET", "/api/auth/profiles", "")
	if all, cur := profileIDs(t, body); code != 200 || strings.Join(all, ",") != "1001,1002,1003" || cur != "1001" {
		t.Fatalf("profiles before: %d %v", code, body)
	}

	// The admin's queue, with an endless source, and a track on screen.
	queueMu.Lock()
	engineQ.Set([]deezer.Track{{ID: "1"}, {ID: "2"}}, 0)
	engineQ.SetSource(queue.Source{Kind: queue.SourceFlow})
	queueMu.Unlock()
	setCurrentTrack(deezer.Track{ID: "1"})
	adminKey, _ := streamKeyOf(curClient(), "1", deezer.QualityHigh)

	code, body = webDo(t, h, "POST", "/api/auth/profile", `{"id":"1002"}`)
	account, _ = body["account"].(map[string]any)
	if code != 200 || body["loggedIn"] != true || account["userId"] != "1002" || account["name"] != "Kid" || account["family"] != true {
		t.Fatalf("switch: %d %v", code, body)
	}
	if c := curClient(); c == nil || c.UserID() != "1002" || c.BaseUserID() != "1001" {
		t.Fatal("the engine's session is not the profile's")
	}
	if ids, _, src, _ := queueState(); ids != "" || src.Endless() {
		t.Fatalf("the previous profile's queue survived the switch: %q %+v", ids, src)
	}
	if cur, _ := currentTrackSnapshot(); cur.ID != "" {
		t.Fatalf("the previous profile's track is still current: %+v", cur)
	}
	if kidKey, _ := streamKeyOf(curClient(), "1", deezer.QualityHigh); kidKey == adminKey {
		t.Fatal("stream keys are shared between profiles")
	}
	if strings.Join(g.multi, ",") != "1002" {
		t.Fatalf("user.loginMulti calls: %v", g.multi)
	}
	_, body = webDo(t, h, "GET", "/api/auth/profiles", "")
	if _, cur := profileIDs(t, body); cur != "1002" {
		t.Fatalf("current profile after the switch: %v", body)
	}

	// Remembered for the next start: two user ids, nothing else.
	dir, _ := config.Dir()
	saved, err := os.ReadFile(filepath.Join(dir, "profile.txt"))
	if err != nil || strings.TrimSpace(string(saved)) != "1001 1002" {
		t.Fatalf("profile.txt = %q (%v)", saved, err)
	}
	if owner, id := config.LoadProfile(); owner != "1001" || id != "1002" {
		t.Fatalf("LoadProfile = %q %q", owner, id)
	}

	// Switching to the active profile is a no-op.
	queueMu.Lock()
	engineQ.Set([]deezer.Track{{ID: "9"}}, 0)
	queueMu.Unlock()
	if code, _ = webDo(t, h, "POST", "/api/auth/profile", `{"id":"1002"}`); code != 200 {
		t.Fatalf("switch to the active profile: %d", code)
	}
	if ids, _, _, _ := queueState(); ids != "9" || len(g.multi) != 1 {
		t.Fatalf("a no-op switch reset the queue (%q) or called Deezer (%v)", ids, g.multi)
	}

	// Back to the account's own user: no user.loginMulti, selection cleared.
	code, body = webDo(t, h, "POST", "/api/auth/profile", `{"id":"1001"}`)
	account, _ = body["account"].(map[string]any)
	if code != 200 || account["userId"] != "1001" || len(g.multi) != 1 {
		t.Fatalf("switch back: %d %v (loginMulti %v)", code, body, g.multi)
	}
	if owner, id := config.LoadProfile(); owner != "" || id != "" {
		t.Fatalf("selection after switching back: %q %q", owner, id)
	}
}

func TestWebAPIProfileSwitchFailuresKeepTheSession(t *testing.T) {
	h, g := familyTest(t)
	queueMu.Lock()
	engineQ.Set([]deezer.Track{{ID: "1"}}, 0)
	queueMu.Unlock()
	before := curClient()

	// An id that is not one of the account's profiles never reaches Deezer.
	for _, id := range []string{"4242", "0", "999999999999"} {
		if code, body := webDo(t, h, "POST", "/api/auth/profile", `{"id":"`+id+`"}`); code != 404 {
			t.Errorf("switch to %s: %d %v, want 404", id, code, body)
		}
	}
	if len(g.multi) != 0 {
		t.Fatalf("user.loginMulti was called for an unknown id: %v", g.multi)
	}

	g.mu.Lock()
	g.down = true
	g.mu.Unlock()
	code, body := webDo(t, h, "POST", "/api/auth/profile", `{"id":"1002"}`)
	if code != 502 && code != 503 {
		t.Fatalf("switch while Deezer fails: %d %v", code, body)
	}
	raw, _ := json.Marshal(body)
	if strings.Contains(string(raw), famTestARL) || strings.Contains(string(raw), "tok-") {
		t.Fatalf("the error leaks a credential: %s", raw)
	}
	if curClient() != before || before.UserID() != "1001" {
		t.Fatal("a failed switch changed the session")
	}
	if ids, _, _, _ := queueState(); ids != "1" {
		t.Fatalf("a failed switch touched the queue: %q", ids)
	}
	if _, id := config.LoadProfile(); id != "" {
		t.Fatalf("a failed switch was remembered: %q", id)
	}
	if code, body := webDo(t, h, "GET", "/api/auth/status", ""); code != 200 || body["loggedIn"] != true || body["loginError"] != "" {
		t.Fatalf("status after a failed switch: %v", body)
	}
}

func TestWebAPIProfilesNeedASession(t *testing.T) {
	h := webTestHandler(t)
	if code, _ := webDo(t, h, "GET", "/api/auth/profiles", ""); code != 401 {
		t.Fatalf("list: %d, want 401", code)
	}
	if code, _ := webDo(t, h, "POST", "/api/auth/profile", `{"id":"2"}`); code != 401 {
		t.Fatalf("switch: %d, want 401", code)
	}
}

// Logout forgets the profile: the next sign-in starts on the account's user.
func TestWebAPILogoutForgetsTheProfile(t *testing.T) {
	h, _ := familyTest(t)
	if code, _ := webDo(t, h, "POST", "/api/auth/profile", `{"id":"1003"}`); code != 200 {
		t.Fatalf("switch: %d", code)
	}
	if _, id := config.LoadProfile(); id != "1003" {
		t.Fatalf("saved profile = %q", id)
	}
	if code, _ := webDo(t, h, "POST", "/api/auth/logout", ""); code != 200 {
		t.Fatalf("logout: %d", code)
	}
	if owner, id := config.LoadProfile(); owner != "" || id != "" {
		t.Fatalf("profile after logout: %q %q", owner, id)
	}
}

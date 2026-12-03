package deezer

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeFamily is a gw-light + auth stand-in that binds each sid to a member,
// the way Deezer does. The response shapes are the ones recorded from a live
// Family account (deezer.getUserData's MULTI_ACCOUNT block, the entries of
// deezer.getChildAccounts), with every value replaced.
type fakeFamily struct {
	t  *testing.T
	ts *httptest.Server

	mu         sync.Mutex
	nextSid    int
	sidUser    map[string]string // sid -> acting user id
	calls      []string          // "method" or "method:arg"
	refuse     bool              // user.loginMulti answers an error
	noSwitch   bool              // user.loginMulti answers ok but does not rebind
	listFails  bool              // deezer.getChildAccounts answers an error
	authBodies []string          // bodies posted to the Pipe sign-in
	jwtUser    string            // userId claim to issue ("" = the requested one)
}

const (
	famARL    = "not-a-real-arl"
	famAdmin  = "1001"
	famChild  = "1002"
	famChild2 = "1003"
	famIndep  = "1004" // a member with its own login: listed, not loggable
)

var famNames = map[string]string{famAdmin: "Admin", famChild: "Kiddo", famChild2: "Teen", famIndep: "Indep"}

// getChildAccounts as recorded: USER_ID is a string, PARENT_ID null for the
// admin and a number for the others, USER_PICTURE "" when there is no avatar.
const famChildAccounts = `[
 {"USER_ID":"1001","BLOG_NAME":"Admin","USER_PICTURE":"0123456789abcdef0123456789abcdef","IS_KID":false,"PARENT_ID":null,"SEX":"M","BIRTHDAY":"1990-01-01","__TYPE__":"user",
  "EXTRA_FAMILY":{"IS_LOGGABLE_AS":true,"IS_DELETABLE":false,"IS_DELINKABLE":false,"IS_PERSONAL_DATA_EDITABLE":true,"IS_EXPLICIT_LEVEL_EDITABLE":true,"TOGGLE_EXPLICIT_CONTROL":false,"CAN_BE_CONVERTED_TO_INDEPENDENT":false,"CAPTION":"Admin"}},
 {"USER_ID":"1002","BLOG_NAME":"Kiddo","USER_PICTURE":"","IS_KID":true,"PARENT_ID":1001,"SEX":"F","BIRTHDAY":"2015-01-01","__TYPE__":"user",
  "EXTRA_FAMILY":{"IS_LOGGABLE_AS":true,"IS_DELETABLE":true,"IS_DELINKABLE":false,"IS_PERSONAL_DATA_EDITABLE":true,"IS_EXPLICIT_LEVEL_EDITABLE":true,"TOGGLE_EXPLICIT_CONTROL":false,"CAN_BE_CONVERTED_TO_INDEPENDENT":true,"CAPTION":""}},
 {"USER_ID":"1003","BLOG_NAME":"Teen","USER_PICTURE":"","IS_KID":false,"PARENT_ID":1001,"SEX":"M","BIRTHDAY":"2008-01-01","__TYPE__":"user",
  "EXTRA_FAMILY":{"IS_LOGGABLE_AS":true,"IS_DELETABLE":true,"IS_DELINKABLE":false,"IS_PERSONAL_DATA_EDITABLE":true,"IS_EXPLICIT_LEVEL_EDITABLE":true,"TOGGLE_EXPLICIT_CONTROL":false,"CAN_BE_CONVERTED_TO_INDEPENDENT":true,"CAPTION":""}},
 {"USER_ID":"1004","BLOG_NAME":"Indep","USER_PICTURE":"","IS_KID":false,"PARENT_ID":1001,"SEX":"F","BIRTHDAY":"1992-01-01","__TYPE__":"user",
  "EXTRA_FAMILY":{"IS_LOGGABLE_AS":false,"IS_DELETABLE":false,"IS_DELINKABLE":true,"IS_PERSONAL_DATA_EDITABLE":false,"IS_EXPLICIT_LEVEL_EDITABLE":false,"TOGGLE_EXPLICIT_CONTROL":false,"CAN_BE_CONVERTED_TO_INDEPENDENT":false,"CAPTION":""}}
]`

func newFakeFamily(t *testing.T) *fakeFamily {
	f := &fakeFamily{t: t, sidUser: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/gw", f.gw)
	mux.HandleFunc("/login/arl", f.auth)
	f.ts = httptest.NewServer(mux)
	t.Cleanup(f.ts.Close)
	return f
}

func (f *fakeFamily) client() *Client {
	c := New(famARL)
	c.gwURLTest = f.ts.URL + "/gw"
	c.pipeAuthURLTest = f.ts.URL + "/login/arl?jo=p&rto=c&i=c"
	c.pipeURLTest = f.ts.URL + "/pipe"
	return c
}

func cookieOf(r *http.Request, name string) string {
	if ck, err := r.Cookie(name); err == nil {
		return ck.Value
	}
	return ""
}

func (f *fakeFamily) gw(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	method := r.URL.Query().Get("method")
	body, _ := io.ReadAll(r.Body)
	if cookieOf(r, "arl") != famARL {
		fmt.Fprint(w, `{"error":[],"results":{"checkForm":"","USER":{"USER_ID":0}}}`)
		return
	}
	sid := cookieOf(r, "sid")
	switch method {
	case "deezer.getUserData":
		if sid == "" { // a request without a session starts one as the ARL's user
			f.nextSid++
			sid = fmt.Sprintf("sid-%d", f.nextSid)
			f.sidUser[sid] = famAdmin
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: sid})
		}
		u := f.sidUser[sid]
		f.calls = append(f.calls, method+":"+u)
		multi := `{"ENABLED":true,"ACTIVE":true,"CHILD_COUNT":4,"MAX_CHILDREN":5,"IS_KID":false,"IS_SUB_ACCOUNT":false,"PARENT":null}`
		if u != famAdmin {
			multi = `{"ENABLED":true,"ACTIVE":true,"CHILD_COUNT":0,"MAX_CHILDREN":0,"IS_KID":false,"IS_SUB_ACCOUNT":true,"PARENT":{"id":1001,"blog_name":"Admin"}}`
		}
		fmt.Fprintf(w, `{"error":[],"results":{"checkForm":"tok-%s-%s","USER":{"USER_ID":%s,"BLOG_NAME":%q,"OPTIONS":{"license_token":"lic-%s","web_hq":true,"web_lossless":true},"MULTI_ACCOUNT":%s},"OFFERS":[{"title":"Deezer Family"}]}}`,
			sid, u, u, famNames[u], u, multi)
	case "deezer.getChildAccounts":
		f.calls = append(f.calls, method+":"+f.sidUser[sid])
		if f.listFails {
			fmt.Fprint(w, `{"error":{"GATEWAY_ERROR":"x"},"results":{}}`)
			return
		}
		fmt.Fprintf(w, `{"error":[],"results":%s}`, famChildAccounts)
	case "user.loginMulti":
		var in struct {
			AccountID json.Number `json:"account_id"`
		}
		if json.Unmarshal(body, &in) != nil || string(body) != `{"account_id":`+in.AccountID.String()+`}` || !validProfileID(in.AccountID.String()) {
			f.t.Errorf("user.loginMulti body = %s, want a numeric account_id", body)
		}
		id := in.AccountID.String()
		f.calls = append(f.calls, method+":"+id)
		if want := "tok-" + sid + "-" + f.sidUser[sid]; r.URL.Query().Get("api_token") != want {
			f.t.Errorf("user.loginMulti api_token does not belong to its session")
		}
		if f.refuse || famNames[id] == "" || id == famIndep {
			fmt.Fprint(w, `{"error":{"DATA_ERROR":"not allowed"},"results":{}}`)
			return
		}
		if !f.noSwitch {
			f.sidUser[sid] = id
		}
		// The real call also sets a jwt cookie; the client must ignore it.
		http.SetCookie(w, &http.Cookie{Name: "jwt", Value: "ignored"})
		fmt.Fprint(w, `{"error":[],"results":true}`)
	default:
		f.calls = append(f.calls, method)
		fmt.Fprint(w, `{"error":[],"results":{}}`)
	}
}

func (f *fakeFamily) auth(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	f.authBodies = append(f.authBodies, r.URL.RawQuery+" "+string(body))
	user := famAdmin
	var in struct {
		ARL       string `json:"arl"`
		AccountID string `json:"account_id"`
	}
	if len(body) > 0 && json.Unmarshal(body, &in) == nil && in.AccountID != "" {
		user = in.AccountID
	}
	if f.jwtUser != "" {
		user = f.jwtUser
	}
	claims := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"userId":%s,"exp":4102444800}`, user)))
	fmt.Fprintf(w, `{"jwt":"h.%s.s"}`, claims)
}

func (f *fakeFamily) callLog() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, " ")
}

func TestLoginWithoutProfileListsTheFamily(t *testing.T) {
	f := newFakeFamily(t)
	c := f.client()
	if err := c.Login(); err != nil {
		t.Fatal(err)
	}
	a := c.Account()
	if a.UserID != famAdmin || !a.Family || c.BaseUserID() != famAdmin {
		t.Fatalf("account = %+v base=%s", a, c.BaseUserID())
	}
	if strings.Contains(f.callLog(), "user.loginMulti") {
		t.Fatalf("no profile selected, yet: %s", f.callLog())
	}
	ps := c.Profiles()
	if len(ps) != 3 {
		t.Fatalf("profiles = %+v, want the 3 loggable ones", ps)
	}
	want := []Profile{
		{ID: famAdmin, Name: "Admin", Picture: "https://e-cdns-images.dzcdn.net/images/user/0123456789abcdef0123456789abcdef/120x120-000000-80-0-0.jpg", Admin: true, Current: true},
		{ID: famChild, Name: "Kiddo", Kid: true},
		{ID: famChild2, Name: "Teen"},
	}
	for i := range want {
		if ps[i] != want[i] {
			t.Errorf("profile %d = %+v, want %+v", i, ps[i], want[i])
		}
	}
	// The wire shape carries nothing but these fields.
	b, _ := json.Marshal(ps[1])
	if string(b) != `{"id":"1002","name":"Kiddo","picture":"","kid":true,"admin":false,"current":false}` {
		t.Errorf("profile JSON = %s", b)
	}
}

func TestLoginEntersTheSelectedProfile(t *testing.T) {
	f := newFakeFamily(t)
	c := f.client()
	if err := c.SetProfile(famAdmin, famChild); err != nil {
		t.Fatal(err)
	}
	if err := c.Login(); err != nil {
		t.Fatal(err)
	}
	a := c.Account()
	if a.UserID != famChild || a.Name != "Kiddo" || !a.Family || c.BaseUserID() != famAdmin {
		t.Fatalf("account = %+v base=%s", a, c.BaseUserID())
	}
	if got, want := f.callLog(), "deezer.getUserData:1001 deezer.getChildAccounts:1001 user.loginMulti:1002 deezer.getUserData:1002"; got != want {
		t.Fatalf("calls = %s\nwant    %s", got, want)
	}
	// The committed tokens are the profile's, on the session that was switched.
	if c.apiTok() != "tok-sid-1-1002" || c.licTok() != "lic-1002" || c.cookie() != "arl="+famARL+"; sid=sid-1" {
		t.Fatalf("session tokens are not the profile's")
	}
	var cur []string
	for _, p := range c.Profiles() {
		if p.Current {
			cur = append(cur, p.ID)
		}
	}
	if len(cur) != 1 || cur[0] != famChild {
		t.Fatalf("current = %v", cur)
	}

	// A re-login (what gw does on a stale token) lands on the profile again,
	// on a new session.
	if err := c.Login(); err != nil {
		t.Fatal(err)
	}
	if c.UserID() != famChild || c.apiTok() != "tok-sid-2-1002" {
		t.Fatalf("re-login left the profile: user %s", c.UserID())
	}
}

func TestLoginProfileUnavailableCommitsNothing(t *testing.T) {
	cases := []struct {
		name      string
		owner, id string
		prep      func(*fakeFamily)
		noMulti   bool
	}{
		{name: "saved for another account", owner: "9999", id: famChild, noMulti: true},
		{name: "not in the family", owner: famAdmin, id: "4242", noMulti: true},
		{name: "member with its own login", owner: famAdmin, id: famIndep, noMulti: true},
		{name: "refused by deezer", owner: famAdmin, id: famChild, prep: func(f *fakeFamily) { f.refuse = true }},
		{name: "session did not switch", owner: famAdmin, id: famChild, prep: func(f *fakeFamily) { f.noSwitch = true }},
		{name: "refused, list unavailable", owner: famAdmin, id: "4242", prep: func(f *fakeFamily) { f.listFails = true }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeFamily(t)
			if tc.prep != nil {
				tc.prep(f)
			}
			c := f.client()
			if err := c.SetProfile(tc.owner, tc.id); err != nil {
				t.Fatal(err)
			}
			err := c.Login()
			if !errors.Is(err, ErrProfileUnavailable) {
				t.Fatalf("err = %v, want ErrProfileUnavailable", err)
			}
			if c.LoggedIn() || c.UserID() != "" {
				t.Fatalf("a failed profile login committed a session (user %q)", c.UserID())
			}
			if tc.noMulti && strings.Contains(f.callLog(), "user.loginMulti") {
				t.Fatalf("user.loginMulti was called: %s", f.callLog())
			}
			if strings.Contains(err.Error(), famARL) || strings.Contains(err.Error(), "tok-") {
				t.Fatalf("error leaks a credential: %v", err)
			}
		})
	}
}

func TestFailedReLoginKeepsTheProfileSession(t *testing.T) {
	f := newFakeFamily(t)
	c := f.client()
	_ = c.SetProfile(famAdmin, famChild)
	if err := c.Login(); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.refuse = true
	f.mu.Unlock()
	if err := c.Login(); !errors.Is(err, ErrProfileUnavailable) {
		t.Fatalf("err = %v", err)
	}
	// Never the admin's identity under a UI that shows the profile.
	if c.UserID() != famChild || c.apiTok() != "tok-sid-1-1002" {
		t.Fatalf("a failed re-login changed the session to user %s", c.UserID())
	}
}

func TestSetProfileValidation(t *testing.T) {
	c := New(famARL)
	for _, bad := range []string{"12a", "-1", `1,"x":1`, "1 2", "0"} {
		if err := c.SetProfile(famAdmin, bad); err == nil {
			t.Errorf("SetProfile(%q) accepted", bad)
		}
	}
	if err := c.SetProfile(famAdmin, famAdmin); err != nil {
		t.Fatal(err)
	}
	if o, id := c.ProfileSelection(); o != "" || id != "" {
		t.Fatalf("selecting the ARL's own user must clear the selection, got %q %q", o, id)
	}
}

func TestWithProfileLeavesTheReceiverAlone(t *testing.T) {
	f := newFakeFamily(t)
	c := f.client()
	c.SetQuality(QualityLossless)
	if err := c.Login(); err != nil {
		t.Fatal(err)
	}
	n, err := c.WithProfile(famChild2)
	if err != nil {
		t.Fatal(err)
	}
	if n.LoggedIn() || c.UserID() != famAdmin {
		t.Fatal("WithProfile must return a logged-out client and not touch the receiver")
	}
	if err := n.Login(); err != nil {
		t.Fatal(err)
	}
	if n.UserID() != famChild2 || n.Quality() != QualityLossless || c.UserID() != famAdmin {
		t.Fatalf("new=%s old=%s", n.UserID(), c.UserID())
	}
	// Back to the ARL's own user: no loginMulti at all.
	back, err := n.WithProfile(famAdmin)
	if err != nil {
		t.Fatal(err)
	}
	before := strings.Count(f.callLog(), "user.loginMulti")
	if err := back.Login(); err != nil {
		t.Fatal(err)
	}
	if back.UserID() != famAdmin || strings.Count(f.callLog(), "user.loginMulti") != before {
		t.Fatalf("back=%s calls=%s", back.UserID(), f.callLog())
	}
	if _, err := c.WithProfile("nope"); err == nil {
		t.Fatal("WithProfile accepted a non-numeric id")
	}
}

func TestNoFamilyAccountHasNoProfiles(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if m := r.URL.Query().Get("method"); m != "deezer.getUserData" {
			t.Errorf("unexpected call %s", m)
		}
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: "s"})
		fmt.Fprint(w, `{"error":[],"results":{"checkForm":"tok","USER":{"USER_ID":7,"BLOG_NAME":"Solo","OPTIONS":{"license_token":"l","web_hq":true},"MULTI_ACCOUNT":{"ENABLED":false,"ACTIVE":false,"CHILD_COUNT":null,"MAX_CHILDREN":null,"IS_KID":false,"IS_SUB_ACCOUNT":false,"PARENT":null}}}}`)
	}))
	defer ts.Close()
	c := New(famARL)
	c.gwURLTest = ts.URL
	if err := c.Login(); err != nil {
		t.Fatal(err)
	}
	if c.Account().Family || len(c.Profiles()) != 0 || c.Profiles() == nil {
		t.Fatalf("family=%v profiles=%v", c.Account().Family, c.Profiles())
	}
}

func TestPipeSignsInAsTheProfile(t *testing.T) {
	f := newFakeFamily(t)
	c := f.client()
	if err := c.Login(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.pipeToken("Op", false); err != nil {
		t.Fatal(err)
	}
	if got := f.authBodies[0]; got != "jo=p&rto=c&i=c " {
		t.Fatalf("admin sign-in = %q, want the plain ARL exchange", got)
	}

	p, _ := c.WithProfile(famChild)
	if err := p.Login(); err != nil {
		t.Fatal(err)
	}
	jwt, err := p.pipeToken("Op", false)
	if err != nil {
		t.Fatal(err)
	}
	if jwtUserID(jwt) != famChild {
		t.Fatalf("token user = %s", jwtUserID(jwt))
	}
	got := f.authBodies[1]
	if !strings.HasPrefix(got, "i=p&jo=p&rto=c ") || !strings.Contains(got, `"account_id":"1002"`) {
		t.Fatalf("profile sign-in = %q", strings.ReplaceAll(got, famARL, "<arl>"))
	}

	// A sign-in that answers as someone else must not be used.
	f.mu.Lock()
	f.jwtUser = famAdmin
	f.mu.Unlock()
	_, err = p.pipeToken("Op", true)
	if class, ok := IsPipeError(err); !ok || class != "auth" {
		t.Fatalf("err = %v, want a pipe auth error", err)
	}
	if strings.Contains(err.Error(), famARL) {
		t.Fatal("error leaks the ARL")
	}
}

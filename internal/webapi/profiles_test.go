package webapi

import (
	"errors"
	"net/http"
	"strings"
	"testing"
)

type profileEngine struct {
	*fakeEngine
	list      any
	err       error
	switched  []string
	switchErr error
}

func (p *profileEngine) Profiles() (any, error) { return p.list, p.err }

func (p *profileEngine) SwitchProfile(id string) error {
	p.switched = append(p.switched, id)
	if p.switchErr != nil {
		return p.switchErr
	}
	p.fakeEngine.auth = AuthStatus{LoggedIn: true, Account: map[string]any{"userId": id, "name": "Kid", "family": true}}
	return nil
}

func TestFamilyProfileRoutes(t *testing.T) {
	do := func(t *testing.T, p *profileEngine, method, path, body string) (int, map[string]any, string) {
		t.Helper()
		return doWith(t, New(p, Options{}), method, path, body, nil)
	}
	p := &profileEngine{fakeEngine: &fakeEngine{}, list: map[string]any{"profiles": []any{
		map[string]any{"id": "1", "name": "Admin", "picture": "", "kid": false, "admin": true, "current": true},
		map[string]any{"id": "2", "name": "Kid", "picture": "", "kid": true, "admin": false, "current": false},
	}}}
	code, body, raw := do(t, p, "GET", "/api/auth/profiles", "")
	if code != 200 || len(body["profiles"].([]any)) != 2 {
		t.Fatalf("list: %d %s", code, raw)
	}
	// Nothing in the list is a credential.
	for _, word := range []string{"arl", "token", "sid", "jwt", "email"} {
		if strings.Contains(strings.ToLower(raw), word) {
			t.Errorf("the profile list mentions %q: %s", word, raw)
		}
	}

	code, body, raw = do(t, p, "POST", "/api/auth/profile", `{"id":"2"}`)
	account, _ := body["account"].(map[string]any)
	if code != 200 || body["loggedIn"] != true || account["userId"] != "2" {
		t.Fatalf("switch: %d %s", code, raw)
	}
	if len(p.switched) != 1 || p.switched[0] != "2" {
		t.Fatalf("engine got %v", p.switched)
	}

	for _, bad := range []string{``, `{}`, `{"id":""}`, `{"id":"1;2"}`, `{"id":2}`} {
		if code, _, raw := do(t, p, "POST", "/api/auth/profile", bad); code != 400 {
			t.Errorf("switch with body %q: %d %s, want 400", bad, code, raw)
		}
	}
	if len(p.switched) != 1 {
		t.Fatalf("a malformed request reached the engine: %v", p.switched)
	}

	p.switchErr = &StatusError{Code: http.StatusNotFound, Err: errors.New("unknown profile")}
	if code, body, _ := do(t, p, "POST", "/api/auth/profile", `{"id":"9"}`); code != 404 || body["error"] != "unknown profile" {
		t.Fatalf("unknown profile: %d %v", code, body)
	}
	p.switchErr = &LoginError{Kind: LoginNetwork, Msg: "Deezer is unreachable"}
	if code, body, _ := do(t, p, "POST", "/api/auth/profile", `{"id":"2"}`); code != 503 || body["kind"] != LoginNetwork {
		t.Fatalf("unreachable: %d %v", code, body)
	}
	p.switchErr = &LoginError{Kind: LoginOther, Msg: "the profile could not be opened"}
	if code, body, _ := do(t, p, "POST", "/api/auth/profile", `{"id":"2"}`); code != 502 || body["kind"] != LoginOther {
		t.Fatalf("refused: %d %v", code, body)
	}

	p.err = ErrNotLoggedIn
	if code, _, _ := do(t, p, "GET", "/api/auth/profiles", ""); code != 401 {
		t.Fatalf("list without a session: %d, want 401", code)
	}
}

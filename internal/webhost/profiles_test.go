package webhost

import (
	"sync/atomic"
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

// profileEngine counts what reaches the engine's profile methods.
type profileEngine struct {
	*fakeEngine
	lists, switches atomic.Int32
	last            atomic.Value // string
}

func (p *profileEngine) Profiles() (any, error) {
	p.lists.Add(1)
	return map[string]any{"profiles": []map[string]any{
		{"id": "1", "name": "Admin", "picture": "", "kid": false, "admin": true, "current": true},
		{"id": "2", "name": "Kid", "picture": "", "kid": true, "admin": false, "current": false},
	}}, nil
}

func (p *profileEngine) SwitchProfile(id string) error {
	p.switches.Add(1)
	p.last.Store(id)
	return nil
}

func (p *profileEngine) AuthStatus() webapi.AuthStatus {
	return webapi.AuthStatus{LoggedIn: true, Account: map[string]any{"userId": "2", "family": true}}
}

// Who the player listens as is decided at the computer: only the desktop UI
// reaches the profile routes. A joined device, an integration token (whatever
// its scopes) and a stranger are refused before the engine.
func TestFamilyProfilesAreForTheDesktopUIOnly(t *testing.T) {
	var eng *profileEngine
	s, _ := newTestServer(t, func(c *Config) {
		eng = &profileEngine{fakeEngine: c.Engine.(*fakeEngine)}
		c.Engine = eng
	})

	r := exec(t, s, local("GET", "/api/auth/profiles", ""))
	want(t, r, 200, "list from the desktop UI")
	if len(r.body["profiles"].([]any)) != 2 {
		t.Fatalf("profiles: %s", r.raw)
	}
	r = exec(t, s, local("POST", "/api/auth/profile", `{"id":"2"}`))
	want(t, r, 200, "switch from the desktop UI")
	if r.body["loggedIn"] != true || eng.last.Load() != "2" {
		t.Fatalf("switch answer: %s (engine got %v)", r.raw, eng.last.Load())
	}
	want(t, exec(t, s, local("POST", "/api/auth/profile", `{}`)), 400, "switch without an id")
	want(t, exec(t, s, local("POST", "/api/auth/profile", `{"id":"1 or 2"}`)), 400, "switch with a malformed id")
	lists, switches := eng.lists.Load(), eng.switches.Load()
	if lists != 1 || switches != 1 {
		t.Fatalf("engine calls from the desktop UI: %d lists, %d switches", lists, switches)
	}

	device := joinDevice(t, s, lanPhone)
	_, token := mintToken(t, s, "everything", "control", "stream")

	for _, who := range []struct {
		name, ip, token, errCode string
		loopback                 bool
		code                     int
	}{
		{name: "a joined device", ip: lanPhone, token: device, errCode: "forbidden_for_devices", code: 403},
		{name: "a joined device on loopback", token: device, loopback: true, errCode: "forbidden_for_devices", code: 403},
		{name: "an integration token", ip: "192.168.1.70", token: token, errCode: "forbidden_scope", code: 403},
		{name: "nobody", ip: "192.168.1.80", code: 401},
	} {
		for _, c := range []call{
			{method: "GET", path: "/api/auth/profiles"},
			{method: "POST", path: "/api/auth/profile", body: `{"id":"2"}`},
		} {
			c.lan, c.token, c.client = who.ip, who.token, who.loopback
			r := exec(t, s, c)
			if r.code != who.code || (who.errCode != "" && r.str("error") != who.errCode) {
				t.Errorf("%s: %s %s: %d %s, want %d %s", who.name, c.method, c.path, r.code, r.raw, who.code, who.errCode)
			}
		}
	}
	if eng.lists.Load() != lists || eng.switches.Load() != switches {
		t.Fatalf("a refused caller reached the engine: %d lists, %d switches", eng.lists.Load(), eng.switches.Load())
	}
}

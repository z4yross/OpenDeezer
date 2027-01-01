package webhost

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/websession"
)

// deviceMay is what a device that joined with the link is meant to reach, row
// by row of apiRoutes ("METHOD path" as written there). It is written out, not
// derived from deviceRoutes: it is the specification the allowlist is checked
// against. Every row of apiRoutes that is not named here must be refused with
// 403 forbidden_for_devices.
var deviceMay = map[string]bool{
	// who am I, leave, event stream
	"GET /api/session":     true,
	"DELETE /api/session":  true,
	"POST /api/sse-ticket": true,
	"GET /api/events":      true,
	// read state
	"GET /api/state":       true,
	"GET /api/player":      true,
	"GET /api/queue":       true,
	"GET /api/now-playing": true,
	"GET /api/auth/status": true,
	"GET /api/settings":    true,
	"GET /api/version":     true,
	// transport, volume, seek, sleep timer
	"POST /api/player/play":    true,
	"POST /api/player/pause":   true,
	"POST /api/player/resume":  true,
	"POST /api/player/toggle":  true,
	"POST /api/player/stop":    true,
	"POST /api/player/next":    true,
	"POST /api/player/prev":    true,
	"POST /api/player/seek":    true,
	"POST /api/player/volume":  true,
	"POST /api/player/shuffle": true,
	"POST /api/player/repeat":  true,
	"POST /api/player/sleep":   true,
	"DELETE /api/player/sleep": true,
	// queue
	"PUT /api/queue":         true,
	"DELETE /api/queue":      true,
	"POST /api/queue/add":    true,
	"POST /api/queue/remove": true,
	"POST /api/queue/move":   true,
	"POST /api/queue/jump":   true,
	"POST /api/queue/more":   true,
	// saved mixes: the reduced list, and the mode of the one that plays
	// (flowmix_test.go says what is left out and which mix)
	"GET /api/mixes":         true,
	"PUT /api/mixes/m1/mode": true,
	// search and browse
	"GET /api/search?q=x":           true,
	"GET /api/search/podcasts?q=x":  true,
	"GET /api/home":                 true,
	"GET /api/flow":                 true,
	"GET /api/charts":               true,
	"GET /api/album/1":              true,
	"GET /api/playlist/1":           true,
	"GET /api/artist/1":             true,
	"GET /api/artist/1/top":         true,
	"GET /api/mix/track/1":          true,
	"GET /api/mix/artist/1":         true,
	"GET /api/podcast/1":            true,
	"GET /api/podcast/1/episodes":   true,
	"GET /api/podcasts/popular":     true,
	"GET /api/podcasts/latest":      true,
	"GET /api/podcasts/progress":    true,
	"GET /api/podcasts/marks":       true,
	"GET /api/podcasts/next-up":     true,
	"GET /api/lyrics/1":             true,
	"GET /api/track/1":              true,
	"GET /api/album/1/header":       true,
	"GET /api/playlist/1/header":    true,
	"GET /api/tracks/1/album-facts": true,
	// library: reads, likes, podcast follows, adding to a playlist
	"GET /api/library/tracks":        true,
	"GET /api/library/track-ids":     true,
	"GET /api/library/playlists":     true,
	"GET /api/library/podcasts":      true,
	"PUT /api/library/tracks/1":      true,
	"DELETE /api/library/tracks/1":   true,
	"PUT /api/library/podcasts/1":    true,
	"DELETE /api/library/podcasts/1": true,
	"PUT /api/playlists/1/tracks/2":  true,
	// play on this phone
	"GET /api/stream/1":    true,
	"HEAD /api/stream/1":   true,
	"GET /api/stream/2":    true,
	"POST /api/stream-url": true,
}

// What must stay closed to a device whatever else changes. The table above
// already implies it; naming these keeps a careless edit of that table from
// passing unnoticed.
var deviceNever = []string{
	"POST /api/auth/login", "POST /api/auth/logout",
	"GET /api/auth/web-login", "POST /api/auth/web-login", "DELETE /api/auth/web-login",
	"GET /api/auth/profiles", "POST /api/auth/profile",
	"PATCH /api/settings", "GET /api/eq", "PATCH /api/eq", "GET /api/audio/devices",
	"GET /api/discord", "PATCH /api/discord", "GET /api/ambient", "PATCH /api/ambient",
	"POST /api/mixes", "PUT /api/mixes/m1", "DELETE /api/mixes/m1", "PATCH /api/mixes/profiles/5",
	"GET /api/private", "PUT /api/private",
	"GET /api/spotify/import", "POST /api/spotify/import", "DELETE /api/spotify/import", "GET /api/spotify/callback",
	"POST /api/downloads/track/1", "POST /api/downloads/album/1", "POST /api/downloads/playlist/1", "POST /api/downloads/offline/1",
	"GET /api/history", "GET /api/history/stats", "GET /api/update",
	"PUT /api/podcasts/episodes/1/played", "DELETE /api/podcasts/episodes/1/played",
	"POST /api/queue/step",
	"POST /api/playlists", "PATCH /api/playlists/1", "DELETE /api/playlists/1", "DELETE /api/playlists/1/tracks/2",
	"GET /api/blocklist", "POST /api/blocklist", "PATCH /api/blocklist", "GET /api/blocklist/options/1",
	"POST /api/blocklist/check", "PATCH /api/blocklist/genre/1", "DELETE /api/blocklist/genre/1", "GET /api/blocklist/genres",
	"GET /api/versions", "POST /api/versions", "PATCH /api/versions/ab12", "DELETE /api/versions/ab12", "GET /api/tracks/1/versions",
	"GET /api/remote", "POST /api/remote/lan", "POST /api/remote/sync", "POST /api/remote/sync/regenerate",
	"GET /api/remote/sessions", "DELETE /api/remote/sessions", "DELETE /api/remote/sessions/abc",
	"GET /api/remote/tokens", "POST /api/remote/tokens", "DELETE /api/remote/tokens/abc",
	// Connect: a joined phone never picks the device or pairs one
	"GET /api/connect", "PATCH /api/connect", "POST /api/connect/reset", "POST /api/connect/join", "DELETE /api/connect/join",
	"POST /api/connect/requests/0123456789abcdef", "DELETE /api/connect/requests/0123456789abcdef",
	"POST /api/connect/devices/0123456789abcdef/command", "GET /api/connect/devices/0123456789abcdef/queue",
	"POST /api/connect/transfer",
	"POST /api/connect/devices/0123456789abcdef/invite", "DELETE /api/connect/devices/0123456789abcdef/invite",
	"GET /api/connect/devices/0123456789abcdef/invite",
	"POST /api/sync/join", // a device has no business joining again with its token
	"GET /api/no-such-route",
}

// routePattern finds the route patterns registered in a Go source file: every
// string literal of the form "METHOD /api/...".
var routePattern = regexp.MustCompile(`"((?:GET|HEAD|POST|PUT|PATCH|DELETE) /api[^"]*)"`)

// registeredRoutes reads the patterns the two muxes are given, from the source
// of the files that register them. A route registered anywhere else, or with a
// pattern built at run time, is not seen: the count checks in the test below
// are there to notice when these files stop being where routes come from.
func registeredRoutes(t *testing.T) []string {
	t.Helper()
	seen := map[string]bool{}
	var out []string
	for _, file := range []string{"server.go", "../webapi/handler.go", "../webapi/flowmix.go"} {
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("reading %s: %v", file, err)
		}
		// Only registrations: the allowlists in server.go repeat patterns that
		// are registered elsewhere, and are checked on their own below.
		body := string(src)
		if file == "server.go" {
			i := strings.Index(body, "func (s *Server) routes() http.Handler {")
			j := strings.Index(body, "// Engine event streams.")
			if i < 0 || j < i {
				t.Fatal("server.go: routes() is not where this test expects it")
			}
			body = body[i:j]
		}
		n := 0
		for _, m := range routePattern.FindAllStringSubmatch(body, -1) {
			n++
			if !seen[m[1]] {
				seen[m[1]] = true
				out = append(out, m[1])
			}
		}
		if n < 10 {
			t.Fatalf("%s: only %d route patterns found; the routes moved and this test must follow", file, n)
		}
	}
	return out
}

// The allowlist of the device role, checked against every registered route.
// A route that is added without a row in apiRoutes fails here, and a row
// without a decision in deviceMay is a row that must be refused: nothing gets
// opened to devices without this test saying so.
func TestDeviceRoutesRouteByRoute(t *testing.T) {
	// A clock that moves on with every reading keeps the request limiters out
	// of the picture: this test is about the gates.
	var ticks atomic.Int64
	start := time.Now()
	s, _ := newStreamServer(t, func(c *Config, _ *streamEngine) {
		c.Sessions.Clock = func() time.Time { return start.Add(time.Duration(ticks.Add(1)) * 100 * time.Millisecond) }
	})
	device := joinDevice(t, s, lanPhone)

	rows := map[string]bool{}
	for _, rt := range apiRoutes {
		rows[rt.method+" "+rt.path] = true
	}

	// 1. Every registered route has a row.
	for _, pattern := range registeredRoutes(t) {
		method, path, _ := strings.Cut(pattern, " ")
		m := websession.NewMatcher(pattern)
		covered := false
		for _, rt := range apiRoutes {
			p, _, _ := strings.Cut(rt.path, "?")
			if rt.method == method && m.Match(rt.method, p) {
				covered = true
				break
			}
		}
		if !covered {
			t.Errorf("route %q (%s) is registered but has no row in apiRoutes: decide who may call it", pattern, path)
		}
	}

	// 2. Every decision names a row, and the two lists do not contradict.
	for key := range deviceMay {
		if !rows[key] {
			t.Errorf("deviceMay names %q, which is not a row of apiRoutes", key)
		}
	}
	for _, key := range deviceNever {
		if !rows[key] {
			t.Errorf("deviceNever names %q, which is not a row of apiRoutes", key)
		}
		if deviceMay[key] {
			t.Errorf("%q is both allowed and never allowed", key)
		}
	}

	// 3. Every row behaves as decided, for a device and for nobody at all.
	for _, rt := range apiRoutes {
		key := rt.method + " " + rt.path
		allowed := deviceMay[key]
		token := device
		if key == "DELETE /api/session" {
			// Leaving ends the session that asks: a device of its own for this row.
			token = joinDevice(t, s, "192.168.1.77")
		}
		code, errCode, reached := outcome(t, s, rt.method, rt.path, token)
		switch {
		case allowed && !reached:
			t.Errorf("device: %s refused with %d %q, want it let through", key, code, errCode)
		case !allowed && (reached || code != 403 || errCode != "forbidden_for_devices"):
			t.Errorf("device: %s: %d %q reached=%v, want 403 forbidden_for_devices", key, code, errCode, reached)
		}
		// The allowlist itself says the same as what happened.
		path, _, _ := strings.Cut(rt.path, "?")
		if deviceRoutes.Match(rt.method, path) != allowed {
			t.Errorf("deviceRoutes and deviceMay disagree about %s", key)
		}

		// Without a session nothing but the join route answers on the LAN.
		code, errCode, reached = outcome(t, s, rt.method, rt.path, "")
		if key == "POST /api/sync/join" {
			if code != 401 || errCode != "invalid_key" {
				t.Errorf("anonymous: %s: %d %q, want 401 invalid_key", key, code, errCode)
			}
			continue
		}
		if reached || code != 401 || errCode != "session_required" {
			t.Errorf("anonymous: %s: %d %q reached=%v, want 401 session_required", key, code, errCode, reached)
		}
	}

	// 4. Every pattern of the allowlist is exercised by a row, so nothing can
	// be listed there without this test saying what it is.
	covered := 0
	for _, pattern := range deviceRoutePatterns(t) {
		method, _, _ := strings.Cut(pattern, " ")
		m := websession.NewMatcher(pattern)
		hit := false
		for key := range deviceMay {
			km, kp, _ := strings.Cut(key, " ")
			kp, _, _ = strings.Cut(kp, "?")
			if km == method && m.Match(km, kp) {
				hit = true
				break
			}
		}
		if !hit {
			t.Errorf("deviceRoutes lists %q, which deviceMay does not decide", pattern)
		}
		covered++
	}
	if covered != deviceRoutes.Len() {
		t.Errorf("deviceRoutes has %d patterns, its source shows %d", deviceRoutes.Len(), covered)
	}

	// The routes of the features this replaced are gone for everybody.
	for _, old := range []struct{ method, path string }{
		{"POST", "/api/pair"}, {"POST", "/api/remote/pairing"}, {"DELETE", "/api/remote/pairing"},
		{"GET", "/api/party"}, {"POST", "/api/party"}, {"POST", "/api/party/join"}, {"GET", "/api/party/events"},
	} {
		if code, errCode, reached := outcome(t, s, old.method, old.path, device); reached || code != 403 || errCode != "forbidden_for_devices" {
			t.Errorf("device: old route %s %s: %d %q reached=%v", old.method, old.path, code, errCode, reached)
		}
		if code, errCode, reached := outcome(t, s, old.method, old.path, ""); reached || code != 401 || errCode != "session_required" {
			t.Errorf("anonymous: old route %s %s: %d %q reached=%v", old.method, old.path, code, errCode, reached)
		}
		if r := exec(t, s, local(old.method, old.path, `{}`)); r.code != 404 {
			t.Errorf("host: old route %s %s: %d, want 404", old.method, old.path, r.code)
		}
	}
}

// deviceRoutePatterns reads the patterns of deviceRoutes from server.go.
func deviceRoutePatterns(t *testing.T) []string {
	t.Helper()
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	// A checkout may carry CRLF line endings; the markers below assume LF.
	body := strings.ReplaceAll(string(src), "\r\n", "\n")
	i := strings.Index(body, "deviceRoutes = websession.NewMatcher(")
	if i < 0 {
		t.Fatal("server.go: deviceRoutes is not where this test expects it")
	}
	body = body[i:]
	end := strings.Index(body, "\n\t)\n")
	if end < 0 {
		t.Fatal("server.go: the end of deviceRoutes is not where this test expects it")
	}
	body = body[:end]
	var out []string
	for _, m := range routePattern.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return out
}

// The link from end to end: what a wrong key costs, what a new link and
// switching off do to the devices and to what they signed, and that the key
// is never written to the log.
func TestJoinLockoutNewLinkAndOff(t *testing.T) {
	var (
		logMu sync.Mutex
		logs  strings.Builder
	)
	s, _ := newStreamServer(t, func(c *Config, _ *streamEngine) {
		c.AnonBurst = 1000 // the lockout is under test, not the anonymous limiter
		c.Logf = func(format string, args ...any) {
			logMu.Lock()
			defer logMu.Unlock()
			fmt.Fprintf(&logs, format+"\n", args...)
		}
	})
	sign := func(c call) string {
		t.Helper()
		r := exec(t, s, c)
		want(t, r, 200, "sign")
		return r.str("path")
	}
	head := func(path string) int { return fetch(s, "HEAD", path, "192.168.1.80", nil).Code }
	join := func(ip, key string) reply { return exec(t, s, phone(ip, "", "POST", "/api/sync/join", joinBody(key))) }
	invalid := func(r reply, what string) {
		t.Helper()
		if r.code != 401 || r.str("error") != "invalid_key" {
			t.Fatalf("%s: %d %q, want 401 invalid_key", what, r.code, r.str("error"))
		}
	}

	// Nothing to join, and nothing to replace, while it is off.
	invalid(join(lanPhone, strings.Repeat("A", 43)), "joining while off")
	if r := exec(t, s, local("POST", "/api/remote/sync/regenerate", "")); r.code != 409 || r.str("error") != "sync_off" {
		t.Fatalf("a new link while off: %d %q", r.code, r.str("error"))
	}

	key := syncOn(t, s)
	if !regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`).MatchString(key) {
		t.Fatalf("the key is not 43 base64url characters (%d)", len(key))
	}
	// What the two old flows sent gets nobody in.
	invalid(exec(t, s, phone("192.168.1.60", "", "POST", "/api/sync/join", `{"code":"123456"}`)), "a pairing code")
	invalid(exec(t, s, phone("192.168.1.60", "", "POST", "/api/sync/join", `{"code":"ABCDEFGHJK","nick":"Eve"}`)), "a party code")

	deviceA := joinDevice(t, s, lanPhone)
	_, token := mintToken(t, s, "speakers", ScopeStream)
	urlA := sign(phone(lanPhone, deviceA, "POST", "/api/stream-url", `{"trackId":"1"}`))
	urlToken := sign(phone(lanPhone, token, "POST", "/api/stream-url", `{"trackId":"1"}`))
	if head(urlA) != 200 || head(urlToken) != 200 {
		t.Fatal("fresh signed URLs do not play")
	}

	// Ten wrong keys lock the address out, the right key included; the wrong
	// key is never repeated back.
	const guesser = "192.168.1.66"
	wrong := strings.Repeat("B", 43)
	for i := 0; i < 10; i++ {
		r := join(guesser, wrong)
		invalid(r, "a wrong key")
		if strings.Contains(r.raw, wrong) {
			t.Fatal("the refusal repeats the key")
		}
	}
	r := join(guesser, key)
	if secs, _ := strconv.Atoi(r.header.Get("Retry-After")); r.code != 429 || secs < 200 {
		t.Fatalf("the right key after ten wrong ones: %d, Retry-After %q", r.code, r.header.Get("Retry-After"))
	}
	want(t, join("192.168.1.67", key), 200, "another address during the lockout")
	want(t, exec(t, s, phone(lanPhone, deviceA, "GET", "/api/player", "")), 200, "a joined device during the lockout")

	// A new link: the old one is dead and every device is out, with what it
	// signed. A token and what it signed are not touched.
	r = exec(t, s, local("POST", "/api/remote/sync/regenerate", ""))
	want(t, r, 200, "a new link")
	key2 := keyIn(r)
	if key2 == "" || key2 == key || r.body["devices"] != float64(0) {
		t.Fatalf("after a new link: same key %v, devices %v", key2 == key, r.body["devices"])
	}
	invalid(join("192.168.1.68", key), "the old link")
	if r := exec(t, s, phone(lanPhone, deviceA, "GET", "/api/player", "")); r.code != 401 || r.str("error") != "invalid_session" {
		t.Fatalf("a device after a new link: %d %q", r.code, r.str("error"))
	}
	if code := head(urlA); code != 401 {
		t.Fatalf("a URL signed by a device that is out: %d", code)
	}
	if code := head(urlToken); code != 200 {
		t.Fatalf("a URL signed by a token after a new link: %d", code)
	}
	want(t, exec(t, s, phone(lanPhone, token, "GET", "/api/session", "")), 200, "the token after a new link")

	// Off: the same for the devices, and the link is gone.
	deviceC := joinDevice(t, s, "192.168.1.69")
	r = exec(t, s, local("POST", "/api/remote/sync", `{"enabled":false}`))
	want(t, r, 200, "switch joining off")
	info, _ := r.body["sync"].(map[string]any)
	lan, _ := r.body["lan"].(map[string]any)
	if info["enabled"] != false || info["url"] != "" || info["qr"] != "" || lan["enabled"] != false {
		t.Fatalf("after off: sync %v, lan enabled %v", info["enabled"], lan["enabled"])
	}
	invalid(join("192.168.1.70", key2), "the last link after off")
	if r := exec(t, s, phone("192.168.1.69", deviceC, "GET", "/api/player", "")); r.code != 401 {
		t.Fatalf("a device after off: %d", r.code)
	}

	// On again is a new key, and turning LAN access off takes joining with it.
	key3 := syncOn(t, s)
	if key3 == key || key3 == key2 {
		t.Fatal("switching on again reused a key")
	}
	deviceD := joinDevice(t, s, "192.168.1.71")
	r = exec(t, s, local("POST", "/api/remote/lan", `{"enabled":false}`))
	want(t, r, 200, "LAN access off")
	if info, _ := r.body["sync"].(map[string]any); info["enabled"] != false {
		t.Fatal("joining stayed on without LAN access")
	}
	invalid(join("192.168.1.72", key3), "the link after LAN access went off")
	if r := exec(t, s, phone("192.168.1.71", deviceD, "GET", "/api/player", "")); r.code != 401 {
		t.Fatalf("a device after LAN access went off: %d", r.code)
	}

	logMu.Lock()
	defer logMu.Unlock()
	for _, secret := range []string{key, key2, key3, deviceA, deviceC, deviceD, token} {
		if strings.Contains(logs.String(), secret) {
			t.Fatal("a key or a token was written to the log")
		}
	}
}

// Keeping LAN access on (for an integration) keeps the listener when joining
// is switched off; the devices still go.
func TestSyncOffKeepsLANForIntegrations(t *testing.T) {
	s, _ := newStreamServer(t, nil)
	syncOn(t, s)
	device := joinDevice(t, s, lanPhone)
	want(t, exec(t, s, local("POST", "/api/remote/lan", `{"enabled":true,"keep":true}`)), 200, "keep LAN access on")
	r := exec(t, s, local("POST", "/api/remote/sync", `{"enabled":false}`))
	want(t, r, 200, "switch joining off")
	info, _ := r.body["sync"].(map[string]any)
	lan, _ := r.body["lan"].(map[string]any)
	if info["enabled"] != false || lan["enabled"] != true || lan["keep"] != true {
		t.Fatalf("sync %v, lan %v, keep %v", info["enabled"], lan["enabled"], lan["keep"])
	}
	if r := exec(t, s, phone(lanPhone, device, "GET", "/api/player", "")); r.code != 401 {
		t.Fatalf("a device after off: %d", r.code)
	}
}

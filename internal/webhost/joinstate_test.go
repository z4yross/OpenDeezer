package webhost

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// testClock is a settable clock for the servers of one test.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// readJoinFile parses web-join.json; ok is false when there is no file. Tests
// never print its content: it holds the key.
func readJoinFile(t *testing.T, dir string) (st joinState, raw string, ok bool) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, joinFileName))
	if os.IsNotExist(err) {
		return joinState{}, "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal("web-join.json is not valid JSON")
	}
	return st, string(b), true
}

func storedIDs(st joinState) map[string]bool {
	out := map[string]bool{}
	for _, d := range st.Devices {
		out[d.ID] = true
	}
	return out
}

// joinNamed joins with a device name and returns the session token.
func joinNamed(t *testing.T, s *Server, ip, key, name string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"key": key, "name": name})
	r := exec(t, s, phone(ip, "", "POST", "/api/sync/join", string(body)))
	if r.code != 200 || r.str("token") == "" {
		t.Fatalf("join from %s: status %d, error %q", ip, r.code, r.str("error"))
	}
	return r.str("token")
}

// The owner's decision: the same QR code and the same phones after a restart.
func TestJoinSurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	clk := &testClock{now: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}
	cfg := func(c *Config) { c.StateDir, c.Sessions.Clock = dir, clk.Now }

	s1, _ := newTestServer(t, cfg)
	if _, _, ok := readJoinFile(t, dir); ok {
		t.Fatal("a join file exists before joining was ever on")
	}
	key := syncOn(t, s1)
	link1 := exec(t, s1, local("GET", "/api/remote", "")).body["sync"].(map[string]any)["url"].(string)
	token := joinNamed(t, s1, lanPhone, key, "Kitchen phone")
	id := sessionIDOf(t, s1, lanPhone)
	want(t, exec(t, s1, phone(lanPhone, token, "GET", "/api/player", "")), 200, "the device before the restart")

	st, raw, ok := readJoinFile(t, dir)
	if !ok || !st.Enabled || st.Version != 1 || st.Key != key || st.LANAddr != "127.0.0.1" {
		t.Fatalf("join file: present=%v enabled=%v version=%d lanAddr=%q, key matches=%v", ok, st.Enabled, st.Version, st.LANAddr, st.Key == key)
	}
	if strings.Contains(raw, token) {
		t.Fatal("the join file holds a session token")
	}
	if len(st.Devices) != 1 || st.Devices[0].ID != id || len(st.Devices[0].Hash) != 64 || st.Devices[0].Label != "Kitchen phone" ||
		st.Devices[0].RemoteIP != lanPhone || !st.Devices[0].ExpiresAt.Equal(clk.Now().Add(7*24*time.Hour)) {
		t.Fatalf("stored device: %d entries", len(st.Devices))
	}
	if fi, err := os.Stat(filepath.Join(dir, joinFileName)); err != nil || (os.PathSeparator == '/' && fi.Mode().Perm() != 0o600) {
		t.Fatalf("join file mode: %v %v", fi.Mode().Perm(), err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("leftovers next to the join file: %v", entries)
	}

	// Closing the app ends this process's sessions, not the stored ones.
	clk.Advance(2 * 24 * time.Hour)
	s1.Close()
	want(t, exec(t, s1, phone(lanPhone, token, "GET", "/api/player", "")), 401, "the device on the closed server")
	if st, _, ok := readJoinFile(t, dir); !ok || st.Key != key || len(st.Devices) != 1 {
		t.Fatal("Close removed the link or the device from disk")
	}

	clk.Advance(24 * time.Hour)
	s2, _ := newTestServer(t, cfg)
	info := exec(t, s2, local("GET", "/api/remote", ""))
	if lan := info.body["lan"].(map[string]any); lan["enabled"] != true || lan["keep"] != false || lan["restore"] != nil {
		t.Fatalf("LAN access after the restart: %v", lan)
	}
	if sync := info.body["sync"].(map[string]any); sync["enabled"] != true || keyIn(info) != key || info.body["devices"] != float64(1) {
		t.Fatalf("after the restart: joining on=%v, same key=%v, devices=%v", sync["enabled"], keyIn(info) == key, info.body["devices"])
	}
	// Same QR code as long as the port is the same (":0" here picks a new one).
	_, path1, _ := strings.Cut(strings.TrimPrefix(link1, "http://"), "/")
	_, path2, _ := strings.Cut(strings.TrimPrefix(info.body["sync"].(map[string]any)["url"].(string), "http://"), "/")
	if path1 != path2 || !strings.HasPrefix(link1, "http://127.0.0.1:") {
		t.Fatal("the link changed with the restart")
	}
	// The phone goes on without scanning again, under its name, with what is
	// left of its 7 days.
	r := exec(t, s2, phone(lanPhone, token, "GET", "/api/session", ""))
	if r.code != 200 || r.str("role") != "device" || r.str("label") != "Kitchen phone" {
		t.Fatalf("the device after the restart: %d %s", r.code, r.raw)
	}
	row := exec(t, s2, local("GET", "/api/remote/sessions", "")).body["sessions"].([]any)[0].(map[string]any)
	if row["id"] != id || row["label"] != "Kitchen phone" || row["expiresAt"] != "2026-03-08T12:00:00Z" {
		t.Fatalf("device row after the restart: %v", row)
	}
	want(t, exec(t, s2, phone(lanPhone, token+"x", "GET", "/api/player", "")), 401, "a wrong token after the restart")
	// The same link still lets a new phone in.
	other := joinNamed(t, s2, "192.168.1.51", key, "")
	want(t, exec(t, s2, phone("192.168.1.51", other, "GET", "/api/player", "")), 200, "a phone that joined after the restart")

	// Four days later the first phone's 7 days are over, across the restart.
	clk.Advance(4*24*time.Hour + time.Minute)
	want(t, exec(t, s2, phone(lanPhone, token, "GET", "/api/player", "")), 401, "the device past its lifetime")
	want(t, exec(t, s2, phone("192.168.1.51", other, "GET", "/api/player", "")), 200, "the younger device")
	if st, _, _ := readJoinFile(t, dir); len(st.Devices) != 1 || st.Devices[0].ID == id {
		t.Fatalf("the expired device is still on disk (%d entries)", len(st.Devices))
	}
}

// Sessions that ran out while the app was closed are dropped when it starts,
// from memory and from the file.
func TestJoinPrunesExpiredSessionsOnLoad(t *testing.T) {
	dir := t.TempDir()
	clk := &testClock{now: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}
	cfg := func(c *Config) { c.StateDir, c.Sessions.Clock = dir, clk.Now }

	s1, _ := newTestServer(t, cfg)
	key := syncOn(t, s1)
	oldToken := joinNamed(t, s1, lanPhone, key, "old")
	oldID := sessionIDOf(t, s1, lanPhone)
	clk.Advance(5 * 24 * time.Hour)
	newToken := joinNamed(t, s1, "192.168.1.51", key, "new")
	newID := sessionIDOf(t, s1, "192.168.1.51")
	s1.Close()
	if st, _, _ := readJoinFile(t, dir); len(st.Devices) != 2 {
		t.Fatalf("%d devices on disk before the restart, want 2", len(st.Devices))
	}

	clk.Advance(3 * 24 * time.Hour)
	s2, _ := newTestServer(t, cfg)
	st, _, ok := readJoinFile(t, dir)
	if ids := storedIDs(st); !ok || len(ids) != 1 || !ids[newID] || ids[oldID] || st.Key != key {
		t.Fatalf("join file after loading: %d devices", len(st.Devices))
	}
	want(t, exec(t, s2, phone(lanPhone, oldToken, "GET", "/api/player", "")), 401, "the expired device")
	want(t, exec(t, s2, phone("192.168.1.51", newToken, "GET", "/api/player", "")), 200, "the live device")
	if n := len(s2.Sessions().Sessions()); n != 1 {
		t.Fatalf("%d sessions after loading, want 1", n)
	}
}

// A new link overwrites the stored key and drops the stored sessions.
func TestJoinRegenerateReplacesWhatIsStored(t *testing.T) {
	dir := t.TempDir()
	cfg := func(c *Config) { c.StateDir = dir }
	s1, _ := newTestServer(t, cfg)
	oldKey := syncOn(t, s1)
	token := joinDevice(t, s1, lanPhone)

	r := exec(t, s1, local("POST", "/api/remote/sync/regenerate", ""))
	want(t, r, 200, "a new link")
	newKey := currentKey(t, s1)
	if newKey == "" || newKey == oldKey {
		t.Fatal("regenerate did not draw a new key")
	}
	st, raw, ok := readJoinFile(t, dir)
	if !ok || !st.Enabled || st.Key != newKey || len(st.Devices) != 0 || strings.Contains(raw, oldKey) {
		t.Fatalf("join file after a new link: present=%v, %d devices, new key stored=%v", ok, len(st.Devices), st.Key == newKey)
	}
	s1.Close()

	s2, _ := newTestServer(t, cfg)
	if currentKey(t, s2) != newKey || len(s2.Sessions().Sessions()) != 0 {
		t.Fatal("the restart did not bring back the new link alone")
	}
	want(t, exec(t, s2, phone(lanPhone, token, "GET", "/api/player", "")), 401, "a device signed out by the new link")
	want(t, exec(t, s2, phone("192.168.1.52", "", "POST", "/api/sync/join", joinBody(oldKey))), 401, "the old link")
	joinNamed(t, s2, "192.168.1.53", newKey, "")
}

// Switching joining off, either way, removes the key and the sessions from
// disk; nothing comes back.
func TestJoinOffRemovesWhatIsStored(t *testing.T) {
	for name, off := range map[string]call{
		"the join switch": local("POST", "/api/remote/sync", `{"enabled":false}`),
		"the LAN switch":  local("POST", "/api/remote/lan", `{"enabled":false}`),
		"signing out":     local("POST", "/api/auth/logout", ""),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := func(c *Config) { c.StateDir = dir }
			s1, _ := newTestServer(t, cfg)
			key := syncOn(t, s1)
			token := joinDevice(t, s1, lanPhone)
			if _, _, ok := readJoinFile(t, dir); !ok {
				t.Fatal("no join file while joining is on")
			}
			want(t, exec(t, s1, off), 200, "switch off")
			if _, _, ok := readJoinFile(t, dir); ok {
				t.Fatal("the join file is still there after switching off")
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Fatalf("left on disk after switching off: %v", entries)
			}
			s1.Close()

			s2, _ := newTestServer(t, cfg)
			info := exec(t, s2, local("GET", "/api/remote", ""))
			if info.body["lan"].(map[string]any)["enabled"] != false || info.body["sync"].(map[string]any)["enabled"] != false ||
				s2.Sessions().JoinOpen() || len(s2.Sessions().Sessions()) != 0 {
				t.Fatalf("after a restart with joining off: %v", info.body["lan"])
			}
			want(t, exec(t, s2, phone(lanPhone, token, "GET", "/api/player", "")), 401, "a device after switching off")
			want(t, exec(t, s2, phone(lanPhone, "", "POST", "/api/sync/join", joinBody(key))), 401, "the link after switching off")
		})
	}
}

// Removing one phone removes its stored session; signing every device out
// removes them all and keeps the link.
func TestJoinRemovingDevicesRemovesThemFromDisk(t *testing.T) {
	dir := t.TempDir()
	cfg := func(c *Config) { c.StateDir = dir }
	s1, _ := newTestServer(t, cfg)
	key := syncOn(t, s1)
	gone := joinDevice(t, s1, lanPhone)
	goneID := sessionIDOf(t, s1, lanPhone)
	stays := joinDevice(t, s1, "192.168.1.51")
	staysID := sessionIDOf(t, s1, "192.168.1.51")
	leaves := joinDevice(t, s1, "192.168.1.52")

	want(t, exec(t, s1, local("DELETE", "/api/remote/sessions/"+goneID, "")), 200, "remove one phone")
	want(t, exec(t, s1, phone("192.168.1.52", leaves, "DELETE", "/api/session", "")), 200, "a phone leaves")
	st, _, _ := readJoinFile(t, dir)
	if ids := storedIDs(st); len(ids) != 1 || !ids[staysID] || st.Key != key {
		t.Fatalf("join file after removing two phones: %d devices", len(st.Devices))
	}
	s1.Close()

	s2, _ := newTestServer(t, cfg)
	want(t, exec(t, s2, phone(lanPhone, gone, "GET", "/api/player", "")), 401, "the removed phone after a restart")
	want(t, exec(t, s2, phone("192.168.1.52", leaves, "GET", "/api/player", "")), 401, "the phone that left after a restart")
	want(t, exec(t, s2, phone("192.168.1.51", stays, "GET", "/api/player", "")), 200, "the other phone after a restart")

	want(t, exec(t, s2, local("DELETE", "/api/remote/sessions", "")), 200, "sign every device out")
	if st, _, ok := readJoinFile(t, dir); !ok || len(st.Devices) != 0 || st.Key != key {
		t.Fatalf("join file after signing everybody out: present=%v, %d devices", ok, len(st.Devices))
	}
}

// The listener comes back for a link that was on, on the address it was on
// and on no other; "keep LAN access on" is not needed for that and is not
// switched on by it.
func TestJoinRestoresLANOnlyOnItsAddress(t *testing.T) {
	old := lanRestoreDelays
	lanRestoreDelays = []time.Duration{10 * time.Millisecond, 10 * time.Millisecond}
	t.Cleanup(func() { lanRestoreDelays = old })
	dir := t.TempDir()
	var listens atomic.Int32
	on := func(cands ...string) func(*Config) {
		return func(c *Config) {
			c.StateDir = dir
			c.LANAddr = "0.0.0.0:0" // no pinned address: the candidates decide
			c.Candidates = func() []string { return cands }
			c.Listen = func(string, string) (net.Listener, error) {
				listens.Add(1)
				return net.Listen("tcp", "127.0.0.1:0")
			}
		}
	}
	remote := func(s *Server) (lan, sync map[string]any) {
		r := exec(t, s, local("GET", "/api/remote", ""))
		return r.body["lan"].(map[string]any), r.body["sync"].(map[string]any)
	}

	// Home: joining on at the second address, keep off.
	s1, _ := newTestServer(t, on("192.168.1.10", "10.0.0.7"))
	want(t, exec(t, s1, local("POST", "/api/remote/sync", `{"enabled":true,"addr":"10.0.0.7"}`)), 200, "switch joining on")
	key := currentKey(t, s1)
	token := joinDevice(t, s1, lanPhone)
	if st, _, _ := readJoinFile(t, dir); st.LANAddr != "10.0.0.7" {
		t.Fatalf("remembered address %q", st.LANAddr)
	}
	// Moving the listener moves what is remembered.
	want(t, exec(t, s1, local("POST", "/api/remote/lan", `{"enabled":true,"addr":"192.168.1.10"}`)), 200, "move the listener")
	if st, _, _ := readJoinFile(t, dir); st.LANAddr != "192.168.1.10" || st.Key != key {
		t.Fatalf("remembered address after moving %q", st.LANAddr)
	}
	if _, err := os.Stat(filepath.Join(dir, stateFileName)); !os.IsNotExist(err) {
		t.Fatal("the keep-LAN setting was written although nobody set it")
	}
	s1.Close()

	// Another network: nothing listens, the link and the phone are kept.
	before := listens.Load()
	s2, _ := newTestServer(t, on("172.20.10.3"))
	waitFor(t, "the restore to give up", func() bool { return s2.lanInfo().Restore == RestoreAddressMissing })
	lan, sync := remote(s2)
	if lan["enabled"] != false || lan["keep"] != false || sync["enabled"] != true || sync["url"] != "" {
		t.Fatalf("on another network: lan %v, joining on=%v", lan, sync["enabled"])
	}
	if listens.Load() != before {
		t.Fatal("a listener was opened on a network that does not have the remembered address")
	}
	if st, _, ok := readJoinFile(t, dir); !ok || st.Key != key || len(st.Devices) != 1 || st.LANAddr != "192.168.1.10" {
		t.Fatal("the link or the device was lost on another network")
	}
	s2.Close()

	// Home again, another adapter listed first: the remembered address is used.
	s3, _ := newTestServer(t, on("10.0.0.7", "192.168.1.10"))
	lan, _ = remote(s3)
	if lan["enabled"] != true || lan["host"] != "192.168.1.10" || lan["keep"] != false || lan["restore"] != nil || lan["error"] != nil {
		t.Fatalf("back home: %v", lan)
	}
	if currentKey(t, s3) != key {
		t.Fatal("the link changed")
	}
	want(t, exec(t, s3, phone(lanPhone, token, "GET", "/api/player", "")), 200, "the device back home")
	// The owner turns LAN access off: joining goes with it, and stays off.
	want(t, exec(t, s3, local("POST", "/api/remote/lan", `{"enabled":false}`)), 200, "LAN off")
	s3.Close()

	before = listens.Load()
	s4, _ := newTestServer(t, on("192.168.1.10", "10.0.0.7"))
	lan, sync = remote(s4)
	if lan["enabled"] != false || sync["enabled"] != false || lan["restore"] != nil || listens.Load() != before {
		t.Fatalf("after LAN access was turned off: %v", lan)
	}
}

// A file that is damaged or edited by hand never crashes the server and never
// lets in more than a device.
func TestJoinFileIsNotTrusted(t *testing.T) {
	dir := t.TempDir()
	cfg := func(c *Config) { c.StateDir = dir }
	path := filepath.Join(dir, joinFileName)

	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s1, _ := newTestServer(t, cfg)
	if s1.Sessions().JoinOpen() || s1.lanInfo().Enabled {
		t.Fatal("an unreadable join file switched something on")
	}
	s1.Close()

	// Too short a key, and a session that claims to be more than a device.
	bad := `{"version":1,"enabled":true,"key":"short","lanAddr":"127.0.0.1","devices":[]}`
	if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	s2, _ := newTestServer(t, cfg)
	if s2.Sessions().JoinOpen() || s2.lanInfo().Enabled || currentKey(t, s2) != "" {
		t.Fatal("a join file with an unusable key switched something on")
	}
	if _, _, ok := readJoinFile(t, dir); ok {
		t.Fatal("a join file with an unusable key was left on disk")
	}
	s2.Close()

	off := `{"version":1,"enabled":false,"key":"` + strings.Repeat("k", 43) + `","lanAddr":"127.0.0.1","devices":[]}`
	if err := os.WriteFile(path, []byte(off), 0o600); err != nil {
		t.Fatal(err)
	}
	s3, _ := newTestServer(t, cfg)
	if s3.Sessions().JoinOpen() || s3.lanInfo().Enabled {
		t.Fatal("a join file that says off switched something on")
	}
	s3.Close()

	host := `{"version":1,"enabled":true,"key":"` + strings.Repeat("k", 43) + `","lanAddr":"not-an-ip","devices":[
		{"id":"aa","role":"host","hash":"` + strings.Repeat("ab", 32) + `","expiresAt":"2999-01-01T00:00:00Z","remoteIp":"192.168.1.50","label":"x"},
		{"id":"bb","role":"device","hash":"nothex","expiresAt":"2999-01-01T00:00:00Z","remoteIp":"192.168.1.50","label":"y"}]}`
	if err := os.WriteFile(path, []byte(host), 0o600); err != nil {
		t.Fatal(err)
	}
	s4, _ := newTestServer(t, cfg)
	if !s4.Sessions().JoinOpen() || len(s4.Sessions().Sessions()) != 0 || s4.lanInfo().Enabled {
		t.Fatal("a doctored join file restored a session or opened a listener on a bogus address")
	}
	if st, _, _ := readJoinFile(t, dir); len(st.Devices) != 0 {
		t.Fatal("the doctored entries were left on disk")
	}
}

// Without a state directory nothing is written and nothing comes back.
func TestJoinWithoutStateDirStaysInMemory(t *testing.T) {
	s, _ := newTestServer(t, nil)
	joinDevice(t, s, lanPhone)
	if s.join.path != "" {
		t.Fatal("a join file path without a state directory")
	}
}

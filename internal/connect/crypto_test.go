package connect

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func testKeys(t *testing.T) (*Keys, []byte) {
	t.Helper()
	k, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	keys, err := DeriveKeys(k)
	if err != nil {
		t.Fatal(err)
	}
	return keys, k
}

func TestSealOpenRoundTrip(t *testing.T) {
	keys, _ := testKeys(t)
	a, _ := NewDeviceID()
	b, _ := NewDeviceID()
	h := Header{Sender: a, To: b, Session: 7, Counter: 1}
	frame := keys.Seal(h, []byte(`{"t":"state"}`))
	if len(frame) != Overhead+len(`{"t":"state"}`) {
		t.Fatalf("frame size %d", len(frame))
	}
	got, payload, err := keys.Open(frame)
	if err != nil {
		t.Fatal(err)
	}
	if string(payload) != `{"t":"state"}` || got.Sender != a || got.To != b || got.Session != 7 || got.Counter != 1 || got.Room != keys.Room {
		t.Fatalf("got %+v %q", got, payload)
	}
	// The payload is not in clear.
	if bytes.Contains(frame, []byte("state")) {
		t.Fatal("payload visible in the frame")
	}
}

func TestOpenRejectsTamperingAndOtherGroups(t *testing.T) {
	keys, _ := testKeys(t)
	other, _ := testKeys(t)
	a, _ := NewDeviceID()
	frame := keys.Seal(Header{Sender: a, Session: 1, Counter: 1}, []byte("hello"))

	for i := 0; i < len(frame); i++ {
		bad := append([]byte(nil), frame...)
		bad[i] ^= 0x01
		if _, _, err := keys.Open(bad); err == nil {
			t.Fatalf("flipped byte %d accepted", i)
		}
	}
	if _, _, err := other.Open(frame); !errors.Is(err, ErrRoom) {
		t.Fatalf("other group: %v", err)
	}
	// Same room id, wrong key (someone who knows only the room).
	forged := *other
	forged.Room = keys.Room
	if _, _, err := forged.Open(frame); !errors.Is(err, ErrOpen) {
		t.Fatalf("forged room: %v", err)
	}
	if _, _, err := keys.Open(frame[:Overhead-1]); !errors.Is(err, ErrFrame) {
		t.Fatalf("short frame: %v", err)
	}
	// A zero sender is never accepted.
	zero := keys.Seal(Header{Session: 1, Counter: 1}, []byte("x"))
	if _, _, err := keys.Open(zero); !errors.Is(err, ErrFrame) {
		t.Fatalf("zero sender: %v", err)
	}
}

func TestDeriveKeysIsDeterministicAndSeparated(t *testing.T) {
	_, k := testKeys(t)
	k1, _ := DeriveKeys(k)
	k2, _ := DeriveKeys(k)
	if k1.Room != k2.Room || k1.auth != k2.auth {
		t.Fatal("not deterministic")
	}
	if bytes.Equal(k1.Room[:], k1.auth[:RoomSize]) {
		t.Fatal("room and auth key not separated")
	}
	if _, err := DeriveKeys(k[:31]); !errors.Is(err, ErrSecret) {
		t.Fatal("short secret accepted")
	}
	if bytes.Equal(k1.RoomProof([]byte("c1")), k1.RoomProof([]byte("c2"))) {
		t.Fatal("room proof ignores the challenge")
	}
}

func TestWindow(t *testing.T) {
	var w Window
	if !w.Accept(1, 5) || w.Accept(1, 5) {
		t.Fatal("first/dup")
	}
	if !w.Accept(1, 3) || w.Accept(1, 3) {
		t.Fatal("out of order")
	}
	if !w.Accept(1, 100) {
		t.Fatal("jump ahead")
	}
	if w.Accept(1, 36) || w.Accept(1, 5) {
		t.Fatal("too old accepted")
	}
	if !w.Accept(1, 37) || !w.Accept(1, 99) || w.Accept(1, 100) {
		t.Fatal("inside window")
	}
	// A new session starts over; the old one is never accepted again.
	if !w.Accept(2, 1) {
		t.Fatal("new session")
	}
	if w.Accept(1, 1000) {
		t.Fatal("retired session accepted")
	}
	if !w.Accept(2, 2) {
		t.Fatal("current session")
	}
}

func TestStorePersistsAndIsPrivate(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	id := s.DeviceID()
	if id.IsZero() {
		t.Fatal("no device id")
	}
	if _, err := s.Secret("123", false); err == nil {
		t.Fatal("secret without create")
	}
	k, err := s.Secret("123", true)
	if err != nil || len(k) != SecretSize {
		t.Fatal(err)
	}
	if _, err := s.Secret("../x", true); err == nil {
		t.Fatal("bad uid accepted")
	}
	_ = s.SetEnabled(true)
	_ = s.SetName("  My\x00 PC\n ")

	s2, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	k2, _ := s2.Secret("123", false)
	if s2.DeviceID() != id || !bytes.Equal(k, k2) || !s2.Enabled() || s2.Name() != "My PC" {
		t.Fatalf("reload: %v %v %q", s2.DeviceID(), s2.Enabled(), s2.Name())
	}
	if err := s2.Forget("123"); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.Secret("123", false); err == nil {
		t.Fatal("forgotten secret still there")
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(filepath.Join(dir, storeFile))
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v %v", fi.Mode(), err)
		}
	}
}

func TestStoreEnabledByDefault(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Enabled() || s.EnabledChoice() != nil {
		t.Fatalf("fresh store: enabled %v choice %v", s.Enabled(), s.EnabledChoice())
	}
	if err := s.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	s2, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c := s2.EnabledChoice(); s2.Enabled() || c == nil || *c {
		t.Fatalf("explicit off not kept: enabled %v choice %v", s2.Enabled(), c)
	}
	if err := s2.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	if c := s2.EnabledChoice(); !s2.Enabled() || c == nil || !*c {
		t.Fatalf("explicit on: %v %v", s2.Enabled(), c)
	}
}

// A fresh profile runs Connect by default, and the running node creates the
// group of its user. The switch was never touched, so the next start must
// still have Connect on.
func TestStoreDefaultOnSurvivesTheSecondStart(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Secret("5", true); err != nil { // what a first run does
		t.Fatal(err)
	}
	s2, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !s2.Enabled() || s2.EnabledChoice() != nil {
		t.Fatalf("second start: enabled %v choice %v", s2.Enabled(), s2.EnabledChoice())
	}
	if k, err := s2.Secret("5", false); err != nil || len(k) != SecretSize {
		t.Fatalf("group lost: %v", err)
	}
}

// The marker is written whatever the switch, so the next start reads the
// choice as it was and never migrates it.
func TestStoreAlwaysWritesTheChoiceMarker(t *testing.T) {
	for _, set := range []*bool{nil, new(bool), func() *bool { b := true; return &b }()} {
		dir := t.TempDir()
		s, err := OpenStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		if set != nil {
			if err := s.SetEnabled(*set); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.Secret("5", true); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(dir, storeFile))
		if err != nil {
			t.Fatal(err)
		}
		var raw map[string]any
		if err := json.Unmarshal(b, &raw); err != nil {
			t.Fatal(err)
		}
		if _, ok := raw["enabledChosen"].(bool); !ok {
			t.Fatalf("choice %v: no marker in %s", set, b)
		}
		s2, err := OpenStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		c := s2.EnabledChoice()
		if (set == nil) != (c == nil) || (set != nil && *c != *set) || s2.Enabled() != (set == nil || *set) {
			t.Fatalf("choice %v: reloaded enabled %v choice %v", set, s2.Enabled(), c)
		}
	}
}

// A store without the "enabledChosen" field comes from an older build: one
// from before Connect was on by default, where "enabled" was the switch, or a
// default-on build that dropped the marker while it was false.
func TestStoreMigratesTheOldSwitch(t *testing.T) {
	id, _ := NewDeviceID()
	k := base64.StdEncoding.EncodeToString(make([]byte, SecretSize))
	head := `{"version":1,"deviceId":"` + id.String() + `"`
	group := `,"groups":{"5":"` + k + `"}}`
	cases := []struct {
		name, doc  string
		on, chosen bool
	}{
		{"old: never turned on", head + `,"name":"","enabled":false,"groups":{}}`, true, false},
		{"old: never turned on, no groups key", head + `,"enabled":false}`, true, false},
		{"old: turned on", head + `,"enabled":true` + group, true, true},
		// Same bytes as a default-on build after its first run; read as never
		// chosen (see migrateChoice).
		{"old: turned on then off, or default-on first run", head + `,"enabled":false` + group, true, false},
		{"no enabled key", head + group, true, false},
		{"null marker", head + `,"enabled":false,"enabledChosen":null` + group, true, false},
		{"marker: never chosen", head + `,"enabled":false,"enabledChosen":false` + group, true, false},
		{"marker: off", head + `,"enabled":false,"enabledChosen":true` + group, false, true},
		{"marker: on", head + `,"enabled":true,"enabledChosen":true` + group, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, storeFile), []byte(c.doc), 0o600); err != nil {
				t.Fatal(err)
			}
			s, err := OpenStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			if s.DeviceID() != id {
				t.Fatal("device id lost")
			}
			if s.Enabled() != c.on || (s.EnabledChoice() != nil) != c.chosen {
				t.Fatalf("enabled %v choice %v", s.Enabled(), s.EnabledChoice())
			}
			// A write turns the read into the marker: the next start agrees.
			if err := s.SetName("x"); err != nil {
				t.Fatal(err)
			}
			s2, err := OpenStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			if s2.Enabled() != c.on || (s2.EnabledChoice() != nil) != c.chosen {
				t.Fatalf("after a write: enabled %v choice %v", s2.Enabled(), s2.EnabledChoice())
			}
		})
	}
}

// A file that is not a store of this version starts afresh, on by default.
func TestStoreUnreadableFileStartsOn(t *testing.T) {
	for _, doc := range []string{
		`{"deviceId":"x","enabled":false,"enabledChosen":true}`, // no version
		`{"version":1,"enabled":false,"enabledChosen":"yes"}`,   // marker of the wrong type
		`{"version":1,`, // truncated
		``,
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, storeFile), []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := OpenStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		if !s.Enabled() || s.EnabledChoice() != nil {
			t.Fatalf("%q: enabled %v choice %v", doc, s.Enabled(), s.EnabledChoice())
		}
	}
}

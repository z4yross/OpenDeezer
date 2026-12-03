package connect

import (
	"bytes"
	"encoding/base64"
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

// A store written before Connect was on by default always carries "enabled".
func TestStoreMigratesTheOldSwitch(t *testing.T) {
	id, _ := NewDeviceID()
	k := base64.StdEncoding.EncodeToString(make([]byte, SecretSize))
	cases := []struct {
		name, doc  string
		on, chosen bool
	}{
		{"never turned on", `{"version":1,"deviceId":"` + id.String() + `","name":"","enabled":false,"groups":{}}`, true, false},
		{"never turned on, no groups key", `{"version":1,"deviceId":"` + id.String() + `","enabled":false}`, true, false},
		{"turned on", `{"version":1,"deviceId":"` + id.String() + `","enabled":true,"groups":{"5":"` + k + `"}}`, true, true},
		{"turned on then off", `{"version":1,"deviceId":"` + id.String() + `","enabled":false,"groups":{"5":"` + k + `"}}`, false, true},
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
		})
	}
}

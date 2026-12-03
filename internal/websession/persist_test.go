package websession

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// A second manager fed with the first one's export accepts the same tokens,
// for what is left of their lifetime.
func TestExportRestoreCarriesSessionsOver(t *testing.T) {
	m1, clk := newManager(t, nil)
	tokA, a := mustJoin(t, m1, "192.168.1.20")
	clk.Advance(3 * 24 * time.Hour)
	tokB, b := mustJoin(t, m1, "192.168.1.21")

	saved := m1.Export()
	if len(saved) != 2 || saved[0].ID != a.ID || saved[1].ID != b.ID {
		t.Fatalf("export: %d sessions, want the two, oldest first", len(saved))
	}
	raw, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), tokA) || strings.Contains(string(raw), tokB) {
		t.Fatal("the export holds a session token")
	}
	var loaded []StoredSession
	if err := json.Unmarshal(raw, &loaded); err != nil {
		t.Fatal(err)
	}

	// One day later: both alive.
	clk.Advance(24 * time.Hour)
	var ended []Session
	m2 := New(Config{Clock: clk.Now, OnSessionEnd: func(s Session) { ended = append(ended, s) }})
	if kept := m2.Restore(loaded); len(kept) != 2 {
		t.Fatalf("restored %d sessions, want 2", len(kept))
	}
	got, ok := m2.Authenticate(tokA)
	if !ok || got.ID != a.ID || got.Role != RoleDevice || !got.ExpiresAt.Equal(a.ExpiresAt) || got.RemoteIP != "192.168.1.20" {
		t.Fatalf("the first session after the restore: ok=%v %+v", ok, got)
	}
	if _, ok := m2.Authenticate(tokB); !ok {
		t.Fatal("the second session does not authenticate after the restore")
	}
	if _, ok := m2.Authenticate(tokA + "x"); ok {
		t.Fatal("a wrong token authenticates")
	}
	if m2.JoinOpen() {
		t.Fatal("Restore opened joining")
	}
	// The first one runs out at its original time, not 7 days after the restore.
	clk.Advance(3*24*time.Hour + time.Minute)
	if _, ok := m2.Authenticate(tokA); ok {
		t.Fatal("a restored session outlived its expiry")
	}
	if _, ok := m2.Authenticate(tokB); !ok {
		t.Fatal("the younger session ended with the older one")
	}
	if len(ended) != 1 || ended[0].ID != a.ID {
		t.Fatalf("OnSessionEnd after the expiry: %+v", ended)
	}
	// An expired session is no longer exported.
	if left := m2.Export(); len(left) != 1 || left[0].ID != b.ID {
		t.Fatalf("export after an expiry: %d sessions", len(left))
	}
	// Revoking a restored session works like any other.
	if !m2.Revoke(b.ID) || len(m2.Export()) != 0 {
		t.Fatal("a restored session could not be revoked")
	}
}

// What a file holds is not trusted.
func TestRestoreDropsWhatItShouldNot(t *testing.T) {
	m1, clk := newManager(t, nil)
	_, old := mustJoin(t, m1, "192.168.1.20")
	clk.Advance(6 * 24 * time.Hour)
	tok, fresh := mustJoin(t, m1, "192.168.1.21")
	saved := m1.Export()
	clk.Advance(25 * time.Hour) // the first one is past its 7 days

	good := saved[1]
	host := good
	host.ID, host.Role, host.Hash = "host", RoleHost, strings.Repeat("ab", 32)
	noRole := good
	noRole.ID, noRole.Role, noRole.Hash = "norole", "", strings.Repeat("ac", 32)
	badHash := good
	badHash.ID, badHash.Hash = "badhash", "zz"
	shortHash := good
	shortHash.ID, shortHash.Hash = "short", "abcd"
	noID := good
	noID.ID, noID.Hash = "", strings.Repeat("ad", 32)
	dupID := good
	dupID.Hash = strings.Repeat("ae", 32)
	dupHash := good
	dupHash.ID = "duphash"
	forever := good
	forever.ID, forever.Hash = "forever", strings.Repeat("af", 32)
	forever.ExpiresAt = clk.Now().Add(1000 * 24 * time.Hour)
	forever.RemoteIP = "not an address"

	m2 := New(Config{Clock: clk.Now})
	kept := m2.Restore([]StoredSession{saved[0], host, noRole, badHash, shortHash, noID, good, dupID, dupHash, forever})
	ids := map[string]Session{}
	for _, s := range kept {
		ids[s.ID] = s
	}
	if len(kept) != 2 || ids[fresh.ID].ID == "" || ids["forever"].ID == "" {
		t.Fatalf("kept %d sessions: %v (the expired one was %s)", len(kept), ids, old.ID)
	}
	if got := ids["forever"]; got.ExpiresAt.After(clk.Now().Add(7*24*time.Hour)) || got.RemoteIP != "" {
		t.Fatalf("an entry was restored beyond the session lifetime or with a bogus address: %+v", got)
	}
	if _, ok := m2.Authenticate(tok); !ok {
		t.Fatal("the good session does not authenticate")
	}
	for _, s := range m2.Sessions() {
		if s.Role != RoleDevice {
			t.Fatalf("a %s session was restored", s.Role)
		}
	}

	// The device cap holds.
	m3 := New(Config{Clock: clk.Now, MaxDevices: 1})
	if kept := m3.Restore([]StoredSession{good, forever}); len(kept) != 1 || kept[0].ID != good.ID {
		t.Fatalf("restore over the device cap kept %d", len(kept))
	}
}

package connect

import (
	"testing"
	"time"
)

// The relay address set on one device reaches the group's other devices,
// which store it; a later change (clearing it too) wins over an earlier one.
func TestRelaySettingIsShared(t *testing.T) {
	ln := newLossyNet(0, 0, 0)
	a, b, _, _ := lossyPair(t, ln, fastClaims)

	if err := a.SetRelay("relay.example.com"); err != nil {
		t.Fatal(err)
	}
	want := "wss://relay.example.com/v1"
	waitFor(t, "the phone to take the relay", func() bool { return b.cfg.Store.Relay() == want })
	if got := b.cfg.Store.RelayChoice().At; got != a.cfg.Store.RelayChoice().At {
		t.Fatalf("phone's setting at %d, PC's at %d", got, a.cfg.Store.RelayChoice().At)
	}

	// Changed on the phone later: the PC follows.
	time.Sleep(2 * time.Millisecond)
	if err := b.SetRelay("other.example.com"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the PC to take the new relay", func() bool { return a.cfg.Store.Relay() == "wss://other.example.com/v1" })

	// Cleared on the PC: off everywhere.
	time.Sleep(2 * time.Millisecond)
	if err := a.SetRelay(""); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the phone to switch the relay off", func() bool { return b.cfg.Store.Relay() == "" })
}

// A device that was away when the relay was set takes it when it comes back,
// and an older setting it held does not overwrite the group's.
func TestRelaySettingReachesALateDevice(t *testing.T) {
	ln := newLossyNet(0, 0, 0)
	a, b, _, _ := lossyPair(t, ln, fastClaims)
	if err := b.cfg.Store.SetRelay("old.example.com"); err != nil {
		t.Fatal(err)
	}
	ln.setLoss(1)
	time.Sleep(2 * time.Millisecond)
	if err := a.SetRelay("new.example.com"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if b.cfg.Store.Relay() != "wss://old.example.com/v1" {
		t.Fatal("the setting crossed a dead network")
	}
	ln.setLoss(0)
	waitFor(t, "the late phone to take the newer relay", func() bool { return b.cfg.Store.Relay() == "wss://new.example.com/v1" })
	time.Sleep(300 * time.Millisecond)
	if a.cfg.Store.Relay() != "wss://new.example.com/v1" {
		t.Fatal("the older setting overwrote the newer one")
	}
}

// Devices of another group (not paired) never get the address.
func TestRelaySettingStaysInTheGroup(t *testing.T) {
	h := newHub()
	a := newTestDevice(t, "42", "PC", h.transport)
	b := newTestDevice(t, "42", "Stranger", h.transport)
	if err := a.node.SetRelay("relay.example.com"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if b.store.Relay() != "" {
		t.Fatal("an unpaired device took the relay setting")
	}
}

func TestAdoptRelayRules(t *testing.T) {
	s, err := OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	// An address stored before times were kept (at 0) wins over none.
	if ok, _ := s.AdoptRelay(RelaySetting{URL: "a.example.com"}); !ok || s.Relay() != "wss://a.example.com/v1" {
		t.Fatal("an address at 0 must fill an empty setting")
	}
	if ok, _ := s.AdoptRelay(RelaySetting{URL: ""}); ok {
		t.Fatal("none at 0 must not clear an address at 0")
	}
	if ok, _ := s.AdoptRelay(RelaySetting{URL: "", At: 5}); !ok || s.Relay() != "" {
		t.Fatal("a later clear must win")
	}
	if ok, _ := s.AdoptRelay(RelaySetting{URL: "b.example.com", At: 4}); ok {
		t.Fatal("an older setting must lose")
	}
	if ok, err := s.AdoptRelay(RelaySetting{URL: "ws://public.example.com", At: 9}); ok || err == nil {
		t.Fatal("an address not valid here must be refused")
	}
}

package webhost

import (
	"strings"
	"testing"
)

// TestInviteOpensAndClosesWhatItTurnedOn: an invite turns joining and LAN
// access on like the owner's switch, guests join with the ordinary device
// role, and closing it turns off only what it turned on.
func TestInviteOpensAndClosesWhatItTurnedOn(t *testing.T) {
	s, _ := newTestServer(t, nil)

	inv, err := s.OpenInvite()
	if err != nil {
		t.Fatal(err)
	}
	if !inv.Enabled || !inv.Opened || !strings.Contains(inv.URL, JoinPath+"#k=") || !strings.HasPrefix(inv.QR, "data:image/png;base64,") {
		t.Fatalf("invite: enabled %v opened %v, url set %v, qr set %v", inv.Enabled, inv.Opened, inv.URL != "", inv.QR != "")
	}
	if !s.lanInfo().Enabled || !s.Sessions().JoinOpen() {
		t.Fatal("the invite did not turn LAN access and joining on")
	}
	// The same link as the desktop UI shows; asking again keeps it.
	if _, key, _ := strings.Cut(inv.URL, "#k="); key != currentKey(t, s) {
		t.Fatal("the invite's link is not the owner's link")
	}
	again, err := s.OpenInvite()
	if err != nil || again.URL != inv.URL || !again.Opened {
		t.Fatalf("a second invite: %v, same link %v, opened %v", err, again.URL == inv.URL, again.Opened)
	}

	// A guest joins with the existing device role and its allowlist.
	token := joinDevice(t, s, lanPhone)
	refusedForDevices(t, exec(t, s, phone(lanPhone, token, "GET", "/api/remote", "")), "a guest reading the link")
	refusedForDevices(t, exec(t, s, phone(lanPhone, token, "POST", "/api/connect/devices/0123456789abcdef/invite", "")), "a guest asking for an invite")

	closed := s.CloseInvite()
	if closed.Enabled || closed.URL != "" || closed.Opened {
		t.Fatalf("after closing: %+v", closed)
	}
	if s.lanInfo().Enabled || s.Sessions().JoinOpen() {
		t.Fatal("closing the invite left LAN access or joining on")
	}
	if r := exec(t, s, phone(lanPhone, token, "GET", "/api/player", "")); r.code != 401 {
		t.Fatalf("a guest after the invite closed: %d", r.code)
	}
}

// TestInviteLeavesTheOwnersLinkOn: a link the owner switched on himself is
// handed out but never switched off by closing an invite.
func TestInviteLeavesTheOwnersLinkOn(t *testing.T) {
	s, _ := newTestServer(t, nil)
	key := syncOn(t, s)
	inv, err := s.OpenInvite()
	if err != nil || inv.Opened || !strings.HasSuffix(inv.URL, "#k="+key) {
		t.Fatalf("invite over the owner's link: %v, opened %v", err, inv.Opened)
	}
	if closed := s.CloseInvite(); !closed.Enabled || currentKey(t, s) != key || !s.lanInfo().Enabled {
		t.Fatal("closing the invite switched the owner's link off")
	}

	// The owner touching the switch after an invite makes it his.
	want(t, exec(t, s, local("POST", "/api/remote/sync", `{"enabled":false}`)), 200, "switch joining off")
	if _, err := s.OpenInvite(); err != nil {
		t.Fatal(err)
	}
	syncOn(t, s)
	if closed := s.CloseInvite(); !closed.Enabled {
		t.Fatal("closing the invite undid the owner's switch")
	}
}

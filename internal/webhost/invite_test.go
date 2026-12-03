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

// What an invite turned on is kept with the join state: after a restart the
// invite still closes, and turns joining and LAN access off.
func TestInviteSurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	cfg := func(c *Config) { c.StateDir = dir }
	s1, _ := newTestServer(t, cfg)
	if _, err := s1.OpenInvite(); err != nil {
		t.Fatal(err)
	}
	if st, _, ok := readJoinFile(t, dir); !ok || !st.InviteSync || !st.InviteLAN {
		t.Fatalf("join file after an invite: present %v, inviteSync %v, inviteLan %v", ok, st.InviteSync, st.InviteLAN)
	}
	s1.Close()

	s2, _ := newTestServer(t, cfg)
	waitFor(t, "the listener back", func() bool { return s2.lanInfo().Enabled })
	if st := s2.InviteStatus(); !st.Enabled || !st.Opened || st.URL == "" {
		t.Fatalf("status after the restart: enabled %v opened %v", st.Enabled, st.Opened)
	}
	if closed := s2.CloseInvite(); closed.Enabled || closed.Opened {
		t.Fatalf("closing after the restart: %+v", closed)
	}
	if s2.lanInfo().Enabled || s2.Sessions().JoinOpen() {
		t.Fatal("closing after the restart left LAN access or joining on")
	}
	if _, _, ok := readJoinFile(t, dir); ok {
		t.Fatal("the join file is still there")
	}
}

// A new link and a sign-out make joining the owner's: the invite's memory is
// gone, and closing it afterwards changes nothing.
func TestInviteForgottenByOwnerActions(t *testing.T) {
	s, _ := newTestServer(t, nil)
	if _, err := s.OpenInvite(); err != nil {
		t.Fatal(err)
	}
	want(t, exec(t, s, local("POST", "/api/remote/sync/regenerate", "")), 200, "a new link")
	if st := s.InviteStatus(); st.Opened {
		t.Fatal("a new link kept the invite's memory")
	}
	if closed := s.CloseInvite(); !closed.Enabled {
		t.Fatal("closing the invite switched off the owner's new link")
	}
	// An invite over the owner's link does not claim it.
	if inv, err := s.OpenInvite(); err != nil || inv.Opened {
		t.Fatalf("invite over the owner's link: %v, opened %v", err, inv.Opened)
	}
	want(t, exec(t, s, local("POST", "/api/auth/logout", "")), 200, "sign out")
	if st := s.InviteStatus(); st.Enabled || st.Opened {
		t.Fatalf("after signing out: %+v", st)
	}
}

// Invites and the owner's switches never interleave: run them together, the
// owner's off last wins.
func TestInviteAgainstOwnerSwitches(t *testing.T) {
	s, _ := newTestServer(t, nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 20; i++ {
			_, _ = s.OpenInvite()
			s.CloseInvite()
		}
	}()
	for i := 0; i < 20; i++ {
		exec(t, s, local("POST", "/api/remote/sync", `{"enabled":true}`))
		exec(t, s, local("POST", "/api/remote/sync", `{"enabled":false}`))
	}
	<-done
	exec(t, s, local("POST", "/api/remote/sync", `{"enabled":false}`))
	if st := s.InviteStatus(); st.Enabled || st.Opened {
		t.Fatalf("after the owner switched joining off last: %+v", st)
	}
}

//go:build webapp

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/connect"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webhost"
)

// inviteServer replaces the engine's web server with one whose LAN listener
// is on loopback, so that an invite never opens a socket on the real network.
func inviteServer(t *testing.T) http.Handler {
	t.Helper()
	h, _ := newWebServer(webhost.Config{
		LANAddr:    "127.0.0.1:0",
		Candidates: func() []string { return []string{"127.0.0.1"} },
	})
	return h
}

// o90: the owner's phone asks the desk for its join link over Connect; the
// desk turns joining on, answers the link and its QR code, and turns it off
// again when the invite closes. The desk's own API asks itself the same way,
// and a device that predates invites is "unsupported".
func TestConnectInviteOverLAN(t *testing.T) {
	if testing.Short() {
		t.Skip("network")
	}
	connectQuiesce(t)
	r := newResumeRig(t)
	h := inviteServer(t)
	r.signIn("42")
	self, phone, _ := pairedPhone(t, h)
	selfID, _ := connect.ParseDeviceID(self)
	ctx := context.Background()

	res, err := phone.CommandResult(ctx, selfID, connect.Command{Name: connect.CmdInviteGet})
	if err != nil {
		t.Fatal(err)
	}
	var inv connect.Invite
	if json.Unmarshal(res, &inv) != nil || !inv.Enabled || !inv.Opened ||
		!strings.HasPrefix(inv.URL, "http://127.0.0.1:") || !strings.Contains(inv.URL, "/join#k=") ||
		!strings.HasPrefix(inv.QR, "data:image/png;base64,") {
		t.Fatalf("invite: enabled %v opened %v loopback %v", inv.Enabled, inv.Opened, strings.HasPrefix(inv.URL, "http://127.0.0.1:"))
	}
	// The desk's UI shows the same link, switched on as by its own switch.
	_, remote := webDo(t, h, "GET", "/api/remote", "")
	if sync := remote["sync"].(map[string]any); sync["url"] != inv.URL {
		t.Fatal("the invite's link is not the desk's link")
	}
	res, err = phone.CommandResult(ctx, selfID, connect.Command{Name: connect.CmdInviteClose})
	if err != nil || json.Unmarshal(res, &inv) != nil || inv.Enabled || inv.URL != "" {
		t.Fatalf("close: %v enabled %v", err, inv.Enabled)
	}

	// Through the API, for this device itself.
	code, body := webDo(t, h, "POST", "/api/connect/devices/"+self+"/invite", "")
	if code != 200 || body["enabled"] != true || body["opened"] != true {
		t.Fatalf("invite here: %d enabled %v opened %v", code, body["enabled"], body["opened"])
	}
	// Reading it changes nothing, and says an invite turned it on.
	for i := 0; i < 2; i++ {
		if code, body := webDo(t, h, "GET", "/api/connect/devices/"+self+"/invite", ""); code != 200 || body["enabled"] != true || body["opened"] != true {
			t.Fatalf("status here: %d enabled %v opened %v", code, body["enabled"], body["opened"])
		}
	}
	res, err = phone.CommandResult(ctx, selfID, connect.Command{Name: connect.CmdInviteStatus})
	if err != nil || json.Unmarshal(res, &inv) != nil || !inv.Enabled || !inv.Opened {
		t.Fatalf("status over Connect: %v enabled %v opened %v", err, inv.Enabled, inv.Opened)
	}
	if code, body := webDo(t, h, "DELETE", "/api/connect/devices/"+self+"/invite", ""); code != 200 || body["enabled"] != false {
		t.Fatalf("close here: %d %v", code, body)
	}
	// The phone's player has no invites (an older build): refused, clearly.
	if code, body := webDo(t, h, "POST", "/api/connect/devices/"+phone.ID().String()+"/invite", ""); code != http.StatusBadGateway || body["error"] != "device_unsupported" {
		t.Fatalf("invite on an older device: %d %v", code, body)
	}

	// A desk with no network address says so, here and to the phone.
	h2, _ := newWebServer(webhost.Config{Candidates: func() []string { return nil }})
	if code, body := webDo(t, h2, "POST", "/api/connect/devices/"+self+"/invite", ""); code != http.StatusBadGateway || body["error"] != "device_no_lan_address" {
		t.Fatalf("invite here without an address: %d %v", code, body)
	}
	_, err = phone.CommandResult(ctx, selfID, connect.Command{Name: connect.CmdInviteGet})
	var re *connect.RemoteError
	if !errors.As(err, &re) || re.Reason != reasonNoLANAddress {
		t.Fatalf("invite over Connect without an address: %v", err)
	}
}

// connectQuiesce, called first, stops whatever node a late sync started
// once every other cleanup has run: a kick queued during the test must not
// leave a node running into the next one.
func connectQuiesce(t *testing.T) {
	t.Cleanup(func() {
		time.Sleep(400 * time.Millisecond) // past connectSync's coalescing
		connectMu.Lock()
		n := connectNode
		connectNode, connectStore = nil, nil
		connectLive.Store(nil)
		connectMu.Unlock()
		if n != nil {
			n.Stop()
		}
	})
}

func queueLen() int {
	queueMu.Lock()
	defer queueMu.Unlock()
	return engineQ.Len()
}

// o90: a friend who joined the desk adds to the queue while the phone holds
// the session: the addition goes to the phone, not to the idle desk. With the
// phone out of reach it is refused, never queued where nobody listens.
func TestConnectQueueAddFollowsTheHolder(t *testing.T) {
	if testing.Short() {
		t.Skip("network")
	}
	connectQuiesce(t)
	r := newResumeRig(t)
	h, _ := webTestEngine(t)
	r.signIn("42")
	prevHere := connectHereState
	connectHereState = func() (bool, bool) { return true, false } // an idle player on the desk
	t.Cleanup(func() { connectHereState = prevHere })
	_, phone, pp := pairedPhone(t, h)
	tracks := `{"tracks":{"id":"777","name":"x"}}`
	loadPlaying(richTracks(2), 0, queue.Source{})

	// Nobody holds the session yet: the addition is the desk's.
	before := queueLen()
	if code, body := webDo(t, h, "POST", "/api/queue/add", tracks); code != 200 {
		t.Fatalf("add with no holder: %d %v", code, body)
	}
	if queueLen() != before+1 {
		t.Fatalf("not added here: %d rows", queueLen())
	}
	before = queueLen()

	pp.status.Store("playing")
	phone.Publish()
	wait(t, "the phone holding the session", func() bool {
		a, ok := connectLive.Load().Active()
		return ok && a.ID == phone.ID() && a.Online
	})
	for _, body := range []string{`{"trackId":"778"}`, `{"trackId":"779","next":true}`, tracks} {
		if code, out := webDo(t, h, "POST", "/api/queue/add", body); code != 200 {
			t.Fatalf("add %s: %d %v", body, code, out)
		}
		select {
		case name := <-pp.commands:
			if name != connect.CmdQueueAdd {
				t.Fatalf("the phone got %q", name)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("add %s: the phone got nothing", body)
		}
	}
	if queueLen() != before {
		t.Fatalf("the desk queued what went to the phone: %d rows, want %d", queueLen(), before)
	}

	// The holder is out of reach: a clear refusal, nothing added here.
	prevActive := connectActiveOf
	connectActiveOf = func(*connect.Node) (connect.ActiveInfo, bool) {
		return connect.ActiveInfo{ID: phone.ID(), Online: false}, true
	}
	t.Cleanup(func() { connectActiveOf = prevActive })
	if code, body := webDo(t, h, "POST", "/api/queue/add", tracks); code != http.StatusConflict || body["error"] != "device_offline" {
		t.Fatalf("add with the holder offline: %d %v", code, body)
	}
	if queueLen() != before {
		t.Fatal("an addition for an offline holder was queued here")
	}
	connectActiveOf = prevActive

	// The holder answers that it is not signed in: it plays nothing, so the
	// addition is the desk's.
	pp.notReady.Store(true)
	if code, body := webDo(t, h, "POST", "/api/queue/add", tracks); code != 200 {
		t.Fatalf("add with the holder not ready: %d %v", code, body)
	}
	pp.notReady.Store(false)
	<-pp.commands // the refused queue_add
	if queueLen() != before+1 {
		t.Fatal("an addition the holder refused as not ready was not added here")
	}
	before = queueLen()

	// Music playing here: additions are the desk's again.
	connectHereState = func() (bool, bool) { return true, true }
	if code, body := webDo(t, h, "POST", "/api/queue/add", tracks); code != 200 {
		t.Fatalf("add while playing here: %d %v", code, body)
	}
	if queueLen() != before+1 {
		t.Fatal("an addition while the desk plays went elsewhere")
	}
	select {
	case name := <-pp.commands:
		t.Fatalf("the phone got %q", name)
	default:
	}
}

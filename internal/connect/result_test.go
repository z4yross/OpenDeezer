package connect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// resultPlayer is a fakePlayer whose commands answer something.
type resultPlayer struct {
	*fakePlayer
	invites atomic.Int32
}

func (r *resultPlayer) CommandResult(from PeerInfo, c Command) (json.RawMessage, error) {
	switch c.Name {
	case CmdInviteGet:
		r.invites.Add(1)
		return json.Marshal(Invite{Enabled: true, URL: "http://192.168.1.10:7655/join#k=abc", QR: "data:image/png;base64,AA", Opened: true})
	case CmdInviteClose:
		return json.Marshal(Invite{})
	}
	return nil, r.fakePlayer.Command(from, c)
}

func newResultDevice(t *testing.T, uid, name string, tr func([RoomSize]byte, DeviceID) Transport) (*testDevice, *resultPlayer) {
	t.Helper()
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = store.SetName(name)
	p := &resultPlayer{fakePlayer: &fakePlayer{state: State{Status: "stopped", Repeat: "off"}}}
	n, err := NewNode(Config{
		Store: store, UserID: uid, Kind: KindDesktop, Version: "test", Handler: p,
		NewTransport: tr, RequestTimeout: 3 * time.Second, TransferTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	return &testDevice{node: n, player: p.fakePlayer, store: store}, p
}

// TestCommandResult: a command's answer travels in the ack, to a peer and on
// this device; a device without results (an older build) is "unsupported";
// the ordinary commands still answer as before.
func TestCommandResult(t *testing.T) {
	h := newHub()
	pc, pcPlayer := newResultDevice(t, "42", "PC", h.transport)
	phone := newTestDevice(t, "42", "Phone", h.transport) // no ResultHandler: an older build
	pair(t, pc, phone)
	ctx := context.Background()

	res, err := phone.node.CommandResult(ctx, pc.node.ID(), Command{Name: CmdInviteGet})
	if err != nil {
		t.Fatal(err)
	}
	var inv Invite
	if err := json.Unmarshal(res, &inv); err != nil || !inv.Enabled || !inv.Opened || inv.URL == "" || inv.QR == "" {
		t.Fatalf("invite %s (%v)", res, err)
	}
	if pcPlayer.invites.Load() != 1 {
		t.Fatalf("the invite ran %d times", pcPlayer.invites.Load())
	}
	if res, err := pc.node.CommandResult(ctx, pc.node.ID(), Command{Name: CmdInviteGet}); err != nil || len(res) == 0 {
		t.Fatalf("on this device: %s %v", res, err)
	}

	// A device that has no results answers an ack without one.
	_, err = pc.node.CommandResult(ctx, phone.node.ID(), Command{Name: CmdInviteGet})
	var re *RemoteError
	if !errors.As(err, &re) || re.Reason != ReasonUnsupported {
		t.Fatalf("an older device: %v", err)
	}
	if _, err := phone.node.CommandResult(ctx, phone.node.ID(), Command{Name: CmdInviteGet}); !errors.As(err, &re) || re.Reason != ReasonUnsupported {
		t.Fatalf("this device without results: %v", err)
	}

	// Plain commands go on as before through a ResultHandler.
	if err := phone.node.Command(ctx, pc.node.ID(), Command{Name: CmdResume}); err != nil {
		t.Fatal(err)
	}
	if _, err := phone.node.CommandResult(ctx, pc.node.ID(), Command{Name: CmdTakeOver}); !errors.As(err, &re) || re.Reason != ReasonBadRequest {
		t.Fatalf("take_over through CommandResult: %v", err)
	}
}

// TestResultWireCompat: an ack without a result is the same JSON as before
// results existed, and an older decoder reads an ack with one.
func TestResultWireCompat(t *testing.T) {
	st := State{Status: "playing"}
	b, err := json.Marshal(Message{Type: TypeAck, Re: "x", State: &st})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte(`"result"`)) {
		t.Fatalf("an ack without a result carries the key: %s", b)
	}
	// The Message of a build before results, field for field.
	type oldMessage struct {
		Type     string        `json:"t"`
		ID       string        `json:"id,omitempty"`
		Re       string        `json:"re,omitempty"`
		For      string        `json:"for,omitempty"`
		Hello    *Hello        `json:"hello,omitempty"`
		State    *State        `json:"state,omitempty"`
		Command  *Command      `json:"cmd,omitempty"`
		Queue    *Queue        `json:"queue,omitempty"`
		Transfer *Transfer     `json:"transfer,omitempty"`
		Done     *TransferDone `json:"done,omitempty"`
		Error    string        `json:"error,omitempty"`
	}
	old, _ := json.Marshal(oldMessage{Type: TypeAck, Re: "x", State: &st})
	if !bytes.Equal(old, b) {
		t.Fatalf("ack bytes changed:\nold %s\nnew %s", old, b)
	}
	withResult, _ := json.Marshal(Message{Type: TypeAck, Re: "x", State: &st, Result: json.RawMessage(`{"url":"u"}`)})
	var o oldMessage
	if err := json.Unmarshal(withResult, &o); err != nil || o.Type != TypeAck || o.Re != "x" || o.State == nil {
		t.Fatalf("an older build reading an ack with a result: %+v %v", o, err)
	}
	var back Message
	if err := json.Unmarshal(withResult, &back); err != nil || string(back.Result) != `{"url":"u"}` {
		t.Fatalf("round trip: %s %v", back.Result, err)
	}
}

//go:build webapp

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/connect"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/queue"
)

// A hand-over without audio: the snapshot of one engine, loaded into an
// emptied engine, gives back the same queue, cursor, source, modes, item and
// position, paused.
func TestConnectSnapshotAdoptRoundTrip(t *testing.T) {
	r := newResumeRig(t)
	r.signIn("42")
	ts := richTracks(6)
	loadPlaying(ts, 3, queue.Source{Kind: queue.SourceFlow})
	queueMu.Lock()
	engineQ.SetRepeat(queue.RepeatAll)
	queueMu.Unlock()
	pendMu.Lock()
	pending = &resumePending{track: ts[3], pos: 61_000, seq: playSeq.Load(), inQueue: true}
	pendMu.Unlock()

	tr, err := connectPlayer{}.Snapshot()
	if err != nil || tr == nil {
		t.Fatalf("snapshot: %v %v", tr, err)
	}
	if tr.Playing {
		t.Fatal("a paused engine reported playing")
	}
	// The snapshot is the resume format, for this user.
	var st resumeState
	if err := json.Unmarshal(tr.Session, &st); err != nil || st.UserID != "42" || st.Index != 3 || st.PositionMS != 61_000 {
		t.Fatalf("session %+v %v", st, err)
	}

	// The other device: an empty engine of the same user.
	resetEngineQueue()
	setCurrentTrack(deezer.Track{})
	pendMu.Lock()
	pending = nil
	pendMu.Unlock()
	if err := (connectPlayer{}).Adopt(connect.PeerInfo{}, tr); err != nil {
		t.Fatal(err)
	}
	queueMu.Lock()
	got, idx, src, rep := engineQ.Tracks(), engineQ.Index(), engineQ.Source(), engineQ.Repeat()
	queueMu.Unlock()
	if !reflect.DeepEqual(got, ts) || idx != 3 || src.Kind != queue.SourceFlow || rep != queue.RepeatAll {
		t.Fatalf("queue after adopt: %d rows, index %d, source %+v, repeat %v", len(got), idx, src, rep)
	}
	pr, ok := pendingResume()
	if !ok || pr.track.ID != ts[3].ID || pr.pos != 61_000 {
		t.Fatalf("pending %+v %v", pr, ok)
	}
	if cur := currentTrack(); cur.ID != ts[3].ID {
		t.Fatalf("now playing %q", cur.ID)
	}
	ps := connectPlayer{}.State()
	if ps.Status != "paused" || ps.PositionMS != 61_000 || ps.QueueIndex != 3 || ps.SourceKind != queue.SourceFlow || len(ps.Track) == 0 {
		t.Fatalf("state %+v", ps)
	}

	// Another user's session is refused and changes nothing.
	other := strings.Replace(string(tr.Session), `"userId":"42"`, `"userId":"43"`, 1)
	err = connectPlayer{}.Adopt(connect.PeerInfo{}, &connect.Transfer{Session: json.RawMessage(other)})
	var re *connect.RemoteError
	if !errors.As(err, &re) || re.Reason != connect.ReasonBadRequest {
		t.Fatalf("other user: %v", err)
	}
	// A playing session needs the audio player, which this engine lacks.
	err = connectPlayer{}.Adopt(connect.PeerInfo{}, &connect.Transfer{Session: tr.Session, Playing: true})
	if !errors.As(err, &re) || re.Reason != reasonNotReady {
		t.Fatalf("no player: %v", err)
	}
	queueMu.Lock()
	n := engineQ.Len()
	queueMu.Unlock()
	if n != len(ts) {
		t.Fatal("a refused hand-over touched the queue")
	}
}

// Commands from another device get the checks of the API routes.
func TestConnectCommandsAreChecked(t *testing.T) {
	r := newResumeRig(t)
	r.signIn("42")
	loadPlaying(richTracks(3), 0, queue.Source{})
	run := func(name, args string) error {
		return connectPlayer{}.Command(connect.PeerInfo{}, connect.Command{Name: name, Args: json.RawMessage(args)})
	}
	reason := func(err error) string {
		var re *connect.RemoteError
		if errors.As(err, &re) {
			return re.Reason
		}
		if err != nil {
			return err.Error()
		}
		return ""
	}
	for _, tc := range []struct{ name, args, want string }{
		{"repeat", `{"mode":"all"}`, ""},
		{"shuffle", `{"on":true}`, ""},
		{"repeat", `{"mode":"sometimes"}`, connect.ReasonBadRequest},
		{"shuffle", `{}`, connect.ReasonBadRequest},
		{"seek", `{"positionMs":-1}`, connect.ReasonBadRequest},
		{"volume", `{"volume":2}`, connect.ReasonBadRequest},
		{"queue_move", `{"from":0}`, connect.ReasonBadRequest},
		{"queue_set", `{"tracks":null,"index":0}`, connect.ReasonBadRequest},
		{"play", `{"trackId":"1","albumId":"2"}`, connect.ReasonBadRequest},
		{"play", `{"trackId":"../x"}`, connect.ReasonBadRequest},
		{"pause", ``, reasonNotReady}, // no audio player in this engine
		{"take_over", `{}`, connect.ReasonUnsupported},
		{"rm_rf", `{}`, connect.ReasonUnsupported},
		{"seek", `[`, connect.ReasonBadRequest},
	} {
		if got := reason(run(tc.name, tc.args)); got != tc.want {
			t.Errorf("%s %s: %q, want %q", tc.name, tc.args, got, tc.want)
		}
	}
	queueMu.Lock()
	rep, sh := engineQ.Repeat(), engineQ.Shuffle()
	queueMu.Unlock()
	if rep != queue.RepeatAll || !sh {
		t.Fatal("valid commands not applied")
	}
}

// The routes answer while Connect is off, and nothing listens.
func TestConnectRoutesWhileOff(t *testing.T) {
	h, _ := webTestEngine(t)
	code, body := webDo(t, h, "GET", "/api/connect", "")
	if code != http.StatusOK || body["available"] != true || body["enabled"] != false || body["running"] != false {
		t.Fatalf("status: %d %v", code, body)
	}
	if code, body := webDo(t, h, "POST", "/api/connect/join", "{}"); code != http.StatusConflict {
		t.Fatalf("join while off: %d %v", code, body)
	}
	if code, body := webDo(t, h, "POST", "/api/connect/transfer", `{"from":"0123456789abcdef","to":"fedcba9876543210"}`); code != http.StatusConflict {
		t.Fatalf("transfer while off: %d %v", code, body)
	}
	connectMu.Lock()
	n := connectNode
	connectMu.Unlock()
	if n != nil {
		t.Fatal("a node runs although the switch is off")
	}
}

// Connect is on until the owner turns it off, and an off is kept.
func TestConnectOnByDefault(t *testing.T) {
	h, _ := webTestEngine(t)
	connectOffByDefault.Store(false)
	t.Cleanup(func() {
		connectMu.Lock()
		connectStore = nil
		connectMu.Unlock()
	})
	// Signed out: on, but nothing runs.
	connectSync()
	code, body := webDo(t, h, "GET", "/api/connect", "")
	if code != http.StatusOK || body["enabled"] != true || body["running"] != false || body["error"] != "signed_out" {
		t.Fatalf("default: %d %v", code, body)
	}
	if code, body := webDo(t, h, "PATCH", "/api/connect", `{"enabled":false}`); code != 200 || body["enabled"] != false {
		t.Fatalf("switch off: %d %v", code, body)
	}
	// The choice is on disk: a fresh store of the same directory keeps it.
	dir, _ := config.Dir()
	s, err := connect.OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c := s.EnabledChoice(); c == nil || *c {
		t.Fatalf("stored choice %v", c)
	}
	connectMu.Lock()
	connectStore = nil
	connectMu.Unlock()
	if _, body := webDo(t, h, "GET", "/api/connect", ""); body["enabled"] != false || body["error"] != nil {
		t.Fatalf("after a reload: %v", body)
	}
}

// peerPlayer is the other device of the engine tests over the LAN: a player
// that only records.
type peerPlayer struct {
	session   json.RawMessage
	adopted   chan *connect.Transfer
	release   chan struct{}
	commands  chan string
	snapshots atomic.Int32
	status    atomic.Value // string; "paused" when unset
	volume    atomic.Value // float64; 0 when unset
	// notReady: commands are refused as by a device that is not signed in.
	notReady atomic.Bool
}

func (p *peerPlayer) State() connect.State {
	s, _ := p.status.Load().(string)
	if s == "" {
		s = "paused"
	}
	v, _ := p.volume.Load().(float64)
	return connect.State{Status: s, Volume: v}
}
func (p *peerPlayer) Command(_ connect.PeerInfo, c connect.Command) error {
	if p.commands != nil {
		select {
		case p.commands <- c.Name:
		default:
		}
	}
	if p.notReady.Load() {
		return &connect.RemoteError{Reason: reasonNotReady}
	}
	switch c.Name {
	case connect.CmdResume:
		p.status.Store("playing")
	case connect.CmdPause:
		p.status.Store("paused")
	case connect.CmdVolume:
		var a struct{ Volume float64 }
		if json.Unmarshal(c.Args, &a) == nil {
			p.volume.Store(a.Volume)
		}
	}
	return nil
}
func (p *peerPlayer) Queue() (*connect.Queue, error) {
	return &connect.Queue{Tracks: json.RawMessage(`[]`)}, nil
}
func (p *peerPlayer) Snapshot() (*connect.Transfer, error) {
	p.snapshots.Add(1)
	return &connect.Transfer{Session: p.session}, nil
}
func (p *peerPlayer) Adopt(_ connect.PeerInfo, t *connect.Transfer) error {
	p.adopted <- t
	return nil
}
func (p *peerPlayer) Release(connect.PeerInfo) { p.release <- struct{}{} }

// pairedPhone starts the engine's node (on by default for the signed-in
// user, named Desk) and a phone over the LAN transport on loopback, and pairs
// them with a code. It returns the desk's id.
func pairedPhone(t *testing.T, h http.Handler) (self string, phone *connect.Node, pp *peerPlayer) {
	t.Helper()
	p1, p2 := freeUDP(t), freeUDP(t)
	lan := func(listen, announce int) func([connect.RoomSize]byte, connect.DeviceID) connect.Transport {
		return func(room [connect.RoomSize]byte, self connect.DeviceID) connect.Transport {
			return connect.NewLAN(connect.LANConfig{
				ListenUDP: "127.0.0.1:" + strconv.Itoa(listen), ListenTCP: "127.0.0.1:0",
				Announce: []string{"127.0.0.1:" + strconv.Itoa(announce)}, BeaconEvery: 300 * time.Millisecond,
			}, room, self)
		}
	}
	prev := connectTransport
	connectTransport = lan(p1, p2)
	t.Cleanup(func() {
		connectMu.Lock()
		n := connectNode
		connectNode = nil
		connectLive.Store(nil)
		connectMu.Unlock()
		if n != nil {
			n.Stop()
		}
		connectTransport = prev
		connectMu.Lock()
		connectStore = nil
		connectMu.Unlock()
	})

	// Nobody turns it on: the default does, for the signed-in user.
	connectOffByDefault.Store(false)
	connectSync()
	code, body := webDo(t, h, "PATCH", "/api/connect", `{"name":"Desk"}`)
	if code != 200 || body["running"] != true || body["enabled"] != true {
		t.Fatalf("on by default: %d %v", code, body)
	}
	self = body["device"].(map[string]any)["id"].(string)

	store, err := connect.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pp = &peerPlayer{adopted: make(chan *connect.Transfer, 1), release: make(chan struct{}, 1), commands: make(chan string, 8)}
	phone, err = connect.NewNode(connect.Config{
		Store: store, UserID: "42", Kind: connect.KindPhone, DefaultName: "Phone", Handler: pp,
		NewTransport: lan(p2, p1),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := phone.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(phone.Stop)

	// Pairing: the phone asks, the desk shows the request, the owner types
	// the code shown on the phone.
	if err := phone.StartJoin(); err != nil {
		t.Fatal(err)
	}
	wait(t, "the request on the desk", func() bool {
		_, body := webDo(t, h, "GET", "/api/connect", "")
		reqs, _ := body["requests"].([]any)
		return len(reqs) == 1 && phone.JoinStatus().State == connect.JoinCode
	})
	sas := phone.JoinStatus().Code
	if code, body := webDo(t, h, "POST", "/api/connect/requests/"+phone.ID().String(), `{"code":"`+sas+`"}`); code != 200 {
		t.Fatalf("approve: %d %v", code, body)
	}
	wait(t, "the two devices to see each other", func() bool {
		_, body := webDo(t, h, "GET", "/api/connect", "")
		devs, _ := body["devices"].([]any)
		return len(devs) == 2 && len(phone.Peers()) == 2
	})
	return self, phone, pp
}

// The engine's node and another device over the LAN transport on loopback:
// on by default, paired with a code, then a command, a
// hand-over to the engine and one away from it.
func TestConnectEngineOverLAN(t *testing.T) {
	if testing.Short() {
		t.Skip("network")
	}
	r := newResumeRig(t)
	h, _ := webTestEngine(t)
	r.signIn("42")
	self, phone, pp := pairedPhone(t, h)

	// The phone controls the desk.
	selfID, _ := connect.ParseDeviceID(self)
	ctx := context.Background()
	if err := phone.Command(ctx, selfID, connect.Command{Name: "repeat", Args: json.RawMessage(`{"mode":"one"}`)}); err != nil {
		t.Fatal(err)
	}
	queueMu.Lock()
	rep := engineQ.Repeat()
	queueMu.Unlock()
	if rep != queue.RepeatOne {
		t.Fatal("command not applied")
	}

	// Hand-over from the phone to the desk, asked on the desk.
	ts := richTracks(4)
	sess, _ := json.Marshal(resumeState{Version: resumeVersion, UserID: "42", Tracks: ts, Index: 2, Repeat: "all",
		SourceKind: queue.SourceFlow, Current: &ts[2], Kind: "track", PositionMS: 30_000})
	pp.session = sess
	if code, body := webDo(t, h, "POST", "/api/connect/transfer", `{"from":"`+phone.ID().String()+`","to":"`+self+`"}`); code != 200 {
		t.Fatalf("transfer: %d %v", code, body)
	}
	queueMu.Lock()
	idx, n := engineQ.Index(), engineQ.Len()
	queueMu.Unlock()
	if pr, ok := pendingResume(); idx != 2 || n != 4 || !ok || pr.pos != 30_000 {
		t.Fatalf("after the hand-over: index %d of %d, pending %+v", idx, n, pr)
	}
	select {
	case <-pp.release:
	case <-time.After(5 * time.Second):
		t.Fatal("the phone was not told to stop")
	}

	// And back to the phone, asked on the desk.
	if code, body := webDo(t, h, "POST", "/api/connect/transfer", `{"from":"`+self+`","to":"`+phone.ID().String()+`"}`); code != 200 {
		t.Fatalf("transfer back: %d %v", code, body)
	}
	select {
	case got := <-pp.adopted:
		var st resumeState
		if json.Unmarshal(got.Session, &st) != nil || st.Index != 2 || len(st.Tracks) != 4 || st.PositionMS != 30_000 {
			t.Fatalf("the phone got %s", got.Session)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the phone got nothing")
	}

	// The phone plays: the desk shows it as the device holding the session.
	if _, body := webDo(t, h, "GET", "/api/connect", ""); body["active"] == phone.ID().String() {
		t.Fatalf("the phone holds the session before it plays: %v", body["active"])
	}
	pp.status.Store("playing")
	phone.Publish()
	wait(t, "the phone as the active device", func() bool {
		_, body := webDo(t, h, "GET", "/api/connect", "")
		return body["active"] == phone.ID().String()
	})

	// Switched off: the node is gone.
	if code, body := webDo(t, h, "PATCH", "/api/connect", `{"enabled":false}`); code != 200 || body["running"] != false {
		t.Fatalf("switch off: %d %v", code, body)
	}
}

func wait(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func freeUDP(t *testing.T) int {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).Port
}

// o51: the phone holds the session, paused (it played last). The desk's own
// play button resumes it on the phone, where it is: no hand-over, nothing
// pulled to the desk (a paused session pulled over arrived paused, and the
// music never came back).
func TestConnectResumeGoesToThePausedHolder(t *testing.T) {
	if testing.Short() {
		t.Skip("network")
	}
	r := newResumeRig(t)
	h, _ := webTestEngine(t)
	r.signIn("42")
	prevHere := connectHereState
	connectHereState = func() (bool, bool) { return true, false } // an idle player on the desk
	t.Cleanup(func() { connectHereState = prevHere })
	_, phone, pp := pairedPhone(t, h)

	holder := func(playing bool) func() bool {
		return func() bool {
			a, ok := connectLive.Load().Active()
			return ok && a.ID == phone.ID() && a.Playing == playing
		}
	}
	// The phone played, then paused: it holds the session, paused.
	pp.status.Store("playing")
	phone.Publish()
	wait(t, "the phone playing", holder(true))

	for _, toggle := range []bool{false, true} {
		pp.status.Store("paused")
		phone.Publish()
		wait(t, "the phone holding the session, paused", holder(false))
		start := time.Now()
		connectResume(toggle)
		select {
		case name := <-pp.commands:
			want := connect.CmdResume
			if toggle {
				want = connect.CmdToggle
			}
			if name != want {
				t.Fatalf("the phone got %q, want %q", name, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("toggle=%v: the phone was not told to resume", toggle)
		}
		t.Logf("toggle=%v: resume on the holder answered in %v", toggle, time.Since(start).Round(time.Microsecond))
		if n := pp.snapshots.Load(); n != 0 {
			t.Fatalf("the session was pulled to the desk (%d snapshots)", n)
		}
		if toggle {
			pp.status.Store("playing") // the fake player acts on resume and pause only
			phone.Publish()
		}
		wait(t, "the phone playing, holding the session", holder(true))
	}
}

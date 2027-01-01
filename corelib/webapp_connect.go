//go:build webapp

package main

// Connect v2 in the web engine: "Connect to my other devices".
//
// The protocol, its keys and the network live in internal/connect; this file
// is the player behind it (connectPlayer, a connect.Handler) and the Node's
// life cycle. The switch is on by default; the owner can turn it off, and that
// choice is kept (connect.Store). One Node runs while the switch is on and a Deezer user
// is signed in; it belongs to that user id (the ACTIVE one: a Family profile
// is a user of its own, so it is a group of its own). A sign-out, an account
// change or a profile switch stops it, and the next user's starts.
//
// A hand-over uses the session format of webapp_resume.go: the source sends
// its resumeState (queue rows, cursor, endless source, shuffle, repeat, item,
// position), the target loads it into its engine the way a restart does and
// starts it at the position; the source stops only once the target plays.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/audio"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/bridge"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/connect"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webhost"
)

var (
	connectMu    sync.Mutex
	connectStore *connect.Store
	connectDir   string
	connectNode  *connect.Node
	// connectLive is connectNode for connectKick, which must not take
	// connectMu: it runs inside engine callbacks of the Node that a stop
	// under connectMu waits for.
	connectLive  atomic.Pointer[connect.Node]
	connectErr   string // why the node does not run although enabled
	connectKickC = make(chan struct{}, 1)

	// The sync goroutine of startConnect, nil while none runs.
	connectLoopMu   sync.Mutex
	connectLoopStop chan struct{}
	connectLoopDone chan struct{}

	// connectTransport builds the Node's transport; tests replace it.
	connectTransport func(room [connect.RoomSize]byte, self connect.DeviceID) connect.Transport
	// connectAdoptWait bounds how long a hand-over waits for the stream.
	connectAdoptWait = 20 * time.Second
	// connectOffByDefault flips the default of the switch. The app leaves it
	// false: until the owner chooses, Connect is on, so a signed-in user's
	// devices find each other with no setup. Tests set it so that signing in a
	// fake user opens no socket.
	connectOffByDefault atomic.Bool
)

// connectRelay is the relay connection of the running node, as it last said.
var connectRelay atomic.Pointer[connect.RelayStatus]

// connectRelayOptions gives the Node the relay the owner set (none by
// default); the address is read again by the node, so a change applies
// without a restart.
func connectRelayOptions(s *connect.Store) *connect.RelayOptions {
	return &connect.RelayOptions{
		URL:      s.Relay,
		OnStatus: func(rs connect.RelayStatus) { connectRelay.Store(&rs) },
	}
}

// connectEnabled is the switch: the owner's choice, else the default.
func connectEnabled(s *connect.Store) bool {
	if c := s.EnabledChoice(); c != nil {
		return *c
	}
	return !connectOffByDefault.Load()
}

// startConnect starts the goroutine that keeps the Node in line with the
// switch and the session. Called with every web server; stopConnect ends it.
func startConnect() {
	connectLoopMu.Lock()
	if connectLoopStop == nil {
		stop, done := make(chan struct{}), make(chan struct{})
		connectLoopStop, connectLoopDone = stop, done
		go connectLoop(stop, done)
	}
	connectLoopMu.Unlock()
	connectKick()
}

func connectLoop(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	for {
		select {
		case <-stop:
			return
		case <-connectKickC:
		}
		wait := time.NewTimer(connectCoalesce) // coalesce a burst of changes
		select {
		case <-stop:
			wait.Stop()
			return
		case <-wait.C:
		}
		connectSync()
	}
}

// stopConnect ends the sync goroutine and the Node, and returns once both are
// gone: no sync runs afterwards, so nothing opens the store of whatever the
// config directory is by then. A sync that was only asked for is dropped.
// startConnect brings both back. Not to be called from a Node callback.
func stopConnect() {
	connectLoopMu.Lock()
	stop, done := connectLoopStop, connectLoopDone
	connectLoopStop, connectLoopDone = nil, nil
	connectLoopMu.Unlock()
	if stop != nil {
		close(stop)
		<-done
	}
	select {
	case <-connectKickC:
	default:
	}
	connectMu.Lock()
	defer connectMu.Unlock()
	if n := connectNode; n != nil {
		connectNode = nil
		connectLive.Store(nil)
		n.Stop()
	}
	connectStore, connectDir, connectErr = nil, "", ""
}

// connectKick asks for a sync and publishes the player state. Cheap and
// non-blocking: notifyWebState calls it on every change.
func connectKick() {
	if n := connectLive.Load(); n != nil {
		n.Publish()
	}
	select {
	case connectKickC <- struct{}{}:
	default:
	}
}

// connectNotify wakes the UI's event streams. Not notifyWebState: nothing of
// this device's player changed.
func connectNotify() {
	if h := webHandler.Load(); h != nil {
		h.Notify()
	}
}

// connectStoreLocked opens the store of the config directory (in memory when
// there is none).
func connectStoreLocked() (*connect.Store, error) {
	dir, _ := config.Dir()
	if connectStore != nil && dir == connectDir {
		return connectStore, nil
	}
	s, err := connect.OpenStore(dir)
	if err != nil {
		return nil, err
	}
	connectStore, connectDir = s, dir
	return s, nil
}

func connectUserID() string {
	c := curClient()
	if c == nil {
		return ""
	}
	resumeMu.Lock() // resumeUserID is swapped by tests under it
	uid := resumeUserID(c)
	resumeMu.Unlock()
	if !validResumeUID(uid) {
		return ""
	}
	return uid
}

// connectSync starts, stops or replaces the Node.
func connectSync() {
	connectMu.Lock()
	defer connectMu.Unlock()
	store, err := connectStoreLocked()
	if err != nil {
		odlog.Warn("connect: %v", err)
		return
	}
	enabled := connectEnabled(store)
	uid := ""
	if enabled {
		uid = connectUserID()
	}
	want := uid != ""
	if n := connectNode; n != nil && (!want || n.UserID() != uid) {
		connectNode = nil
		connectLive.Store(nil)
		n.Stop()
	}
	connectErr = ""
	if enabled && uid == "" {
		connectErr = "signed_out"
	}
	if !want {
		return
	}
	if connectNode == nil {
		n, err := connect.NewNode(connect.Config{
			Store: store, UserID: uid,
			Kind: connectKind(), Version: coreVersion, DefaultName: connectDefaultName(),
			Handler:      connectPlayer{},
			NewTransport: connectTransport,
			Account:      connectAccountFor(uid),
			Logf:         odlog.Info,
			// The UI's event stream carries the devices (webapi "connect"
			// event): a peer's state is on screen as soon as it arrives.
			OnChange: connectNotify,
			Relay:    connectRelayOptions(store),
		})
		if err != nil {
			odlog.Warn("connect: %v", err)
			return
		}
		connectNode = n
		connectLive.Store(n)
	}
	if !connectNode.Running() {
		if err := connectNode.Start(); err != nil {
			connectErr = "network"
			odlog.Warn("connect: could not open the network: %v", err)
		}
		connectNotify()
	}
}

func connectKind() string {
	if runtime.GOOS == "android" {
		return connect.KindPhone
	}
	return connect.KindDesktop
}

func connectDefaultName() string {
	if runtime.GOOS == "android" {
		return "Android phone"
	}
	if h, err := os.Hostname(); err == nil && h != "" && h != "localhost" {
		return h
	}
	return "Computer"
}

func runningNode() (*connect.Node, error) {
	connectMu.Lock()
	n := connectNode
	connectMu.Unlock()
	if n == nil || !n.Running() {
		return nil, webapi.ErrConnectOff
	}
	return n, nil
}

// connectError maps a Node error to the API.
func connectError(err error) error {
	var re *connect.RemoteError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, connect.ErrNotRunning):
		return webapi.ErrConnectOff
	case errors.Is(err, connect.ErrUnknownPeer), errors.Is(err, connect.ErrNoRequest):
		return &webapi.StatusError{Code: http.StatusNotFound, Err: errors.New("unknown_device")}
	case errors.Is(err, connect.ErrWrongCode):
		return &webapi.StatusError{Code: http.StatusBadRequest, Err: errors.New("wrong_code")}
	case errors.Is(err, connect.ErrSelf):
		return webapi.BadRequestf("that is this device")
	case errors.Is(err, connect.ErrUnreachable):
		return &webapi.StatusError{Code: http.StatusGatewayTimeout, Err: errors.New("device_unreachable")}
	case errors.Is(err, connect.ErrTimeout), errors.Is(err, context.DeadlineExceeded):
		return &webapi.StatusError{Code: http.StatusGatewayTimeout, Err: errors.New("device_timeout")}
	case errors.As(err, &re):
		reason := connect.ReasonFailed
		switch re.Reason {
		case connect.ReasonBadRequest, connect.ReasonUnsupported, connect.ReasonBusy, connect.ReasonNothing, reasonNotReady,
			reasonNoLANAddress, reasonLANListenFailed, reasonShuttingDown:
			reason = re.Reason
		}
		return webapi.Upstreamf("device_%s", reason)
	}
	return err
}

const reasonNotReady = "not_ready"

// connectCoalesce is how long a sync waits for more changes to arrive.
const connectCoalesce = 200 * time.Millisecond

// Why a device could not open an invite (the codes of its web server).
const (
	reasonNoLANAddress    = "no_lan_address"    // no network address (no Wi-Fi)
	reasonLANListenFailed = "lan_listen_failed" // the port is taken
	reasonShuttingDown    = "shutting_down"
)

func connectDevice(s string) (connect.DeviceID, error) {
	id, ok := connect.ParseDeviceID(s)
	if !ok {
		return id, webapi.BadRequestf("invalid device id")
	}
	return id, nil
}

// ---- webapi.Connect ----

var _ webapi.Connect = (*webEngine)(nil)

func (e *webEngine) ConnectStatus() webapi.ConnectStatus {
	connectMu.Lock()
	store, _ := connectStoreLocked()
	n, cerr := connectNode, connectErr
	connectMu.Unlock()
	st := webapi.ConnectStatus{Available: true, Error: cerr, Devices: []connect.PeerInfo{}, Requests: []connect.JoinRequest{}, Join: connect.JoinStatus{State: connect.JoinIdle}, RelayState: connect.RelayOff}
	if store != nil {
		st.Enabled = connectEnabled(store)
		name := store.Name()
		if name == "" {
			name = connectDefaultName()
		}
		st.Device = map[string]string{"id": store.DeviceID().String(), "name": name, "kind": connectKind()}
		st.Relay = store.Relay()
	}
	if n != nil && n.Running() {
		st.Running = true
		st.Devices = n.Peers()
		st.Join = n.JoinStatus()
		st.AutoPaused = n.AutoPairPaused()
		if secret, err := store.Secret(n.UserID(), false); err == nil && secret != nil {
			st.RelayRoomKey, _ = connect.RelayRoomKey(secret)
		}
		if rs := connectRelay.Load(); rs != nil {
			st.RelayState, st.RelayError, st.RelayPeers = rs.State, rs.Error, rs.Peers
		}
		if r := n.JoinRequests(); r != nil {
			st.Requests = r
		}
		if a, ok := n.Active(); ok {
			st.Active = a.ID.String()
		}
	}
	return st
}

func (e *webEngine) ConnectUpdate(p webapi.ConnectPatch) error {
	connectMu.Lock()
	store, err := connectStoreLocked()
	n := connectNode
	connectMu.Unlock()
	if err != nil {
		return err
	}
	if p.Name != nil {
		if n != nil {
			err = n.SetName(*p.Name)
		} else {
			err = store.SetName(*p.Name)
		}
		if err != nil {
			return err
		}
	}
	if p.Relay != nil {
		// A running node picks the new address up within seconds, and shares
		// it with the group's other devices, which adopt it.
		set := store.SetRelay
		if n != nil {
			set = n.SetRelay
		}
		if err := set(*p.Relay); err != nil {
			return webapi.BadRequestf("invalid relay address")
		}
	}
	if p.Enabled != nil {
		// Stored even when it matches the default: from then on it is the
		// owner's choice.
		if c := store.EnabledChoice(); c == nil || *c != *p.Enabled {
			if err := store.SetEnabled(*p.Enabled); err != nil {
				return err
			}
		}
		connectSync() // at once, so the answer says what is
	}
	return nil
}

func (e *webEngine) ConnectReset() error {
	n, err := runningNode()
	if err != nil {
		return err
	}
	return connectError(n.Reset())
}

func (e *webEngine) ConnectJoin() error {
	n, err := runningNode()
	if err != nil {
		return err
	}
	return connectError(n.StartJoin())
}

func (e *webEngine) ConnectJoinCancel() {
	if n, err := runningNode(); err == nil {
		n.CancelJoin()
	}
}

func (e *webEngine) ConnectApprove(id, code string) error {
	n, err := runningNode()
	if err != nil {
		return err
	}
	did, err := connectDevice(id)
	if err != nil {
		return err
	}
	return connectError(n.Approve(did, code))
}

func (e *webEngine) ConnectReject(id string) error {
	n, err := runningNode()
	if err != nil {
		return err
	}
	did, err := connectDevice(id)
	if err != nil {
		return err
	}
	return connectError(n.Reject(did))
}

func (e *webEngine) ConnectCommand(id, name string, args json.RawMessage) error {
	n, err := runningNode()
	if err != nil {
		return err
	}
	did, err := connectDevice(id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if did == n.ID() {
		// This device: the same code path as for a peer, errors as the API's.
		return connectPlayer{}.run(connect.Command{Name: name, Args: args})
	}
	return connectError(n.Command(ctx, did, connect.Command{Name: name, Args: args}))
}

func (e *webEngine) ConnectQueue(id string) (any, error) {
	n, err := runningNode()
	if err != nil {
		return nil, err
	}
	did, err := connectDevice(id)
	if err != nil {
		return nil, err
	}
	if did == n.ID() {
		return e.Queue()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	q, err := n.QueueOf(ctx, did)
	if err != nil {
		return nil, connectError(err)
	}
	src := webapi.QueueSource{Kind: q.SourceKind, ID: q.SourceID, Endless: q.SourceKind != ""}
	tracks := q.Tracks
	if len(tracks) == 0 {
		tracks = json.RawMessage("[]")
	}
	return map[string]any{"version": q.Version, "index": q.Index, "tracks": tracks, "source": src}, nil
}

func (e *webEngine) ConnectTransfer(from, to string) error {
	n, err := runningNode()
	if err != nil {
		return err
	}
	f, err := connectDevice(from)
	if err != nil {
		return err
	}
	t, err := connectDevice(to)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), connectAdoptWait+20*time.Second)
	defer cancel()
	return connectError(n.Transfer(ctx, f, t))
}

// ---- inviting friends to a device ----

var _ webapi.ConnectInviter = (*webEngine)(nil)

// ConnectInvite asks a device of the group for its join link (turning joining
// on there if it is off): the owner shows its QR code on his phone, and his
// friends join the device that plays with the ordinary device role.
func (e *webEngine) ConnectInvite(id string) (webapi.ConnectInvite, error) {
	return connectInviteCall(id, connect.CmdInviteGet)
}

// ConnectInviteStatus is a device's invite as it is, changing nothing: the
// phone shows an invite that is still open after it restarted.
func (e *webEngine) ConnectInviteStatus(id string) (webapi.ConnectInvite, error) {
	return connectInviteCall(id, connect.CmdInviteStatus)
}

// ConnectInviteClose turns joining back off on the device if the invite
// turned it on.
func (e *webEngine) ConnectInviteClose(id string) (webapi.ConnectInvite, error) {
	return connectInviteCall(id, connect.CmdInviteClose)
}

func connectInviteCall(id, name string) (webapi.ConnectInvite, error) {
	n, err := runningNode()
	if err != nil {
		return webapi.ConnectInvite{}, err
	}
	did, err := connectDevice(id)
	if err != nil {
		return webapi.ConnectInvite{}, err
	}
	var res json.RawMessage
	if did == n.ID() {
		inv, err := connectInviteHere(name)
		if err != nil {
			return webapi.ConnectInvite{}, connectError(err) // as a peer's: 502 device_*
		}
		res, _ = json.Marshal(inv)
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		res, err = n.CommandResult(ctx, did, connect.Command{Name: name})
		cancel()
		if err != nil {
			return webapi.ConnectInvite{}, connectError(err)
		}
	}
	var inv webapi.ConnectInvite
	if json.Unmarshal(res, &inv) != nil {
		return webapi.ConnectInvite{}, webapi.Upstreamf("device_%s", connect.ReasonFailed)
	}
	return inv, nil
}

// connectInviteHere opens or closes an invite on this device's web server.
func connectInviteHere(name string) (connect.Invite, error) {
	h := webHandler.Load()
	if h == nil {
		return connect.Invite{}, &connect.RemoteError{Reason: connect.ReasonUnsupported}
	}
	var (
		inv webhost.Invite
		err error
	)
	switch name {
	case connect.CmdInviteGet:
		inv, err = h.OpenInvite()
	case connect.CmdInviteClose:
		inv = h.CloseInvite()
	default: // connect.CmdInviteStatus
		inv = h.InviteStatus()
	}
	if err != nil {
		odlog.Warn("connect: could not open an invite: %v", err)
		// The web server's short code says why (no Wi-Fi address, the port is
		// taken), for the owner's phone to say so.
		reason := connect.ReasonFailed
		switch code := err.Error(); code {
		case reasonNoLANAddress, reasonLANListenFailed, reasonShuttingDown:
			reason = code
		}
		return connect.Invite{}, &connect.RemoteError{Reason: reason}
	}
	return connect.Invite{Enabled: inv.Enabled, URL: inv.URL, QR: inv.QR, Opened: inv.Opened}, nil
}

// ---- one session per group ----

// connectHereState reports whether this device has an audio player and
// whether it plays (or loads) now; tests replace it.
var connectHereState = func() (ready, playing bool) {
	p := curPlayer()
	if p == nil {
		return false, false
	}
	s := p.State()
	return true, s == audio.Playing || s == audio.Loading
}

// connectResumeWait bounds a resume sent to the device holding the session.
var connectResumeWait = 8 * time.Second

// connectSessionElsewhere reports the device that holds the group's session
// when it is another one: online, while nothing plays here.
func connectSessionElsewhere() (*connect.Node, connect.DeviceID, bool) {
	n := connectLive.Load()
	if n == nil || !n.Running() || routedRemote() != nil {
		return nil, connect.DeviceID{}, false
	}
	if ready, playing := connectHereState(); !ready || playing {
		return nil, connect.DeviceID{}, false
	}
	a, ok := n.Active()
	if !ok || a.ID == n.ID() || !a.Online {
		return nil, connect.DeviceID{}, false
	}
	return n, a.ID, true
}

// connectResume is a resume (or a toggle) from this device's API: the app's
// own play button. While another device holds the group's session, the
// session stays where it is, as with Spotify: the command goes to that
// device, which plays on (its resume is a new start there, so it holds the
// session from then on). Only when that device cannot be reached does this
// device resume what it has.
func connectResume(toggle bool) {
	if n, holder, ok := connectSessionElsewhere(); ok {
		name := connect.CmdResume
		if toggle {
			name = connect.CmdToggle
		}
		ctx, cancel := context.WithTimeout(context.Background(), connectResumeWait)
		err := n.Command(ctx, holder, connect.Command{Name: name})
		cancel()
		if err == nil {
			return
		}
		odlog.Info("connect: could not resume on the device holding the session, resuming here: %v", err)
	}
	if toggle {
		DZTogglePause()
	} else {
		DZResume()
	}
}

// connectActiveOf is the device holding the group's session; tests replace it.
var connectActiveOf = func(n *connect.Node) (connect.ActiveInfo, bool) { return n.Active() }

// connectQueueWait bounds a queue addition sent to the device holding the
// session.
var connectQueueWait = 8 * time.Second

// errHolderOffline answers an addition while the device holding the group's
// session is shown offline (or has left).
var errHolderOffline = &webapi.StatusError{Code: http.StatusConflict, Err: errors.New("device_offline")}

// connectQueueAdd sends a queue addition (add, play next) made through this
// device's API to the device that holds the group's session, when nothing
// plays here and another device holds it: a friend who joined the computer
// while the music plays on the phone adds to what plays. It reports whether
// the addition was dealt with (sent, or refused); false: add it here.
// A holder that cannot be reached is an error, never an addition here, where
// nobody would hear it.
func connectQueueAdd(req webapi.QueueAddRequest) (bool, error) {
	n := connectLive.Load()
	if n == nil || !n.Running() || routedRemote() != nil {
		return false, nil
	}
	if _, playing := connectHereState(); playing {
		return false, nil
	}
	a, ok := connectActiveOf(n)
	if !ok || a.ID == n.ID() {
		return false, nil
	}
	if !a.Online {
		return true, errHolderOffline
	}
	args, err := json.Marshal(req)
	if err != nil {
		return true, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), connectQueueWait)
	defer cancel()
	err = n.Command(ctx, a.ID, connect.Command{Name: connect.CmdQueueAdd, Args: args})
	var re *connect.RemoteError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &re) && re.Reason == reasonNotReady:
		// The holder is not signed in (any more): it plays nothing, so the
		// addition is this device's.
		odlog.Info("connect: the device holding the session is not ready, adding here")
		return false, nil
	case errors.Is(err, connect.ErrUnknownPeer):
		return true, errHolderOffline // gone since it was looked at
	}
	odlog.Info("connect: could not add to the queue of the device holding the session: %v", err)
	return true, connectError(err)
}

// connectPullSession brings the group's session here when another device
// holds it (connectSessionElsewhere), and plays it: a session that was paused
// there arrives paused, and is started here. It reports whether it did; when
// it could not, the caller resumes what is here.
func connectPullSession() bool {
	n, from, ok := connectSessionElsewhere()
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), connectAdoptWait+20*time.Second)
	defer cancel()
	if err := n.Transfer(ctx, from, n.ID()); err != nil {
		odlog.Info("connect: could not bring the session here, resuming this device's: %v", err)
		return false
	}
	if ready, playing := connectHereState(); ready && !playing {
		DZResume() // starts the adopted session at its position
	}
	return true
}

// connectSystemResume is a resume (or a toggle) from this device's system
// media controls: the notification, the lock screen, a headset button. Those
// are pressed on this device to hear the music on it, so the group's session
// comes here (a hand-over) and plays.
func connectSystemResume(toggle bool) {
	if connectPullSession() {
		return
	}
	if toggle {
		DZTogglePause()
	} else {
		DZResume()
	}
}

// ---- connect.Handler: this device's player ----

type connectPlayer struct{}

var (
	_ connect.Handler       = connectPlayer{}
	_ connect.ResultHandler = connectPlayer{}
)

// CommandResult answers the commands that have an answer (the invite) and
// carries the others out as Command does. Only a device of the owner's group
// gets here: the frames are sealed with the group's key.
func (p connectPlayer) CommandResult(from connect.PeerInfo, c connect.Command) (json.RawMessage, error) {
	switch c.Name {
	case connect.CmdInviteGet, connect.CmdInviteClose, connect.CmdInviteStatus:
		inv, err := connectInviteHere(c.Name)
		if err != nil {
			return nil, err
		}
		odlog.Info("connect: %s from %s: joining %v", c.Name, from.Name, inv.Enabled)
		return json.Marshal(inv)
	}
	return nil, p.Command(from, c)
}

func (connectPlayer) State() connect.State {
	ps := (&webEngine{}).PlayerState()
	st := connect.State{
		Status: ps.State, PositionMS: ps.PositionMS, DurationMS: ps.DurationMS, Volume: ps.Volume,
		Repeat: ps.Repeat, Shuffle: ps.Shuffle, Kind: ps.Kind,
		QueueIndex: ps.QueueIndex, QueueLength: ps.QueueLength, QueueVersion: ps.QueueVersion,
		SourceKind: ps.QueueSource.Kind, SourceID: ps.QueueSource.ID,
		Format: ps.Format, FormatLabel: ps.FormatLabel, IsPreview: ps.IsPreview, Error: ps.Error,
	}
	if ps.Track != nil {
		if b, err := json.Marshal(ps.Track); err == nil {
			st.Track = b
		}
	}
	return st
}

func (p connectPlayer) Command(_ connect.PeerInfo, c connect.Command) error {
	err := p.run(c)
	var se *webapi.StatusError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, webapi.ErrNotLoggedIn):
		return &connect.RemoteError{Reason: reasonNotReady}
	case errors.As(err, &se) && se.Code == http.StatusBadRequest:
		return &connect.RemoteError{Reason: connect.ReasonBadRequest}
	case errors.As(err, &se) && se.Code == http.StatusNotImplemented:
		return &connect.RemoteError{Reason: connect.ReasonUnsupported}
	}
	return &connect.RemoteError{Reason: connect.ReasonFailed}
}

// run carries out a command with the checks of the API route of the same
// name: the arguments come from another device.
func (connectPlayer) run(c connect.Command) error {
	e := &webEngine{}
	args := c.Args
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	var a struct {
		PositionMS *int64          `json:"positionMs"`
		Volume     *float64        `json:"volume"`
		On         *bool           `json:"on"`
		Mode       string          `json:"mode"`
		Tracks     json.RawMessage `json:"tracks"`
		Index      *int            `json:"index"`
		From       *int            `json:"from"`
		To         *int            `json:"to"`
	}
	if c.Name != connect.CmdPlay && c.Name != connect.CmdQueueAdd {
		if json.Unmarshal(args, &a) != nil {
			return webapi.BadRequestf("invalid args")
		}
	}
	index := func() (int, error) {
		if a.Index == nil || *a.Index < 0 {
			return 0, webapi.BadRequestf("index must be >= 0")
		}
		return *a.Index, nil
	}
	switch c.Name {
	case connect.CmdPlay:
		var req webapi.PlayRequest
		if json.Unmarshal(args, &req) != nil {
			return webapi.BadRequestf("invalid args")
		}
		if err := webapi.ValidatePlay(req); err != nil {
			return err
		}
		return e.Play(req)
	case connect.CmdPause:
		return e.Pause()
	// A peer's resume plays what is here: never the hand-over of
	// connectPullSession, which is for this device's system controls.
	case connect.CmdResume:
		return withAudio(DZResume)
	case connect.CmdToggle:
		return withAudio(DZTogglePause)
	case connect.CmdStop:
		return e.Stop()
	case connect.CmdNext:
		return e.Next()
	case connect.CmdPrev:
		return e.Prev()
	case connect.CmdSeek:
		if a.PositionMS == nil || *a.PositionMS < 0 {
			return webapi.BadRequestf("positionMs must be >= 0")
		}
		return e.SeekTo(*a.PositionMS)
	case connect.CmdVolume:
		if a.Volume == nil || *a.Volume < 0 || *a.Volume > 1 {
			return webapi.BadRequestf("volume must be between 0 and 1")
		}
		return e.SetVolume(*a.Volume)
	case connect.CmdShuffle:
		if a.On == nil {
			return webapi.BadRequestf("on is required")
		}
		e.SetShuffle(*a.On)
		return nil
	case connect.CmdRepeat:
		switch a.Mode {
		case "off", "all", "one":
		default:
			return webapi.BadRequestf("invalid mode")
		}
		e.SetRepeat(a.Mode)
		return nil
	case connect.CmdQueueSet:
		i, err := index()
		if err != nil {
			return err
		}
		n, err := webapi.TrackCount(a.Tracks, false)
		if err != nil {
			return err
		}
		if (n == 0 && i != 0) || (n > 0 && i >= n) {
			return webapi.BadRequestf("index out of range")
		}
		return e.QueueSet(a.Tracks, i)
	case connect.CmdQueueAdd:
		var req webapi.QueueAddRequest
		if json.Unmarshal(args, &req) != nil {
			return webapi.BadRequestf("invalid args")
		}
		hasTracks := len(req.Tracks) > 0 && strings.TrimSpace(string(req.Tracks)) != "null"
		if (req.TrackID == "") == !hasTracks || (req.TrackID != "" && !webapi.ValidID(req.TrackID)) {
			return webapi.BadRequestf("exactly one of trackId or tracks is required")
		}
		if hasTracks {
			if n, err := webapi.TrackCount(req.Tracks, true); err != nil || n == 0 {
				return webapi.BadRequestf("invalid tracks")
			}
		}
		return e.queueAddHere(req) // a peer's addition is for this queue: never sent on
	case connect.CmdQueueRemove:
		i, err := index()
		if err != nil {
			return err
		}
		return e.QueueRemove(i)
	case connect.CmdQueueMove:
		if a.From == nil || a.To == nil || *a.From < 0 || *a.To < 0 {
			return webapi.BadRequestf("from and to must be >= 0")
		}
		return e.QueueMove(*a.From, *a.To)
	case connect.CmdQueueJump:
		i, err := index()
		if err != nil {
			return err
		}
		return e.QueueJump(i)
	case connect.CmdQueueClear:
		return e.QueueClear()
	case connect.CmdQueueMore:
		_, err := e.QueueMore()
		return err
	}
	return &webapi.StatusError{Code: http.StatusNotImplemented, Err: errors.New("unsupported command")}
}

func (connectPlayer) Queue() (*connect.Queue, error) {
	queueMu.Lock()
	ts := append([]deezer.Track(nil), engineQ.Tracks()...)
	idx, ver, src := engineQ.Index(), engineQ.Version(), engineQ.Source()
	queueMu.Unlock()
	b, err := json.Marshal(bridge.FromTracks(ts))
	if err != nil {
		return nil, err
	}
	return &connect.Queue{Version: ver, Index: idx, Tracks: b, SourceKind: src.Kind, SourceID: src.ID}, nil
}

func (connectPlayer) Snapshot() (*connect.Transfer, error) {
	c := curClient()
	if c == nil {
		return nil, &connect.RemoteError{Reason: reasonNotReady}
	}
	if routedRemote() != nil {
		return nil, &connect.RemoteError{Reason: connect.ReasonUnsupported}
	}
	st := resumeSnapshot(resumeUserID(c))
	if st.Current == nil && len(st.Tracks) == 0 {
		return nil, nil
	}
	playing := false
	if p := curPlayer(); p != nil {
		s := p.State()
		playing = s == audio.Playing || s == audio.Loading
	}
	b, err := json.Marshal(st)
	if err != nil {
		return nil, err
	}
	return &connect.Transfer{Session: b, Playing: playing}, nil
}

// Adopt replaces what this device has with the peer's session and starts it
// at its position; it returns once the stream plays.
func (connectPlayer) Adopt(_ connect.PeerInfo, t *connect.Transfer) error {
	c, p := curClient(), curPlayer()
	if c == nil || (t.Playing && p == nil) {
		return &connect.RemoteError{Reason: reasonNotReady}
	}
	if routedRemote() != nil {
		return &connect.RemoteError{Reason: connect.ReasonUnsupported}
	}
	uid := resumeUserID(c)
	var st resumeState
	if json.Unmarshal(t.Session, &st) != nil || st.Version != resumeVersion || st.UserID != uid {
		return &connect.RemoteError{Reason: connect.ReasonBadRequest}
	}
	st, ok := cleanResume(st)
	if !ok {
		return &connect.RemoteError{Reason: connect.ReasonNothing}
	}

	resumeMu.Lock()
	playSeq.Add(1)
	dropPendingResume()
	DZStop()
	queueMu.Lock()
	engineQ.Set(nil, 0)
	queueMu.Unlock()
	clearEnginePreload()
	setCurrentTrack(deezer.Track{})
	applied := resumeApply(st)
	if applied && resumeOwner == "" {
		resumeOwner, resumeLast = uid, nil // saved as this user's session from now on
	}
	resumeMu.Unlock()
	notifyControlState()
	if !applied {
		return &connect.RemoteError{Reason: connect.ReasonFailed}
	}
	if !t.Playing {
		return nil
	}
	engineResumePending()
	deadline := time.Now().Add(connectAdoptWait)
	for time.Now().Before(deadline) {
		switch p.State() {
		case audio.Playing:
			return nil
		case audio.Errored:
			resumeStop()
			return &connect.RemoteError{Reason: connect.ReasonFailed}
		}
		time.Sleep(100 * time.Millisecond)
	}
	resumeStop() // never both devices at once
	return &connect.RemoteError{Reason: connect.ReasonFailed}
}

// Release stops playback here: another device continues it. The queue stays,
// paused at the position, as after a stop from the notification.
func (connectPlayer) Release(connect.PeerInfo) {
	playSeq.Add(1)
	resumeStop()
}

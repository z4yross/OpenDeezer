package webapi

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// Connect is "Connect to my other devices" (Connect v2, internal/connect): the
// owner's OpenDeezer devices on one network see each other, control each
// other and hand playback over. An engine that has it implements this
// interface next to Engine; without it every /api/connect route answers 501.
//
// Device ids are 16 lower-case hex characters. Every method that needs the
// feature running returns a StatusError 409 "connect_off" while it is not.
type Connect interface {
	// ConnectStatus is the body of GET /api/connect (ConnectStatus).
	ConnectStatus() ConnectStatus
	// ConnectUpdate switches the feature and renames this device.
	ConnectUpdate(p ConnectPatch) error
	// ConnectReset gives this device a new group: it leaves the others.
	ConnectReset() error
	// Enrolment, joiner side: ask nearby devices of the same Deezer user.
	ConnectJoin() error
	ConnectJoinCancel()
	// Enrolment, member side: answer a device that shows a code.
	ConnectApprove(id, code string) error
	ConnectReject(id string) error
	// ConnectCommand runs a player command on a device (this one included).
	ConnectCommand(id, name string, args json.RawMessage) error
	// ConnectQueue is a device's queue, in the shape of GET /api/queue.
	ConnectQueue(id string) (any, error)
	// ConnectTransfer moves playback from one device to another and returns
	// once the target plays (or failed to).
	ConnectTransfer(from, to string) error
}

// ConnectInviter is the invite of a Connect engine: a device's join link, for
// friends to scan. An engine without it answers 501 on the invite routes.
type ConnectInviter interface {
	// ConnectInvite asks a device (this one included) for its join link,
	// turning joining on there if it is off.
	ConnectInvite(id string) (ConnectInvite, error)
	// ConnectInviteClose turns joining back off on that device if the invite
	// turned it on; a link the owner switched on there stays.
	ConnectInviteClose(id string) (ConnectInvite, error)
	// ConnectInviteStatus is that device's invite as it is, changing nothing.
	ConnectInviteStatus(id string) (ConnectInvite, error)
}

// ConnectInvite is the body of POST and DELETE /api/connect/devices/{id}/invite.
type ConnectInvite struct {
	// Enabled says whether joining is on on the device now.
	Enabled bool `json:"enabled"`
	// URL is the device's join link (http://<lan address>:<port>/join#k=...),
	// QR the same as a PNG data URL. Empty when off.
	URL string `json:"url"`
	QR  string `json:"qr"`
	// Opened: the invite turned joining on (closing it turns it off).
	Opened bool `json:"opened"`
}

// ConnectStatus is the body of GET /api/connect.
type ConnectStatus struct {
	// Available: this build has Connect. Enabled is the owner's switch;
	// Running: the devices of this user can be reached now (enabled, signed
	// in, the network is open).
	Available bool `json:"available"`
	Enabled   bool `json:"enabled"`
	Running   bool `json:"running"`
	// Error is a short reason why it is enabled but not running ("" when none):
	// "signed_out" or "network".
	Error string `json:"error,omitempty"`
	// AutoPaused: automatic pairing is paused for a while (too many attempts
	// in the last hour); pairing with a code still works.
	AutoPaused bool `json:"autoPaused,omitempty"`
	// Device is this device: {id,name,kind}.
	Device any `json:"device"`
	// Devices are the devices of the group seen now, this one first:
	// [{id,name,kind,version,self,state}] (state: see docs/web-api.md).
	Devices any `json:"devices"`
	// Join is the enrolment started here: {state,reason,code,peerId,peerName,peerKind}.
	Join any `json:"join"`
	// Requests are devices that wait for their code to be typed here:
	// [{id,name,kind}].
	Requests any `json:"requests"`
	// Relay is the relay address the owner set ("" when none: devices are
	// only reached on the local network). RelayState is the connection to it:
	// "off", "connecting", "connected" or "error" (RelayError then says why:
	// "url", "dial", "auth", "denied", "full", "closed", "replaced");
	// RelayPeers counts the other devices of the group on the relay now.
	// RelayRoomKey is the public key of this group's room on a relay, for the
	// relay's list of admitted rooms (not secret; it changes with the group).
	Relay        string `json:"relay"`
	RelayState   string `json:"relayState"`
	RelayError   string `json:"relayError,omitempty"`
	RelayPeers   int    `json:"relayPeers"`
	RelayRoomKey string `json:"relayRoomKey,omitempty"`
	// Active is the device that holds the group's one session (its id): the
	// one that plays, else the one that played last. The other devices show
	// that session and their controls act on it. "" when no device has played
	// since they met.
	Active string `json:"active,omitempty"`
}

// ConnectPatch is the body of PATCH /api/connect; absent keys are untouched.
type ConnectPatch struct {
	Enabled *bool   `json:"enabled"`
	Name    *string `json:"name"`
	// Relay sets the relay address ("" switches the relay off).
	Relay *string `json:"relay"`
}

// Commands a client may send to a device (POST /api/connect/devices/{id}/command).
// The arguments are the bodies of the API routes of the same meaning.
var connectCommands = map[string]bool{
	"play": true, "pause": true, "resume": true, "toggle": true, "stop": true,
	"next": true, "prev": true, "seek": true, "volume": true, "shuffle": true, "repeat": true,
	"queue_set": true, "queue_add": true, "queue_remove": true, "queue_move": true,
	"queue_jump": true, "queue_clear": true, "queue_more": true,
}

const maxConnectArgs = 1 << 20

// ErrConnectOff is what a Connect method returns while the feature is not
// running.
var ErrConnectOff = &StatusError{Code: http.StatusConflict, Err: errors.New("connect_off")}

func validDeviceID(id string) bool {
	if len(id) != 16 || strings.ToLower(id) != id {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func (h *Handler) connect() (Connect, error) {
	c, ok := h.eng.(Connect)
	if !ok {
		return nil, &StatusError{Code: http.StatusNotImplemented, Err: errors.New("connect is not available")}
	}
	return c, nil
}

func (h *Handler) connectDeviceID(r *http.Request, name string) (Connect, string, error) {
	c, err := h.connect()
	if err != nil {
		return nil, "", err
	}
	id := r.PathValue(name)
	if !validDeviceID(id) {
		return nil, "", BadRequestf("invalid device id")
	}
	return c, id, nil
}

func (h *Handler) connectGet(*http.Request) (any, error) {
	c, err := h.connect()
	if err != nil {
		return nil, err
	}
	return c.ConnectStatus(), nil
}

func (h *Handler) connectPatch(r *http.Request) (any, error) {
	c, err := h.connect()
	if err != nil {
		return nil, err
	}
	var p ConnectPatch
	if err := decode(r, &p); err != nil {
		return nil, err
	}
	if p.Name != nil && (len(*p.Name) > 200 || strings.ContainsRune(*p.Name, 0)) {
		return nil, BadRequestf("invalid name")
	}
	if p.Relay != nil && (len(*p.Relay) > 300 || strings.ContainsRune(*p.Relay, 0)) {
		return nil, BadRequestf("invalid relay")
	}
	if err := c.ConnectUpdate(p); err != nil {
		return nil, err
	}
	return c.ConnectStatus(), nil
}

// connectAction wraps a call that answers with the fresh status.
func (h *Handler) connectAction(fn func(c Connect, r *http.Request) error) endpoint {
	return func(r *http.Request) (any, error) {
		c, err := h.connect()
		if err != nil {
			return nil, err
		}
		if err := fn(c, r); err != nil {
			return nil, err
		}
		return c.ConnectStatus(), nil
	}
}

func (h *Handler) connectApprove(r *http.Request) (any, error) {
	c, id, err := h.connectDeviceID(r, "id")
	if err != nil {
		return nil, err
	}
	var req struct {
		Code string `json:"code"`
	}
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	code := strings.TrimSpace(req.Code)
	if len(code) != 6 || strings.Trim(code, "0123456789") != "" {
		return nil, BadRequestf("code must be 6 digits")
	}
	if err := c.ConnectApprove(id, code); err != nil {
		return nil, err
	}
	return c.ConnectStatus(), nil
}

func (h *Handler) connectReject(r *http.Request) (any, error) {
	c, id, err := h.connectDeviceID(r, "id")
	if err != nil {
		return nil, err
	}
	if err := c.ConnectReject(id); err != nil {
		return nil, err
	}
	return c.ConnectStatus(), nil
}

func (h *Handler) connectCommand(r *http.Request) (any, error) {
	c, id, err := h.connectDeviceID(r, "id")
	if err != nil {
		return nil, err
	}
	var req struct {
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	}
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if !connectCommands[req.Name] {
		return nil, BadRequestf("unknown command")
	}
	args := bytes.TrimSpace(req.Args)
	if len(args) > maxConnectArgs {
		return nil, BadRequestf("args too large")
	}
	if len(args) == 0 || string(args) == "null" {
		args = nil
	} else if args[0] != '{' {
		return nil, BadRequestf("args must be an object")
	}
	if err := c.ConnectCommand(id, req.Name, args); err != nil {
		return nil, err
	}
	return nil, nil
}

func (h *Handler) connectQueue(r *http.Request) (any, error) {
	c, id, err := h.connectDeviceID(r, "id")
	if err != nil {
		return nil, err
	}
	return c.ConnectQueue(id)
}

// connectInvite serves the invite routes: POST opens, DELETE closes, GET reads.
func (h *Handler) connectInvite(method string) endpoint {
	return func(r *http.Request) (any, error) {
		_, id, err := h.connectDeviceID(r, "id")
		if err != nil {
			return nil, err
		}
		inv, ok := h.eng.(ConnectInviter)
		if !ok {
			return nil, &StatusError{Code: http.StatusNotImplemented, Err: errors.New("invites are not available")}
		}
		switch method {
		case http.MethodPost:
			return inv.ConnectInvite(id)
		case http.MethodDelete:
			return inv.ConnectInviteClose(id)
		}
		return inv.ConnectInviteStatus(id)
	}
}

func (h *Handler) connectTransfer(r *http.Request) (any, error) {
	c, err := h.connect()
	if err != nil {
		return nil, err
	}
	var req struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if !validDeviceID(req.From) || !validDeviceID(req.To) || req.From == req.To {
		return nil, BadRequestf("from and to must be two device ids")
	}
	if err := c.ConnectTransfer(req.From, req.To); err != nil {
		return nil, err
	}
	return c.ConnectStatus(), nil
}

// ValidatePlay checks a play request as POST /api/player/play does. A device
// that receives "play" from another one through Connect runs the same checks.
func ValidatePlay(req PlayRequest) error {
	if n := req.sources(); n != 1 {
		return BadRequestf("exactly one play source is required (got %d)", n)
	}
	if req.Index < 0 {
		return BadRequestf("index must be >= 0")
	}
	if err := req.checkQueueOnly(); err != nil {
		return err
	}
	for name, id := range req.ids() {
		if id != "" && !validID(id) {
			return BadRequestf("invalid %s", name)
		}
	}
	if len(req.Tracks) > 0 {
		n, err := trackCount(req.Tracks, false)
		if err != nil {
			return err
		}
		if req.Index >= n {
			return BadRequestf("index %d out of range (%d tracks)", req.Index, n)
		}
	}
	return nil
}

// ValidID reports whether id is a Deezer id the API accepts.
func ValidID(id string) bool { return validID(id) }

// TrackCount counts the wire tracks of a JSON array (or one object when
// allowObject), checking their ids, as the queue routes do.
func TrackCount(raw json.RawMessage, allowObject bool) (int, error) {
	return trackCount(raw, allowObject)
}

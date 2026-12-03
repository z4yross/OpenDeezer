package connect

import (
	"encoding/json"
	"strconv"
)

// Message types (Message.Type).
const (
	// TypeHello introduces a device (name, kind, version). Sent on every new
	// link and whenever one of the three changes.
	TypeHello = "hello"
	// TypeBye says the sender is leaving (switched off, signed out, closing).
	TypeBye = "bye"
	// TypeState is the sender's player state. Sent on change and every few
	// seconds, so it is the keepalive too.
	TypeState = "state"
	// TypeCommand asks the recipient to act on its own player (Command).
	TypeCommand = "command"
	// TypeQueueGet asks for the recipient's queue; TypeQueue is the answer.
	TypeQueueGet = "queue_get"
	TypeQueue    = "queue"
	// TypeTransferGet asks the recipient for what it is playing, to continue
	// it here; TypeTransfer is the answer. TypeTransferDone ends a hand-over:
	// sent to everybody by the device that took playback over (or failed to).
	TypeTransferGet  = "transfer_get"
	TypeTransfer     = "transfer"
	TypeTransferDone = "transfer_done"
	// TypeAck answers a command that was carried out; TypeError answers a
	// request that could not be served.
	TypeAck   = "ack"
	TypeError = "error"
	// TypeWorking answers a request that was received again while it is still
	// being carried out: the sender keeps waiting and stops suspecting the
	// link.
	TypeWorking = "working"
	// TypePing asks a device that has been quiet for a while for a sign of
	// life; TypePong is that sign. Devices that predate them ignore both.
	TypePing = "ping"
	TypePong = "pong"
)

// Message is the JSON document sealed inside a frame.
type Message struct {
	Type string `json:"t"`
	// ID names a request; the answer carries it in Re.
	ID string `json:"id,omitempty"`
	Re string `json:"re,omitempty"`
	// A request sent again (no answer yet) keeps its ID: the recipient
	// carries a command out once whatever the number of copies, and answers
	// the copies with the answer it gave (TypeAck carries the state after the
	// command, so the sender shows it at once).
	// For is the recipient's session, as the sender last saw it. A directed
	// message is dropped by a recipient whose session is another one: that is
	// what stops a recorded command from being played back to a device that
	// has restarted since. Empty on messages for everybody.
	For string `json:"for,omitempty"`

	Hello    *Hello        `json:"hello,omitempty"`
	State    *State        `json:"state,omitempty"`
	Command  *Command      `json:"cmd,omitempty"`
	Queue    *Queue        `json:"queue,omitempty"`
	Transfer *Transfer     `json:"transfer,omitempty"`
	Done     *TransferDone `json:"done,omitempty"`
	// Error is a short machine-readable reason (TypeError).
	Error string `json:"error,omitempty"`
	// Result is what a command that has an answer answered (TypeAck of
	// CmdInviteGet, CmdInviteClose; see ResultHandler). Absent from every
	// other message, so an ack without one is the same bytes as before it
	// existed; a device that predates it ignores it.
	Result json.RawMessage `json:"result,omitempty"`
}

// Device kinds (Hello.Kind).
const (
	KindDesktop = "desktop"
	KindPhone   = "phone"
	KindWeb     = "web"
)

// Hello is a device's presence.
type Hello struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"` // desktop | phone | web
	Version string `json:"version"`
	// Relay is the sender's relay setting, shared with the group so the owner
	// types the address once: a device adopts a later one (Store.AdoptRelay).
	// It only travels sealed with the group's key. Nil from an older build.
	Relay *RelaySetting `json:"relay,omitempty"`
}

// State is a compact snapshot of a device's player. It carries what another
// device needs to show a transport bar for it.
type State struct {
	Status string `json:"status"` // stopped | loading | playing | paused | error
	// PositionMS is the position when the snapshot was taken, AtMS the
	// sender's clock then (Unix ms). A receiver on the same network adds the
	// time since it received the snapshot; AtMS is there for transports with a
	// delay worth correcting.
	PositionMS int64   `json:"positionMs"`
	AtMS       int64   `json:"atMs"`
	DurationMS int64   `json:"durationMs"`
	Volume     float64 `json:"volume"`
	Repeat     string  `json:"repeat"` // off | all | one
	Shuffle    bool    `json:"shuffle"`
	// Kind is "track" or "episode"; Track is the item in the web API's track
	// shape ({id,name,durationMs,artists,artistLine,albumName,artworkUrl,...}).
	Kind  string          `json:"kind,omitempty"`
	Track json.RawMessage `json:"track,omitempty"`

	QueueIndex   int    `json:"queueIndex"`
	QueueLength  int    `json:"queueLength"`
	QueueVersion uint64 `json:"queueVersion"`
	// SourceKind and SourceID are the queue's endless source: "flow",
	// "mix_track" or "mix_artist" with its seed, or "" for a finite queue.
	SourceKind string `json:"sourceKind,omitempty"`
	SourceID   string `json:"sourceId,omitempty"`

	Format      string `json:"format,omitempty"`
	FormatLabel string `json:"formatLabel,omitempty"`
	IsPreview   bool   `json:"isPreview,omitempty"`
	Error       string `json:"error,omitempty"`

	// ActiveAt is when this device last started playback (Unix ms, at least
	// one more than any start it had heard of then): its claim to be the
	// group's one player. 0 when it has not played since Connect started.
	// Of two devices that play, the one with the later claim (then the larger
	// device id) plays on and the other stops (Node.arbitrate).
	ActiveAt int64 `json:"activeAt,omitempty"`

	// Seq numbers the sender's reads of its player, in order, within one run
	// of it (Header.Session). A state with a lower number than the one held
	// is an older read that arrived late (a state message overtaken by a
	// command's answer) and is dropped. 0 from an older version: always taken.
	Seq uint64 `json:"seq,omitempty"`
}

// Command names (Command.Name). Args is the JSON body the web API route of
// the same name takes.
const (
	CmdPlay        = "play"         // PlayRequest
	CmdPause       = "pause"        //
	CmdResume      = "resume"       //
	CmdToggle      = "toggle"       //
	CmdStop        = "stop"         //
	CmdNext        = "next"         //
	CmdPrev        = "prev"         //
	CmdSeek        = "seek"         // {"positionMs":N}
	CmdVolume      = "volume"       // {"volume":0..1}
	CmdShuffle     = "shuffle"      // {"on":bool}
	CmdRepeat      = "repeat"       // {"mode":"off|all|one"}
	CmdQueueSet    = "queue_set"    // {"tracks":[...],"index":N}
	CmdQueueAdd    = "queue_add"    // QueueAddRequest
	CmdQueueRemove = "queue_remove" // {"index":N}
	CmdQueueMove   = "queue_move"   // {"from":N,"to":N}
	CmdQueueJump   = "queue_jump"   // {"index":N}
	CmdQueueClear  = "queue_clear"  //
	CmdQueueMore   = "queue_more"   //
	// CmdTakeOver asks the recipient to take playback over from the device
	// named in args ({"from":"<device id>"}): it then runs the hand-over
	// itself (TypeTransferGet to that device, TypeTransferDone to everybody).
	CmdTakeOver = "take_over"
	// CmdInviteGet asks the recipient for its join link, so the owner's
	// friends can join it from a browser: it turns joining on if it is off
	// and answers an Invite in Message.Result. CmdInviteClose turns joining
	// back off if the invite turned it on, and answers an Invite too. A
	// device that predates them refuses them as unsupported.
	CmdInviteGet   = "invite_get"
	CmdInviteClose = "invite_close"
	// CmdInviteStatus answers the recipient's Invite as it is, changing
	// nothing (whether joining is on, and whether an invite turned it on).
	CmdInviteStatus = "invite_status"
)

// Invite is the answer to CmdInviteGet and CmdInviteClose.
type Invite struct {
	// Enabled says whether joining is on on the device now.
	Enabled bool `json:"enabled"`
	// URL is the device's join link (http://<lan address>:<port>/join#k=...);
	// QR is the same as a PNG data URL. Both empty while joining is off.
	URL string `json:"url"`
	QR  string `json:"qr"`
	// Opened says the invite turned joining on.
	Opened bool `json:"opened"`
}

// Command is one action on the recipient's player.
type Command struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args,omitempty"`
}

// Queue is a device's queue: the tracks in the web API's track shape.
type Queue struct {
	Version    uint64          `json:"version"`
	Index      int             `json:"index"`
	Tracks     json.RawMessage `json:"tracks"`
	SourceKind string          `json:"sourceKind,omitempty"`
	SourceID   string          `json:"sourceId,omitempty"`
}

// Transfer is everything needed to continue playback on another device.
type Transfer struct {
	// Session is the sender's queue, cursor, endless source, shuffle, repeat,
	// current item and position, in the format of the engine's saved session
	// (resume-<user id>.json). The rows travel whole, so the receiver does not
	// fetch the metadata of every track again.
	Session json.RawMessage `json:"session"`
	// Playing says whether the sender was playing when it took the snapshot;
	// the receiver then starts at the position plus the time that has passed.
	Playing bool `json:"playing"`
}

// TransferDone is the outcome of a hand-over, announced by the device that
// was to take playback over.
type TransferDone struct {
	From string `json:"from"` // device id playback came from
	To   string `json:"to"`   // device id that took it over
	OK   bool   `json:"ok"`
	// Reason is a short machine-readable cause when OK is false.
	Reason string `json:"reason,omitempty"`
}

// MaxMessageSize bounds a sealed message. A queue of a thousand tracks with
// their metadata is well under a megabyte.
const MaxMessageSize = 4 << 20

func sessionString(s uint64) string { return strconv.FormatUint(s, 16) }

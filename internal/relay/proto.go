// Package relay is the Connect relay: a small WebSocket server that lets the
// devices of one Connect group reach each other when they are not on the same
// network. It is untrusted by design. It forwards opaque frames between the
// connections of a room and knows nothing of what they carry: every frame is
// sealed end to end by the devices with keys the relay never sees
// (internal/connect, crypto.go).
//
// The relay keeps no state on disk and holds no secret. A room is named by an
// Ed25519 public key the devices derive from their group secret; a connection
// joins the room of a key by signing a fresh challenge with the matching
// private key. Somebody without the group secret can therefore neither join a
// room nor see that it exists, and the relay itself can verify membership but
// cannot sign, so it cannot hand room access to anybody else.
//
// The protocol, over one WebSocket (path /v1):
//
//	relay  -> device  text   {"t":"challenge","v":1,"nonce":"<b64 32 bytes>","maxFrame":N}
//	device -> relay   text   {"t":"auth","pub":"<b64 32>","device":"<hex 8>","sig":"<b64 64>"}
//	relay  -> device  text   {"t":"ready","peers":["<hex 8>",...]}
//	relay  -> device  text   {"t":"join","id":"<hex 8>"} / {"t":"leave","id":"<hex 8>"}
//	device -> relay   binary to(8) || frame      (to zero: every other member)
//	relay  -> device  binary from(8) || frame    (from: the sender's device id)
//
// sig is Ed25519 over AuthContext || len(host) (1) || host || nonce || pub ||
// device, where host is the relay's host name as the device dialled it (lower
// case, no port): an answer is only good for the relay it was made for. A
// failure closes the WebSocket with one of the Close* codes below; a message
// over the announced maxFrame closes it with 1009.
//
// A relay may admit only the rooms of a list of public keys (cmd/odrelay
// -rooms); the others are refused with CloseDenied.
//
// maxFrame is small (DefaultMaxFrame): a device cuts a larger frame into
// pieces and the receiving device puts them back together
// (internal/connect, relay_transport.go). The relay never sees the difference.
package relay

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net"
	"strings"
)

const (
	// Path is where the relay serves WebSockets.
	Path = "/v1"
	// HealthPath answers "ok" for health checks.
	HealthPath = "/healthz"
	// Version is the protocol version announced in the challenge.
	Version = 1

	// AuthContext separates relay signatures from any other use of the key.
	AuthContext = "odrelay-auth-v1\x00"
	roomContext = "odrelay-room-v1\x00"

	// NonceSize is the size of a challenge.
	NonceSize = 32
	// IDSize is the size of a device id (as in internal/connect).
	IDSize = 8
	// RoomSize is the size of a room id.
	RoomSize = 16
	// AddrSize is the size of the to/from prefix of a binary message.
	AddrSize = IDSize

	// ChunkSize is the largest piece of a frame a device sends in one
	// binary message.
	ChunkSize = 128 << 10
	// DefaultMaxFrame bounds a binary message: a piece of ChunkSize with its
	// headers and some room.
	DefaultMaxFrame = ChunkSize + 256
)

// WebSocket close codes the relay uses.
const (
	CloseBadRequest  = 4400
	CloseAuthFailed  = 4401
	CloseDenied      = 4403
	CloseAuthTimeout = 4408
	CloseReplaced    = 4409
	CloseLimit       = 4429
)

// Control is a text message of the protocol.
type Control struct {
	T        string   `json:"t"`
	V        int      `json:"v,omitempty"`
	Nonce    []byte   `json:"nonce,omitempty"`
	MaxFrame int      `json:"maxFrame,omitempty"`
	Pub      []byte   `json:"pub,omitempty"`
	Device   string   `json:"device,omitempty"`
	Sig      []byte   `json:"sig,omitempty"`
	Peers    []string `json:"peers,omitempty"`
	ID       string   `json:"id,omitempty"`
}

// Control message types.
const (
	TChallenge = "challenge"
	TAuth      = "auth"
	TReady     = "ready"
	TJoin      = "join"
	TLeave     = "leave"
)

// Room is the room a public key names.
type Room [RoomSize]byte

// String is a short, non-reversible label for logs.
func (r Room) String() string { return hex.EncodeToString(r[:4]) }

// RoomOf is the room of a public key.
func RoomOf(pub ed25519.PublicKey) Room {
	h := sha256.New()
	h.Write([]byte(roomContext))
	h.Write(pub)
	var r Room
	copy(r[:], h.Sum(nil))
	return r
}

// HostName is the form of a relay's host name that answers are bound to:
// lower case, without a port or brackets.
func HostName(hostport string) string {
	h := hostport
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		h = host
	}
	h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
	return strings.ToLower(strings.TrimSuffix(h, "."))
}

func authMessage(host string, nonce []byte, pub ed25519.PublicKey, device [IDSize]byte) []byte {
	if len(host) > 255 {
		host = host[:255]
	}
	m := make([]byte, 0, len(AuthContext)+1+len(host)+len(nonce)+len(pub)+IDSize)
	m = append(m, AuthContext...)
	m = append(m, byte(len(host)))
	m = append(m, host...)
	m = append(m, nonce...)
	m = append(m, pub...)
	return append(m, device[:]...)
}

// SignAuth answers a challenge of the relay at host (HostName).
func SignAuth(priv ed25519.PrivateKey, host string, nonce []byte, device [IDSize]byte) Control {
	pub := priv.Public().(ed25519.PublicKey)
	return Control{
		T: TAuth, Pub: pub, Device: hex.EncodeToString(device[:]),
		Sig: ed25519.Sign(priv, authMessage(HostName(host), nonce, pub, device)),
	}
}

// VerifyAuth checks an answer to the challenge nonce of the relay at host and
// returns the room, public key and device it proves.
func VerifyAuth(c Control, host string, nonce []byte) (Room, ed25519.PublicKey, [IDSize]byte, bool) {
	var dev [IDSize]byte
	if c.T != TAuth || len(c.Pub) != ed25519.PublicKeySize || len(c.Sig) != ed25519.SignatureSize {
		return Room{}, nil, dev, false
	}
	d, ok := ParseID(c.Device)
	if !ok {
		return Room{}, nil, dev, false
	}
	pub := ed25519.PublicKey(c.Pub)
	if !ed25519.Verify(pub, authMessage(HostName(host), nonce, pub, d), c.Sig) {
		return Room{}, nil, dev, false
	}
	return RoomOf(pub), pub, d, true
}

// ParseRoomKey reads a room's public key, in hex (64 characters) or base64
// (standard or URL alphabet, padded or not).
func ParseRoomKey(s string) (ed25519.PublicKey, bool) {
	s = strings.TrimSpace(s)
	for _, dec := range []func(string) ([]byte, error){
		hex.DecodeString, base64.StdEncoding.DecodeString, base64.RawStdEncoding.DecodeString,
		base64.URLEncoding.DecodeString, base64.RawURLEncoding.DecodeString,
	} {
		if b, err := dec(s); err == nil && len(b) == ed25519.PublicKeySize {
			return ed25519.PublicKey(b), true
		}
	}
	return nil, false
}

// ParseID reads a non-zero device id in hex.
func ParseID(s string) ([IDSize]byte, bool) {
	var d [IDSize]byte
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != IDSize {
		return d, false
	}
	copy(d[:], b)
	return d, d != [IDSize]byte{}
}

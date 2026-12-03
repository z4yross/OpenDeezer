// Package connect is "Connect v2": the devices of one listener (the desktop
// app, the Android app) find each other, show what each one is playing,
// control each other and hand playback over with its queue and position.
//
// The package is the protocol and its plumbing, without any playback: the
// engine plugs in through Handler. Its layers, bottom up:
//
//   - crypto.go    the device-group key, the frame envelope, replay windows
//   - message.go   the messages carried inside a frame
//   - transport.go Transport: "send a frame to the group / receive frames"
//   - lan.go       the one Transport there is today: the local network
//   - enrol.go     how a device gets the group key (a 6-digit code)
//   - store.go     what is kept on disk (identity, switch, one key per user)
//   - node.go      Node: ties the above together for the engine
//
// Every frame is sealed end to end with a key only the listener's devices
// hold, whatever carries it. A transport sees the room id, the sender, the
// recipient and two counters, and nothing else, so the same frames can later
// cross a relay that is not trusted. docs/web-api.md ("Connect") describes the
// envelope for whoever writes that relay.
package connect

import (
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"

	"golang.org/x/crypto/chacha20poly1305"
)

const (
	// SecretSize is the size of the group secret K.
	SecretSize = 32
	// RoomSize is the size of the room id derived from K.
	RoomSize = 16
	// IDSize is the size of a device id.
	IDSize = 8

	frameMagic   = "ODC2"
	frameVersion = 1
	// HeaderSize is the size of the clear frame header:
	// magic(4) version(1) room(16) sender(8) to(8) session(8) counter(8).
	HeaderSize = 4 + 1 + RoomSize + IDSize + IDSize + 8 + 8
	// Overhead is what sealing adds to a payload.
	Overhead = HeaderSize + chacha20poly1305.Overhead

	hkdfSalt = "opendeezer-connect-v2"
)

// Errors of Open.
var (
	ErrFrame   = errors.New("connect: malformed frame")
	ErrRoom    = errors.New("connect: frame of another group")
	ErrOpen    = errors.New("connect: frame does not authenticate")
	ErrReplay  = errors.New("connect: replayed frame")
	ErrSecret  = errors.New("connect: invalid group secret")
	errNoGroup = errors.New("connect: no device group")
)

// DeviceID names a device inside its group: 8 random bytes drawn once and
// kept. The zero id is "nobody" as a sender and "everybody" as a recipient.
type DeviceID [IDSize]byte

// String is the lower-case hex form used in JSON.
func (d DeviceID) String() string { return hex.EncodeToString(d[:]) }

// IsZero reports whether d is the zero id.
func (d DeviceID) IsZero() bool { return d == DeviceID{} }

// ParseDeviceID reads the hex form.
func ParseDeviceID(s string) (DeviceID, bool) {
	var d DeviceID
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != IDSize {
		return d, false
	}
	copy(d[:], b)
	return d, !d.IsZero()
}

// NewDeviceID draws a device id.
func NewDeviceID() (DeviceID, error) {
	var d DeviceID
	for d.IsZero() {
		if _, err := rand.Read(d[:]); err != nil {
			return d, err
		}
	}
	return d, nil
}

// NewSecret draws a group secret K.
func NewSecret() ([]byte, error) {
	k := make([]byte, SecretSize)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	return k, nil
}

// Keys is what a group secret expands to. Room is public: it names the group
// to a transport. The two keys never leave the device.
type Keys struct {
	Room [RoomSize]byte
	auth [32]byte
	aead cipher.AEAD
}

// DeriveKeys expands K with HKDF-SHA256 (salt "opendeezer-connect-v2") into
// the room id (info "room", 16 bytes), the authentication key (info "auth",
// 32 bytes) and the encryption key (info "enc", 32 bytes).
func DeriveKeys(secret []byte) (*Keys, error) {
	if len(secret) != SecretSize {
		return nil, ErrSecret
	}
	expand := func(info string, n int) ([]byte, error) {
		return hkdf.Key(sha256.New, secret, []byte(hkdfSalt), info, n)
	}
	room, err := expand("room", RoomSize)
	if err != nil {
		return nil, err
	}
	auth, err := expand("auth", 32)
	if err != nil {
		return nil, err
	}
	enc, err := expand("enc", chacha20poly1305.KeySize)
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.NewX(enc)
	if err != nil {
		return nil, err
	}
	k := &Keys{aead: aead}
	copy(k.Room[:], room)
	copy(k.auth[:], auth)
	return k, nil
}

// RoomProof answers a challenge with HMAC-SHA256 under the authentication
// key. It is how a member proves to a relay that it belongs to the room
// without showing the encryption key; the LAN transport does not need it.
func (k *Keys) RoomProof(challenge []byte) []byte {
	m := hmac.New(sha256.New, k.auth[:])
	m.Write([]byte("room-proof"))
	m.Write(challenge)
	return m.Sum(nil)
}

// Header is the clear, authenticated part of a frame.
type Header struct {
	Room   [RoomSize]byte
	Sender DeviceID
	// To is the recipient; zero means every member of the room.
	To DeviceID
	// Session is drawn at random each time the sender starts; Counter counts
	// its frames within the session. Together with Sender they are the nonce,
	// so a (Sender, Session, Counter) triple is never sealed twice.
	Session uint64
	Counter uint64
}

func (h Header) marshal(dst []byte) {
	copy(dst, frameMagic)
	dst[4] = frameVersion
	o := 5
	copy(dst[o:], h.Room[:])
	o += RoomSize
	copy(dst[o:], h.Sender[:])
	o += IDSize
	copy(dst[o:], h.To[:])
	o += IDSize
	binary.BigEndian.PutUint64(dst[o:], h.Session)
	binary.BigEndian.PutUint64(dst[o+8:], h.Counter)
}

// PeekHeader parses the header of a frame without authenticating anything.
// A transport uses it to route; nothing it returns may be trusted.
func PeekHeader(frame []byte) (Header, error) {
	var h Header
	if len(frame) < Overhead || string(frame[:4]) != frameMagic || frame[4] != frameVersion {
		return h, ErrFrame
	}
	o := 5
	copy(h.Room[:], frame[o:])
	o += RoomSize
	copy(h.Sender[:], frame[o:])
	o += IDSize
	copy(h.To[:], frame[o:])
	o += IDSize
	h.Session = binary.BigEndian.Uint64(frame[o:])
	h.Counter = binary.BigEndian.Uint64(frame[o+8:])
	return h, nil
}

// nonce is sender(8) || session(8) || counter(8): the 24 bytes of
// XChaCha20-Poly1305.
func (h Header) nonce() []byte {
	n := make([]byte, chacha20poly1305.NonceSizeX)
	copy(n, h.Sender[:])
	binary.BigEndian.PutUint64(n[IDSize:], h.Session)
	binary.BigEndian.PutUint64(n[IDSize+8:], h.Counter)
	return n
}

// Seal builds a frame: the header in clear, then payload sealed with
// XChaCha20-Poly1305 under the group's encryption key, with the header as
// additional data. h.Room is set from k. The caller must never reuse a
// (Sender, Session, Counter) triple.
func (k *Keys) Seal(h Header, payload []byte) []byte {
	h.Room = k.Room
	frame := make([]byte, HeaderSize, HeaderSize+len(payload)+chacha20poly1305.Overhead)
	h.marshal(frame)
	return k.aead.Seal(frame, h.nonce(), payload, frame[:HeaderSize])
}

// Open authenticates and decrypts a frame of this group. Replay protection is
// the caller's (Window).
func (k *Keys) Open(frame []byte) (Header, []byte, error) {
	h, err := PeekHeader(frame)
	if err != nil {
		return h, nil, err
	}
	if h.Room != k.Room {
		return h, nil, ErrRoom
	}
	if h.Sender.IsZero() {
		return h, nil, ErrFrame
	}
	payload, err := k.aead.Open(nil, h.nonce(), frame[HeaderSize:], frame[:HeaderSize])
	if err != nil {
		return h, nil, ErrOpen
	}
	return h, payload, nil
}

// Window is the replay window of one sender, as seen by one receiver.
//
// Within a session it is the usual sliding window: a counter is accepted once,
// and only while it is not more than 64 behind the highest one seen (frames
// may arrive out of order through a relay). A frame with another session
// starts a new window; the sessions that were left are remembered and never
// accepted again, so a recording of an earlier run cannot be played back.
//
// What a window cannot know is what it saw before its own process started.
// Messages that make a device act are therefore also bound to the receiver's
// session (Message.For), which a recording made before the restart cannot
// name.
type Window struct {
	session uint64
	started bool
	max     uint64
	bits    uint64
	retired []uint64
}

const retiredSessions = 16

// Accept reports whether (session, counter) is new, and records it.
func (w *Window) Accept(session, counter uint64) bool {
	if !w.started || session != w.session {
		for _, old := range w.retired {
			if old == session {
				return false
			}
		}
		if w.started {
			w.retired = append(w.retired, w.session)
			if len(w.retired) > retiredSessions {
				w.retired = w.retired[len(w.retired)-retiredSessions:]
			}
		}
		w.session, w.started, w.max, w.bits = session, true, counter, 1
		return true
	}
	switch {
	case counter > w.max:
		shift := counter - w.max
		if shift >= 64 {
			w.bits = 0
		} else {
			w.bits <<= shift
		}
		w.bits |= 1
		w.max = counter
		return true
	case w.max-counter >= 64:
		return false
	default:
		bit := uint64(1) << (w.max - counter)
		if w.bits&bit != 0 {
			return false
		}
		w.bits |= bit
		return true
	}
}

// Session is the session the window is on (0 before the first frame).
func (w *Window) Session() uint64 { return w.session }

// randomUint64 draws a non-zero random number.
func randomUint64() (uint64, error) {
	var b [8]byte
	for {
		if _, err := rand.Read(b[:]); err != nil {
			return 0, err
		}
		if v := binary.BigEndian.Uint64(b[:]); v != 0 {
			return v, nil
		}
	}
}

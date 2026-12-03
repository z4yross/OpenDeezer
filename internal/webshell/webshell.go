// Package webshell holds what a native shell needs to host the web UI in its
// own web view on a device where the loopback interface is shared with other
// apps (Android): a guard that keeps the loopback listener to the shell's web
// view, a broker that hands a sign-in request to the shell's native sign-in
// screen, and a few helpers. It has no dependency on the engine.
package webshell

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"unicode/utf16"
)

// CookieName is the cookie the shell's web view presents on every request.
const CookieName = "od_shell"

// NewSecret returns a fresh random value for Guard.
func NewSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Guard answers 403 to every request that does not carry the shell cookie
// with the given secret.
//
// On Android 127.0.0.1 is one interface for the whole device, so any app
// could otherwise reach the listener and pass for the owner's UI (the API
// trusts loopback callers). The shell sets the cookie in its own web view
// only; the secret is new at every start and never leaves the process by any
// other way. Guard wraps the loopback listener's handler only: the LAN
// listener keeps its own session rules.
func Guard(next http.Handler, secret string) http.Handler {
	want := []byte(secret)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(CookieName)
		if secret == "" || err != nil || subtle.ConstantTimeCompare([]byte(c.Value), want) != 1 {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ListenLoopback binds 127.0.0.1:port, or a free port when that one is taken.
// A stable port keeps the UI's origin, and with it its localStorage, across
// launches; port 0 always picks a free one.
func ListenLoopback(port int) (net.Listener, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err == nil || port == 0 {
		return ln, err
	}
	return net.Listen("tcp", "127.0.0.1:0")
}

// ASCIIJSON rewrites every non-ASCII character of a JSON document as a \uXXXX
// escape (a surrogate pair above the BMP). The result is the same document in
// plain ASCII, which is what JNI's NewStringUTF needs: it takes modified
// UTF-8, where a 4-byte sequence is invalid. Non-ASCII characters only occur
// inside JSON strings, so no parsing is needed.
func ASCIIJSON(s string) string {
	ascii := true
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			ascii = false
			break
		}
	}
	if ascii {
		return s
	}
	const hexDigits = "0123456789abcdef"
	var b strings.Builder
	b.Grow(len(s) + 16)
	esc := func(u uint16) {
		b.WriteString(`\u`)
		b.WriteByte(hexDigits[u>>12])
		b.WriteByte(hexDigits[u>>8&0xf])
		b.WriteByte(hexDigits[u>>4&0xf])
		b.WriteByte(hexDigits[u&0xf])
	}
	for _, r := range s { // invalid UTF-8 decodes to U+FFFD
		switch {
		case r < 0x80:
			b.WriteByte(byte(r))
		case r < 0x10000:
			esc(uint16(r))
		default:
			hi, lo := utf16.EncodeRune(r)
			esc(uint16(hi))
			esc(uint16(lo))
		}
	}
	return b.String()
}

// ErrLoginClosed is returned by LoginBroker.Run when the shell's sign-in
// screen was closed without a session.
var ErrLoginClosed = errors.New("sign-in screen closed")

// ErrLoginBusy is returned by LoginBroker.Run while another request is open.
var ErrLoginBusy = errors.New("a sign-in is already running")

// LoginBroker passes a sign-in request from the web server to the shell and
// the captured credential back, without the engine ever calling into the
// shell: the shell waits in Await on a thread of its own, shows its sign-in
// screen, and answers with Complete or Cancel.
//
// The credential only travels through Complete to Run's caller. It is never
// stored here beyond that hand-over and never logged.
type LoginBroker struct {
	mu     sync.Mutex
	seq    int64
	cur    *loginRequest
	wake   chan struct{} // closed, then replaced, whenever cur or closed changes
	closed bool
}

type loginRequest struct {
	id     int64
	result chan string // buffered; "" means closed without a session
}

// NewLoginBroker returns an idle broker.
func NewLoginBroker() *LoginBroker {
	return &LoginBroker{wake: make(chan struct{})}
}

func (b *LoginBroker) signalLocked() {
	close(b.wake)
	b.wake = make(chan struct{})
}

// Run opens a sign-in request and blocks until the shell answers it or ctx is
// done. It has the shape of webhost.WebLogin.Run.
func (b *LoginBroker) Run(ctx context.Context) (string, error) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return "", ErrLoginClosed
	}
	if b.cur != nil {
		b.mu.Unlock()
		return "", ErrLoginBusy
	}
	b.seq++
	req := &loginRequest{id: b.seq, result: make(chan string, 1)}
	b.cur = req
	b.signalLocked()
	b.mu.Unlock()

	defer func() {
		b.mu.Lock()
		if b.cur == req {
			b.cur = nil
			b.signalLocked()
		}
		b.mu.Unlock()
	}()

	select {
	case arl := <-req.result:
		if arl == "" {
			return "", ErrLoginClosed
		}
		return arl, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// Await blocks until a request newer than after is open and returns its id
// (always > 0). It returns 0 once the broker is closed or ctx is done. The
// shell calls it in a loop, passing the last id it handled.
func (b *LoginBroker) Await(ctx context.Context, after int64) int64 {
	for {
		b.mu.Lock()
		if b.closed {
			b.mu.Unlock()
			return 0
		}
		if b.cur != nil && b.cur.id > after {
			id := b.cur.id
			b.mu.Unlock()
			return id
		}
		wake := b.wake
		b.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return 0
		}
	}
}

// Pending reports whether request id is still waiting for an answer. The
// sign-in screen polls it to close itself when the request was cancelled or
// timed out on the server side.
func (b *LoginBroker) Pending(id int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cur != nil && b.cur.id == id
}

// Complete answers request id with the captured credential. It reports
// whether the request was still open; an empty credential is a Cancel.
func (b *LoginBroker) Complete(id int64, arl string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cur == nil || b.cur.id != id {
		return false
	}
	select {
	case b.cur.result <- arl:
	default: // already answered
		return false
	}
	// The request stays current until Run returns, so Pending stays true for
	// an instant; the screen that answered is closing anyway.
	return true
}

// Cancel answers request id with "closed without a session".
func (b *LoginBroker) Cancel(id int64) bool { return b.Complete(id, "") }

// Close ends the broker: the open request, if any, is cancelled and Await
// returns 0 from now on.
func (b *LoginBroker) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closed = true
	if b.cur != nil {
		select {
		case b.cur.result <- "":
		default:
		}
	}
	b.signalLocked()
}

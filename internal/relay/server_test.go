package relay

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func newTestServer(t *testing.T, cfg Config) (*Server, string) {
	t.Helper()
	s := New(cfg)
	hs := httptest.NewServer(s)
	t.Cleanup(func() {
		s.Close()
		hs.Close()
	})
	return s, "ws" + strings.TrimPrefix(hs.URL, "http") + Path
}

func newKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return priv
}

// testHost is the host name a test client binds its answers to: httptest
// servers listen on 127.0.0.1.
const testHost = "127.0.0.1"

func devID(b byte) [IDSize]byte { return [IDSize]byte{0, 0, 0, 0, 0, 0, 0, b} }

type wsMsg struct {
	kind int
	b    []byte
}

// client is an authenticated test connection. A goroutine reads it, so a
// wait that times out leaves the connection usable.
type client struct {
	t   *testing.T
	ws  *websocket.Conn
	id  [IDSize]byte
	in  chan wsMsg
	err chan error
}

func dialRaw(t *testing.T, url string) (*websocket.Conn, Control) {
	t.Helper()
	ws, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = ws.Close() })
	var ch Control
	if err := ws.ReadJSON(&ch); err != nil || ch.T != TChallenge || len(ch.Nonce) != NonceSize {
		t.Fatalf("challenge: %+v %v", ch, err)
	}
	return ws, ch
}

// join authenticates and waits for "ready".
func join(t *testing.T, url string, key ed25519.PrivateKey, id [IDSize]byte) (*client, []string) {
	t.Helper()
	ws, ch := dialRaw(t, url)
	if err := ws.WriteJSON(SignAuth(key, testHost, ch.Nonce, id)); err != nil {
		t.Fatal(err)
	}
	var ready Control
	if err := ws.ReadJSON(&ready); err != nil || ready.T != TReady {
		t.Fatalf("ready: %+v %v", ready, err)
	}
	c := &client{t: t, ws: ws, id: id, in: make(chan wsMsg, 64), err: make(chan error, 1)}
	go func() {
		for {
			kind, b, err := ws.ReadMessage()
			if err != nil {
				c.err <- err
				return
			}
			c.in <- wsMsg{kind, b}
		}
	}()
	return c, ready.Peers
}

func (c *client) send(to [IDSize]byte, payload []byte) {
	c.t.Helper()
	if err := c.ws.WriteMessage(websocket.BinaryMessage, append(to[:], payload...)); err != nil {
		c.t.Fatal(err)
	}
}

var errNothing = errors.New("nothing arrived")

func (c *client) read(kind int, d time.Duration) ([]byte, error) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case m := <-c.in:
			if m.kind == kind {
				return m.b, nil
			}
		case err := <-c.err:
			c.err <- err
			return nil, err
		case <-timer.C:
			return nil, errNothing
		}
	}
}

// next reads the next binary message (skipping controls) within d.
func (c *client) next(d time.Duration) (from [IDSize]byte, payload []byte, err error) {
	b, err := c.read(websocket.BinaryMessage, d)
	if err != nil {
		return from, nil, err
	}
	copy(from[:], b)
	return from, b[AddrSize:], nil
}

// control reads the next text message (skipping frames) within d.
func (c *client) control(d time.Duration) (Control, error) {
	var m Control
	b, err := c.read(websocket.TextMessage, d)
	if err == nil {
		err = json.Unmarshal(b, &m)
	}
	return m, err
}

// closed waits for the server to close c and returns its close code.
func (c *client) closed(d time.Duration) int {
	for {
		_, err := c.read(-1, d)
		if err == errNothing {
			return -2
		}
		return closeCode(err)
	}
}

func closeCode(err error) int {
	var ce *websocket.CloseError
	if errors.As(err, &ce) {
		return ce.Code
	}
	return -1
}

// readUntilClosed reads a raw connection until the server closes it and
// returns its close code.
func readUntilClosed(ws *websocket.Conn, d time.Duration) int {
	_ = ws.SetReadDeadline(time.Now().Add(d))
	for {
		if _, _, err := ws.ReadMessage(); err != nil {
			return closeCode(err)
		}
	}
}

func TestAuthRequired(t *testing.T) {
	_, url := newTestServer(t, Config{AuthTimeout: 300 * time.Millisecond})
	key := newKey(t)

	t.Run("frame before auth", func(t *testing.T) {
		ws, _ := dialRaw(t, url)
		_ = ws.WriteMessage(websocket.BinaryMessage, make([]byte, 64))
		if code := readUntilClosed(ws, 2*time.Second); code != CloseBadRequest {
			t.Fatalf("close code %d", code)
		}
	})
	t.Run("bad signature", func(t *testing.T) {
		ws, ch := dialRaw(t, url)
		a := SignAuth(key, testHost, ch.Nonce, devID(1))
		a.Sig[0] ^= 1
		_ = ws.WriteJSON(a)
		if code := readUntilClosed(ws, 2*time.Second); code != CloseAuthFailed {
			t.Fatalf("close code %d", code)
		}
	})
	t.Run("replayed answer", func(t *testing.T) {
		_, ch := dialRaw(t, url)
		old := SignAuth(key, testHost, ch.Nonce, devID(1))
		ws, _ := dialRaw(t, url)
		_ = ws.WriteJSON(old) // signed for another challenge
		if code := readUntilClosed(ws, 2*time.Second); code != CloseAuthFailed {
			t.Fatalf("close code %d", code)
		}
	})
	t.Run("another key for the room", func(t *testing.T) {
		ws, ch := dialRaw(t, url)
		a := SignAuth(newKey(t), testHost, ch.Nonce, devID(1))
		a.Pub = key.Public().(ed25519.PublicKey) // claims key's room
		_ = ws.WriteJSON(a)
		if code := readUntilClosed(ws, 2*time.Second); code != CloseAuthFailed {
			t.Fatalf("close code %d", code)
		}
	})
	t.Run("zero device", func(t *testing.T) {
		ws, ch := dialRaw(t, url)
		_ = ws.WriteJSON(SignAuth(key, testHost, ch.Nonce, [IDSize]byte{}))
		if code := readUntilClosed(ws, 2*time.Second); code != CloseAuthFailed {
			t.Fatalf("close code %d", code)
		}
	})
	t.Run("silence", func(t *testing.T) {
		ws, _ := dialRaw(t, url)
		if code := readUntilClosed(ws, 3*time.Second); code != CloseAuthTimeout {
			t.Fatalf("close code %d", code)
		}
	})
	t.Run("unauthenticated frames reach nobody", func(t *testing.T) {
		member, _ := join(t, url, key, devID(9))
		ws, _ := dialRaw(t, url)
		_ = ws.WriteMessage(websocket.BinaryMessage, make([]byte, 64))
		if _, _, err := member.next(300 * time.Millisecond); err == nil {
			t.Fatal("a member got a frame from an unauthenticated connection")
		}
	})
}

func TestRoomIsolationAndRouting(t *testing.T) {
	_, url := newTestServer(t, Config{})
	ka, kb := newKey(t), newKey(t)
	a1, peers := join(t, url, ka, devID(1))
	if len(peers) != 0 {
		t.Fatalf("peers of the first member: %v", peers)
	}
	a2, peers := join(t, url, ka, devID(2))
	if len(peers) != 1 || peers[0] != "0000000000000001" {
		t.Fatalf("peers: %v", peers)
	}
	if m, err := a1.control(2 * time.Second); err != nil || m.T != TJoin || m.ID != "0000000000000002" {
		t.Fatalf("join note: %+v %v", m, err)
	}
	a3, _ := join(t, url, ka, devID(3))
	b1, _ := join(t, url, kb, devID(1)) // same device id, other room

	// Broadcast: the other members of the room, with the sender's id.
	a1.send([IDSize]byte{}, []byte("hello room a"))
	for _, c := range []*client{a2, a3} {
		from, p, err := c.next(2 * time.Second)
		if err != nil || from != devID(1) || string(p) != "hello room a" {
			t.Fatalf("broadcast: %v %q %v", from, p, err)
		}
	}
	if _, _, err := b1.next(300 * time.Millisecond); err == nil {
		t.Fatal("a frame crossed rooms")
	}
	if _, _, err := a1.next(300 * time.Millisecond); err == nil {
		t.Fatal("the sender got its own frame")
	}

	// Directed: that member only.
	a2.send(devID(3), []byte("for 3"))
	if from, p, err := a3.next(2 * time.Second); err != nil || from != devID(2) || string(p) != "for 3" {
		t.Fatalf("directed: %v %q %v", from, p, err)
	}
	if _, _, err := a1.next(300 * time.Millisecond); err == nil {
		t.Fatal("a directed frame reached another member")
	}
	// Directed to an id that is only in another room: nobody.
	b1.send(devID(2), []byte("nope"))
	if _, _, err := a2.next(300 * time.Millisecond); err == nil {
		t.Fatal("a directed frame crossed rooms")
	}
	// A sender cannot claim another id: the relay writes the prefix.
	a3.send(devID(1), []byte("spoof"))
	if from, _, err := a1.next(2 * time.Second); err != nil || from != devID(3) {
		t.Fatalf("from: %v %v", from, err)
	}

	// Leave.
	_ = a3.ws.Close()
	if m, err := a2.control(2 * time.Second); err != nil || m.T != TLeave || m.ID != "0000000000000003" {
		t.Fatalf("leave note: %+v %v", m, err)
	}
}

func TestReconnectReplaces(t *testing.T) {
	_, url := newTestServer(t, Config{})
	k := newKey(t)
	other, _ := join(t, url, k, devID(1))
	old, _ := join(t, url, k, devID(2))
	_, _ = other.control(time.Second) // join of 2
	fresh, peers := join(t, url, k, devID(2))
	if len(peers) != 1 {
		t.Fatalf("peers: %v", peers)
	}
	if code := old.closed(2 * time.Second); code != CloseReplaced {
		t.Fatalf("old connection: close code %d", code)
	}
	other.send(devID(2), []byte("x"))
	if _, p, err := fresh.next(2 * time.Second); err != nil || string(p) != "x" {
		t.Fatalf("to the new connection: %q %v", p, err)
	}
	// The old connection going away is not a leave.
	if m, err := other.control(300 * time.Millisecond); err == nil {
		t.Fatalf("unexpected note %+v", m)
	}
}

func TestLimits(t *testing.T) {
	t.Run("members per room", func(t *testing.T) {
		_, url := newTestServer(t, Config{MaxPerRoom: 2})
		k := newKey(t)
		join(t, url, k, devID(1))
		join(t, url, k, devID(2))
		ws, ch := dialRaw(t, url)
		_ = ws.WriteJSON(SignAuth(k, testHost, ch.Nonce, devID(3)))
		if code := readUntilClosed(ws, 2*time.Second); code != CloseLimit {
			t.Fatalf("close code %d", code)
		}
		join(t, url, newKey(t), devID(3)) // another room still has space
	})
	t.Run("connections per address", func(t *testing.T) {
		s, url := newTestServer(t, Config{MaxPerIP: 2})
		join(t, url, newKey(t), devID(1))
		join(t, url, newKey(t), devID(2))
		_, resp, err := websocket.DefaultDialer.Dial(url, nil)
		if err == nil || resp == nil || resp.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("third connection: %v %v", resp, err)
		}
		if st := s.Stats(); st.Conns != 2 {
			t.Fatalf("stats %+v", st)
		}
	})
	t.Run("pending per address", func(t *testing.T) {
		_, url := newTestServer(t, Config{MaxPendingPerIP: 1})
		dialRaw(t, url)
		if _, resp, err := websocket.DefaultDialer.Dial(url, nil); err == nil || resp.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("second pending connection: %v", err)
		}
	})
	t.Run("frame size", func(t *testing.T) {
		_, url := newTestServer(t, Config{MaxFrame: 1024})
		k := newKey(t)
		a, _ := join(t, url, k, devID(1))
		b, _ := join(t, url, k, devID(2))
		a.send(devID(2), make([]byte, 1000))
		if _, _, err := b.next(2 * time.Second); err != nil {
			t.Fatal(err)
		}
		a.send(devID(2), make([]byte, 2000))
		if code := a.closed(2 * time.Second); code != websocket.CloseMessageTooBig {
			t.Fatalf("close code %d", code)
		}
	})
	t.Run("rate", func(t *testing.T) {
		_, url := newTestServer(t, Config{MsgRate: 0.001, MsgBurst: 3})
		k := newKey(t)
		a, _ := join(t, url, k, devID(1))
		b, _ := join(t, url, k, devID(2))
		for i := 0; i < 10; i++ {
			a.send(devID(2), []byte{byte(i)})
		}
		got := 0
		for {
			if _, _, err := b.next(300 * time.Millisecond); err != nil {
				break
			}
			got++
		}
		if got != 3 {
			t.Fatalf("%d frames went through, want 3", got)
		}
	})
	t.Run("bytes in flight", func(t *testing.T) {
		s, url := newTestServer(t, Config{QueueBytes: 100})
		k := newKey(t)
		a, _ := join(t, url, k, devID(1))
		b, _ := join(t, url, k, devID(2))
		a.send(devID(2), bytes.Repeat([]byte{1}, 200))
		if _, _, err := b.next(300 * time.Millisecond); err == nil {
			t.Fatal("a frame over the budget went through")
		}
		a.send(devID(2), []byte("small"))
		if _, p, err := b.next(2 * time.Second); err != nil || string(p) != "small" {
			t.Fatalf("%q %v", p, err)
		}
		waitZero := time.Now().Add(2 * time.Second)
		for s.Stats().Inflight != 0 && time.Now().Before(waitZero) {
			time.Sleep(10 * time.Millisecond)
		}
		if n := s.Stats().Inflight; n != 0 {
			t.Fatalf("inflight %d after delivery", n)
		}
	})
}

func TestBudgetsAndCounting(t *testing.T) {
	t.Run("a broadcast is counted once", func(t *testing.T) {
		s, url := newTestServer(t, Config{QueueBytes: 200})
		k := newKey(t)
		a, _ := join(t, url, k, devID(1))
		b, _ := join(t, url, k, devID(2))
		c, _ := join(t, url, k, devID(3))
		// The "ready" and "join" notes of the three joins count against the
		// same budget until the server has written them, which is a moment
		// after the clients have read them: the frame goes out once they are
		// off the books, so that it is measured alone.
		for deadline := time.Now().Add(5 * time.Second); s.Stats().Inflight != 0; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("the joins are still queued: %+v", s.Stats())
			}
		}
		// 8 + 120 bytes for two members: 256 counted per member, 128 once.
		a.send([IDSize]byte{}, bytes.Repeat([]byte{7}, 120))
		for _, m := range []*client{b, c} {
			if _, p, err := m.next(2 * time.Second); err != nil || len(p) != 120 {
				t.Fatalf("broadcast: %d %v", len(p), err)
			}
		}
	})
	t.Run("bytes queued for one connection", func(t *testing.T) {
		_, url := newTestServer(t, Config{ConnQueueBytes: 100})
		k := newKey(t)
		a, _ := join(t, url, k, devID(1))
		b, _ := join(t, url, k, devID(2))
		a.send(devID(2), bytes.Repeat([]byte{1}, 200))
		if _, _, err := b.next(300 * time.Millisecond); err == nil {
			t.Fatal("a frame over the connection's queue went through")
		}
		a.send(devID(2), []byte("small"))
		if _, p, err := b.next(2 * time.Second); err != nil || string(p) != "small" {
			t.Fatalf("%q %v", p, err)
		}
	})
	t.Run("read budget", func(t *testing.T) {
		s, url := newTestServer(t, Config{ReadBytes: 32 << 10})
		k := newKey(t)
		a, _ := join(t, url, k, devID(1))
		b, _ := join(t, url, k, devID(2))
		a.send(devID(2), make([]byte, 60<<10)) // over the budget: read and dropped
		a.send(devID(2), []byte("small"))
		if _, p, err := b.next(2 * time.Second); err != nil || string(p) != "small" {
			t.Fatalf("after a frame over the read budget: %d bytes, %v", len(p), err)
		}
		if st := s.Stats(); st.Reading != 0 {
			t.Fatalf("reading %d after the frames", st.Reading)
		}
	})
	t.Run("empty messages count against the rate", func(t *testing.T) {
		_, url := newTestServer(t, Config{MsgRate: 0.001, MsgBurst: 3})
		k := newKey(t)
		a, _ := join(t, url, k, devID(1))
		b, _ := join(t, url, k, devID(2))
		for i := 0; i < 3; i++ {
			_ = a.ws.WriteMessage(websocket.BinaryMessage, nil)
		}
		a.send(devID(2), []byte("late"))
		if _, _, err := b.next(300 * time.Millisecond); err == nil {
			t.Fatal("a frame went through after the burst was spent on empty messages")
		}
	})
	t.Run("nothing stays queued after churn", func(t *testing.T) {
		// A write to a socket that dropped without reading what it was sent
		// can block until the write timeout (on macOS the server only learns
		// of it from a window probe, seconds later), and its frames are
		// counted until then: the timeout is what bounds the wait below.
		s, url := newTestServer(t, Config{WriteTimeout: time.Second})
		k := newKey(t)
		stay, _ := join(t, url, k, devID(1))
		for round := 0; round < 5; round++ {
			var cs []*client
			for i := 0; i < 5; i++ {
				c, _ := join(t, url, k, devID(byte(10+i)))
				cs = append(cs, c)
			}
			for _, c := range cs {
				// Big broadcasts that are still queued when the sockets drop.
				for j := 0; j < 5; j++ {
					c.send([IDSize]byte{}, make([]byte, 64<<10))
				}
				_ = c.ws.Close()
			}
		}
		_ = stay.ws.Close()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if st := s.Stats(); st.Conns == 0 && st.Inflight == 0 && st.Reading == 0 {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("after churn: %+v", s.Stats())
	})
}

func TestRoomsAndHost(t *testing.T) {
	ka, kb := newKey(t), newKey(t)
	t.Run("admitted rooms", func(t *testing.T) {
		_, url := newTestServer(t, Config{Rooms: []ed25519.PublicKey{ka.Public().(ed25519.PublicKey)}})
		join(t, url, ka, devID(1))
		ws, ch := dialRaw(t, url)
		_ = ws.WriteJSON(SignAuth(kb, testHost, ch.Nonce, devID(1)))
		if code := readUntilClosed(ws, 2*time.Second); code != CloseDenied {
			t.Fatalf("close code %d", code)
		}
	})
	t.Run("answer for another relay", func(t *testing.T) {
		_, url := newTestServer(t, Config{})
		ws, ch := dialRaw(t, url)
		_ = ws.WriteJSON(SignAuth(ka, "evil.example", ch.Nonce, devID(1)))
		if code := readUntilClosed(ws, 2*time.Second); code != CloseAuthFailed {
			t.Fatalf("close code %d", code)
		}
	})
	t.Run("configured host", func(t *testing.T) {
		_, url := newTestServer(t, Config{Host: "connect.example.com"})
		ws, ch := dialRaw(t, url)
		_ = ws.WriteJSON(SignAuth(ka, "Connect.Example.com:443", ch.Nonce, devID(1)))
		var ready Control
		if err := ws.ReadJSON(&ready); err != nil || ready.T != TReady {
			t.Fatalf("ready: %+v %v", ready, err)
		}
		ws2, ch2 := dialRaw(t, url)
		_ = ws2.WriteJSON(SignAuth(ka, testHost, ch2.Nonce, devID(2))) // the address, not the name
		if code := readUntilClosed(ws2, 2*time.Second); code != CloseAuthFailed {
			t.Fatalf("close code %d", code)
		}
	})
	t.Run("room key forms", func(t *testing.T) {
		pub := ka.Public().(ed25519.PublicKey)
		for _, s := range []string{hex.EncodeToString(pub), base64.StdEncoding.EncodeToString(pub), base64.RawURLEncoding.EncodeToString(pub)} {
			if got, ok := ParseRoomKey(s); !ok || !got.Equal(pub) {
				t.Errorf("ParseRoomKey(%q) failed", s)
			}
		}
		if _, ok := ParseRoomKey("abcd"); ok {
			t.Error("short key accepted")
		}
	})
}

func TestClientKey(t *testing.T) {
	s := New(Config{TrustProxy: true})
	key := func(remote string, hdr map[string]string) string {
		r := httptest.NewRequest("GET", Path, nil)
		r.RemoteAddr = remote
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		return s.clientKey(r)
	}
	if a, b := key("[2001:db8:1:2::1]:5000", nil), key("[2001:db8:1:2:ffff::9]:6000", nil); a != b {
		t.Errorf("one /64, two keys: %s %s", a, b)
	}
	if a, b := key("[2001:db8:1:2::1]:5000", nil), key("[2001:db8:1:3::1]:5000", nil); a == b {
		t.Error("two /64s, one key")
	}
	if got := key("127.0.0.1:9", map[string]string{"CF-Connecting-IP": "203.0.113.7"}); got != "203.0.113.7" {
		t.Errorf("CF-Connecting-IP from loopback: %s", got)
	}
	if got := key("127.0.0.1:9", map[string]string{"X-Forwarded-For": "203.0.113.7"}); got != "127.0.0.1" {
		t.Errorf("X-Forwarded-For was trusted: %s", got)
	}
	if got := key("198.51.100.1:9", map[string]string{"CF-Connecting-IP": "203.0.113.7"}); got != "198.51.100.1" {
		t.Errorf("CF-Connecting-IP from a remote address was trusted: %s", got)
	}
}

func TestKeepaliveAndIdle(t *testing.T) {
	_, url := newTestServer(t, Config{PingEvery: 50 * time.Millisecond, IdleTimeout: 300 * time.Millisecond})
	k := newKey(t)
	// A reading client answers pings and stays.
	live, _ := join(t, url, k, devID(1))
	if code := live.closed(time.Second); code != -2 {
		t.Fatalf("live connection closed: %d", code)
	}

	// A client that never reads never answers a ping and is dropped.
	ws, ch := dialRaw(t, url)
	_ = ws.WriteJSON(SignAuth(k, testHost, ch.Nonce, devID(2)))
	time.Sleep(time.Second)
	_ = ws.SetReadDeadline(time.Now().Add(time.Second))
	for {
		if _, _, err := ws.ReadMessage(); err != nil {
			if ne, ok := err.(interface{ Timeout() bool }); ok && ne.Timeout() {
				t.Fatal("the silent connection is still open")
			}
			break
		}
	}
	if m, err := live.control(2 * time.Second); err != nil || m.T != TJoin {
		t.Fatalf("join note: %+v %v", m, err)
	}
	if m, err := live.control(2 * time.Second); err != nil || m.T != TLeave {
		t.Fatalf("leave note: %+v %v", m, err)
	}
}

func TestHealth(t *testing.T) {
	s := New(Config{})
	hs := httptest.NewServer(s)
	defer hs.Close()
	resp, err := http.Get(hs.URL + HealthPath)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v", resp, err)
	}
	_ = resp.Body.Close()
	resp, _ = http.Get(hs.URL + Path) // not a WebSocket
	if resp.StatusCode == 200 || resp.StatusCode == 101 {
		t.Fatalf("plain GET of the socket path: %d", resp.StatusCode)
	}
	_ = resp.Body.Close()
}

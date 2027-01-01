package webshell

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestGuard(t *testing.T) {
	secret, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	other, _ := NewSecret()
	if secret == other || len(secret) != 64 {
		t.Fatalf("secrets are not random 256-bit values: %d chars, equal=%v", len(secret), secret == other)
	}
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

	cases := []struct {
		name   string
		secret string
		cookie *http.Cookie
		want   int
	}{
		{"no cookie", secret, nil, http.StatusForbidden},
		{"wrong value", secret, &http.Cookie{Name: CookieName, Value: other}, http.StatusForbidden},
		{"empty value", secret, &http.Cookie{Name: CookieName, Value: ""}, http.StatusForbidden},
		{"other cookie", secret, &http.Cookie{Name: "session", Value: secret}, http.StatusForbidden},
		{"right value", secret, &http.Cookie{Name: CookieName, Value: secret}, http.StatusNoContent},
		{"no secret configured", "", &http.Cookie{Name: CookieName, Value: ""}, http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7656/api/auth", nil)
			if tc.cookie != nil {
				req.AddCookie(tc.cookie)
			}
			rr := httptest.NewRecorder()
			Guard(ok, tc.secret).ServeHTTP(rr, req)
			if rr.Code != tc.want {
				t.Fatalf("status %d, want %d", rr.Code, tc.want)
			}
		})
	}
}

func TestListenLoopback(t *testing.T) {
	first, err := ListenLoopback(0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	addr := first.Addr().(*net.TCPAddr)
	if !addr.IP.IsLoopback() {
		t.Fatalf("bound %v, want loopback", addr)
	}
	// The port is taken now: a second listener falls back to a free one.
	second, err := ListenLoopback(addr.Port)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	got := second.Addr().(*net.TCPAddr)
	if !got.IP.IsLoopback() || got.Port == addr.Port {
		t.Fatalf("fallback bound %v (first was %v)", got, addr)
	}
}

func TestASCIIJSON(t *testing.T) {
	in := map[string]string{"title": "Déjà vu \U0001F3B5 日本", "plain": `a "quoted" \ value`}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	out := ASCIIJSON(string(raw))
	for i := 0; i < len(out); i++ {
		if out[i] >= 0x80 {
			t.Fatalf("non-ASCII byte at %d in %q", i, out)
		}
	}
	var back map[string]string
	if err := json.Unmarshal([]byte(out), &back); err != nil {
		t.Fatalf("not JSON any more: %v: %q", err, out)
	}
	for k, v := range in {
		if back[k] != v {
			t.Errorf("%s = %q, want %q", k, back[k], v)
		}
	}
	if s := `{"a":1}`; ASCIIJSON(s) != s {
		t.Errorf("ASCII input was changed")
	}
}

type runResult struct {
	arl string
	err error
}

func runAsync(b *LoginBroker, ctx context.Context) chan runResult {
	ch := make(chan runResult, 1)
	go func() {
		arl, err := b.Run(ctx)
		ch <- runResult{arl, err}
	}()
	return ch
}

func await(t *testing.T, b *LoginBroker, after int64) int64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	id := b.Await(ctx, after)
	if id == 0 {
		t.Fatal("Await returned 0: no request showed up")
	}
	return id
}

func result(t *testing.T, ch chan runResult) runResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
		return runResult{}
	}
}

func TestLoginBrokerComplete(t *testing.T) {
	b := NewLoginBroker()
	ch := runAsync(b, context.Background())
	id := await(t, b, 0)
	if !b.Pending(id) {
		t.Fatal("request not pending")
	}
	if b.Complete(id+1, "x") {
		t.Fatal("Complete accepted a wrong id")
	}
	if !b.Complete(id, "the-credential") {
		t.Fatal("Complete refused the open request")
	}
	if r := result(t, ch); r.err != nil || r.arl != "the-credential" {
		t.Fatalf("Run = %q, %v", r.arl, r.err)
	}
	if b.Pending(id) || b.Complete(id, "again") {
		t.Fatal("request still open after Run returned")
	}

	// A second request gets a new id, and Await(after) skips the handled one.
	ch = runAsync(b, context.Background())
	id2 := await(t, b, id)
	if id2 <= id {
		t.Fatalf("second id %d not after %d", id2, id)
	}
	if !b.Cancel(id2) {
		t.Fatal("Cancel refused the open request")
	}
	if r := result(t, ch); !errors.Is(r.err, ErrLoginClosed) || r.arl != "" {
		t.Fatalf("Run after Cancel = %q, %v", r.arl, r.err)
	}
}

func TestLoginBrokerBusyAndContext(t *testing.T) {
	b := NewLoginBroker()
	ctx, cancel := context.WithCancel(context.Background())
	ch := runAsync(b, ctx)
	id := await(t, b, 0)
	if _, err := b.Run(context.Background()); !errors.Is(err, ErrLoginBusy) {
		t.Fatalf("second Run = %v, want ErrLoginBusy", err)
	}
	if !b.Pending(id) {
		t.Fatal("the refused second Run ended the first request")
	}
	cancel()
	if r := result(t, ch); !errors.Is(r.err, context.Canceled) {
		t.Fatalf("Run = %v, want context.Canceled", r.err)
	}
	// The server gave up: the screen sees it and a late answer is dropped.
	deadline := time.Now().Add(5 * time.Second)
	for b.Pending(id) {
		if time.Now().After(deadline) {
			t.Fatal("request still pending after its context ended")
		}
		time.Sleep(time.Millisecond)
	}
	if b.Complete(id, "late") {
		t.Fatal("Complete accepted an answer for a request that ended")
	}
}

func TestLoginBrokerAwaitContext(t *testing.T) {
	b := NewLoginBroker()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if id := b.Await(ctx, 0); id != 0 {
		t.Fatalf("Await = %d with no request", id)
	}
}

func TestLoginBrokerClose(t *testing.T) {
	b := NewLoginBroker()
	ch := runAsync(b, context.Background())
	id := await(t, b, 0)
	waiter := make(chan int64, 1)
	go func() { waiter <- b.Await(context.Background(), id) }()
	b.Close()
	b.Close() // idempotent
	if r := result(t, ch); !errors.Is(r.err, ErrLoginClosed) {
		t.Fatalf("Run after Close = %v", r.err)
	}
	select {
	case got := <-waiter:
		if got != 0 {
			t.Fatalf("Await after Close = %d", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Await did not return after Close")
	}
	if _, err := b.Run(context.Background()); !errors.Is(err, ErrLoginClosed) {
		t.Fatalf("Run on a closed broker = %v", err)
	}
}

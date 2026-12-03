//go:build webapp

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webhost"
)

func streamDo(h http.Handler, method, path string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://127.0.0.1:7655"+path, nil)
	req.RemoteAddr = "127.0.0.1:50000"
	req.Header.Set("X-OpenDeezer-Client", "1")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func TestStreamNeedsASession(t *testing.T) {
	h := webTestHandler(t)
	for _, m := range []string{"GET", "HEAD"} {
		if rr := streamDo(h, m, "/api/stream/3135556", nil); rr.Code != 401 {
			t.Fatalf("%s logged out: %d %s", m, rr.Code, rr.Body.String())
		}
	}
	code, body := webDo(t, h, "GET", "/api/now-playing", "")
	if code != 200 || body["track"] != nil || body["state"] != "stopped" {
		t.Fatalf("now playing: %d %v", code, body)
	}
	// No URL is signed while signed out of Deezer: it could not play.
	code, body = webDo(t, h, "POST", "/api/stream-url", `{"trackId":"3135556"}`)
	if code != 401 || body["error"] != "not logged in" || body["url"] != nil {
		t.Fatalf("stream-url while signed out: %d %v", code, body)
	}
	if format, ok := (&webEngine{}).StreamCached("3135556", 1); ok || format != "" {
		t.Fatal("a track is cached while signed out")
	}
}

func resetStreamState() {
	streamPlanMu.Lock()
	streamPlans = map[string]streamPlanEntry{}
	streamFails = map[string]streamFailure{}
	streamPlanMu.Unlock()
}

// Resolving is rationed: one resolve per track at a time, two in flight in
// total, a bounded queue behind them, a short memory of failures, and callers
// that stop waiting when their request is over.
func TestStreamResolveRationing(t *testing.T) {
	var resolves, running, peak atomic.Int32
	release := make(chan struct{})
	oldResolve, oldSize := streamResolve, streamSize
	streamResolve = func(_ *deezer.Client, id string, _ int) (*deezer.StreamPlan, error) {
		resolves.Add(1)
		if n := running.Add(1); n > peak.Load() {
			peak.Store(n)
		}
		defer running.Add(-1)
		<-release
		if id == "bad" {
			return nil, errors.New("get_url failed")
		}
		return &deezer.StreamPlan{TrackID: id, Format: "MP3_320"}, nil
	}
	streamSize = func(context.Context, *deezer.StreamPlan) (int64, error) { return 1000, nil }
	mu.Lock()
	oldClient := client
	client = deezer.New("not-a-real-arl")
	mu.Unlock()
	resetStreamState()
	t.Cleanup(func() {
		streamResolve, streamSize = oldResolve, oldSize
		mu.Lock()
		client = oldClient
		mu.Unlock()
		resetStreamState()
	})
	e := &webEngine{}
	wait := func(what string, cond func() bool) {
		t.Helper()
		for deadline := time.Now().Add(3 * time.Second); !cond(); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
		}
	}
	flights := func() (n, waiters int) {
		streamPlanMu.Lock()
		defer streamPlanMu.Unlock()
		for _, f := range streamFlights {
			waiters += f.waiters
		}
		return len(streamFlights), waiters
	}
	open := func(ctx context.Context, id string) chan error {
		done := make(chan error, 1)
		go func() {
			_, err := e.OpenStream(ctx, id, 1)
			done <- err
		}()
		return done
	}

	// Ten requests for one track are one resolve.
	var same []chan error
	for i := 0; i < 10; i++ {
		same = append(same, open(context.Background(), "1"))
	}
	wait("ten callers on one flight", func() bool { n, w := flights(); return n == 1 && w == 10 && resolves.Load() == 1 })
	if _, ok := e.StreamCached("1", 1); ok {
		t.Fatal("cached before it was resolved")
	}

	// Other tracks: one more runs, the rest queue, and past the queue the
	// answer is "busy" at once.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	second := open(ctx, "2")
	wait("the second slot", func() bool { return resolves.Load() == 2 })
	var queued []chan error
	for i := 3; i <= streamResolveSlots+streamResolveQueue; i++ {
		queued = append(queued, open(ctx, strconv.Itoa(i)))
	}
	wait("the queue to fill", func() bool { n, _ := flights(); return n == streamResolveSlots+streamResolveQueue })
	if _, err := e.OpenStream(context.Background(), "99", 1); !errors.Is(err, webhost.ErrStreamBusy) {
		t.Fatalf("past the queue: %v", err)
	}
	if resolves.Load() != 2 || peak.Load() != 2 {
		t.Fatalf("%d resolves started, %d at once; want 2 and 2", resolves.Load(), peak.Load())
	}

	// A caller whose request ends stops waiting, although the resolver is
	// still blocked: the HTTP side gets its slot back.
	cancel()
	for _, ch := range append(queued, second) {
		select {
		case err := <-ch:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("a cancelled caller got %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("a cancelled caller kept waiting for the resolver")
		}
	}

	// Let Deezer answer. The ten get their track; what was queued for nobody
	// is dropped without a call; what was already running is kept.
	close(release)
	for _, ch := range same {
		if err := <-ch; err != nil {
			t.Fatalf("a caller of the shared resolve: %v", err)
		}
	}
	wait("the flights to end", func() bool { n, _ := flights(); return n == 0 })
	if resolves.Load() != 2 || peak.Load() > streamResolveSlots {
		t.Fatalf("%d resolves, %d at once", resolves.Load(), peak.Load())
	}
	for _, id := range []string{"1", "2"} {
		if format, ok := e.StreamCached(id, 1); !ok || format != "MP3_320" {
			t.Fatalf("track %s is not cached after its resolve", id)
		}
	}
	if _, ok := e.StreamCached("3", 1); ok {
		t.Fatal("an abandoned track was resolved")
	}
	if _, err := e.OpenStream(context.Background(), "1", 1); err != nil || resolves.Load() != 2 {
		t.Fatalf("a cached track: %v, %d resolves", err, resolves.Load())
	}

	// A failure is remembered briefly: asking again does not ask Deezer again.
	for i := 0; i < 5; i++ {
		if _, err := e.OpenStream(context.Background(), "bad", 1); err == nil || errors.Is(err, webhost.ErrStreamBusy) {
			t.Fatalf("a failing track: %v", err)
		}
	}
	if resolves.Load() != 3 {
		t.Fatalf("%d resolves after five requests for a failing track, want 3", resolves.Load())
	}
	streamPlanMu.Lock()
	for k, f := range streamFails {
		f.at = time.Now().Add(-streamFailTTL - time.Second)
		streamFails[k] = f
	}
	streamPlanMu.Unlock()
	if _, err := e.OpenStream(context.Background(), "bad", 1); err == nil || resolves.Load() != 4 {
		t.Fatalf("after the failure was forgotten: %v, %d resolves", err, resolves.Load())
	}
}

// The adapter over a stand-in for Deezer: a CDN that serves a plain file with
// Range support, and a resolver that points at it. Decryption is covered where
// it lives (internal/deezer); this checks the glue: sizes, ranges, the plan
// cache and the content type.
func TestStreamAdapter(t *testing.T) {
	h := webTestHandler(t)
	data := make([]byte, 300_000)
	for i := range data {
		data[i] = byte((i*13 + i/97) % 255)
	}
	var cdnHits atomic.Int32
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cdnHits.Add(1)
		start := 0
		if rng := r.Header.Get("Range"); rng != "" {
			start, _ = strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(rng, "bytes="), "-"))
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(data)-1, len(data)))
			w.Header().Set("Content-Length", strconv.Itoa(len(data)-start))
			w.WriteHeader(http.StatusPartialContent)
		} else {
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		}
		_, _ = w.Write(data[start:])
	}))
	defer cdn.Close()

	var resolves atomic.Int32
	var failResolve atomic.Bool
	oldResolve := streamResolve
	streamResolve = func(_ *deezer.Client, id string, quality int) (*deezer.StreamPlan, error) {
		resolves.Add(1)
		if failResolve.Load() {
			return nil, errors.New("get_url: https://media.example/?license_token=SECRET")
		}
		format := []string{"MP3_128", "MP3_320", "FLAC"}[quality]
		return &deezer.StreamPlan{CDNURL: cdn.URL, TrackID: id, Format: format}, nil
	}
	mu.Lock()
	client = deezer.New("not-a-real-arl") // a session object; nothing here calls Deezer
	mu.Unlock()
	t.Cleanup(func() {
		streamResolve = oldResolve
		resetStreamState()
	})

	rr := streamDo(h, "GET", "/api/stream/3135556?q=2", nil)
	if rr.Code != 200 || !bytes.Equal(rr.Body.Bytes(), data) || rr.Header().Get("Content-Type") != "audio/flac" ||
		rr.Header().Get("Content-Length") != "300000" || rr.Header().Get("X-OpenDeezer-Format") != "FLAC" {
		t.Fatalf("full GET: %d %v (%d bytes)", rr.Code, rr.Header(), rr.Body.Len())
	}
	for _, c := range []struct {
		rng        string
		start, end int
	}{{"bytes=0-99", 0, 99}, {"bytes=123456-", 123456, 299999}, {"bytes=-4096", 295904, 299999}, {"bytes=65535-65537", 65535, 65537}} {
		rr := streamDo(h, "GET", "/api/stream/3135556?q=2", map[string]string{"Range": c.rng})
		if rr.Code != 206 || !bytes.Equal(rr.Body.Bytes(), data[c.start:c.end+1]) {
			t.Fatalf("Range %s: %d, %d bytes", c.rng, rr.Code, rr.Body.Len())
		}
	}
	if rr := streamDo(h, "GET", "/api/stream/3135556?q=2", map[string]string{"Range": "bytes=300000-"}); rr.Code != 416 {
		t.Fatalf("range past the end: %d", rr.Code)
	}
	if rr := streamDo(h, "HEAD", "/api/stream/3135556?q=2", nil); rr.Code != 200 || rr.Header().Get("Content-Length") != "300000" {
		t.Fatalf("HEAD: %d", rr.Code)
	}
	// One resolve and one size probe for all of the above; one CDN request per
	// transfer (HEAD and the 416 made none).
	if resolves.Load() != 1 || cdnHits.Load() != 1+5 {
		t.Fatalf("%d resolves, %d CDN requests", resolves.Load(), cdnHits.Load())
	}
	// Another quality is another plan.
	if rr := streamDo(h, "HEAD", "/api/stream/3135556?q=0", nil); rr.Code != 200 || rr.Header().Get("Content-Type") != "audio/mpeg" || resolves.Load() != 2 {
		t.Fatalf("q=0: %d %v, %d resolves", rr.Code, rr.Header(), resolves.Load())
	}

	// A resolver failure is a fixed 502 with no detail.
	failResolve.Store(true)
	rr = streamDo(h, "GET", "/api/stream/42", nil)
	if rr.Code != 502 || strings.Contains(rr.Body.String(), "SECRET") || strings.Contains(rr.Body.String(), "media.example") {
		t.Fatalf("resolver failure: %d %s", rr.Code, rr.Body.String())
	}

	// The engine itself: quality is clamped, and a cancelled context ends a
	// transfer without evicting the plan.
	failResolve.Store(false)
	st, err := (&webEngine{}).OpenStream(context.Background(), "3135556", 9)
	if err != nil || st.Format != "FLAC" || st.Size != 300000 || resolves.Load() != 3 {
		t.Fatalf("OpenStream: %+v, %v, %d resolves", st, err, resolves.Load())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := st.Copy(ctx, &bytes.Buffer{}, 0); err == nil {
		t.Fatal("a cancelled transfer reported success")
	}
	if _, err := (&webEngine{}).OpenStream(context.Background(), "3135556", 2); err != nil || resolves.Load() != 3 {
		t.Fatalf("the plan was not reused: %v, %d resolves", err, resolves.Load())
	}
}

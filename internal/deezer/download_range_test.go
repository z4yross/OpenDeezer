package deezer

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/blowfish"
)

// stripeEncrypt is the inverse of StripeDecryptor: every third full
// 2048-byte chunk is Blowfish-CBC encrypted with the fixed IV, the rest
// (and a trailing partial chunk) is left as it is.
func stripeEncrypt(t *testing.T, trackID string, plain []byte) []byte {
	t.Helper()
	c, err := blowfish.NewCipher(BlowfishKey(trackID))
	if err != nil {
		t.Fatal(err)
	}
	out := append([]byte{}, plain...)
	for chunk := 0; (chunk+1)*chunkSize <= len(plain); chunk += 3 {
		prev := append([]byte{}, stripeIV...)
		base := chunk * chunkSize
		for off := 0; off+8 <= chunkSize; off += 8 {
			block := make([]byte, 8)
			for k := 0; k < 8; k++ {
				block[k] = plain[base+off+k] ^ prev[k]
			}
			c.Encrypt(out[base+off:base+off+8], block)
			prev = out[base+off : base+off+8]
		}
	}
	return out
}

// rangeCDN serves body with or without honouring Range, recording the Range
// header of every request.
type rangeCDN struct {
	srv    *httptest.Server
	mu     sync.Mutex
	ranges []string
}

func newRangeCDN(t *testing.T, body []byte, honourRange bool) *rangeCDN {
	t.Helper()
	c := &rangeCDN{}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rng := r.Header.Get("Range")
		c.mu.Lock()
		c.ranges = append(c.ranges, rng)
		c.mu.Unlock()
		w.Header().Set("ETag", `"v1"`)
		if rng != "" && honourRange {
			start, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(rng, "bytes="), "-"))
			if err != nil || start >= len(body) {
				w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
				return
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(body)-1, len(body)))
			w.Header().Set("Content-Length", strconv.Itoa(len(body)-start))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(body[start:])
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		_, _ = w.Write(body)
	}))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *rangeCDN) seen() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string{}, c.ranges...)
}

func testPlain(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte((i*31 + i/251 + 7) % 256)
	}
	return b
}

func TestStripeEncryptRoundTrip(t *testing.T) {
	plain := testPlain(7*chunkSize + 333)
	got, err := DecryptTrack("3135556", stripeEncrypt(t, "3135556", plain))
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("round trip failed (err=%v)", err)
	}
}

func TestDownloadTrackFromOffsets(t *testing.T) {
	const id = "3135556"
	plain := testPlain(9*chunkSize + 700)
	cipher := stripeEncrypt(t, id, plain)

	for _, honour := range []bool{true, false} {
		cdn := newRangeCDN(t, cipher, honour)
		plan := &StreamPlan{CDNURL: cdn.srv.URL, TrackID: id, Format: "MP3_320", Encrypted: true}
		for _, off := range []int64{0, 1, 8, chunkSize - 1, chunkSize, chunkSize + 5, 3 * chunkSize, 6*chunkSize + 100,
			9 * chunkSize, 9*chunkSize + 699} {
			var buf bytes.Buffer
			total := int64(-1)
			err := DownloadTrackFrom(context.Background(), plan, &buf, off, func(n int64) { total = n })
			if err != nil {
				t.Fatalf("honour=%v offset %d: %v", honour, off, err)
			}
			if !bytes.Equal(buf.Bytes(), plain[off:]) {
				t.Fatalf("honour=%v offset %d: got %d bytes, want %d, content differs", honour, off, buf.Len(), len(plain)-int(off))
			}
			if total != int64(len(plain)) {
				t.Fatalf("honour=%v offset %d: total %d, want %d", honour, off, total, len(plain))
			}
		}
		// The CDN was asked for the chunk holding the offset, not for the start.
		seen := cdn.seen()
		if seen[0] != "" || seen[1] != "" || seen[4] != "bytes=2048-" || seen[7] != "bytes=12288-" {
			t.Fatalf("Range headers sent: %q", seen)
		}
	}
}

func TestDownloadTrackFromPlainStream(t *testing.T) {
	plain := testPlain(5000)
	cdn := newRangeCDN(t, plain, true)
	plan := &StreamPlan{CDNURL: cdn.srv.URL, TrackID: "1", Format: "MP3_128", Preview: true}
	var buf bytes.Buffer
	if err := DownloadTrackFrom(context.Background(), plan, &buf, 4097, nil); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf.Bytes(), plain[4097:]) {
		t.Fatalf("got %d bytes", buf.Len())
	}
	if seen := cdn.seen(); seen[0] != "bytes=4097-" {
		t.Fatalf("Range = %q", seen)
	}
	if err := DownloadTrackFrom(context.Background(), plan, &buf, -1, nil); err == nil {
		t.Fatal("negative offset accepted")
	}
}

func TestStreamSize(t *testing.T) {
	const id = "42"
	plain := testPlain(64*chunkSize + 1)
	cdn := newRangeCDN(t, stripeEncrypt(t, id, plain), true)
	plan := &StreamPlan{CDNURL: cdn.srv.URL, TrackID: id, Format: "FLAC", Encrypted: true}
	n, err := StreamSize(context.Background(), plan)
	if err != nil || n != int64(len(plain)) {
		t.Fatalf("StreamSize = %d, %v; want %d", n, err, len(plain))
	}
	if len(cdn.seen()) != 1 {
		t.Fatalf("requests: %q", cdn.seen())
	}
	// A dead CDN is an error, not a size of 0.
	cdn.srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := StreamSize(ctx, plan); err == nil {
		t.Fatal("no error from a cancelled probe")
	}
}

// A writer that stops taking bytes only ends the transfer once the context is
// cancelled, which is how a caller serving a byte range stops at its end.
func TestDownloadTrackFromStopsOnCancel(t *testing.T) {
	const id = "7"
	plain := testPlain(200 * chunkSize)
	cdn := newRangeCDN(t, stripeEncrypt(t, id, plain), true)
	plan := &StreamPlan{CDNURL: cdn.srv.URL, TrackID: id, Format: "MP3_128", Encrypted: true}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	lw := &stopAfter{limit: 5000, stop: cancel}
	err := DownloadTrackFrom(ctx, plan, lw, 100, nil)
	if err == nil {
		t.Fatal("transfer ran to the end")
	}
	if !bytes.Equal(lw.buf.Bytes(), plain[100:5100]) {
		t.Fatalf("got %d bytes", lw.buf.Len())
	}
	if n := len(cdn.seen()); n != 1 {
		t.Fatalf("%d CDN requests, want 1 (no retry after the cancel)", n)
	}
}

type stopAfter struct {
	buf   bytes.Buffer
	limit int
	stop  func()
}

func (s *stopAfter) Write(p []byte) (int, error) {
	room := s.limit - s.buf.Len()
	if len(p) >= room {
		s.buf.Write(p[:room])
		s.stop()
		return room, context.Canceled
	}
	return s.buf.Write(p)
}

package audio

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/hajimehoshi/go-mp3"
)

// withSpillWindow shrinks the in-memory window of disk-spilled buffers for one
// test so the spill-file path is exercised with small fixtures.
func withSpillWindow(t *testing.T, n int) {
	t.Helper()
	old := spillWindow
	spillWindow = n
	t.Cleanup(func() { spillWindow = old })
}

func patterned(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + i>>11)
	}
	return b
}

// TestDiskSpillReadsWhileAppending is the o127 regression: a reader that falls
// behind the in-memory window reads from the spill file while the producer is
// still appending. Reads used to move the file's shared offset, so later
// appends overwrote unread audio and the reader hit EOF early (podcasts cut
// out a few seconds in). Every byte must come back, in order.
func TestDiskSpillReadsWhileAppending(t *testing.T) {
	withSpillWindow(t, 64*1024)
	b := newStreamBuffer()
	if err := b.enableDiskSpill(); err != nil {
		t.Fatal(err)
	}
	defer b.close()

	src := patterned(2 << 20)
	const chunk = 16 * 1024
	var got []byte
	rd := make([]byte, 3000)
	for off := 0; off < len(src); off += chunk {
		b.append(src[off : off+chunk])
		if off >= 256*1024 { // reader now lags far behind the 64KB window
			n, err := b.Read(rd)
			if err != nil {
				t.Fatalf("read at %d: %v", len(got), err)
			}
			got = append(got, rd[:n]...)
		}
	}
	b.finish(nil)
	rest, err := io.ReadAll(b)
	if err != nil {
		t.Fatalf("read tail after %d bytes: %v", len(got), err)
	}
	got = append(got, rest...)
	if len(got) != len(src) {
		t.Fatalf("read %d bytes, want %d", len(got), len(src))
	}
	if !bytes.Equal(got, src) {
		t.Fatal("bytes read back differ from the bytes appended")
	}

	// Seeking back into the spilled region (the MP3 seek-upgrade path rescans
	// from 0) must also return the original bytes.
	for _, at := range []int64{0, 100_000, int64(len(src)) - 70_000} {
		if _, err := b.Seek(at, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		p := make([]byte, 50_000)
		if _, err := io.ReadFull(b, p); err != nil {
			t.Fatalf("read after seek to %d: %v", at, err)
		}
		if !bytes.Equal(p, src[at:at+int64(len(p))]) {
			t.Fatalf("bytes after seek to %d differ", at)
		}
	}
}

// TestDiskSpillWindowStaysBounded checks the resident window keeps its bound
// while a long stream spills to disk.
func TestDiskSpillWindowStaysBounded(t *testing.T) {
	withSpillWindow(t, 64*1024)
	b := newStreamBuffer()
	if err := b.enableDiskSpill(); err != nil {
		t.Fatal(err)
	}
	defer b.close()
	p := make([]byte, 10_000)
	for i := 0; i < 200; i++ {
		b.append(p)
		b.mu.Lock()
		n := len(b.buf)
		b.mu.Unlock()
		if n > spillWindow {
			t.Fatalf("resident window %d bytes, want <= %d", n, spillWindow)
		}
	}
}

// expectedPCM decodes body directly (no network, no spill) for the reference
// PCM byte count.
func expectedPCM(t *testing.T, body []byte) int64 {
	t.Helper()
	d, err := mp3.NewDecoder(readerOnly{bytes.NewReader(body)})
	if err != nil {
		t.Fatal(err)
	}
	n, err := io.Copy(io.Discard, d)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// playToEnd runs a plain (podcast) source against url, drains the PCM ring
// like the audio callback does, and returns the PCM bytes produced.
func playToEnd(t *testing.T, url string) (int64, string) {
	t.Helper()
	s := newSource(&deezer.StreamPlan{CDNURL: url, TrackID: "ep", Format: "MP3", Encrypted: false}, 0)
	defer s.kill()
	go s.download()
	go s.decode()
	p := make([]byte, 64*1024)
	var played int64
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		n := s.ring.read(p)
		played += int64(n)
		if n == 0 {
			if s.eof.Load() && s.ring.buffered() == 0 {
				return played, s.lastErr()
			}
			time.Sleep(time.Millisecond)
		}
	}
	t.Fatalf("episode did not finish (played %d PCM bytes)", played)
	return 0, ""
}

// TestPodcastEpisodePlaysPastSpillWindow plays an episode much larger than the
// in-memory window from a fast host, which is what cut real episodes short:
// the download raced past the window within seconds and the decoder's spill
// reads corrupted the file. Covers a Content-Length body, a chunked body with
// no length, and a host that drops the connection mid-body and then honours
// a Range resume.
func TestPodcastEpisodePlaysPastSpillWindow(t *testing.T) {
	withSpillWindow(t, 64*1024)
	body := makeMP3(3000) // ~1.25MB, ~20x the shrunk window
	want := expectedPCM(t, body)

	cases := map[string]http.HandlerFunc{
		"content-length": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			_, _ = w.Write(body)
		},
		"chunked": func(w http.ResponseWriter, r *http.Request) {
			fl := w.(http.Flusher)
			for off := 0; off < len(body); off += 32 * 1024 {
				end := min(off+32*1024, len(body))
				_, _ = w.Write(body[off:end])
				fl.Flush()
			}
		},
		"drop-then-range": func(w http.ResponseWriter, r *http.Request) {
			start := 0
			if rg := r.Header.Get("Range"); rg != "" {
				var err error
				start, err = strconv.Atoi(rg[len("bytes=") : len(rg)-1])
				if err != nil {
					http.Error(w, "bad range", http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Range", "bytes "+strconv.Itoa(start)+"-"+
					strconv.Itoa(len(body)-1)+"/"+strconv.Itoa(len(body)))
				w.Header().Set("Content-Length", strconv.Itoa(len(body)-start))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(body[start:])
				return
			}
			// First request: promise the full body, send part, then hang up.
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			_, _ = w.Write(body[:len(body)/2])
			w.(http.Flusher).Flush()
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("no hijacker")
				return
			}
			c, _, err := hj.Hijack()
			if err == nil {
				_ = c.Close()
			}
		},
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(h)
			defer srv.Close()
			got, errMsg := playToEnd(t, srv.URL)
			if errMsg != "" {
				t.Fatalf("stream error: %s", errMsg)
			}
			if got != want {
				t.Fatalf("played %d PCM bytes, want %d (episode cut short)", got, want)
			}
		})
	}
}

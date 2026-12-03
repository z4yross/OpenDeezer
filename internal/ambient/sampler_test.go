package ambient

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A cover off Deezer's image CDN is never downloaded: the cover URL can come
// from a client, so the engine must not fetch the LAN, a router page or plain
// http for it. It gets its fallback palette at once.
func TestSamplerFetchesDeezerImagesOnly(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer srv.Close()
	f := &fakeFetch{}
	s := NewSampler(f.fetch, nil)
	for i, cover := range []string{
		srv.URL + "/cover.jpg",
		"http://e-cdns-images.dzcdn.net/images/cover/a/500x500.jpg",
		"https://e-cdns-images.dzcdn.net:8443/images/cover/a/500x500.jpg",
		"https://user@e-cdns-images.dzcdn.net/images/cover/a/500x500.jpg",
		"https://169.254.169.254/latest/meta-data",
		"https://dzcdn.net.evil.example/x.jpg",
		"//192.168.1.1/admin",
		"data:image/png;base64,AAAA",
	} {
		id := string(rune('a' + i))
		inks, track, ok := s.Settled(id, cover)
		if !ok || track != id || inks != FallbackInks(cover) {
			t.Errorf("%s: %v %q %v, want its fallback at once", cover, inks, track, ok)
		}
	}
	if n := f.calls.Load(); n != 0 {
		t.Fatalf("%d downloads of covers off the CDN", n)
	}
	// And HTTPFetch itself refuses them, whatever calls it.
	fetch := HTTPFetch(srv.Client(), DeezerImage)
	if _, err := fetch(context.Background(), srv.URL+"/cover.jpg"); err == nil {
		t.Fatal("HTTPFetch fetched a LAN address")
	}
	if hits.Load() != 0 {
		t.Fatal("the LAN server was reached")
	}
	// A protocol-relative Deezer cover is fetched over https.
	s.Settled("z", "//e-cdns-images.dzcdn.net/images/cover/a/250x250.jpg")
	time.Sleep(50 * time.Millisecond)
	if f.calls.Load() != 1 {
		t.Fatal("a protocol-relative Deezer cover must be read")
	}
}

// A redirect is followed only to an address the rule allows.
func TestHTTPFetchRedirects(t *testing.T) {
	var secret atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/ok/away", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/secret", http.StatusFound)
	})
	mux.HandleFunc("/ok/near", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/ok/cover", http.StatusFound)
	})
	mux.HandleFunc("/ok/loop", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/ok/loop", http.StatusFound)
	})
	mux.HandleFunc("/ok/cover", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("cover")) })
	mux.HandleFunc("/secret", func(w http.ResponseWriter, _ *http.Request) {
		secret.Add(1)
		_, _ = w.Write([]byte("secret"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	allow := func(u string) bool { return strings.HasPrefix(u, srv.URL+"/ok/") }
	fetch := HTTPFetch(srv.Client(), allow)

	if _, err := fetch(context.Background(), srv.URL+"/ok/away"); err == nil {
		t.Fatal("a redirect off the allowed hosts was followed")
	}
	if secret.Load() != 0 {
		t.Fatal("the redirect target was requested")
	}
	if _, err := fetch(context.Background(), srv.URL+"/ok/loop"); err == nil {
		t.Fatal("a redirect loop must fail")
	}
	b, err := fetch(context.Background(), srv.URL+"/ok/near")
	if err != nil || string(b) != "cover" {
		t.Fatalf("an allowed redirect: %q %v", b, err)
	}
}

// One download at a time: a newer cover cancels the older one, which leaves
// nothing in the cache.
func TestSamplerCancelsTheOlderDownload(t *testing.T) {
	started := make(chan string, 4)
	cancelled := make(chan string, 4)
	body := pngCover(t, color.RGBA{255, 90, 54, 255})
	fetch := func(ctx context.Context, url string) ([]byte, error) {
		started <- url
		if strings.Contains(url, "slow") {
			<-ctx.Done()
			cancelled <- url
			return nil, ctx.Err()
		}
		return body, nil
	}
	changed := make(chan struct{}, 8)
	s := NewSampler(fetch, func() { changed <- struct{}{} })
	s.wait = time.Hour
	slow := "https://e-cdns-images.dzcdn.net/images/cover/slow/500x500.jpg"
	fast := "https://e-cdns-images.dzcdn.net/images/cover/fast/500x500.jpg"
	s.Settled("1", slow)
	<-started
	s.Settled("2", fast)
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("the older download was not cancelled")
	}
	waitFor(t, changed)
	if inks, id, _ := s.Settled("2", fast); id != "2" || inks[0] != "#ff5a36" {
		t.Fatalf("newer cover: %v %q", inks, id)
	}
	s.mu.Lock()
	_, cached := s.cache[slow]
	s.mu.Unlock()
	if cached {
		t.Fatal("a cancelled download must not be remembered")
	}
}

func TestInksOfBytesRefusesHugeImages(t *testing.T) {
	encode := func(img image.Image) []byte {
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	if _, err := InksOfBytes(encode(image.NewGray(image.Rect(0, 0, maxCoverSide+1, 1)))); err == nil {
		t.Fatal("wider than the cap must be refused")
	}
	if _, err := InksOfBytes(encode(image.NewNRGBA64(image.Rect(0, 0, maxCoverSide16+1, 1)))); err == nil {
		t.Fatal("a 16-bit image wider than its cap must be refused")
	}
	small := image.NewNRGBA64(image.Rect(0, 0, 40, 40))
	for i := range small.Pix {
		small.Pix[i] = 0xff
	}
	if _, err := InksOfBytes(encode(small)); err != nil {
		t.Fatalf("a small 16-bit cover: %v", err)
	}
}

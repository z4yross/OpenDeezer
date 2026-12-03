package ambient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/jpeg" // covers are JPEG
	_ "image/png"  // some podcast artwork is PNG
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// SampleSize is the side of the downscale the inks are read from, like
	// the UI's canvas.
	SampleSize = 32
	// WaitTimeout is how long a new cover may take before its track settles
	// for a fallback palette (WAIT_MS in the UI).
	WaitTimeout = 1500 * time.Millisecond
	// cacheLimit bounds the remembered covers (CACHE_LIMIT in the UI).
	cacheLimit = 400
	// fetchTimeout bounds one cover download.
	fetchTimeout = 10 * time.Second
	// maxCoverBytes and maxCoverSide refuse what is not a cover.
	maxCoverBytes = 8 << 20
	maxCoverSide  = 4096
)

// Fetch downloads the bytes at url.
type Fetch func(ctx context.Context, url string) ([]byte, error)

// HTTPFetch is a Fetch over client (http.DefaultClient when nil).
func HTTPFetch(client *http.Client) Fetch {
	if client == nil {
		client = &http.Client{Timeout: fetchTimeout}
	}
	return func(ctx context.Context, url string) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("cover answered %s", resp.Status)
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, maxCoverBytes+1))
		if err != nil {
			return nil, err
		}
		if len(b) > maxCoverBytes {
			return nil, errors.New("cover too large")
		}
		return b, nil
	}
}

// IsArtworkURL mirrors isArtworkUrl in the UI: an absolute http(s) URL, a
// protocol-relative one or a data: URL.
func IsArtworkURL(cover string) bool {
	lower := strings.ToLower(cover)
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(cover, "//") || strings.HasPrefix(cover, "data:")
}

// InksOfImage reads the inks of a decoded cover: a SampleSize square
// downscale (box filter), then PickInks.
func InksOfImage(img image.Image) (Inks, bool) {
	return PickInks(downscale(img, SampleSize))
}

// InksOfBytes decodes a JPEG or PNG cover and reads its inks.
func InksOfBytes(b []byte) (Inks, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return Inks{}, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxCoverSide || cfg.Height > maxCoverSide {
		return Inks{}, errors.New("cover has an unexpected size")
	}
	img, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return Inks{}, err
	}
	inks, ok := InksOfImage(img)
	if !ok {
		return Inks{}, errors.New("cover has no opaque pixel")
	}
	return inks, nil
}

// downscale averages img into a size x size RGBA buffer (straight alpha).
func downscale(img image.Image, size int) []byte {
	b := img.Bounds()
	src := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(src, src.Bounds(), img, b.Min, draw.Src)
	w, h := b.Dx(), b.Dy()
	out := make([]byte, size*size*4)
	for ty := 0; ty < size; ty++ {
		y0, y1 := ty*h/size, (ty+1)*h/size
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for tx := 0; tx < size; tx++ {
			x0, x1 := tx*w/size, (tx+1)*w/size
			if x1 <= x0 {
				x1 = x0 + 1
			}
			var r, g, bl, a, n uint64
			for y := y0; y < y1 && y < h; y++ {
				row := src.Pix[y*src.Stride:]
				for x := x0; x < x1 && x < w; x++ {
					p := row[x*4 : x*4+4]
					r += uint64(p[0])
					g += uint64(p[1])
					bl += uint64(p[2])
					a += uint64(p[3])
					n++
				}
			}
			if n == 0 {
				continue
			}
			o := (ty*size + tx) * 4
			out[o] = byte((r + n/2) / n)
			out[o+1] = byte((g + n/2) / n)
			out[o+2] = byte((bl + n/2) / n)
			out[o+3] = byte((a + n/2) / n)
		}
	}
	return out
}

// Sampler keeps the inks of the playing track the way the UI's
// useSettledInks does: on a track change the previous inks stay until the new
// cover has been read, or for WaitTimeout, after which the track settles for
// a fallback palette. Covers are fetched once and remembered.
type Sampler struct {
	fetch    Fetch
	onChange func()
	now      func() time.Time
	wait     time.Duration

	mu      sync.Mutex
	cache   map[string]Inks
	order   []string // insertion order of cache, oldest first
	pending map[string]bool

	shownKey   string
	shownTrack string
	shown      Inks
	hasShown   bool

	waitingKey   string
	waitingSince time.Time
}

// NewSampler returns a Sampler that downloads covers with fetch and calls
// onChange (from another goroutine) when what Settled answers may have
// changed: a cover was read, or a wait ran out.
func NewSampler(fetch Fetch, onChange func()) *Sampler {
	if onChange == nil {
		onChange = func() {}
	}
	return &Sampler{
		fetch: fetch, onChange: onChange, now: time.Now, wait: WaitTimeout,
		cache: map[string]Inks{}, pending: map[string]bool{},
	}
}

// Settled returns the inks to show for the track trackID with cover cover,
// and the id of the track they belong to. While a new cover is being read it
// returns the previous track's inks and id; ok is false when there is nothing
// to show yet (the first track, its cover still loading).
func (s *Sampler) Settled(trackID, cover string) (inks Inks, settledTrack string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := trackID + "\x00" + cover
	if s.hasShown && key == s.shownKey {
		return s.shown, s.shownTrack, true
	}
	if ready, known := s.inksNowLocked(trackID, cover); known {
		s.showLocked(key, trackID, ready)
		return ready, trackID, true
	}
	now := s.now()
	if s.waitingKey != key {
		s.waitingKey, s.waitingSince = key, now
		s.startFetchLocked(cover)
		time.AfterFunc(s.wait, s.onChange)
	} else if now.Sub(s.waitingSince) >= s.wait {
		// Too slow: settle now. The sample still lands in the cache.
		fb := FallbackInks(cover)
		s.showLocked(key, trackID, fb)
		return fb, trackID, true
	}
	return s.shown, s.shownTrack, s.hasShown
}

func (s *Sampler) showLocked(key, trackID string, inks Inks) {
	s.shownKey, s.shownTrack, s.shown, s.hasShown = key, trackID, inks, true
	s.waitingKey = ""
}

// inksNowLocked: inks known without waiting (inksNow in the UI). A track
// without a cover gets its fallback at once: the engine has the full track,
// so the cover is not about to arrive.
func (s *Sampler) inksNowLocked(trackID, cover string) (Inks, bool) {
	switch {
	case trackID == "":
		return IdleInks, true
	case cover == "" || !IsArtworkURL(cover):
		return FallbackInks(trackID), true
	}
	inks, ok := s.cache[cover]
	return inks, ok
}

func (s *Sampler) startFetchLocked(cover string) {
	if s.pending[cover] {
		return
	}
	s.pending[cover] = true
	go func() {
		inks := s.sample(cover)
		s.mu.Lock()
		delete(s.pending, cover)
		if _, ok := s.cache[cover]; !ok {
			if len(s.order) >= cacheLimit {
				delete(s.cache, s.order[0])
				s.order = s.order[1:]
			}
			s.cache[cover] = inks
			s.order = append(s.order, cover)
		}
		s.mu.Unlock()
		s.onChange()
	}()
}

// sample reads one cover; any failure gives the cover's fallback palette,
// like the UI does for a load error or a tainted canvas.
func (s *Sampler) sample(cover string) Inks {
	url := cover
	if strings.HasPrefix(url, "//") {
		url = "https:" + url
	}
	if strings.HasPrefix(url, "data:") || s.fetch == nil {
		return FallbackInks(cover)
	}
	ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancel()
	b, err := s.fetch(ctx, url)
	if err != nil {
		return FallbackInks(cover)
	}
	inks, err := InksOfBytes(b)
	if err != nil {
		return FallbackInks(cover)
	}
	return inks
}

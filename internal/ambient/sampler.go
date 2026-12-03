package ambient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg" // covers are JPEG
	_ "image/png"  // some covers are PNG
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/blocklist"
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
	// maxCoverBytes and maxCoverSide refuse what is not a cover. Deezer's
	// covers are at most 1900 px; a 16-bit image (8 bytes a pixel once
	// decoded) gets half the side.
	maxCoverBytes  = 8 << 20
	maxCoverSide   = 2048
	maxCoverSide16 = 1024
	// maxRedirects bounds the redirects of one cover download.
	maxRedirects = 3
)

// Fetch downloads the bytes at url.
type Fetch func(ctx context.Context, url string) ([]byte, error)

// Allow reports whether the engine may download the cover at url.
type Allow func(url string) bool

// DeezerImage allows https URLs on Deezer's image hosts only (*.dzcdn.net,
// *.deezer.com, no port, no user info: blocklist.CleanImage). The cover URL
// of the playing track can come from a client (a joined device, a token
// starting a queue), so nothing else is ever fetched: not the LAN, not the
// router, not plain http.
func DeezerImage(url string) bool { return blocklist.CleanImage(url) != "" }

var errNotAllowed = errors.New("cover address not allowed")

// HTTPFetch is a Fetch over a copy of client (a fresh one when nil) that
// only requests URLs allow accepts, redirects included.
func HTTPFetch(client *http.Client, allow Allow) Fetch {
	c := &http.Client{Timeout: fetchTimeout}
	if client != nil {
		copied := *client
		c = &copied
	}
	if allow == nil {
		allow = DeezerImage
	}
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return errors.New("too many redirects")
		}
		if !allow(req.URL.String()) {
			return errNotAllowed
		}
		return nil
	}
	return func(ctx context.Context, url string) ([]byte, error) {
		if !allow(url) {
			return nil, errNotAllowed
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		resp, err := c.Do(req)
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

// fetchURL is the URL a cover is downloaded from: a protocol-relative one
// gets https.
func fetchURL(cover string) string {
	if strings.HasPrefix(cover, "//") {
		return "https:" + cover
	}
	return cover
}

// InksOfImage reads the inks of a decoded cover: a SampleSize square
// downscale (box filter), then PickInks.
func InksOfImage(img image.Image) (Inks, bool) {
	return PickInks(downscale(img, SampleSize))
}

func is16Bit(m color.Model) bool {
	return m == color.RGBA64Model || m == color.NRGBA64Model || m == color.Gray16Model
}

// InksOfBytes decodes a JPEG or PNG cover and reads its inks.
func InksOfBytes(b []byte) (Inks, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return Inks{}, err
	}
	side := maxCoverSide
	if is16Bit(cfg.ColorModel) {
		side = maxCoverSide16
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > side || cfg.Height > side {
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

// downscale averages img into a size x size RGBA buffer (straight alpha),
// reading the decoded image in place.
func downscale(img image.Image, size int) []byte {
	b := img.Bounds()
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
				for x := x0; x < x1 && x < w; x++ {
					p := color.NRGBAModel.Convert(img.At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA)
					r += uint64(p.R)
					g += uint64(p.G)
					bl += uint64(p.B)
					a += uint64(p.A)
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
// a fallback palette. Covers are fetched once and remembered, one at a time:
// a newer cover cancels the download of an older one.
type Sampler struct {
	fetch    Fetch
	allow    Allow
	onChange func()
	now      func() time.Time
	wait     time.Duration

	mu    sync.Mutex
	cache map[string]Inks
	order []string // insertion order of cache, oldest first

	// The one download under way: its cover and how to cancel it.
	inflight string
	cancel   context.CancelFunc

	shownKey   string
	shownTrack string
	shown      Inks
	hasShown   bool

	waitingKey   string
	waitingSince time.Time
}

// NewSampler returns a Sampler that downloads covers on Deezer's image hosts
// (DeezerImage) with fetch and calls onChange (from another goroutine) when
// what Settled answers may have changed: a cover was read, or a wait ran
// out. Any other cover gets its fallback palette without a download.
func NewSampler(fetch Fetch, onChange func()) *Sampler {
	return NewSamplerAllowing(fetch, DeezerImage, onChange)
}

// NewSamplerAllowing is NewSampler with another rule for which covers may be
// downloaded (tests serve covers from a local server).
func NewSamplerAllowing(fetch Fetch, allow Allow, onChange func()) *Sampler {
	if onChange == nil {
		onChange = func() {}
	}
	if allow == nil {
		allow = DeezerImage
	}
	return &Sampler{
		fetch: fetch, allow: allow, onChange: onChange, now: time.Now, wait: WaitTimeout,
		cache: map[string]Inks{},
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
// so the cover is not about to arrive. So does a cover the engine may not
// download, like a cover the UI cannot read.
func (s *Sampler) inksNowLocked(trackID, cover string) (Inks, bool) {
	switch {
	case trackID == "":
		return IdleInks, true
	case cover == "" || !IsArtworkURL(cover):
		return FallbackInks(trackID), true
	case s.fetch == nil || !s.allow(fetchURL(cover)):
		return FallbackInks(cover), true
	}
	inks, ok := s.cache[cover]
	return inks, ok
}

// startFetchLocked downloads cover, cancelling the download of any other
// cover first: only the cover of the playing track is worth reading.
func (s *Sampler) startFetchLocked(cover string) {
	if s.inflight == cover {
		return
	}
	if s.cancel != nil {
		s.cancel()
	}
	ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	s.inflight, s.cancel = cover, cancel
	go func() {
		inks, done := s.sample(ctx, cover)
		cancel()
		s.mu.Lock()
		if s.inflight == cover {
			s.inflight, s.cancel = "", nil
		}
		if _, known := s.cache[cover]; done && !known {
			if len(s.order) >= cacheLimit {
				delete(s.cache, s.order[0])
				s.order = s.order[1:]
			}
			s.cache[cover] = inks
			s.order = append(s.order, cover)
		}
		s.mu.Unlock()
		if done {
			s.onChange()
		}
	}()
}

// sample reads one cover; any failure gives the cover's fallback palette,
// like the UI does for a load error or a tainted canvas. done is false when
// the download was cancelled for a newer cover: nothing is learnt then.
func (s *Sampler) sample(ctx context.Context, cover string) (inks Inks, done bool) {
	b, err := s.fetch(ctx, fetchURL(cover))
	if errors.Is(ctx.Err(), context.Canceled) {
		return Inks{}, false
	}
	if err != nil {
		return FallbackInks(cover), true
	}
	inks, err = InksOfBytes(b)
	if err != nil {
		return FallbackInks(cover), true
	}
	return inks, true
}

package ambient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestParityWithWebUI: the Go port answers what pickInks and fallbackInks of
// the web UI answer (testdata/genparity.ts wrote the expectations).
func TestParityWithWebUI(t *testing.T) {
	raw, err := os.ReadFile("testdata/parity.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Cases []struct {
			Pixels string    `json:"pixels"`
			Inks   *[]string `json:"inks"`
		} `json:"cases"`
		Fallbacks []struct {
			Key  string   `json:"key"`
			Inks []string `json:"inks"`
		} `json:"fallbacks"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) < 50 {
		t.Fatalf("only %d cases", len(doc.Cases))
	}
	for i, c := range doc.Cases {
		px, err := base64.StdEncoding.DecodeString(c.Pixels)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := PickInks(px)
		if c.Inks == nil {
			if ok {
				t.Errorf("case %d: got %v, the UI finds no inks", i, got)
			}
			continue
		}
		want := *c.Inks
		if !ok || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
			t.Errorf("case %d: got %v, the UI picks %v", i, got, want)
		}
	}
	for _, f := range doc.Fallbacks {
		got := FallbackInks(f.Key)
		if got[0] != f.Inks[0] || got[1] != f.Inks[1] || got[2] != f.Inks[2] {
			t.Errorf("fallback %q: got %v, the UI picks %v", f.Key, got, f.Inks)
		}
	}
}

func flat(areas ...[4]int) []byte {
	var out []byte
	for _, a := range areas {
		for i := 0; i < a[3]; i++ {
			out = append(out, byte(a[0]), byte(a[1]), byte(a[2]), 255)
		}
	}
	return out
}

func TestPickInksThreeAreas(t *testing.T) {
	got, ok := PickInks(flat([4]int{61, 57, 224, 300}, [4]int{255, 90, 54, 500}, [4]int{255, 179, 71, 224}))
	want := Inks{"#ff5a36", "#3d39e0", "#ffb347"}
	if !ok || got != want {
		t.Fatalf("got %v, want %v", got, want)
	}
	if _, ok := PickInks(nil); ok {
		t.Fatal("no pixels must give no inks")
	}
}

func pngCover(t *testing.T, c color.Color) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 100, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 100; x++ {
			if x < 60 {
				img.Set(x, y, c)
			} else {
				img.Set(x, y, color.RGBA{61, 57, 224, 255})
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestInksOfBytes(t *testing.T) {
	inks, err := InksOfBytes(pngCover(t, color.RGBA{255, 90, 54, 255}))
	if err != nil {
		t.Fatal(err)
	}
	if inks[0] != "#ff5a36" || inks[1] != "#3d39e0" {
		t.Fatalf("got %v", inks)
	}
	if _, err := InksOfBytes([]byte("not an image")); err == nil {
		t.Fatal("garbage must fail")
	}
}

type fakeFetch struct {
	mu    sync.Mutex
	gate  chan struct{}
	body  []byte
	err   error
	calls atomic.Int32
}

func (f *fakeFetch) fetch(ctx context.Context, _ string) ([]byte, error) {
	f.calls.Add(1)
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.body, f.err
}

func waitFor(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("no change notification")
	}
}

func TestSamplerKeepsPreviousInksUntilTheCoverIsRead(t *testing.T) {
	f := &fakeFetch{gate: make(chan struct{}), body: pngCover(t, color.RGBA{255, 90, 54, 255})}
	changed := make(chan struct{}, 8)
	s := NewSampler(f.fetch, func() { changed <- struct{}{} })
	s.wait = time.Hour

	// Idle first.
	if inks, id, ok := s.Settled("", ""); !ok || inks != IdleInks || id != "" {
		t.Fatalf("idle: %v %q %v", inks, id, ok)
	}
	// A new track: the idle inks stay while the cover loads.
	inks, id, ok := s.Settled("101", "https://e-cdns-images.dzcdn.net/images/cover/a.jpg")
	if !ok || inks != IdleInks || id != "" {
		t.Fatalf("loading: %v %q %v", inks, id, ok)
	}
	close(f.gate)
	waitFor(t, changed)
	inks, id, ok = s.Settled("101", "https://e-cdns-images.dzcdn.net/images/cover/a.jpg")
	if !ok || id != "101" || inks[0] != "#ff5a36" {
		t.Fatalf("read: %v %q %v", inks, id, ok)
	}
	// Remembered: the same cover again is not fetched again.
	s.Settled("102", "")
	s.Settled("101", "https://e-cdns-images.dzcdn.net/images/cover/a.jpg")
	if n := f.calls.Load(); n != 1 {
		t.Fatalf("fetched %d times", n)
	}
}

func TestSamplerFallsBackWhenTheCoverIsSlowOrBroken(t *testing.T) {
	f := &fakeFetch{gate: make(chan struct{})}
	s := NewSampler(f.fetch, nil)
	clock := time.Unix(1000, 0)
	s.now = func() time.Time { return clock }

	if _, _, ok := s.Settled("101", "https://e-cdns-images.dzcdn.net/images/cover/slow.jpg"); ok {
		t.Fatal("nothing to show before the first cover")
	}
	clock = clock.Add(WaitTimeout)
	inks, id, ok := s.Settled("101", "https://e-cdns-images.dzcdn.net/images/cover/slow.jpg")
	if !ok || id != "101" || inks != FallbackInks("https://e-cdns-images.dzcdn.net/images/cover/slow.jpg") {
		t.Fatalf("slow: %v %q %v", inks, id, ok)
	}
	close(f.gate)

	f2 := &fakeFetch{err: errors.New("404")}
	changed := make(chan struct{}, 8)
	s2 := NewSampler(f2.fetch, func() { changed <- struct{}{} })
	s2.wait = time.Hour
	s2.Settled("7", "https://e-cdns-images.dzcdn.net/images/cover/missing.jpg")
	waitFor(t, changed)
	if inks, _, _ := s2.Settled("7", "https://e-cdns-images.dzcdn.net/images/cover/missing.jpg"); inks != FallbackInks("https://e-cdns-images.dzcdn.net/images/cover/missing.jpg") {
		t.Fatalf("broken: %v", inks)
	}
	// A track without a usable cover gets the fallback of its id at once.
	if inks, id, _ := s2.Settled("8", "not-a-url"); inks != FallbackInks("8") || id != "8" {
		t.Fatalf("no cover: %v", inks)
	}
}

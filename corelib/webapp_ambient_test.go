//go:build webapp

package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/ambient"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

// TestAmbientStatus: off by default with no inks; once on, the inks of the
// playing cover, read by the engine itself; the switch persists.
func TestAmbientStatus(t *testing.T) {
	config.SetBaseDir(t.TempDir())
	t.Cleanup(func() { config.SetBaseDir("") })
	ambientMu.Lock()
	ambientLoaded = false
	ambientMu.Unlock()

	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			img.Set(x, y, color.RGBA{255, 90, 54, 255})
		}
	}
	var cover bytes.Buffer
	if err := png.Encode(&cover, img); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(cover.Bytes())
	}))
	defer srv.Close()

	changed := make(chan struct{}, 8)
	prev := ambientSampler
	// The test server is not Deezer's image CDN: let it through here only.
	local := func(u string) bool { return strings.HasPrefix(u, srv.URL+"/") }
	ambientSampler = ambient.NewSamplerAllowing(ambient.HTTPFetch(srv.Client(), local), local, func() { changed <- struct{}{} })
	t.Cleanup(func() { ambientSampler = prev })
	prevTrack, _ := currentTrackSnapshot()
	t.Cleanup(func() { setCurrentTrack(prevTrack) })
	setCurrentTrack(deezer.Track{ID: "3135556", Name: "Song", ArtworkURL: srv.URL + "/cover.png"})

	e := &webEngine{}
	if st := e.AmbientStatus(); st.Enabled || len(st.Inks) != 0 {
		t.Fatalf("default: %+v", st)
	}
	if err := e.SetAmbientEnabled(true); err != nil {
		t.Fatal(err)
	}
	if !config.LoadAmbientSettings().Enabled {
		t.Fatal("on not persisted")
	}
	// The first call starts reading the cover; nothing to show yet.
	if st := e.AmbientStatus(); !st.Enabled || len(st.Inks) != 0 {
		t.Fatalf("loading: %+v", st)
	}
	select {
	case <-changed:
	case <-time.After(5 * time.Second):
		t.Fatal("the cover was never read")
	}
	st := e.AmbientStatus()
	if st.TrackID != "3135556" || len(st.Inks) != 3 || st.Inks[0] != "#ff5a36" {
		t.Fatalf("read: %+v", st)
	}
	if err := e.SetAmbientEnabled(false); err != nil {
		t.Fatal(err)
	}
	if st := e.AmbientStatus(); st.Enabled || len(st.Inks) != 0 || config.LoadAmbientSettings().Enabled {
		t.Fatalf("off: %+v", st)
	}
}

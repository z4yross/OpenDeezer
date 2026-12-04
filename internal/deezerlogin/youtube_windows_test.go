//go:build windows && (amd64 || arm64)

package deezerlogin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestLiveSiteWindow opens the YouTube sign-in window on a throwaway profile
// for a few seconds and closes it, so it only runs when asked to:
//
//	OPENDEEZER_LIVE_WINDOW=1 go test -run TestLiveSiteWindow ./internal/deezerlogin
//
// Nobody signs in: the test checks that the window comes up on a profile it
// does not own, with the browser arguments of the main window, and that the
// profile is left in place when it closes.
func TestLiveSiteWindow(t *testing.T) {
	if os.Getenv("OPENDEEZER_LIVE_WINDOW") == "" {
		t.Skip("set OPENDEEZER_LIVE_WINDOW=1 to open a real window")
	}
	profile := filepath.Join(t.TempDir(), "webview")
	if err := os.MkdirAll(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	_, err := Config{
		Title: "OpenDeezer YouTube sign-in window test",
		Logf:  t.Logf,
		Site:  YouTube(profile, "--disable-features=msSmartScreenProtection"),
	}.Run(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run = %v, want the deadline (the window should have stayed open)", err)
	}
	entries, err := os.ReadDir(profile)
	if err != nil || len(entries) == 0 {
		t.Fatalf("the shared profile was removed or never used: %v %d", err, len(entries))
	}
}

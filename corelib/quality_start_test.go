package main

import (
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

func TestStartQuality(t *testing.T) {
	config.SetBaseDir(t.TempDir())
	t.Cleanup(func() { config.SetBaseDir("") })

	if got := startQuality(deezer.Account{CanHQ: true, CanHiFi: true}); got != deezer.QualityLossless {
		t.Fatalf("hifi account, nothing saved: got %d, want lossless", got)
	}
	if got := startQuality(deezer.Account{CanHQ: true}); got != deezer.QualityHigh {
		t.Fatalf("premium account, nothing saved: got %d, want high", got)
	}
	if got := startQuality(deezer.Account{}); got != deezer.QualityNormal {
		t.Fatalf("free account: got %d, want normal", got)
	}
	if err := config.SaveQuality(deezer.QualityHigh); err != nil {
		t.Fatal(err)
	}
	if got := startQuality(deezer.Account{CanHQ: true, CanHiFi: true}); got != deezer.QualityHigh {
		t.Fatalf("saved preference must win: got %d", got)
	}
}

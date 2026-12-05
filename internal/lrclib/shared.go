package lrclib

import (
	"path/filepath"
	"sync"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
)

var (
	sharedOnce sync.Once
	shared     *Client
)

// Shared returns the process-wide client, caching in <config dir>/lyricscache.
func Shared() *Client {
	sharedOnce.Do(func() {
		dir := ""
		if base, err := config.Dir(); err == nil {
			dir = filepath.Join(base, "lyricscache")
		}
		shared = New(dir)
	})
	return shared
}

// IfEnabled returns Shared() while the LRCLIB fallback is on in the settings
// (lyrics-lrclib.txt, on by default), nil otherwise: Resolve then answers
// with Deezer alone.
func IfEnabled() *Client {
	if !config.LoadLyricsFallback() {
		return nil
	}
	return Shared()
}

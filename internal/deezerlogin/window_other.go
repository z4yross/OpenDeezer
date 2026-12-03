//go:build !windows || !(amd64 || arm64)

package deezerlogin

import "context"

// Supported reports whether this build can show the sign-in window.
func Supported() bool { return false }

// Run is not available here.
func (c Config) Run(context.Context) (string, error) { return "", ErrUnsupported }

// MainWindow is not available here.
func MainWindow() uintptr { return 0 }

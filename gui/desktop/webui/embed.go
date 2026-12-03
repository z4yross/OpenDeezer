//go:build desktop

// Package webui holds the built web UI for the desktop app.
//
// The bundle is not checked in: gui/desktop/build.ps1 builds gui/web and
// copies gui/web/dist to the dist directory next to this file (go:embed cannot
// reach outside its own package directory). Without it the build stops with
// "pattern all:dist: no matching files found". Only the desktop build compiles
// this package, so every other build works without a bundle.
package webui

import (
	"embed"
	"errors"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// FS returns the bundle rooted at its index.html.
func FS() (fs.FS, error) {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		return nil, err
	}
	if _, err := fs.Stat(sub, "index.html"); err != nil {
		return nil, errors.New("the embedded web UI has no index.html: rebuild with gui/desktop/build.ps1")
	}
	return sub, nil
}

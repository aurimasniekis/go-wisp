//go:build embedui

// Package ui is the console's web UI: a React app in this directory, built by Vite into dist/ and embedded into the
// binary with the embedui build tag.
package ui

import (
	"embed"
	"io/fs"
)

// The production build of the web UI (`make ui`), embedded with -tags embedui.
//
//go:embed all:dist
var dist embed.FS

// Dist returns the built web UI rooted at its index.html, and true.
func Dist() (fs.FS, bool) {
	sub, err := fs.Sub(dist, "dist")
	return sub, err == nil
}

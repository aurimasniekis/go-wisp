//go:build !embedui

// Package ui is the console's web UI: a React app in this directory, built by Vite into dist/ and embedded into the
// binary with the embedui build tag.
package ui

import "io/fs"

// Dist reports false: this binary was built without -tags embedui and serves no web UI.
func Dist() (fs.FS, bool) { return nil, false }

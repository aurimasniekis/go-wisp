//go:build !unix

package worker

import "io/fs"

// owned is true where file ownership is not checked.
func owned(fs.FileInfo) bool { return true }

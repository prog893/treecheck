//go:build darwin

package main

import (
	"os"
	"syscall"
)

// fileKey is the filesystem identity of a checked file. Two spellings that
// name one file share a key, so create mode cannot publish two sidecars for it.
func hardLinked(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Nlink > 1
}

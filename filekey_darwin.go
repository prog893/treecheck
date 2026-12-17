//go:build darwin

package main

import (
	"fmt"
	"os"
	"syscall"
)

// fileKey is the filesystem identity of a checked file. Two spellings that
// name one file share a key, so create mode cannot publish two sidecars for it.
func fileKey(fi os.FileInfo) string {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fi.Name()
	}
	return fmt.Sprintf("%d:%d", st.Dev, st.Ino)
}

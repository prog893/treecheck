//go:build linux

package main

import (
	"fmt"
	"os"
	"syscall"
)

func fileKey(fi os.FileInfo) string {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fi.Name()
	}
	return fmt.Sprintf("%d:%d", st.Dev, st.Ino)
}

func hardLinked(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Nlink > 1
}

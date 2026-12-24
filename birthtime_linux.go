//go:build linux

package main

import (
	"os"
	"syscall"
	"time"
)

// Linux has no portable creation time in FileInfo. Ctim is the inode change
// time, which is labelled as such rather than being passed off as a birth time.
func fileBirth(fi os.FileInfo) (time.Time, string) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return time.Unix(st.Ctim.Sec, st.Ctim.Nsec), "inode changed"
	}
	return time.Time{}, "inode changed"
}

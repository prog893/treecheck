//go:build linux

package main

import (
	"os"
	"syscall"
	"time"
)

// Linux has no portable creation time in FileInfo. Ctim is the inode change
// time, labelled ctime rather than being passed off as a creation time.
func fileBirth(fi os.FileInfo) (time.Time, string) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return time.Unix(st.Ctim.Sec, st.Ctim.Nsec), "ctime"
	}
	return time.Time{}, "ctime"
}

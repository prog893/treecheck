//go:build darwin

package main

import (
	"os"
	"syscall"
	"time"
)

// fileBirth is the filesystem's creation time. Darwin stores it in the stat
// record, so the review can show it beside the modification time rather than a
// permission mode nobody reading a hash mismatch asked for.
func fileBirth(fi os.FileInfo) (time.Time, string) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return time.Unix(st.Birthtimespec.Sec, st.Birthtimespec.Nsec), "created"
	}
	return time.Time{}, "created"
}

//go:build linux

package main

import (
	"os"
	"syscall"
	"unsafe"
)

func openChild(dir *os.File, name, full string) (*os.File, error) {
	fd, _, errno := syscall.Syscall6(syscall.SYS_OPENAT, dir.Fd(),
		uintptr(unsafe.Pointer(syscall.StringBytePtr(name))),
		uintptr(syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY), 0, 0, 0)
	if errno != 0 {
		return nil, errno
	}
	return os.NewFile(fd, full), nil
}

func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
}

func openSidecarForRead(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

// openSidecarForWrite opens a sidecar, or with fresh set creates one that must
// not exist yet.
func openSidecarForWrite(path string, fresh bool) (*os.File, error) {
	flags := os.O_RDWR | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
	if fresh {
		flags |= os.O_CREATE | os.O_EXCL
	}
	return os.OpenFile(path, flags, 0o644)
}

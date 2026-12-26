package main

import (
	"context"
	"os"
	"syscall"
	"unsafe"
)

// rawMode puts the terminal into non-canonical, non-echoing mode so a keypress
// arrives immediately instead of on the next newline, and returns a restore
// function. ISIG is deliberately left on, so Ctrl-C still raises SIGINT and the
// interrupt path stays exactly as it is for a non-interactive run.
func rawMode(f *os.File) (func(), bool) { return rawModeTimed(f, 0) }

// rawModeTimed is rawMode with a read timeout, expressed the way a terminal
// expresses one: VMIN=0 with VTIME in tenths of a second, so a read returns
// empty once the time is up.
//
// This is the only portable way to bound a read on a terminal.
// os.File.SetReadDeadline does not work here: /dev/tty is not registered with
// Go's poller, so it fails outright with "file type does not support deadline"
// and any code that treats that as fatal never performs the read at all.
//
// deciseconds of 0 means block until a byte arrives, which is what the key
// watcher wants.
func rawModeTimed(f *os.File, deciseconds uint8) (func(), bool) {
	var old syscall.Termios
	if err := ioctlTermios(f.Fd(), ioctlGetTermios, &old); err != nil {
		return func() {}, false
	}
	raw := old
	raw.Lflag &^= syscall.ICANON | syscall.ECHO
	if deciseconds > 0 {
		raw.Cc[syscall.VMIN] = 0
		raw.Cc[syscall.VTIME] = deciseconds
	} else {
		raw.Cc[syscall.VMIN] = 1
		raw.Cc[syscall.VTIME] = 0
	}
	if err := ioctlTermios(f.Fd(), ioctlSetTermios, &raw); err != nil {
		return func() {}, false
	}
	restored := false
	return func() {
		if restored {
			return
		}
		restored = true
		_ = ioctlTermios(f.Fd(), ioctlSetTermios, &old)
	}, true
}

func ioctlTermios(fd uintptr, req uintptr, t *syscall.Termios) error {
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(unsafe.Pointer(t)))
	if e != 0 {
		return e
	}
	return nil
}

// watchKeys reads the controlling terminal directly rather than stdin, which
// may be a pipe. It never touches the hashing path: a key can change the view,
// pause the work, move the selection or ask to quit, and nothing else.
//
// One reader at a time. The terminal is a single shared resource, and two
// blocked readers means whichever got there first takes the keystroke.
func watchKeys(ctx context.Context, d *Display, quit func(), done chan<- struct{}) {
	defer close(done)

	tty, err := os.OpenFile("/dev/tty", os.O_RDONLY, 0)
	if err != nil {
		return
	}
	defer tty.Close()

	// A timed read, not a blocking one. Closing a descriptor does not
	// interrupt a read already blocked on it, so a watcher parked in a
	// blocking read cannot be shut down at all: waiting for it deadlocks, and
	// not waiting for it leaves a second reader on the terminal that steals
	// the next keystroke from whoever owns the screen. VTIME makes the read
	// return empty every tenth of a second, which is often enough to notice
	// cancellation and rare enough to cost nothing.
	restore, ok := rawModeTimed(tty, 1)
	if !ok {
		return
	}
	defer restore()

	buf := make([]byte, 64)
	var pending []byte
	fd := int(tty.Fd())
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		// syscall.Read, not tty.Read.
		//
		// os.File.Read turns a zero-byte read into io.EOF, and under VTIME
		// every timeout IS a zero-byte read. Treating that as an error made
		// the watcher exit a tenth of a second into the run, restoring the
		// terminal to cooked mode on its way out: keystrokes were echoed,
		// arrow keys appeared as ^[[A, and nothing responded for the rest of
		// the run. The raw call reports a timeout as n=0 with no error, which
		// is what it is.
		n, err := syscall.Read(fd, buf)
		if err == syscall.EINTR {
			continue
		}
		if err != nil || n < 0 {
			return
		}
		if n == 0 {
			continue
		}
		var keys []key
		keys, pending = decodeKeys(append(pending, buf[:n]...))
		for _, k := range keys {
			if watchKey(d, k, quit) {
				return
			}
		}
	}
}

// watchKey applies one key during a scan, and reports whether the watcher
// should stop.
func watchKey(d *Display, k key, quit func()) bool {
	switch k {
	case keyQuit:
		// Quit means quit, at any point. Stopping a scan to look at its
		// partial results is what letting it finish is for; a key labelled
		// quit that instead moves to another screen is not one.
		quit()
		return true
	case keyPause:
		d.TogglePause()
	case keyBand:
		d.ToggleExpanded()
	case keyFocus:
		d.CycleFocus()
	case keyView:
		d.ToggleView()
	case keyLeft:
		d.TreeLeft()
	case keyRight:
		d.TreeRight()
	case keyUp:
		d.Scroll(-1)
	case keyDown:
		d.Scroll(1)
	case keyPageUp:
		d.Scroll(-d.pageSize())
	case keyPageDown:
		d.Scroll(d.pageSize())
	case keyHome:
		d.ScrollHome()
	case keyEnd:
		d.ScrollEnd()
	}
	return false
}

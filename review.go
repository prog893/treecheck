package main

import (
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Failure is one problem, kept in full for the review screen. The printed recap
// caps how many paths it names; this does not, because the whole point of the
// screen is to go through them.
type Failure struct {
	Path               string
	CheckPath          string
	CheckedDiffers     bool
	Token              string
	Outcome            Outcome
	Detail             []string
	Err                error
	Recorded, Computed string
	Size               int64
}

// forensics is what the review screen can tell you about a failure beyond the
// fact that it failed. Gathered when a row is selected rather than during the
// run, so a scan pays nothing for it.
type forensics struct {
	fileOK     bool
	fileSize   int64
	fileMode   os.FileMode
	fileMod    time.Time
	fileBirth  time.Time
	birthLabel string
	sideOK     bool
	sideSize   int64
	sideMod    time.Time
	sideBody   string
	sideErr    error
	fileErr    error
	assessment []string
}

func gather(f Failure) forensics {
	var fo forensics
	target := f.CheckPath
	if target == "" {
		target = f.Path
	}
	side := target + hashExt

	if fi, err := os.Lstat(target); err == nil {
		fo.fileOK = true
		fo.fileSize, fo.fileMode, fo.fileMod = fi.Size(), fi.Mode(), fi.ModTime()
		fo.fileBirth, fo.birthLabel = fileBirth(fi)
	} else {
		fo.fileErr = err
	}
	if fi, err := os.Lstat(side); err == nil {
		fo.sideOK = true
		fo.sideSize, fo.sideMod = fi.Size(), fi.ModTime()
		// Bounded like every other read of a sidecar. The size is already
		// known here, so an oversized one is simply not read.
		if fi.Size() > maxSidecarBytes {
			fo.sideErr = errSidecarTooBig
		} else if body, rerr := readSidecar(side); rerr == nil {
			fo.sideBody = body
		} else {
			fo.sideErr = rerr
		}
	} else {
		fo.sideErr = err
	}

	fo.assessment = assess(f, fo)
	return fo
}

// assess is the reason this screen exists. A mismatch alone does not say
// whether the data rotted or somebody edited the file, and those call for
// opposite responses: restore from backup, or re-create the sidecar.
//
// The timestamps separate them. A file whose contents changed *and* whose mtime
// moved past the sidecar was rewritten, which is what an edit, a re-encode or a
// re-export looks like. A file whose contents changed while its mtime did not
// was never rewritten by anything that updates metadata, and that is the
// signature of corruption: bad blocks, a failing controller, a bad cable.
//
// Stated as evidence and its likely reading, never as a verdict. The mtime can
// be preserved deliberately (rsync -t, a restore from archive), so this narrows
// the question rather than answering it.
func assess(f Failure, fo forensics) []string {
	switch f.Outcome {
	case OutcomeMismatch:
		if !fo.fileOK || !fo.sideOK {
			return []string{"the file or its sidecar has gone since the scan"}
		}
		// Compared with a tolerance, not for equality. Timestamps carry
		// sub-second precision, so a file written microseconds before its
		// sidecar is not "newer" in any sense a reader cares about, and
		// reporting it as "0s newer" is worse than saying nothing.
		const tol = time.Second
		gap := fo.fileMod.Sub(fo.sideMod)
		switch {
		case gap > tol:
			return []string{
				fmt.Sprintf("the file was modified %s after its sidecar was written",
					gap.Round(time.Second)),
				"consistent with an edit, a re-encode or a restore, rather than with decay",
				"if the change was intended, re-create the sidecar with -c -f",
			}
		case gap < -tol:
			return []string{
				fmt.Sprintf("the sidecar is %s newer than the file",
					(-gap).Round(time.Second)),
				"the contents changed without the file being rewritten",
				"treat as corruption unless the timestamp was preserved deliberately",
			}
		default:
			return []string{
				"the file's contents changed but its timestamp did not",
				"nothing rewrote this file through the filesystem",
				"this is what corruption looks like: restore from a known-good copy",
			}
		}
	case OutcomeIOError:
		if len(f.Detail) > 0 && strings.HasPrefix(f.Detail[0], "sidecar") {
			lines := []string{f.Detail[0]}
			if f.Err != nil {
				lines = append(lines, reason(f.Err))
			}
			lines = append(lines, "a problem with the sidecar, not a reading of the file")
			for _, l := range f.Detail[1:] {
				// The previous digest has a row of its own.
				if !strings.HasPrefix(l, previousDigest) {
					lines = append(lines, l)
				}
			}
			return lines
		}
		if fo.fileErr != nil {
			return []string{"the file could not be examined: " + reason(fo.fileErr)}
		}
		if !fo.fileOK {
			return []string{"the file is gone"}
		}
		if fo.fileMode.Perm()&0o400 == 0 {
			return []string{
				fmt.Sprintf("mode is %v, so it is not readable by this user", fo.fileMode.Perm()),
				"a permissions problem, not a data problem",
			}
		}
		if f.Err != nil {
			return []string{
				"the read failed: " + reason(f.Err),
				"readable by permission but not in fact readable: suspect the device",
			}
		}
		return []string{"the read failed for a reason this tool could not narrow down"}
	case OutcomeMissing:
		switch {
		case !fo.sideOK:
			return []string{
				"no sidecar exists for this file",
				"nothing is known to be wrong with it; create one with -c",
			}
		case fo.sideSize == 0:
			return []string{
				"the sidecar exists but is empty",
				"a write that did not complete; re-create it with -c -f",
			}
		default:
			return []string{
				"the sidecar holds something that is not a SHA-256 digest",
				fmt.Sprintf("%d bytes, refused rather than compared", fo.sideSize),
				"re-create it with -c -f once the file is known to be good",
			}
		}
	}
	return nil
}

// reason is what went wrong without the path, which the details already show
// and which is long enough to push the reason itself out of sight.
func reason(err error) string {
	if pe, ok := err.(*os.PathError); ok {
		err = pe.Err
	}
	return displayPath(err.Error())
}

// results is everything the view needs to describe a finished run.
type results struct {
	counts     *Counters
	roots      []string
	mode       string
	elapsed    int64
	status     int
	walkFailed bool
	strict     bool
	create     bool
}

// runResults keeps the live view on screen and turns it into the results view,
// then waits. The frame does not change shape: the same panes carry problems
// and evidence instead of workers and a stream, so nothing the reader was
// looking at moves at the moment they have something to act on. It returns the
// exit status of the results as they stand when the view is left.
func runResults(d *Display, res results) int {
	// Wrapped, not "defer d.Screen().Leave()": the receiver of a deferred
	// method call is evaluated when the defer is registered, which is before
	// ShowResults has created the screen. That captured nil every time.
	defer func() { d.Screen().Leave() }()
	defer d.quitOnSignal()()
	d.ShowResults(res)
	d.resultsLoop()
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.res.status
}

// resultsLoop alternates between browsing and the prompts Enter opens, so only
// one of them ever reads the terminal.
func (d *Display) resultsLoop() {
	for readKeys(d) == keyEnter {
		d.openSelectedDetails()
	}
}

// quitOnSignal makes an interrupt leave the results view the way q does. With
// the default disposition the process died where it stood, leaving the
// alternate screen up and possibly a sidecar half written.
func (d *Display) quitOnSignal() (stop func()) {
	quit := make(chan struct{})
	sigc := make(chan os.Signal, 1)
	done := make(chan struct{})
	signal.Notify(sigc, syscall.SIGINT, syscall.SIGTERM)
	d.quit = quit
	go func() {
		select {
		case <-sigc:
			close(quit)
		case <-done:
		}
	}()
	return func() {
		signal.Stop(sigc)
		close(done)
	}
}

// runReviewStandalone shows the same results view for a run that printed its
// verdicts to stdout, where no live view was ever on screen.
func runReviewStandalone(out *os.File, c *colors, jobs int, res results) {
	rows, cols := terminalSize(out)
	d := NewDisplay(NewRenderer(out), c, jobs, res.counts.Scanned, 0,
		res.roots, res.mode, true)
	d.screen = NewScreen(out, rows, cols)
	d.screen.Enter()
	defer d.screen.Leave()
	defer d.quitOnSignal()()
	d.ShowResults(res)
	d.resultsLoop()
}

// readKeys owns the terminal until quit or Enter. Enter returns ownership so
// the caller can open a modal without competing terminal readers. Timed reads
// keep resize notifications responsive.
func readKeys(d *Display) key {
	tty, err := os.OpenFile("/dev/tty", os.O_RDONLY, 0)
	if err != nil {
		return keyQuit
	}
	defer tty.Close()

	restore, ok := rawModeTimed(tty, 1)
	if !ok {
		return keyQuit
	}
	defer restore()

	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)

	fd := int(tty.Fd())
	buf := make([]byte, 64)
	var pending []byte
	for {
		select {
		case <-d.quit:
			return keyQuit
		case <-winch:
			d.repaint()
		default:
		}
		n, err := syscall.Read(fd, buf)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return keyQuit
		}
		if n == 0 {
			continue
		}
		var keys []key
		keys, pending = decodeKeys(append(pending, buf[:n]...))
		for _, k := range keys {
			switch k {
			case keyQuit:
				return keyQuit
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
			case keyBand:
				d.ToggleExpanded()
			case keyFocus:
				d.CycleFocus()
			case keyView:
				d.ToggleView()
			case keyEnter:
				return keyEnter
			case keyLeft, keyRight:
				d.ToggleFolder()
			}
		}
	}
}

type scopeAction int

const (
	scopeRescan scopeAction = iota
	scopeCreateMissing
	scopeRecreate
	scopeClose
)

func (d *Display) filesUnder(path string) []File {
	files := make([]File, 0)
	for _, f := range d.files {
		rel, err := filepath.Rel(path, f.Path)
		if err == nil && rel != ".." && !filepath.IsAbs(rel) &&
			!strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			files = append(files, f)
		}
	}
	return files
}

type key int

const (
	keyNone key = iota
	keyUp
	keyDown
	keyPageUp
	keyPageDown
	keyHome
	keyEnd
	keyQuit
	keyPause
	keyBand
	keyFocus
	keyView
	keyLeft
	keyRight
	keyEnter
)

// decodeKeys consumes every complete key in buf and returns what is left: an
// escape sequence cut short by the read boundary, which the next read
// completes.
//
// A terminal delivers bytes, not keys. Holding an arrow key puts several
// sequences in one read, and decoding only the first dropped the rest; a read
// that ends mid-sequence used to lose it entirely.
func decodeKeys(buf []byte) (keys []key, rest []byte) {
	for len(buf) > 0 {
		k, used := decodeOne(buf)
		if used == 0 {
			// Incomplete: keep it for the next read. A sequence that never
			// completes would otherwise stall every later key, so an
			// implausibly long one is discarded instead.
			if len(buf) > maxPendingKeyBytes {
				return keys, nil
			}
			return keys, buf
		}
		if k != keyNone {
			keys = append(keys, k)
		}
		buf = buf[used:]
	}
	return keys, nil
}

// maxPendingKeyBytes bounds a partial escape sequence. The longest this
// decoder recognises is four bytes.
const maxPendingKeyBytes = 16

// decodeOne decodes the key at the front of buf and reports how many bytes it
// consumed. Zero means the buffer ends mid-sequence.
func decodeOne(buf []byte) (key, int) {
	if buf[0] != 0x1b {
		return decodeByte(buf[0]), 1
	}
	if len(buf) < 2 {
		return keyNone, 0
	}
	if buf[1] != '[' {
		// Alt-modified key, or an escape this decoder has no use for.
		return keyNone, 2
	}
	if len(buf) < 3 {
		return keyNone, 0
	}
	switch buf[2] {
	case 'A':
		return keyUp, 3
	case 'B':
		return keyDown, 3
	case 'C':
		return keyRight, 3
	case 'D':
		return keyLeft, 3
	case 'H':
		return keyHome, 3
	case 'F':
		return keyEnd, 3
	case '5', '6':
		// Page keys carry a trailing tilde, which has to be consumed with
		// them or it decodes as a key of its own.
		if len(buf) < 4 {
			return keyNone, 0
		}
		if buf[2] == '5' {
			return keyPageUp, 4
		}
		return keyPageDown, 4
	}
	return keyNone, 3
}

func decodeByte(b byte) key {
	switch b {
	case '\r', '\n':
		return keyEnter
	case 'k':
		return keyUp
	case 'j':
		return keyDown
	case 'g':
		return keyHome
	case 'G':
		return keyEnd
	case 'p', 'P':
		return keyPause
	case 'v', 'V':
		return keyView
	case ' ':
		return keyBand
	case '\t':
		return keyFocus
	case 'q', 'Q', 3, 4:
		return keyQuit
	}
	return keyNone
}

// decodeKey is decodeKeys for a buffer known to hold one key, and reports
// keyNone for anything incomplete.
//
// A bare ESC is deliberately not quit: it is the first byte of every arrow
// key, and a short read would otherwise end the session on an arrow press.
func decodeKey(b []byte) key {
	keys, _ := decodeKeys(b)
	if len(keys) == 0 {
		return keyNone
	}
	return keys[0]
}

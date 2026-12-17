package main

import (
	"os"
	"strings"
	"syscall"
)

// modalRows composes a centered modal as a frame of exactly rows rows, each at
// most cols visible cells wide. The box is four rows of chrome (top rule, a
// blank row, the buttons row and the bottom rule) plus one row per message
// line. Lines that do not fit are dropped from the end.
func modalRows(rows, cols int, c *colors, title string, lines []string, buttons []string, sel int) []string {
	if rows <= 0 {
		return nil
	}
	frame := make([]string, rows)

	blank := ""
	if cols > 0 {
		blank = strings.Repeat(" ", cols)
	}
	for i := range frame {
		frame[i] = blank
	}

	if sel < 0 || sel >= len(buttons) {
		sel = 0
	}
	plainButtons := modalButtonRow(buttons, nil, 0)

	w := 44
	for _, line := range lines {
		if n := visibleLen(line) + 4; n > w {
			w = n
		}
	}
	if n := visibleLen(plainButtons) + 4; n > w {
		w = n
	}
	avail := cols - 4
	if avail < 0 {
		avail = 0
	}
	if w > avail {
		w = avail
	}
	// A box needs two cells for its corners. Anything narrower carries no
	// information, so leave a plain blank frame rather than a broken outline.
	if w < 2 {
		return frame
	}

	n := len(lines)
	if n > rows-4 {
		n = rows - 4
	}
	if n < 0 {
		n = 0
	}

	place := func(row string) string {
		left := (cols - w) / 2
		return strings.Repeat(" ", left) + row + strings.Repeat(" ", cols-w-left)
	}
	box := make([]string, 0, n+4)
	box = append(box, place(hrule(bTL, bTR, w, title, nil)))
	box = append(box, place(boxRowFocus(w, "", c, false)))
	for _, line := range lines[:n] {
		box = append(box, place(boxRowFocus(w, " "+line+" ", c, false)))
	}
	box = append(box, place(boxRowFocus(w, " "+modalButtonRow(buttons, c, sel)+" ", c, false)))
	box = append(box, place(hrule(bBL, bBR, w, "", nil)))

	top := (rows - len(box)) / 2
	if top < 0 {
		top = 0
	}
	for i := range frame {
		if j := i - top; j >= 0 && j < len(box) {
			frame[i] = box[j]
		}
	}
	return frame
}

// modalButtonRow renders the buttons as "[ label ]" groups separated by one
// space. The selected group is the only styled text in the modal.
func modalButtonRow(buttons []string, c *colors, sel int) string {
	parts := make([]string, len(buttons))
	for i, label := range buttons {
		part := "[ " + label + " ]"
		if i == sel && c != nil {
			part = c.cyan(part)
		}
		parts[i] = part
	}
	return strings.Join(parts, " ")
}

const (
	modalStay = iota
	modalCancel
	modalChoose
	modalChooseFirst
	modalPrev
	modalNext
)

// choiceDismissed means the prompt was dismissed with Escape, q or n, as
// opposed to interrupted (choiceInterrupted) or answered with a button index.
const choiceDismissed = -1

// modalAction maps one decoded key and the exact bytes that produced it to a
// modal action. The decoder maps most single letters to keyNone, so those are
// read from the raw bytes it consumed.
func modalAction(k key, raw []byte) int {
	switch k {
	case keyQuit:
		return modalCancel
	case keyFocus, keyRight:
		return modalNext
	case keyLeft:
		return modalPrev
	}
	if len(raw) == 1 {
		switch raw[0] {
		case '\r', '\n', 'y', 'Y':
			return modalChoose
		case 'o', 'O':
			return modalChooseFirst
		case 'n', 'N':
			return modalCancel
		}
	}
	return modalStay
}

// escGraceReads is the number of empty timed reads a lone escape is allowed to
// survive before it is treated as dismissal. At one decisecond a read that is
// three timeouts without a further byte (about 300 ms) can no longer be the
// prefix of an arrow key split across reads.
const escGraceReads = 3

// askModal draws a modal and reads the controlling terminal until a button is
// chosen or the reader is dismissed. It is askModalCancel without a cancel
// channel.
func askModal(sc *Screen, c *colors, title string, lines []string, buttons []string) int {
	return askModalCancel(sc, c, title, lines, buttons, nil)
}

// askModalCancel is askModal with a cancellation channel. Closing cancel ends
// the wait with -2 and restores the terminal on the way out, so a pre-scan
// prompt can be interrupted without leaving raw mode behind. Escape, q and n
// return -1; Enter, y and o return the selected button index.
//
// The caller owns the screen lifecycle: this function only draws frames and
// never enters or leaves the alternate buffer.
func askModalCancel(sc *Screen, c *colors, title string, lines []string, buttons []string, cancel <-chan struct{}) int {
	if sc == nil {
		return choiceDismissed
	}
	canceled := func() bool {
		select {
		case <-cancel:
			return true
		default:
			return false
		}
	}
	if canceled() {
		return choiceInterrupted
	}
	sel := 0
	sc.Draw(modalRows(sc.rows, sc.cols, c, title, lines, buttons, sel))

	tty, err := os.OpenFile("/dev/tty", os.O_RDONLY, 0)
	if err != nil {
		return choiceDismissed
	}
	defer tty.Close()
	// A timed read, so a closed cancel channel or a resized terminal is
	// noticed within a decisecond rather than never.
	restore, ok := rawModeTimed(tty, 1)
	if !ok {
		return choiceDismissed
	}
	defer restore()

	fd := int(tty.Fd())
	buf := make([]byte, 64)
	var pending []byte
	escWaits := 0
	for {
		if canceled() {
			return choiceInterrupted
		}
		n, err := syscall.Read(fd, buf)
		if err == syscall.EINTR {
			continue
		}
		if err != nil || n < 0 {
			return choiceDismissed
		}
		if n == 0 {
			// A timeout is not EOF under VMIN=0/VTIME: use it to notice
			// cancellation, a resize, and an escape that never completed.
			if canceled() {
				return choiceInterrupted
			}
			if rows, cols := terminalSize(sc.out); rows != sc.rows || cols != sc.cols {
				sc.Resize(rows, cols)
				sc.Draw(modalRows(sc.rows, sc.cols, c, title, lines, buttons, sel))
			}
			if len(pending) > 0 && pending[0] == 0x1b {
				// decodeOne left an incomplete escape pending. Give a
				// split arrow a few reads to arrive before dismissing.
				escWaits++
				if escWaits >= escGraceReads {
					return choiceDismissed
				}
			}
			continue
		}
		// A byte arrived, so any pending escape may now be completed.
		escWaits = 0
		pending = append(pending, buf[:n]...)
		for len(pending) > 0 {
			k, used := decodeOne(pending)
			if used <= 0 {
				// Incomplete escape sequence: keep it across reads.
				break
			}
			raw := append([]byte(nil), pending[:used]...)
			pending = pending[used:]
			switch act := modalAction(k, raw); act {
			case modalCancel:
				return choiceDismissed
			case modalChoose:
				return sel
			case modalChooseFirst:
				return 0
			case modalPrev, modalNext:
				if len(buttons) > 0 {
					if act == modalNext {
						sel = (sel + 1) % len(buttons)
					} else {
						sel = (sel - 1 + len(buttons)) % len(buttons)
					}
					sc.Draw(modalRows(sc.rows, sc.cols, c, title, lines, buttons, sel))
				}
			}
		}
	}
}

package main

import (
	"fmt"
	"os"
	"strings"
	"syscall"
)

// modalRows composes a centered modal as a frame of exactly rows rows, each at
// most cols visible cells wide. The box is a top rule, a blank row, the
// message, the buttons and the bottom rule. Long lines and rows of buttons are
// wrapped. When the message is too tall its blank lines go first, and then its
// end, with a count of what is missing.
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
	// The whole width, not a margin inside it: a digest row needs 79 cells,
	// and half a digest at 80 columns is not evidence.
	if w > cols {
		w = cols
	}
	// A box this narrow carries no information, so leave a plain blank frame
	// rather than a broken outline.
	if cols < 6 {
		return frame
	}

	buttonRows := modalButtonRows(buttons, c, sel, w-4)
	all := lines
	lines = fitLines(wrapLines(lines, w-4), rows-3-len(buttonRows))

	place := func(row string) string {
		left := (cols - w) / 2
		return strings.Repeat(" ", left) + row + strings.Repeat(" ", cols-w-left)
	}
	if rows < 3+len(buttonRows) {
		// Too short for the frame. The selected button stays in view, since
		// Enter presses it whether or not it can be seen.
		selected := buttonRows[0]
		for i, row := range modalButtonRows(buttons, nil, sel, w-4) {
			if strings.Contains(row, cursorMark) {
				selected = buttonRows[i]
			}
		}
		text := fitLines(wrapLines(all, w-4), rows-1)
		for i, row := range append(text[:len(text):len(text)], selected) {
			frame[i] = place(padVisible(truncVisible(" "+row, w), w))
		}
		return frame
	}
	box := make([]string, 0, len(lines)+len(buttonRows)+3)
	box = append(box, place(hrule(bTL, bTR, w, title, nil)))
	box = append(box, place(boxRowFocus(w, "", c, false)))
	for _, line := range lines {
		box = append(box, place(boxRowFocus(w, " "+line+" ", c, false)))
	}
	for _, row := range buttonRows {
		box = append(box, place(boxRowFocus(w, " "+row+" ", c, false)))
	}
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

// wrapLines breaks lines wider than w.
func wrapLines(lines []string, w int) []string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, wrapVisible(line, w)...)
	}
	return out
}

// fitLines reduces lines to at most n without hiding that it did.
func fitLines(lines []string, n int) []string {
	if len(lines) <= n {
		return lines
	}
	if n <= 0 {
		return nil
	}
	text := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			text = append(text, line)
		}
	}
	if len(text) <= n {
		return text
	}
	if n == 1 {
		return text[:1] // what the prompt is about outranks the count
	}
	return append(text[:n-1:n-1], fmt.Sprintf("... %d more lines, enlarge the window", len(text)-n+1))
}

// modalButtonRows breaks the buttons over as many rows as w requires, since a
// button that is cut off can still be selected and pressed.
func modalButtonRows(buttons []string, c *colors, sel, w int) []string {
	var rows []string
	for i := range buttons {
		at := -1
		if i == sel {
			at = 0
		}
		b := modalButtonRow(buttons[i:i+1], c, at)
		if k := len(rows); k > 0 && visibleLen(rows[k-1])+visibleLen(b) <= w {
			rows[k-1] += b
		} else {
			rows = append(rows, b)
		}
	}
	if len(rows) == 0 {
		rows = []string{""}
	}
	return rows
}

// modalButtonRow renders the buttons as "[ label ]" groups, each after a blank
// cell. The selected one is highlighted. Without color the cell in front of it
// holds the cursor instead, or Yes and No would look the same.
func modalButtonRow(buttons []string, c *colors, sel int) string {
	parts := make([]string, len(buttons))
	for i, label := range buttons {
		lead, part := " ", "[ "+label+" ]"
		if i == sel {
			if c != nil && c.on {
				part = c.selected(part)
			} else {
				lead = cursorMark
			}
		}
		parts[i] = lead + part
	}
	return strings.Join(parts, "")
}

// menuBox is the compact box used by both the centered modal and the
// contextual menu. Sharing it means the two presentations cannot drift: a
// contextual menu shows the same title, lines and buttons as the fullscreen
// fallback.
func menuBox(c *colors, w int, title string, lines []string, buttons []string, sel int) []string {
	if w < 2 {
		return nil
	}
	if sel < 0 || sel >= len(buttons) {
		sel = 0
	}
	box := []string{
		hrule(bTL, bTR, w, title, nil),
		boxRowFocus(w, "", c, false),
	}
	for _, line := range lines {
		box = append(box, boxRowFocus(w, " "+line+" ", c, false))
	}
	// A blank row between the reading and the buttons: without it the last
	// line of evidence and the actions read as one cramped block.
	box = append(box, boxRowFocus(w, "", c, false))
	for _, row := range modalButtonRows(buttons, c, sel, w-4) {
		box = append(box, boxRowFocus(w, " "+row+" ", c, false))
	}
	return append(box, hrule(bBL, bBR, w, "", nil))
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

// choiceUnavailable means the terminal could not be read, so nobody was asked.
// Like a dismissal it authorizes nothing, but it is not a request to stop.
const choiceUnavailable = -3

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

// modalRenderer composes one frame of a prompt for a given selected button.
type modalRenderer func(sel int) []string

// askModalCustom owns the terminal until a button is chosen or the prompt is
// dismissed. Escape, q and n return choiceDismissed; Enter, y and o return the
// selected button index. Enter never dismisses: a modal that opens with Enter
// and closes with Enter needs a second Enter to get back to where it started.
//
// selected is the button that starts out selected. When that is not the first,
// the first is something to be careful with, and the letter shortcuts that
// would press a button are ignored: only moving to it and Enter do.
//
// Closing cancel ends the wait with choiceInterrupted. A live prompt is redrawn
// on every read timeout, for content that changes while it is open.
//
// The caller owns the screen lifecycle: this function only draws frames and
// never enters or leaves the alternate buffer.
func askModalCustom(sc *Screen, buttons []string, selected int, render modalRenderer, live bool, cancel <-chan struct{}) int {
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
	sel := selected
	sc.Draw(render(sel))

	tty, err := os.OpenFile("/dev/tty", os.O_RDONLY, 0)
	if err != nil {
		return choiceUnavailable
	}
	defer tty.Close()
	// A timed read, so a closed cancel channel or a resized terminal is
	// noticed within a decisecond rather than never.
	restore, ok := rawModeTimed(tty, 1)
	if !ok {
		return choiceUnavailable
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
				sc.Draw(render(sel))
			} else if live {
				sc.Draw(render(sel))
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
			if selected != 0 && len(raw) == 1 && strings.ContainsRune("yYoO", rune(raw[0])) {
				continue
			}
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
					sc.Draw(render(sel))
				}
			}
		}
	}
}

// askModalCancel is askModal with a cancellation channel. Closing cancel ends
// the wait with choiceInterrupted, so a pre-scan prompt can be interrupted
// without leaving raw mode behind.
func askModalCancel(sc *Screen, c *colors, title string, lines []string, buttons []string, cancel <-chan struct{}) int {
	return askModalCustom(sc, buttons, 0, func(sel int) []string {
		return modalRows(sc.rows, sc.cols, c, title, lines, buttons, sel)
	}, false, cancel)
}

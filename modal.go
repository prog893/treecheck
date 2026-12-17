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

// modalAction maps one decoded key and its raw bytes to a modal action. The
// decoder has no left or right key and maps most single letters to keyNone, so
// those are read from the raw bytes it consumed.
func modalAction(k key, raw []byte) int {
	if k == keyQuit {
		return modalCancel
	}
	if k == keyFocus {
		return modalNext
	}
	if len(raw) == 3 && raw[0] == 0x1b && raw[1] == '[' {
		switch raw[2] {
		case 'C':
			return modalNext
		case 'D':
			return modalPrev
		}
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

// askModal draws a modal and reads the controlling terminal until a button is
// chosen or the reader is dismissed. The caller owns the screen lifecycle: this
// function only draws frames and never enters or leaves the alternate buffer.
func askModal(sc *Screen, c *colors, title string, lines []string, buttons []string) int {
	if sc == nil {
		return -1
	}
	sel := 0
	sc.Draw(modalRows(sc.rows, sc.cols, c, title, lines, buttons, sel))

	tty, err := os.OpenFile("/dev/tty", os.O_RDONLY, 0)
	if err != nil {
		return -1
	}
	defer tty.Close()
	restore, ok := rawMode(tty)
	if !ok {
		return -1
	}
	defer restore()

	fd := int(tty.Fd())
	buf := make([]byte, 64)
	var pending []byte
	for {
		n, err := syscall.Read(fd, buf)
		if err == syscall.EINTR {
			continue
		}
		if err != nil || n <= 0 {
			return -1
		}
		pending = append(pending, buf[:n]...)
		for len(pending) > 0 {
			// A lone escape is the dismiss key. The decoder leaves it pending
			// because it is also the prefix of an arrow key.
			if len(pending) == 1 && pending[0] == 0x1b {
				return -1
			}
			k := decodeKey(pending)
			_, used := decodeOne(pending)
			if used <= 0 {
				break
			}
			raw := append([]byte(nil), pending[:used]...)
			pending = pending[used:]
			switch act := modalAction(k, raw); act {
			case modalCancel:
				return -1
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

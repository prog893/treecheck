package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// displayPath neutralizes control bytes in a filename.
//
// A filename is untrusted input. Printed straight to a terminal it can carry
// ESC and rewrite the report about itself, and a name that erases its own
// MISMATCH line is precisely the silent failure this tool exists to prevent.
// Quoting the whole path with %q instead would wrap every ordinary path
// containing a space, which on a media tree is most of them.
func displayPath(p string) string {
	if !strings.ContainsFunc(p, func(r rune) bool { return unicode.IsControl(r) || r == utf8.RuneError }) {
		return p
	}
	var b strings.Builder
	b.Grow(len(p))
	for _, r := range p {
		if unicode.IsControl(r) || r == utf8.RuneError {
			b.WriteByte('?')
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// samePath reports whether two spellings name the same file. Paths that differ
// only by symlinked ancestors are equivalent and must not produce a second
// "checked" line in the verdict stream.
func samePath(a, b string) bool {
	if a == b {
		return true
	}
	// A relative operand and its absolute checked path name one file.
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	if errA == nil {
		a = absA
	}
	if errB == nil {
		b = absB
	}
	if errA == nil && errB == nil && filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	// When the working directory has been removed, Abs cannot normalize a
	// relative spelling. An absolute checked path is still comparable.
	ra, err := filepath.EvalSymlinks(a)
	if err != nil {
		return false
	}
	rb, err := filepath.EvalSymlinks(b)
	if err != nil {
		return false
	}
	return filepath.Clean(ra) == filepath.Clean(rb)
}

// humanBytes renders a byte count to one decimal place in binary units. The
// format is part of the output, so logs from different runs stay comparable.
func humanBytes(n int64) string {
	const k = 1024
	switch {
	case n < k*k:
		return fmt.Sprintf("%dKiB", n/k)
	case n < k*k*k:
		return fmt.Sprintf("%d.%dMiB", n/(k*k), (n%(k*k))*10/(k*k))
	case n < k*k*k*k:
		return fmt.Sprintf("%d.%dGiB", n/(k*k*k), (n%(k*k*k))*10/(k*k*k))
	default:
		return fmt.Sprintf("%d.%dTiB", n/(k*k*k*k), (n%(k*k*k*k))*10/(k*k*k*k))
	}
}

// fmtDur reads as a duration rather than a raw second count, which stops being
// legible somewhere around the four-digit mark on a large volume.
func fmtDur(seconds int64) string {
	switch {
	case seconds < 60:
		return fmt.Sprintf("%ds", seconds)
	case seconds < 3600:
		return fmt.Sprintf("%dm%02ds", seconds/60, seconds%60)
	default:
		return fmt.Sprintf("%dh%02dm", seconds/3600, seconds%3600/60)
	}
}

// truncRunes cuts to a width in cells, never mid-rune, and marks the cut.
func truncRunes(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if textCells(s) <= w {
		return s
	}
	if w <= 3 {
		return headCells(s, w)
	}
	return headCells(s, w-1) + "…"
}

// tailRunes is truncRunes keeping the end instead. The tail of a path is where
// the file name is.
func tailRunes(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if textCells(s) <= w {
		return s
	}
	if w <= 3 {
		return tailCells(s, w)
	}
	return "…" + tailCells(s, w-1)
}

func headCells(s string, w int) string {
	n := 0
	for i, r := range s {
		if n += runeCells(r); n > w {
			return s[:i]
		}
	}
	return s
}

func tailCells(s string, w int) string {
	r := []rune(s)
	n, start := 0, len(r)
	for i := len(r) - 1; i >= 0; i-- {
		c := runeCells(r[i])
		if n+c > w {
			break
		}
		n += c
		if c > 0 {
			start = i // never at a mark, which belongs to the rune before it
		}
	}
	return string(r[start:])
}

func padRight(s string, w int) string {
	n := textCells(s)
	if n >= w {
		return s
	}
	return s + strings.Repeat(" ", w-n)
}

// visibleLen counts terminal cells, skipping ANSI escape sequences.
//
// Truncating a colored row by raw rune count cuts inside an escape sequence or
// discards the tail of a row that was never too wide to begin with: the escapes
// occupy no cells but count as runes. Every width decision in the display goes
// through this instead of len() or RuneCountInString.
func visibleLen(s string) int {
	n, inEsc := 0, false
	for _, r := range s {
		switch {
		case inEsc:
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				inEsc = false
			}
		case r == 0x1b:
			inEsc = true
		default:
			n += runeCells(r)
		}
	}
	return n
}

// truncVisible cuts to a visible width while carrying escape sequences through,
// and closes any style it cut in the middle of so the colour cannot bleed into
// the rest of the terminal.
func truncVisible(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if visibleLen(s) <= w {
		return s
	}
	var b strings.Builder
	n, inEsc, sawEsc := 0, false, false
	for _, r := range s {
		switch {
		case inEsc:
			b.WriteRune(r)
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				inEsc = false
			}
		case r == 0x1b:
			inEsc, sawEsc = true, true
			b.WriteRune(r)
		default:
			if n+runeCells(r) > w {
				if sawEsc {
					b.WriteString("\033[0m")
				}
				return b.String()
			}
			b.WriteRune(r)
			n += runeCells(r)
		}
	}
	return b.String()
}

// wrapVisible breaks a line into pieces of at most w cells. A style that is
// open at a break is closed there and opened again on the next piece.
func wrapVisible(s string, w int) []string {
	if w <= 0 || visibleLen(s) <= w {
		return []string{s}
	}
	var out []string
	var b strings.Builder
	var esc, style string
	n := 0
	for _, r := range s {
		switch {
		case esc != "" || r == 0x1b:
			esc += string(r)
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				b.WriteString(esc)
				style = esc
				if esc == "\033[0m" {
					style = ""
				}
				esc = ""
			}
		default:
			if c := runeCells(r); c > 0 && n > 0 && n+c > w {
				if style != "" {
					b.WriteString("\033[0m")
				}
				out = append(out, b.String())
				b.Reset()
				b.WriteString(style)
				n = 0
			}
			b.WriteRune(r)
			n += runeCells(r)
		}
	}
	return append(out, b.String())
}

// padVisible pads to a visible width, ignoring escape sequences.
func padVisible(s string, w int) string {
	if n := visibleLen(s); n < w {
		return s + strings.Repeat(" ", w-n)
	}
	return s
}

// exactBytes is for the review screen, where the exact count is the reading
// that matters: humanBytes rounds to KiB, so every small file showed as "0KiB",
// and a file truncated to a handful of bytes is diagnostic on its own.
func exactBytes(n int64) string {
	if n < 1<<20 {
		if n == 1 {
			return "1 byte"
		}
		return fmt.Sprintf("%d bytes", n)
	}
	return fmt.Sprintf("%s (%d bytes)", humanBytes(n), n)
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

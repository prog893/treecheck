package main

import (
	"strings"
	"testing"
)

// modalFixture uses only synthetic labels. It keeps the layout tests about
// geometry rather than about whatever text a caller happens to pass in.
func modalFixture() (string, []string, []string) {
	return "Confirm", []string{"Sample line one", "Sample line two"}, []string{"OK", "Cancel"}
}

func TestModalRowsGeometry(t *testing.T) {
	title, lines, buttons := modalFixture()
	for _, size := range []struct{ rows, cols int }{
		{24, 80}, {30, 100}, {12, 40}, {10, 20},
		{7, 60}, {6, 12}, {3, 10}, {0, 10}, {10, 0},
	} {
		frame := modalRows(size.rows, size.cols, nil, title, lines, buttons, 0)
		if len(frame) != size.rows {
			t.Errorf("%dx%d: %d rows, want %d", size.rows, size.cols, len(frame), size.rows)
		}
		for i, row := range frame {
			if w := visibleLen(row); w > size.cols {
				t.Errorf("%dx%d: row %d is %d cells wide, screen is %d\n%q",
					size.rows, size.cols, i, w, size.cols, row)
			}
		}
	}
}

func TestModalRowsTitleAndButtons(t *testing.T) {
	title, lines, buttons := modalFixture()
	frame := modalRows(24, 80, nil, title, lines, buttons, 0)
	joined := strings.Join(frame, "\n")

	top := -1
	for i, row := range frame {
		if strings.Contains(row, bTL) {
			top = i
			break
		}
	}
	if top < 0 {
		t.Fatalf("no top rule in frame:\n%s", joined)
	}
	if !strings.Contains(frame[top], bH+" "+title+" "+bH) {
		t.Errorf("top rule has no title: %q", frame[top])
	}
	for _, want := range []string{"[ " + buttons[0] + " ]", "[ " + buttons[1] + " ]"} {
		if !strings.Contains(joined, want) {
			t.Errorf("buttons row is missing %q:\n%s", want, joined)
		}
	}
}

func TestModalRowsButtonHighlight(t *testing.T) {
	_, lines, buttons := modalFixture()
	plain := strings.Join(modalRows(24, 80, nil, "Confirm", lines, buttons, 1), "\n")
	if !strings.Contains(plain, cursorMark+"[ "+buttons[1]+" ]") ||
		strings.Contains(plain, cursorMark+"[ "+buttons[0]+" ]") {
		t.Errorf("selection is not visible without color: %q", plain)
	}
	if strings.Contains(plain, "\033[") {
		t.Errorf("nil colors must not emit escapes: %q", plain)
	}

	colored := &colors{on: true}
	frame := modalRows(24, 80, colored, "Confirm", lines, buttons, 1)
	joined := strings.Join(frame, "\n")
	if want := colored.selected("[ " + buttons[1] + " ]"); !strings.Contains(joined, want) {
		t.Errorf("selected button is not highlighted: %q", joined)
	}
	if want := colored.selected("[ " + buttons[0] + " ]"); strings.Contains(joined, want) {
		t.Errorf("unselected button is highlighted: %q", joined)
	}
	if strings.Contains(joined, cursorMark) {
		t.Errorf("a highlighted button needs no cursor: %q", joined)
	}
}

func TestModalRowsClampsSelection(t *testing.T) {
	_, lines, buttons := modalFixture()
	want := strings.Join(modalRows(24, 80, nil, "Confirm", lines, buttons, 0), "\n")
	for _, sel := range []int{-1, 2, 99} {
		got := strings.Join(modalRows(24, 80, nil, "Confirm", lines, buttons, sel), "\n")
		if got != want {
			t.Errorf("sel %d changed the frame:\n%s", sel, got)
		}
	}
}

func TestModalRowsSaysWhatItClips(t *testing.T) {
	lines := []string{"keep-one", "", "keep-two", "drop-three", "drop-four", "drop-five"}
	joined := strings.Join(modalRows(7, 80, nil, "Confirm", lines, []string{"OK"}, 0), "\n")
	for _, want := range []string{"keep-one", "keep-two", "... 3 more lines", "[ OK ]"} {
		if !strings.Contains(joined, want) {
			t.Errorf("%q is missing: %q", want, joined)
		}
	}
	if strings.Contains(joined, "drop-") {
		t.Errorf("clipped lines are shown: %q", joined)
	}
	// Dropping blank lines alone is enough here, so nothing is reported.
	joined = strings.Join(modalRows(9, 80, nil, "Confirm", lines, []string{"OK"}, 0), "\n")
	if !strings.Contains(joined, "drop-five") || strings.Contains(joined, "more lines") {
		t.Errorf("text was clipped before blank lines: %q", joined)
	}
}

// These inputs are complete keys: decodeOne consumes all of each one, and the
// action must be decided by that key and those exact bytes.
func TestModalActionUsesDecodedKeyAndBytes(t *testing.T) {
	cases := []struct {
		input string
		want  int
	}{
		{"\x1b[C", modalNext}, // right arrow
		{"\x1b[D", modalPrev}, // left arrow
		{"\t", modalNext},     // keyFocus
		{"q", modalCancel},    // keyQuit
		{"\x03", modalCancel}, // ctrl-c, also keyQuit
		{"n", modalCancel},
		{"N", modalCancel},
		{"o", modalChooseFirst},
		{"O", modalChooseFirst},
		{"y", modalChoose},
		{"Y", modalChoose},
		{"\r", modalChoose},
		{"\n", modalChoose},
		{"k", modalStay}, // keyUp is not a modal key
		{"x", modalStay},
	}
	for _, tc := range cases {
		buf := []byte(tc.input)
		k, used := decodeOne(buf)
		if used != len(buf) {
			t.Errorf("%q: decodeOne consumed %d, want %d", tc.input, used, len(buf))
			continue
		}
		if got := modalAction(k, buf[:used]); got != tc.want {
			t.Errorf("%q: action %d, want %d", tc.input, got, tc.want)
		}
	}
}

// A batched read decodes one key at a time. Each key must be paired with the
// bytes it consumed, not with the rest of the batch.
func TestModalActionBatchedReadPairsKeyWithBytes(t *testing.T) {
	buf := []byte("\x1b[Cy\x1b[Dn\to")
	want := []int{modalNext, modalChoose, modalPrev, modalCancel, modalNext, modalChooseFirst}
	for i, expected := range want {
		k, used := decodeOne(buf)
		if used <= 0 {
			t.Fatalf("step %d: incomplete key in %q", i, buf)
		}
		if got := modalAction(k, buf[:used]); got != expected {
			t.Errorf("step %d: action %d, want %d", i, got, expected)
		}
		buf = buf[used:]
	}
	if len(buf) != 0 {
		t.Errorf("leftover bytes after batch: %q", buf)
	}
}

// An incomplete escape is held, not turned into an action, until the read that
// completes it. This is what lets a right arrow split as ESC then "[C" select
// the next button instead of dismissing the modal.
func TestModalActionIncompleteEscapeIsHeld(t *testing.T) {
	for _, partial := range []string{"\x1b", "\x1b["} {
		k, used := decodeOne([]byte(partial))
		if used != 0 {
			t.Errorf("%q: decodeOne consumed %d, want 0 (incomplete)", partial, used)
		}
		if got := modalAction(k, nil); got != modalStay {
			t.Errorf("%q: action %d, want modalStay", partial, got)
		}
	}
	if k, used := decodeOne([]byte("\x1b[C")); k != keyRight || used != 3 {
		t.Errorf("completed arrow: key %d used %d, want keyRight 3", k, used)
	}
}

func TestModalRowsClipsAtSmallSizes(t *testing.T) {
	title, lines, buttons := modalFixture()

	// Too narrow for a box, the frame is blank; widening it recovers the box.
	narrow := modalRows(10, 4, nil, title, lines, buttons, 0)
	for i, row := range narrow {
		if strings.TrimSpace(row) != "" {
			t.Errorf("narrow row %d is not blank: %q", i, row)
		}
	}
	wide := strings.Join(modalRows(10, 40, nil, title, lines, buttons, 0), "\n")
	if !strings.Contains(wide, bTL) {
		t.Errorf("widened frame has no box: %q", wide)
	}

	// A short frame clips message lines from the end but keeps the buttons.
	short := modalRows(5, 60, nil, title, lines, buttons, 0)
	joined := strings.Join(short, "\n")
	if strings.Contains(joined, lines[1]) {
		t.Errorf("short frame kept clipped line %q: %q", lines[1], joined)
	}
	if !strings.Contains(joined, lines[0]) {
		t.Errorf("short frame dropped line %q: %q", lines[0], joined)
	}
	for _, label := range buttons {
		if !strings.Contains(joined, "[ "+label+" ]") {
			t.Errorf("short frame lost button %q: %q", label, joined)
		}
	}
	for i, row := range short {
		if w := visibleLen(row); w > 60 {
			t.Errorf("short row %d is %d cells wide, screen is 60", i, w)
		}
	}
}

func TestFoldLinesFollowTheTerminalHeight(t *testing.T) {
	folds := make([]foldPair, 10)
	for i := range folds {
		folds[i] = foldPair{keep: "root" + itoa(i), drop: "root" + itoa(i) + "/child"}
	}
	for rows := 5; rows <= 30; rows++ {
		lines := foldLines(folds, rows)
		if len(lines) > rows-4 {
			t.Errorf("%d rows: %d lines will be clipped", rows, len(lines))
		}
		pairs := lines
		omitted := 0
		if strings.HasPrefix(lines[0], "... and ") {
			pairs = lines[1:]
			omitted = len(folds) - len(pairs)/2
			if want := "... and " + itoa(omitted) + " more folds"; lines[0] != want {
				t.Errorf("%d rows: %q, want %q", rows, lines[0], want)
			}
		}
		if len(pairs)%2 != 0 || len(pairs)/2+omitted != len(folds) {
			t.Errorf("%d rows: folds unaccounted for: %q", rows, lines)
		}
	}
}

func TestShortPromptShowsTheSelectedButton(t *testing.T) {
	buttons := []string{"No", "Yes, recreate"}
	for rows := 1; rows <= 8; rows++ {
		for _, cols := range []int{24, 28, 80} {
			for sel, label := range buttons {
				frame := modalRows(rows, cols, nil, "confirm", []string{"scope: x", "Sure?"}, buttons, sel)
				if len(frame) != rows {
					t.Fatalf("%dx%d: %d rows", rows, cols, len(frame))
				}
				if !strings.Contains(strings.Join(frame, "\n"), cursorMark+"[ "+label+" ]") {
					t.Errorf("%dx%d: %q is selected but not shown:\n%s", rows, cols, label, strings.Join(frame, "\n"))
				}
			}
		}
	}
}

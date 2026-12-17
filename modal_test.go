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
	if strings.Contains(plain, "\033[") {
		t.Errorf("nil colors must not emit escapes: %q", plain)
	}

	colored := &colors{on: true}
	frame := modalRows(24, 80, colored, "Confirm", lines, buttons, 1)
	joined := strings.Join(frame, "\n")
	if want := colored.cyan("[ " + buttons[1] + " ]"); !strings.Contains(joined, want) {
		t.Errorf("selected button is not highlighted: %q", joined)
	}
	if want := colored.cyan("[ " + buttons[0] + " ]"); strings.Contains(joined, want) {
		t.Errorf("unselected button is highlighted: %q", joined)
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

func TestModalRowsClipsLinesAtTheEnd(t *testing.T) {
	lines := []string{"keep-one", "keep-two", "keep-three", "drop-four", "drop-five", "drop-six"}
	frame := modalRows(7, 80, nil, "Confirm", lines, []string{"OK"}, 0)
	joined := strings.Join(frame, "\n")
	for _, want := range lines[:3] {
		if !strings.Contains(joined, want) {
			t.Errorf("line %q was dropped: %q", want, joined)
		}
	}
	for _, gone := range lines[3:] {
		if strings.Contains(joined, gone) {
			t.Errorf("line %q should have been clipped: %q", gone, joined)
		}
	}
}

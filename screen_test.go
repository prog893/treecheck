package main

import (
	"os"
	"strings"
	"testing"
)

// TestScreenNilSafe pins a crash that made the exit status depend on where
// output went. A scan that finishes before the first frame never creates a
// screen, and the teardown path dereferenced it anyway: the process died with
// Go's panic status 2 where a pipe reported 1, so the same tree gave different
// answers depending on whether stdout was a terminal.
func TestScreenNilSafe(t *testing.T) {
	var s *Screen
	// None of these may panic.
	s.Enter()
	s.Resize(24, 80)
	s.Draw([]string{"x"})
	s.Leave()
}

func TestScreenResizeRedrawsEveryRow(t *testing.T) {
	out, err := os.CreateTemp(t.TempDir(), "screen")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	s := NewScreen(out, 2, 8)
	s.Enter()
	s.Draw([]string{"same top", "old bottom"})
	// Only what the resize causes counts: Enter clears the screen as well.
	before, err := out.Seek(0, 1)
	if err != nil {
		t.Fatal(err)
	}
	s.Resize(4, 12)
	s.Draw([]string{"same top", "new second", "new third", "new bottom"})
	if err := out.Sync(); err != nil {
		t.Fatal(err)
	}
	if _, err := out.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)[before:]
	if !strings.Contains(text, "\033[2J") {
		t.Fatal("resize did not clear the previous geometry")
	}
	for row, content := range []string{"same top", "new second", "new third", "new bottom"} {
		if !strings.Contains(text, sprintfCSI(row+1, 1)+content) {
			t.Errorf("row %d was not redrawn after resize: %q", row+1, text)
		}
	}
	s.Leave()
}

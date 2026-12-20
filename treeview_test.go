package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func syntheticTree(t *testing.T) (*Display, []File) {
	t.Helper()
	root := t.TempDir()
	files := []File{
		{Path: filepath.Join(root, "setA", "group1", "f1.bin"), Rel: "setA/group1/f1.bin", Size: 1},
		{Path: filepath.Join(root, "setA", "group1", "f2.bin"), Rel: "setA/group1/f2.bin", Size: 1},
		{Path: filepath.Join(root, "setB", "g1", "f3.bin"), Rel: "setB/g1/f3.bin", Size: 1},
	}
	devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	d := NewDisplay(NewRenderer(devnull), newColors(false), 1, len(files), 3,
		[]string{root}, "Verify only", true)
	d.BuildTree(files, []string{root})
	d.start = time.Now()
	return d, files
}

func findRow(rows []treeRow, name string) (treeRow, bool) {
	for _, r := range rows {
		if r.name == name {
			return r, true
		}
	}
	return treeRow{}, false
}

func TestTreeStartsWithRootsExpanded(t *testing.T) {
	d, _ := syntheticTree(t)
	rows := d.treeRows()
	if len(rows) != 3 {
		t.Fatalf("got %d rows, want root and two folders: %+v", len(rows), rows)
	}
	root, ok := findRow(rows, filepath.Base(d.roots[0]))
	if !ok || !root.expanded || root.glyph != '-' {
		t.Errorf("root row = %+v, want expanded and unprocessed", root)
	}
	for _, name := range []string{"setA", "setB"} {
		row, ok := findRow(rows, name)
		if !ok || row.expanded {
			t.Errorf("%s row = %+v, want collapsed", name, row)
		}
	}
}

func TestTreeToggleRevealsChildren(t *testing.T) {
	d, files := syntheticTree(t)
	before := d.treeLines(8, 70)
	if !contains(before, "▸") {
		t.Errorf("collapsed arrow missing from:\n%s", strings.Join(before, "\n"))
	}
	d.tree.toggle(filepath.Join(d.roots[0], "setA"))
	after := d.treeLines(8, 70)
	if !contains(after, "▾") {
		t.Errorf("expanded arrow missing from:\n%s", strings.Join(after, "\n"))
	}
	if !contains(after, "group1") {
		t.Error("expanding setA did not reveal group1")
	}
	if len(files) != 3 {
		t.Fatal("fixture changed")
	}
}

func contains(rows []string, s string) bool {
	for _, r := range rows {
		if strings.Contains(r, s) {
			return true
		}
	}
	return false
}

func TestTreeViewGlyphPrecedenceAndPlus(t *testing.T) {
	d, files := syntheticTree(t)
	d.tree.finish(Verdict{Path: files[0].Path, Token: TokenMismatch,
		Outcome: OutcomeMismatch, Size: 1})
	d.tree.finish(Verdict{Path: files[1].Path, Token: TokenMissing,
		Outcome: OutcomeMissing, Size: 1})

	rows := d.treeRows()
	setA, _ := findRow(rows, "setA")
	if setA.glyph != '!' || !setA.plus {
		t.Errorf("setA glyph = %c plus = %v, want ! and true", setA.glyph, setA.plus)
	}
	setB, _ := findRow(rows, "setB")
	if setB.glyph != '-' {
		t.Errorf("setB glyph = %c, want -", setB.glyph)
	}
	root, _ := findRow(rows, filepath.Base(d.roots[0]))
	if root.glyph != '!' || root.matched != 3 {
		t.Errorf("root glyph = %c matched = %d, want ! and 3", root.glyph, root.matched)
	}

	d.tree.toggle(filepath.Join(d.roots[0], "setA"))
	d.statSel.Store(2) // needs attention
	filtered := d.treeRows()
	setA, _ = findRow(filtered, "setA")
	if setA.matched != 2 || setA.glyph != '!' || !setA.plus {
		t.Errorf("filtered setA = %+v, want 2, !, plus", setA)
	}
	setB, ok := findRow(filtered, "setB")
	if ok {
		t.Errorf("setB has no problem, should be omitted: %+v", setB)
	}
}

func TestTreeWithRelativeRoot(t *testing.T) {
	root := "relroot"
	files := []File{{Path: filepath.Join(root, "setA", "f1.bin"), Rel: "setA/f1.bin", Size: 1}}
	built := newFileTree(files, []string{root})
	rows := built.rows(nil)
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want root and setA: %+v", len(rows), rows)
	}
	if rows[0].total != 1 || rows[1].total != 1 {
		t.Errorf("seeded totals = %d, %d; want 1, 1", rows[0].total, rows[1].total)
	}
}

func TestTreeNameIsSanitized(t *testing.T) {
	root := t.TempDir()
	name := "setA\033[2Jx"
	files := []File{{Path: filepath.Join(root, name), Rel: name, Size: 1}}
	devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	d := NewDisplay(NewRenderer(devnull), newColors(false), 1, 1, 1,
		[]string{root}, "Verify only", true)
	d.BuildTree(files, []string{root})
	d.tree.toggle(filepath.Join(root, name))
	frame := d.treeLines(8, 70)
	for _, row := range frame {
		if strings.ContainsRune(row, '\033') {
			t.Errorf("escape byte reached the screen: %q", row)
		}
	}
}

func TestViewToggleKeepsFilter(t *testing.T) {
	d, _ := syntheticTree(t)
	d.statSel.Store(3) // mismatched
	if !d.treeMode.Load() {
		t.Error("tree should be the default")
	}
	d.ToggleView()
	if d.treeMode.Load() {
		t.Error("view did not toggle to log")
	}
	if d.statSel.Load() != 3 {
		t.Error("toggling view changed the filter")
	}
	d.ToggleView()
	if !d.treeMode.Load() {
		t.Error("view did not toggle back to tree")
	}
	if d.statSel.Load() != 3 {
		t.Error("returning to tree changed the filter")
	}
	if !d.done.Load() && d.paneTitle(false) != "tree" {
		t.Errorf("pane title = %q, want tree", d.paneTitle(false))
	}
}

func TestPostRunTreeIsDefaultAndViewToggleWorks(t *testing.T) {
	d, files := syntheticTree(t)
	d.Commit([]string{"ok synthetic"})
	d.ShowResults(results{
		counts: &Counters{Scanned: len(files), OK: len(files)},
		roots:  d.roots,
		status: 0,
	})

	if got := d.paneTitle(true); got != "tree" {
		t.Fatalf("post-run pane = %q, want tree", got)
	}
	if hint := d.hintText(true, false, 100); !strings.Contains(hint, "[v] log") {
		t.Errorf("tree view hint = %q, want log toggle", hint)
	}
	if rows := d.leftPane(8, 70, true); !contains(rows, "setA") {
		t.Errorf("post-run tree missing folders:\n%s", strings.Join(rows, "\n"))
	}

	d.ToggleView()
	if got := d.paneTitle(true); got != "log" {
		t.Fatalf("toggled post-run pane = %q, want log", got)
	}
	if hint := d.hintText(true, false, 100); !strings.Contains(hint, "[v] tree") {
		t.Errorf("log view hint = %q, want tree toggle", hint)
	}
	if rows := d.leftPane(8, 70, true); !contains(rows, "ok synthetic") {
		t.Errorf("post-run log missing verdict:\n%s", strings.Join(rows, "\n"))
	}
	d.ToggleView()
	if got := d.paneTitle(true); got != "tree" {
		t.Errorf("second toggle pane = %q, want tree", got)
	}
}

func TestViewKeys(t *testing.T) {
	if decodeByte('v') != keyView || decodeByte('V') != keyView {
		t.Error("v should toggle the view")
	}
	for seq, want := range map[string]key{
		"\x1b[C": keyRight,
		"\x1b[D": keyLeft,
	} {
		keys, _ := decodeKeys([]byte(seq))
		if len(keys) != 1 || keys[0] != want {
			t.Errorf("%q decoded to %v, want %v", seq, keys, want)
		}
	}
}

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

func TestPostRunViewToggleKeepsTreeAndLogDistinctWithFailures(t *testing.T) {
	d, files := syntheticTree(t)
	failure := Failure{
		Path:     files[0].Path,
		Token:    TokenMismatch,
		Outcome:  OutcomeMismatch,
		Recorded: "synthetic-recorded",
		Computed: "synthetic-computed",
	}
	d.CommitVerdict(Verdict{Path: files[0].Path, Outcome: OutcomeMismatch, Size: 1}, []string{"MISMATCH " + files[0].Path})
	d.ShowResults(results{
		counts: &Counters{Scanned: len(files), Mismatch: 1, Failures: []Failure{failure}},
		roots:  d.roots,
		status: 1,
	})
	if got := d.paneTitle(true); got != "tree" {
		t.Fatalf("post-run pane = %q, want tree", got)
	}

	d.ToggleView()
	if got := d.paneTitle(true); got != "log" {
		t.Fatalf("v changed pane to %q, want log", got)
	}
	if hint := d.hintText(true, false, 100); !strings.Contains(hint, "[v] tree") {
		t.Errorf("log view hint = %q, want tree toggle", hint)
	}

	d.CycleFocus()
	d.CycleFocus()
	if got := d.paneTitle(true); got != "log" {
		t.Fatalf("tab focus changed pane to %q, want log", got)
	}
	// Focus alone must not open details, but the problem band has to resolve
	// the same file that Enter would open from the log.
	if scope, ok := d.selectedScope(); !ok || scope.folder || scope.path != files[0].Path {
		t.Fatalf("band focus scope = %+v, %v", scope, ok)
	}
	d.focus.Store(focusStream)
	scope, ok := d.selectedScope()
	if !ok || scope.path != files[0].Path {
		t.Fatalf("log focus scope = %+v, %v", scope, ok)
	}
	if _, lines, _, _ := d.actionModalContent(scope); !contains(lines, "synthetic-recorded") {
		t.Fatal("details did not include the recorded digest")
	}

	d.ToggleView()
	if got := d.paneTitle(true); got != "tree" {
		t.Errorf("v changed pane to %q, want tree", got)
	}
}

func TestLogVerdictIsOneScrollableGroup(t *testing.T) {
	d, files := syntheticTree(t)
	d.treeMode.Store(false)
	d.CommitVerdict(Verdict{Path: files[0].Path, Token: TokenMismatch,
		Outcome: OutcomeMismatch, Size: 17,
		Detail: []string{"synthetic mismatch", "second line"}}, []string{
		"MISMATCH " + files[0].Path,
		"         synthetic mismatch",
		"         second line",
	})
	d.CommitVerdict(Verdict{Path: files[1].Path, Token: TokenOK,
		Outcome: OutcomeOK, Size: 1}, []string{"ok       " + files[1].Path})

	lines := d.recentLines(4)
	if strings.Contains(lines[2], cursorMark) || !strings.Contains(lines[3], cursorMark) {
		t.Fatalf("cursor is not on the whole newest verdict: %#v", lines)
	}
	d.Scroll(-1)
	lines = d.recentLines(4)
	cursors := 0
	for _, line := range lines {
		if strings.Contains(line, cursorMark) {
			cursors++
		}
	}
	if cursors != 3 || !contains(lines, "synthetic mismatch") {
		t.Fatalf("scroll did not select the three-line verdict: %#v", lines)
	}
	if path := d.selectedLogPath(); path != files[0].Path {
		t.Fatalf("selected path = %q, want %q", path, files[0].Path)
	}
	d.ScrollEnd()
	if got := d.recentLines(4); !contains(got, "synthetic mismatch") {
		t.Fatal("ScrollEnd did not return to the newest verdict")
	}
	if scope, ok := d.selectedScope(); !ok || scope.path != files[1].Path {
		t.Fatalf("log scope = %+v, %v", scope, ok)
	}
}

func TestFolderArrowsRequireTreeFocus(t *testing.T) {
	d, _ := syntheticTree(t)
	rows := d.treeRows()
	if len(rows) < 2 || rows[1].name != "setA" || rows[1].expanded {
		t.Fatalf("fixture setA row = %+v", rows)
	}
	d.treeSel.Store(1)

	d.focus.Store(focusStats)
	d.ToggleFolder()
	if d.treeRows()[1].expanded {
		t.Fatal("folder expanded while filter pane had focus")
	}
	d.focus.Store(focusStream)
	d.treeMode.Store(false)
	d.ToggleFolder()
	if d.treeRows()[1].expanded {
		t.Fatal("folder expanded while log view was active")
	}
	d.treeMode.Store(true)
	d.ToggleFolder()
	if !d.treeRows()[1].expanded {
		t.Error("folder did not expand while tree pane had focus")
	}
}

func TestAttentionBandQualifiesPathsByRoot(t *testing.T) {
	base := t.TempDir()
	rootA := filepath.Join(base, "vault-a")
	rootB := filepath.Join(base, "vault-b")
	pathA := filepath.Join(rootA, "large", "payload-a.bin")
	pathB := filepath.Join(rootB, "large", "payload-a.bin")
	devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	d := NewDisplay(NewRenderer(devnull), newColors(false), 1, 2, 2,
		[]string{rootA, rootB}, "Verify only", true)
	d.ShowResults(results{
		counts: &Counters{
			Scanned:  2,
			Mismatch: 2,
			Failures: []Failure{
				{Path: pathA, Token: TokenMismatch, Outcome: OutcomeMismatch},
				{Path: pathB, Token: TokenMismatch, Outcome: OutcomeMismatch},
			},
		},
		roots:  []string{rootA, rootB},
		status: 1,
	})
	rows := strings.Join(d.bandRows(100), "\n")
	for _, want := range []string{"vault-a/large/payload-a.bin", "vault-b/large/payload-a.bin"} {
		if !strings.Contains(rows, want) {
			t.Errorf("attention band missing %q:\n%s", want, rows)
		}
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

func TestTreeRowsKeepTheGlyphAtAnyDepth(t *testing.T) {
	d, _ := syntheticTree(t)
	root := t.TempDir()
	path := filepath.Join(root, "a1", "a2", "a3", "a4", "a5", "a6", "a7", "a8", "damaged.bin")
	d.roots = []string{root}
	d.BuildTree([]File{{Path: path, Size: 1}}, d.roots)
	d.tree.begin(path)
	d.tree.finish(Verdict{Path: path, Token: TokenMismatch, Outcome: OutcomeMismatch, Size: 1})
	for p := filepath.Dir(path); p != root; p = filepath.Dir(p) {
		d.tree.toggle(p)
	}
	for _, w := range []int{28, 34, 60, 120} {
		lines := d.treeLines(12, w)
		for i, line := range lines[:10] {
			if !strings.Contains(line, "!") || visibleLen(line) > w {
				t.Errorf("width %d row %d lost its status or overflowed: %q", w, i, line)
			}
		}
	}
}

func TestLongRootsWithOneNameStayDistinct(t *testing.T) {
	d, _ := syntheticTree(t)
	prefix := "/synthetic/" + strings.Repeat("shared/", 12)
	d.roots = []string{prefix + "one/data", prefix + "two/data"}
	d.BuildTree([]File{{Path: d.roots[0] + "/f.bin", Size: 1}, {Path: d.roots[1] + "/f.bin", Size: 1}}, d.roots)
	joined := strings.Join(d.treeLines(6, 60), "\n")
	if !strings.Contains(joined, "one/data") || !strings.Contains(joined, "two/data") {
		t.Errorf("roots cannot be told apart:\n%s", joined)
	}
}

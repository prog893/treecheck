package main

import (
	"os"
	"path/filepath"
	"regexp"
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

	lines := d.recentLines(4, 200)
	if strings.Contains(lines[2], cursorMark) || !strings.Contains(lines[3], cursorMark) {
		t.Fatalf("cursor is not on the whole newest verdict: %#v", lines)
	}
	d.Scroll(-1)
	lines = d.recentLines(4, 200)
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
	if got := d.recentLines(4, 200); !contains(got, "synthetic mismatch") {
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
	d.TreeRight()
	if d.treeRows()[1].expanded {
		t.Fatal("folder expanded while filter pane had focus")
	}
	d.focus.Store(focusStream)
	d.treeMode.Store(false)
	d.TreeRight()
	if d.treeRows()[1].expanded {
		t.Fatal("folder expanded while log view was active")
	}
	d.treeMode.Store(true)
	d.TreeRight()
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

func TestLeftGoesToTheParentBeforeClosingIt(t *testing.T) {
	d, _ := syntheticTree(t)
	at := func() (string, bool) {
		row, _ := d.selectedTreeRow()
		return row.name, row.expanded
	}
	sel := func(name string) {
		t.Helper()
		for i, r := range d.treeRows() {
			if r.name == name {
				d.treeSel.Store(int32(i))
				return
			}
		}
		t.Fatalf("no row %q", name)
	}
	sel("setA")
	d.TreeRight()
	sel("group1")
	d.TreeRight()
	d.TreeRight() // opening an open folder does not close it
	if _, open := at(); !open {
		t.Fatal("right closed the folder")
	}
	sel("f2.bin")
	for i, want := range []struct {
		name string
		open bool
	}{
		{"group1", true},  // from a file to its folder, still open
		{"group1", false}, // which then closes
		{"setA", true},    // from a closed folder to the one above
		{"setA", false},
	} {
		d.TreeLeft()
		if name, open := at(); name != want.name || open != want.open {
			t.Fatalf("left %d: at %s, open=%v, want %s, open=%v", i+1, name, open, want.name, want.open)
		}
	}
	d.TreeLeft()
	d.TreeLeft()
	root, _ := at()
	d.TreeLeft() // nothing above the root
	if name, _ := at(); name != root {
		t.Errorf("left moved off the root to %s", name)
	}
}

func TestSelectedTreeRowIsHighlightedNotMarked(t *testing.T) {
	d, _ := syntheticTree(t)
	d.c = &colors{on: true}
	d.treeSel.Store(1)
	rows := d.treeLines(6, 60)
	if !strings.HasPrefix(rows[1], "\033[7m") || visibleLen(rows[1]) != 60 {
		t.Errorf("selected row is not highlighted across the pane: %q", rows[1])
	}
	// A color inside the row must not end the highlight.
	if strings.Contains(strings.TrimSuffix(rows[1], "\033[0m"), "\033[0m") || strings.Contains(rows[1], "\033[0;3") {
		t.Errorf("highlight stops part-way: %q", rows[1])
	}
	if strings.Contains(rows[0], "\033[7m") {
		t.Errorf("another row is highlighted: %q", rows[0])
	}
	d.focus.Store(focusBand)
	if rows := d.treeLines(6, 60); strings.HasPrefix(rows[1], "\033[7m") || !strings.HasPrefix(rows[1], "\033[100m") {
		t.Errorf("a pane without focus looks as if it had it: %q", rows[1])
	}
	d.c = &colors{}
	if rows := d.treeLines(6, 60); !strings.HasPrefix(rows[1], cursorMark) {
		t.Errorf("without color nothing marks the selection: %q", rows[1])
	}
}

func TestHighlightSurvivesColorsInsideIt(t *testing.T) {
	c := &colors{on: true}
	got := c.selected("a" + c.red("b") + "c" + c.dim("d") + "e")
	// Every piece of text has to be reached with the highlight still on.
	on := false
	for _, part := range regexp.MustCompile("(\033\\[[0-9;]*m)|([a-e])").FindAllString(got, -1) {
		if len(part) == 1 {
			if !on {
				t.Errorf("%q is outside the highlight: %q", part, got)
			}
			continue
		}
		for _, code := range strings.Split(strings.Trim(part, "\033[m"), ";") {
			switch code {
			case "0":
				on = false
			case "7":
				on = true
			}
		}
	}
	if on {
		t.Errorf("the highlight is left on: %q", got)
	}
}

func TestLogKeepsTheFileNameOfALongPath(t *testing.T) {
	for _, on := range []bool{false, true} {
		d, _ := syntheticTree(t)
		d.c = &colors{on: on}
		d.treeMode.Store(false)
		dir := "/synthetic/" + strings.Repeat("deep/", 30)
		digest := strings.Repeat("0123456789abcdef", 4)
		for _, v := range []Verdict{
			{Path: dir + "first.bin", Token: TokenOK, Size: 1},
			{Path: dir + "second.bin", CheckPath: dir + "elsewhere.bin", Token: TokenMismatch,
				Outcome: OutcomeMismatch, Detail: []string{"recorded " + digest}},
			{Path: "/synthetic/short.bin", Token: TokenOK, Size: 1},
		} {
			d.CommitVerdict(v, v.Render(d.c))
		}
		for _, w := range []int{40, 60, 100} {
			rows := d.recentLines(5, w)
			for i, want := range []string{"first.bin", "second.bin", "checked: …", "recorded 0123", "/synthetic/short.bin"} {
				if !strings.Contains(rows[i], want) {
					t.Errorf("color=%v width %d row %d lacks %q: %q", on, w, i, want, rows[i])
				}
				// Digests are cut by the pane, at the end.
				if i != 3 && visibleLen(rows[i]) > w {
					t.Errorf("color=%v width %d row %d takes %d cells", on, w, i, visibleLen(rows[i]))
				}
			}
			if !strings.Contains(rows[0], "ok ") || !strings.HasSuffix(rows[2], "elsewhere.bin") {
				t.Errorf("color=%v width %d: outcome or checked file is lost: %q", on, w, rows)
			}
		}
	}
}

func TestLogLinesAreToldApartByPlaceNotText(t *testing.T) {
	digest := strings.Repeat("0123456789abcdef", 4)
	for _, on := range []bool{false, true} {
		d, _ := syntheticTree(t)
		d.c = &colors{on: on}
		d.treeMode.Store(false)
		for _, v := range []Verdict{
			// A file named like the digest recorded for it.
			{Path: digest, Token: TokenMismatch, Outcome: OutcomeMismatch, Detail: []string{"recorded " + digest}},
			// A checked path that ends in the reported one.
			{Path: "f.bin", CheckPath: "/synthetic/" + strings.Repeat("deep/", 20) + "f.bin", Token: TokenIOError, Outcome: OutcomeIOError},
		} {
			d.CommitVerdict(v, v.Render(d.c))
		}
		rows := d.recentLines(4, 40)
		if !strings.Contains(rows[1], "recorded "+digest) {
			t.Errorf("color=%v: digest was shortened from the front: %q", on, rows[1])
		}
		if !strings.HasSuffix(rows[3], "/f.bin") || !strings.Contains(rows[3], "checked: …") || visibleLen(rows[3]) > 40 {
			t.Errorf("color=%v: checked file is cut off: %q", on, rows[3])
		}
	}
}

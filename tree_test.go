package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// treeItem is a synthetic file under a synthetic display root such as vol.
// rel is a slash separated path like setA/group1/f1.bin, never a real path.
type treeItem struct {
	rel  string
	size int64
}

func treeFiles(root string, items []treeItem) []File {
	files := make([]File, 0, len(items))
	for _, it := range items {
		rel := filepath.FromSlash(it.rel)
		files = append(files, File{Path: filepath.Join(root, rel), Rel: rel, Size: it.size})
	}
	return files
}

func treeVerdict(path string, size int64, outcome Outcome) Verdict {
	var token string
	switch outcome {
	case OutcomeOK:
		token = TokenOK
	case OutcomeMismatch:
		token = TokenMismatch
	case OutcomeMissing:
		token = TokenMissing
	case OutcomeIOError:
		token = TokenIOError
	case OutcomeUnverified:
		token = TokenCreated
	}
	return Verdict{Path: path, Token: token, Outcome: outcome, Size: size}
}

func treeRowNames(rows []treeRow) []string {
	names := make([]string, 0, len(rows))
	for _, r := range rows {
		names = append(names, strings.Repeat("  ", r.depth)+r.name)
	}
	return names
}

func treeRowNamesJoined(rows []treeRow) string {
	return strings.Join(treeRowNames(rows), "|")
}

func treeRowNamed(t *testing.T, rows []treeRow, name string) treeRow {
	t.Helper()
	for _, r := range rows {
		if r.name == name {
			return r
		}
	}
	t.Fatalf("no row named %q in %s", name, treeRowNamesJoined(rows))
	return treeRow{}
}

func TestTreeSeededTotals(t *testing.T) {
	base := t.TempDir()
	rootA := filepath.Join(base, "vol")
	rootB := filepath.Join(base, "vol2")
	// Seeded out of order on purpose so the sort is part of the assertion.
	files := treeFiles(rootA, []treeItem{
		{"setB/f4.bin", 40},
		{"setA/group2/f3.bin", 30},
		{"setA/group1/f2.bin", 20},
		{"setA/group1/f1.bin", 10},
	})
	files = append(files, treeFiles(rootB, []treeItem{{"other/f5.bin", 50}})...)
	tr := newFileTree(files, []string{rootA, rootB})

	if got, want := treeRowNamesJoined(tr.rows(nil)), "vol|  setA|  setB|vol2|  other"; got != want {
		t.Fatalf("default rows = %s, want %s", got, want)
	}
	r := treeRowNamed(t, tr.rows(nil), "vol")
	if r.total != 4 || r.done != 0 || r.matched != 4 || r.unproc != 4 || r.pct != 0 || r.glyph != '-' {
		t.Errorf("vol row = %+v, want four unprocessed files", r)
	}

	for _, tc := range []struct {
		path  string
		count int
		bytes int64
	}{
		{rootA, 4, 100},
		{filepath.Join(rootA, "setA"), 3, 60},
		{filepath.Join(rootA, "setA", "group1"), 2, 30},
		{filepath.Join(rootA, "setB"), 1, 40},
		{rootB, 1, 50},
		{filepath.Join(rootB, "other"), 1, 50},
	} {
		n := tr.nodes[tc.path]
		if n == nil {
			t.Fatalf("no node for %s", tc.path)
		}
		if n.total != tc.count || n.bytesTotal != tc.bytes {
			t.Errorf("%s: total = %d, bytesTotal = %d; want %d, %d",
				tc.path, n.total, n.bytesTotal, tc.count, tc.bytes)
		}
	}

	for _, p := range []string{
		filepath.Join(rootA, "setA"),
		filepath.Join(rootA, "setA", "group1"),
		filepath.Join(rootA, "setA", "group2"),
		filepath.Join(rootA, "setB"),
		filepath.Join(rootB, "other"),
	} {
		tr.toggle(p)
	}
	want := "vol|  setA|    group1|      f1.bin|      f2.bin|    group2|      f3.bin|" +
		"  setB|    f4.bin|vol2|  other|    f5.bin"
	if got := treeRowNamesJoined(tr.rows(nil)); got != want {
		t.Fatalf("expanded rows = %s, want %s", got, want)
	}
	tr.toggle(filepath.Join(rootA, "setA"))
	collapsed := "vol|  setA|  setB|    f4.bin|vol2|  other|    f5.bin"
	if got := treeRowNamesJoined(tr.rows(nil)); got != collapsed {
		t.Fatalf("collapsed rows = %s, want %s", got, collapsed)
	}
}

func TestTreeLongestRootWins(t *testing.T) {
	base := t.TempDir()
	outer := filepath.Join(base, "vol")
	inner := filepath.Join(outer, "setA")
	f := filepath.Join(inner, "group1", "f1.bin")
	tr := newFileTree([]File{{Path: f, Size: 10}}, []string{outer, inner})

	n := tr.nodes[f]
	if n == nil || n.parent == nil || n.parent.parent == nil || n.parent.parent.path != inner {
		t.Fatalf("setA/group1/f1.bin chain = %v, want it under the nested display root", n)
	}
	if got, want := treeRowNamesJoined(tr.rows(nil)), "vol|setA|  group1"; got != want {
		t.Fatalf("rows = %s, want %s", got, want)
	}
	tr.toggle(filepath.Join(inner, "group1"))
	if got, want := treeRowNamesJoined(tr.rows(nil)), "vol|setA|  group1|    f1.bin"; got != want {
		t.Fatalf("expanded rows = %s, want %s", got, want)
	}
}

func TestTreeBeginFinishAbandon(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "vol")
	f1 := filepath.Join(root, "setA", "f1.bin")
	f2 := filepath.Join(root, "setA", "f2.bin")
	tr := newFileTree([]File{{Path: f1, Size: 10}, {Path: f2, Size: 7}}, []string{root})

	tr.begin(f1)
	tr.begin(f2)
	tr.abandon(f2)
	for _, p := range []string{root, filepath.Join(root, "setA"), f1} {
		if n := tr.nodes[p]; n.inflight != 1 {
			t.Errorf("%s: inflight = %d, want 1", p, n.inflight)
		}
	}
	if got := tr.nodes[f2].inflight; got != 0 {
		t.Errorf("setA/f2.bin: inflight = %d, want 0", got)
	}

	// A verdict with no token was interrupted and must change nothing.
	tr.finish(Verdict{Path: f2, Token: "", Outcome: OutcomeMismatch, Size: 7})
	if n := tr.nodes[f2]; n.done != 0 || n.inflight != 0 || n.bytesDone != 0 {
		t.Errorf("empty token changed setA/f2.bin: %+v", n)
	}
	if len(tr.outcomes) != 0 {
		t.Errorf("empty token recorded an outcome: %v", tr.outcomes)
	}

	tr.finish(treeVerdict(f1, 10, OutcomeOK))
	if n := tr.nodes[f1]; n.inflight != 0 || n.done != 1 || n.bytesDone != 10 || n.ok != 1 {
		t.Errorf("setA/f1.bin after finish = %+v", n)
	}
	nroot := tr.nodes[root]
	if nroot.inflight != 0 || nroot.done != 1 || nroot.bytesDone != 10 || nroot.ok != 1 {
		t.Errorf("vol after finish = %+v", nroot)
	}

	// An unverified file is done and carries bytes, but no outcome counter.
	tr.finish(treeVerdict(f2, 7, OutcomeUnverified))
	if n := tr.nodes[f2]; n.done != 1 || n.bytesDone != 7 || n.ok+n.mismatch+n.missing+n.ioerr != 0 {
		t.Errorf("setA/f2.bin unverified = %+v", n)
	}
	if nroot.done != 2 || nroot.bytesDone != 17 || nroot.ok != 1 || nroot.mismatch+nroot.missing+nroot.ioerr != 0 {
		t.Errorf("vol unverified = %+v", nroot)
	}
	if got := treeRowNamed(t, tr.rows(nil), "vol").pct; got != 1 {
		t.Errorf("vol pct = %v, want 1", got)
	}
}

func TestTreeFilteringKeepsAncestors(t *testing.T) {
	base := t.TempDir()
	rootA := filepath.Join(base, "vol")
	rootB := filepath.Join(base, "vol2")
	files := treeFiles(rootA, []treeItem{
		{"setA/group1/f1.bin", 10},
		{"setA/group1/f2.bin", 20},
		{"setA/group1/f6.bin", 60},
		{"setA/empty/f3.bin", 30},
		{"setB/f4.bin", 40},
	})
	files = append(files, treeFiles(rootB, []treeItem{{"other/f5.bin", 50}})...)
	tr := newFileTree(files, []string{rootA, rootB})

	tr.finish(treeVerdict(filepath.Join(rootA, "setA", "group1", "f1.bin"), 10, OutcomeMismatch))
	tr.finish(treeVerdict(filepath.Join(rootA, "setA", "group1", "f2.bin"), 20, OutcomeOK))
	tr.finish(treeVerdict(filepath.Join(rootA, "setA", "empty", "f3.bin"), 30, OutcomeOK))
	tr.finish(treeVerdict(filepath.Join(rootA, "setB", "f4.bin"), 40, OutcomeMissing))
	tr.finish(treeVerdict(filepath.Join(rootB, "other", "f5.bin"), 50, OutcomeOK))
	for _, p := range []string{
		filepath.Join(rootA, "setA"),
		filepath.Join(rootA, "setA", "group1"),
		filepath.Join(rootA, "setA", "empty"),
		filepath.Join(rootA, "setB"),
		filepath.Join(rootB, "other"),
	} {
		tr.toggle(p)
	}

	match := func(o Outcome) bool { return o == OutcomeMismatch || o == OutcomeMissing }
	filtered := tr.rows(match)
	if got, want := treeRowNamesJoined(filtered), "vol|  setA|    group1|      f1.bin|  setB|    f4.bin"; got != want {
		t.Fatalf("filtered rows = %s, want %s", got, want)
	}
	root := treeRowNamed(t, filtered, "vol")
	if root.matched != 2 || root.bang != 1 || root.question != 1 || root.unproc != 0 {
		t.Errorf("vol filtered = %+v, want two matches", root)
	}
	setA := treeRowNamed(t, filtered, "setA")
	if setA.matched != 1 || setA.bang != 1 || setA.question != 0 {
		t.Errorf("setA filtered = %+v", setA)
	}
	f1 := treeRowNamed(t, filtered, "f1.bin")
	if !f1.isFile || f1.matched != 1 || f1.bang != 1 || f1.total != 1 || f1.done != 1 {
		t.Errorf("f1.bin filtered = %+v", f1)
	}

	if got, want := treeRowNamesJoined(tr.rows(nil)),
		"vol|  setA|    empty|      f3.bin|    group1|      f1.bin|      f2.bin|      f6.bin|"+
			"  setB|    f4.bin|vol2|  other|    f5.bin"; got != want {
		t.Fatalf("unfiltered rows = %s, want %s", got, want)
	}
}

func TestTreeGlyphPrecedenceAndPlus(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "vol")
	items := []treeItem{
		{"setA/m1.bin", 10},
		{"setA/m2.bin", 10},
		{"setB/q1.bin", 10},
		{"setC/p1.bin", 10},
		{"setC/p2.bin", 10},
		{"setD/d1.bin", 10},
		{"setE/e1.bin", 10},
	}
	tr := newFileTree(treeFiles(root, items), []string{root})
	tr.finish(treeVerdict(filepath.Join(root, "setA", "m1.bin"), 10, OutcomeMismatch))
	tr.finish(treeVerdict(filepath.Join(root, "setA", "m2.bin"), 10, OutcomeMissing))
	tr.finish(treeVerdict(filepath.Join(root, "setB", "q1.bin"), 10, OutcomeMissing))
	tr.finish(treeVerdict(filepath.Join(root, "setC", "p1.bin"), 10, OutcomeOK))
	tr.finish(treeVerdict(filepath.Join(root, "setD", "d1.bin"), 10, OutcomeOK))
	tr.finish(treeVerdict(filepath.Join(root, "setE", "e1.bin"), 10, OutcomeIOError))
	for _, name := range []string{"setA", "setB", "setC", "setD", "setE"} {
		tr.toggle(filepath.Join(root, name))
	}

	for _, tc := range []struct {
		name  string
		glyph byte
		plus  bool
	}{
		{"setA", '!', true},
		{"setB", '?', false},
		{"setC", '-', false},
		{"setD", '.', false},
		{"setE", '!', false},
		{"vol", '!', true},
	} {
		r := treeRowNamed(t, tr.rows(nil), tc.name)
		if r.glyph != tc.glyph || r.plus != tc.plus {
			t.Errorf("%s: glyph = %q, plus = %v; want %q, %v", tc.name, r.glyph, r.plus, tc.glyph, tc.plus)
		}
	}
	if r := treeRowNamed(t, tr.rows(nil), "vol"); r.bang != 2 || r.question != 2 || r.unproc != 1 || r.done != 6 {
		t.Errorf("vol counters = %+v", r)
	}
}

func TestTreeOrderIndependentOfFinishSequence(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "vol")
	items := []treeItem{
		{"group2/f3.bin", 3},
		{"group1/f2.bin", 2},
		{"f0.bin", 4},
		{"group1/f1.bin", 1},
	}
	files := treeFiles(root, items)
	first := newFileTree(files, []string{root})
	second := newFileTree(files, []string{root})
	for _, tr := range []*fileTree{first, second} {
		tr.toggle(filepath.Join(root, "group1"))
		tr.toggle(filepath.Join(root, "group2"))
	}
	for _, i := range []int{3, 0, 2, 1} {
		first.begin(files[i].Path)
		first.finish(treeVerdict(files[i].Path, files[i].Size, OutcomeOK))
	}
	for _, i := range []int{1, 2, 0, 3} {
		second.begin(files[i].Path)
		second.finish(treeVerdict(files[i].Path, files[i].Size, OutcomeOK))
	}

	want := "vol|  f0.bin|  group1|    f1.bin|    f2.bin|  group2|    f3.bin"
	if got := treeRowNamesJoined(first.rows(nil)); got != want {
		t.Fatalf("first order = %s, want %s", got, want)
	}
	if got := treeRowNamesJoined(second.rows(nil)); got != want {
		t.Fatalf("second order = %s, want %s", got, want)
	}
	match := func(o Outcome) bool { return o == OutcomeOK }
	if got, other := treeRowNamesJoined(first.rows(match)), treeRowNamesJoined(second.rows(match)); got != other {
		t.Fatalf("filtered order differs: %s versus %s", got, other)
	}
}

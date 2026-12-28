package main

import (
	"path/filepath"
	"strings"
	"testing"
)

const (
	kanji      = "\u8cc7\u6599"       // two wide characters
	composed   = "\u304c"             // one kana with its mark built in
	decomposed = "\u304b\u3099"       // the same kana as macOS volumes store it
	hangul     = "\u1112\u1161\u11ab" // one syllable as three jamo
	mixed      = "a" + kanji + decomposed + "b"
)

func TestTextIsMeasuredInCells(t *testing.T) {
	for s, want := range map[string]int{
		"abc": 3, kanji: 4, composed: 2, decomposed: 2, hangul: 2, "e\u0301": 1,
		"\U0001f5a5\U0001f321": 2, "\U0001f600\U0001f4c1": 4,
		mixed: 8, bV + bTL + cursorMark + "\u2191\u2026": 5,
	} {
		if got := visibleLen("\033[31m" + s + "\033[0m"); got != want {
			t.Errorf("%q is %d cells, want %d", s, got, want)
		}
	}
}

func TestCuttingNeverExceedsTheWidthOrSplitsAMark(t *testing.T) {
	s := strings.Repeat(mixed, 4)
	for w := 1; w <= visibleLen(s)+1; w++ {
		pieces := append(wrapVisible(s, w), truncVisible(s, w), truncRunes(s, w), tailRunes(s, w))
		for _, p := range pieces {
			// A wide character cannot fit in one cell, so a wrap has to allow it.
			if visibleLen(p) > w && w > 1 {
				t.Errorf("width %d: %q takes %d cells", w, p, visibleLen(p))
			}
			if strings.HasPrefix(p, "\u3099") {
				t.Errorf("width %d: %q starts with a mark cut from its letter", w, p)
			}
		}
		if got := strings.Join(wrapVisible(s, w), ""); got != s {
			t.Errorf("width %d: wrapping lost text: %q", w, got)
		}
	}
}

func TestFramesStayAlignedWithWideNames(t *testing.T) {
	d, _ := syntheticTree(t)
	root := filepath.Join("/synthetic", kanji)
	var files []File
	for i := 0; i < 8; i++ {
		files = append(files, File{Path: filepath.Join(root, mixed+itoa(i), strings.Repeat(kanji, 20)+".bin"), Size: 1})
	}
	d.roots = []string{root}
	d.BuildTree(files, d.roots)
	counts := &Counters{}
	for _, f := range files {
		v := Verdict{Path: f.Path, Token: TokenMissing, Outcome: OutcomeMissing, Size: 1}
		counts.Add(v)
		d.tree.begin(v.Path)
		d.tree.finish(v)
		d.CommitVerdict(v, v.Render(d.c))
	}
	d.ShowResults(results{counts: counts, roots: d.roots, status: 2})
	for _, tree := range []bool{true, false} {
		d.treeMode.Store(tree)
		for _, menu := range []bool{false, true} {
			if menu {
				d.setMenu(menuState{open: true, title: strings.Repeat(kanji, 3), lines: []string{d.menuPath(files[0].Path)}, buttons: []string{"OK"}})
			} else {
				d.clearMenu()
			}
			for cols := 80; cols <= 140; cols += 7 {
				for i, row := range d.renderDashboard(40, cols) {
					edge := strings.HasPrefix(ansiPattern.ReplaceAllString(row, ""), bV)
					if n := visibleLen(row); n > cols || edge && n != cols {
						t.Fatalf("tree=%v menu=%v %d cols: row %d takes %d cells: %q", tree, menu, cols, i, n, row)
					}
				}
			}
		}
	}
}

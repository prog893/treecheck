package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeResults builds a Display already in its results state, which is what the
// post-run view renders from now that the live view and the results view share
// one frame.
func TestAssessSanitizesErrorText(t *testing.T) {
	f := Failure{Outcome: OutcomeIOError, Err: errors.New("bad\033[2Jname")}
	for _, line := range assess(f, forensics{fileOK: true, fileMode: 0o644}) {
		if strings.ContainsRune(line, '\033') {
			t.Errorf("assessment carries a control byte: %q", line)
		}
	}
}

func TestGatherUsesCheckedPath(t *testing.T) {
	real := filepath.Join(t.TempDir(), "f.bin")
	if err := os.WriteFile(real, []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real+hashExt, []byte(sha256Hex("one")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fo := gather(Failure{
		Path:      "/synthetic/alias/f.bin",
		CheckPath: real,
		Outcome:   OutcomeMismatch,
	})
	if !fo.fileOK || !fo.sideOK {
		t.Errorf("forensics did not open the checked path: %+v", fo)
	}
}

func TestScopedCreateAndRecreateSidecars(t *testing.T) {
	root := t.TempDir()
	scope := filepath.Join(root, "inside")
	outside := filepath.Join(root, "outside")
	for _, dir := range []string{scope, outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := []File{
		{Path: filepath.Join(scope, "mismatch.bin"), Size: 3},
		{Path: filepath.Join(scope, "missing.bin"), Size: 3},
		{Path: filepath.Join(outside, "untouched.bin"), Size: 3},
	}
	for _, f := range files {
		if err := os.WriteFile(f.Path, []byte("abc"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(files[0].Path+hashExt, []byte(sha256Hex("old")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	d := NewDisplay(NewRenderer(devnull), newColors(false), 1, len(files), 9,
		[]string{root}, "Verify only", true)
	d.BuildTree(files, []string{root})
	counts := &Counters{}
	for _, f := range files {
		v := checkFile(context.Background(), f, checkOpts{}, make([]byte, 64), nil, nil)
		counts.Add(v)
		d.CommitVerdict(v, v.Render(d.c))
	}
	d.ShowResults(results{counts: counts, roots: d.roots, status: 1})

	if got := len(d.filesUnder(scope)); got != 2 {
		t.Fatalf("scope contains %d files, want 2", got)
	}
	inScope := actionScope{path: scope, files: d.filesUnder(scope), folder: true}
	d.tree.toggle(scope)
	d.processFiles(d.filesFor(inScope, scopeCreateMissing), scopeCreateMissing)
	if row, ok := findRow(d.tree.rows(nil), filepath.Base(scope)); !ok || !row.expanded {
		t.Fatalf("rescan collapsed the open folder: %+v, %v", row, ok)
	}
	if got, err := readSidecar(files[1].Path + hashExt); err != nil || got != sha256Hex("abc") {
		t.Fatalf("missing sidecar = %q, %v", got, err)
	}
	if got, err := readSidecar(files[0].Path + hashExt); err != nil || got != sha256Hex("old") {
		t.Fatalf("create-missing overwrote existing sidecar: %q, %v", got, err)
	}
	if d.res.counts.Mismatch != 1 || d.res.counts.Missing != 1 {
		t.Fatalf("refreshed counts = %+v", d.res.counts)
	}
	var missingFilter int
	for i, filter := range statFilters {
		if filter.label == "missing sidecar" {
			missingFilter = i
		}
	}
	d.statSel.Store(int32(missingFilter))
	rootRows := d.tree.rows(nil)
	if stats, ok := d.tree.stats(rootRows[0].path, nil); !ok || stats.inflight != 0 {
		t.Fatalf("rebuilt tree inflight count = %+v, found=%v", stats, ok)
	}
	detail := strings.Join(d.folderLines(rootRows[0].path), "\n")
	if !strings.Contains(detail, "filter: missing sidecar") ||
		!strings.Contains(detail, "1 of 3 files in this folder match") {
		t.Fatalf("directory stats did not distinguish scope from filter:\n%s", detail)
	}

	d.processFiles(d.filesFor(inScope, scopeRecreate), scopeRecreate)
	if got, err := readSidecar(files[0].Path + hashExt); err != nil || got != sha256Hex("abc") {
		t.Fatalf("recreated sidecar = %q, %v", got, err)
	}
	if d.res.counts.Mismatch != 0 || d.res.counts.Created != 2 {
		t.Fatalf("recreated counts = %+v", d.res.counts)
	}
	if _, err := os.Stat(files[2].Path + hashExt); !os.IsNotExist(err) {
		t.Fatalf("out-of-scope sidecar changed: %v", err)
	}
}

func fakeResults(n int) *Display {
	fs := make([]Failure, 0, n)
	for i := 0; i < n; i++ {
		switch i % 3 {
		case 0:
			fs = append(fs, Failure{
				Path: "/synthetic/vol1/alpha" + itoa(i) + ".bin", Token: TokenMismatch,
				Outcome: OutcomeMismatch, Size: 2 << 30,
				Recorded: strings.Repeat("a", 64), Computed: strings.Repeat("b", 64),
			})
		case 1:
			fs = append(fs, Failure{
				Path: "/synthetic/vol1/beta" + itoa(i) + ".bin", Token: TokenIOError,
				Outcome: OutcomeIOError, Err: os.ErrPermission,
			})
		default:
			fs = append(fs, Failure{
				Path: "/synthetic/vol1/gamma" + itoa(i) + ".bin", Token: TokenMissing,
				Outcome: OutcomeMissing,
			})
		}
	}
	// Rendered, never painted: the renderer points at the null device so a
	// test that only inspects the frame does not scribble on the test output.
	devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		panic(err)
	}
	d := NewDisplay(NewRenderer(devnull), newColors(false), 4, 500, 0,
		[]string{"/synthetic/vol1"}, "Verify only", true)
	d.ShowResults(results{
		counts: &Counters{
			Scanned: 500, OK: 500 - n, Failures: fs,
			Mismatch: countOutcome(fs, OutcomeMismatch),
			IOErr:    countOutcome(fs, OutcomeIOError),
			Missing:  countOutcome(fs, OutcomeMissing),
		},
		roots:   []string{"/synthetic/vol1"},
		mode:    "Verify only",
		elapsed: 62,
		status:  1,
	})
	return d
}

// TestReviewGeometry is the same property the dashboard has to hold: every row
// exactly fits the screen and the frame never exceeds its height. A row one
// cell too wide wraps and shifts everything below it.
func TestReviewGeometry(t *testing.T) {
	for _, size := range []struct{ rows, cols int }{
		{30, 100}, {24, 80}, {50, 200}, {14, 60}, {10, 40}, {9, 100}, {40, 41},
	} {
		for _, n := range []int{1, 5, 200} {
			d := fakeResults(n)
			d.SelectLast()
			frame := d.renderDashboard(size.rows, size.cols)
			if len(frame) > size.rows {
				t.Errorf("%dx%d n=%d: %d rows, screen has %d",
					size.rows, size.cols, n, len(frame), size.rows)
			}
			for i, row := range frame {
				if w := visibleLen(row); w > size.cols {
					t.Errorf("%dx%d n=%d: row %d is %d wide, screen is %d\n%q",
						size.rows, size.cols, n, i, w, size.cols, row)
				}
			}
		}
	}
}

// TestReviewKeepsSelectionVisible: with more problems than rows, the selected
// row has to stay on screen or the keys move something the reader cannot see.
func TestReviewKeepsSelectionVisible(t *testing.T) {
	d := fakeResults(200)
	for _, sel := range []int{0, 1, 50, 150, 199} {
		d.SelectFirst()
		d.Move(sel)
		frame := d.renderDashboard(30, 100)
		found := false
		for _, row := range frame {
			if strings.Contains(row, "▸") {
				found = true
			}
		}
		if !found {
			t.Errorf("selection %d is not on screen", sel)
		}
	}
}

// TestAssessSeparatesEditFromCorruption is the judgement this screen exists to
// make. A mismatch alone does not say whether to restore from backup or to
// re-create the sidecar, and the timestamps are what separate the two.
func TestAssessSeparatesEditFromCorruption(t *testing.T) {
	base := time.Date(2026, 9, 15, 12, 0, 0, 0, time.UTC)
	f := Failure{Outcome: OutcomeMismatch, Recorded: sha256Hex("old")}

	edited := assess(f, forensics{fileOK: true, sideOK: true,
		sideMod: base, fileMod: base.Add(2 * time.Hour)})
	if !strings.Contains(strings.Join(edited, " "), "edit") {
		t.Errorf("a file rewritten after its sidecar should read as an edit: %v", edited)
	}

	rotted := assess(f, forensics{fileOK: true, sideOK: true,
		sideMod: base, fileMod: base})
	if !strings.Contains(strings.Join(rotted, " "), "corruption") {
		t.Errorf("unchanged timestamp with changed contents should read as corruption: %v", rotted)
	}

	// Sub-second skew is not evidence of anything, and must not be reported
	// as "0s newer".
	skew := assess(f, forensics{fileOK: true, sideOK: true,
		sideMod: base.Add(300 * time.Millisecond), fileMod: base})
	joined := strings.Join(skew, " ")
	if strings.Contains(joined, "0s") {
		t.Errorf("sub-second skew reported as a duration: %v", skew)
	}
	if !strings.Contains(joined, "corruption") {
		t.Errorf("sub-second skew should read as the unchanged-timestamp case: %v", skew)
	}
}

// TestAssessNamesTheRemedy: every category has to end with what to do, because
// a screen that only restates the problem sends the reader back to the docs.
func TestAssessNamesTheRemedy(t *testing.T) {
	base := time.Now()
	cases := []struct {
		name string
		f    Failure
		fo   forensics
		want string
	}{
		{"no sidecar", Failure{Outcome: OutcomeMissing}, forensics{fileOK: true}, "create one"},
		{"empty sidecar", Failure{Outcome: OutcomeMissing},
			forensics{fileOK: true, sideOK: true, sideSize: 0}, "create it again"},
		{"junk sidecar", Failure{Outcome: OutcomeMismatch},
			forensics{fileOK: true, sideOK: true, sideSize: 12}, "recreate the sidecar"},
		{"edited", Failure{Outcome: OutcomeMismatch, Recorded: "x"},
			forensics{fileOK: true, sideOK: true, sideMod: base, fileMod: base.Add(time.Hour)}, "recreate the sidecar"},
		{"corrupt", Failure{Outcome: OutcomeMismatch, Recorded: "x"},
			forensics{fileOK: true, sideOK: true, sideMod: base, fileMod: base}, "restore"},
		{"unreadable", Failure{Outcome: OutcomeIOError},
			forensics{fileOK: true, fileMode: 0o000}, "permissions"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := strings.Join(assess(tc.f, tc.fo), " ")
			if got == "" {
				t.Fatal("no assessment at all")
			}
			if !strings.Contains(got, tc.want) {
				t.Errorf("assessment does not mention %q: %s", tc.want, got)
			}
		})
	}
}

// TestDecodeKey covers the escape sequences, which arrive as several bytes and
// are the easy half to get wrong.
func TestDecodeKey(t *testing.T) {
	for _, tc := range []struct {
		in   []byte
		want key
	}{
		{[]byte("\x1b[A"), keyUp},
		{[]byte("\x1b[B"), keyDown},
		{[]byte("\x1b[H"), keyHome},
		{[]byte("\x1b[F"), keyEnd},
		{[]byte("k"), keyUp},
		{[]byte("j"), keyDown},
		{[]byte("g"), keyHome},
		{[]byte("G"), keyEnd},
		{[]byte("q"), keyQuit},
		{[]byte("p"), keyPause},
		{[]byte(" "), keyBand},
		{[]byte("\t"), keyFocus},
		// A bare ESC is not quit. It is the first byte of every arrow key, and
		// a short read would otherwise end the session on an arrow press.
		{[]byte("\x1b"), keyNone},
		{[]byte("z"), keyNone},
	} {
		if got := decodeKey(tc.in); got != tc.want {
			t.Errorf("decodeKey(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func countOutcome(fs []Failure, o Outcome) int {
	n := 0
	for _, f := range fs {
		if f.Outcome == o {
			n++
		}
	}
	return n
}

// TestDecodeKeysStream: a terminal delivers bytes, not keys. Holding an arrow
// key puts several sequences in one read, and a read can end mid-sequence.
func TestDecodeKeysStream(t *testing.T) {
	// Several keys in one read, all of them delivered.
	keys, rest := decodeKeys([]byte("\x1b[B\x1b[Bjq"))
	want := []key{keyDown, keyDown, keyDown, keyQuit}
	if len(rest) != 0 {
		t.Errorf("leftover bytes %q", rest)
	}
	if len(keys) != len(want) {
		t.Fatalf("got %v, want %v", keys, want)
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Fatalf("got %v, want %v", keys, want)
		}
	}

	// A sequence split across two reads survives the boundary.
	keys, rest = decodeKeys([]byte("j\x1b["))
	if len(keys) != 1 || keys[0] != keyDown {
		t.Fatalf("first half: got %v", keys)
	}
	if string(rest) != "\x1b[" {
		t.Fatalf("incomplete sequence not carried: %q", rest)
	}
	keys, rest = decodeKeys(append(rest, 'A'))
	if len(keys) != 1 || keys[0] != keyUp || len(rest) != 0 {
		t.Fatalf("second half: got %v rest %q", keys, rest)
	}

	// The tilde of a page key is consumed with it, not left to decode alone.
	keys, rest = decodeKeys([]byte("\x1b[5~\x1b[6~"))
	if len(keys) != 2 || keys[0] != keyPageUp || keys[1] != keyPageDown || len(rest) != 0 {
		t.Fatalf("page keys: got %v rest %q", keys, rest)
	}

	// A sequence that never completes cannot stall every later key.
	_, rest = decodeKeys([]byte("\x1b[" + strings.Repeat("\x1b", maxPendingKeyBytes)))
	if len(rest) > maxPendingKeyBytes {
		t.Errorf("pending bytes grew without bound: %d", len(rest))
	}
}

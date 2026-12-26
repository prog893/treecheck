package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func actionFixture(t *testing.T) (*Display, []File) {
	t.Helper()
	d, files := syntheticTree(t)
	verdicts := []Verdict{
		{Path: files[0].Path, Token: TokenMismatch, Outcome: OutcomeMismatch, Size: 1,
			Recorded: strings.Repeat("a", 64), Computed: strings.Repeat("b", 64)},
		{Path: files[1].Path, Token: TokenMissing, Outcome: OutcomeMissing, Size: 1},
		{Path: files[2].Path, Token: TokenOK, Outcome: OutcomeOK, Size: 1},
	}
	counts := &Counters{}
	for _, v := range verdicts {
		counts.Add(v)
		d.tree.begin(v.Path)
		d.tree.finish(v)
		d.CommitVerdict(v, v.Render(d.c))
	}
	d.ShowResults(results{counts: counts, roots: d.roots, status: 1})
	return d, files
}

func TestFolderActionShowsFullBreakdownWithoutFilter(t *testing.T) {
	d, _ := actionFixture(t)
	scope, ok := d.selectedScope()
	if !ok || !scope.folder {
		t.Fatalf("scope = %+v, %v, want the selected folder", scope, ok)
	}
	title, lines, buttons, acts := d.actionModalContent(scope)
	if title != "folder actions" {
		t.Fatalf("title = %q", title)
	}
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"3 files in subtree", "1 mismatched",
		"1 without sidecar", "1 verified"} {
		if !strings.Contains(joined, want) {
			t.Errorf("breakdown missing %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "filter:") {
		t.Errorf("unfiltered breakdown mentions a filter:\n%s", joined)
	}
	all := strings.Join(buttons, " ")
	for _, want := range []string{"Rescan 3", "Create 1 sidecar", "Recreate 1 sidecar", "Close"} {
		if !strings.Contains(all, want) {
			t.Errorf("buttons missing %q: %s", want, all)
		}
	}
	if strings.Contains(all, "Stats") {
		t.Errorf("stats is still a button: %s", all)
	}
	if len(acts) != len(buttons) {
		t.Fatalf("%d actions for %d buttons", len(acts), len(buttons))
	}
}

func TestFolderActionNamesTheFilter(t *testing.T) {
	d, _ := actionFixture(t)
	for i, f := range statFilters {
		if f.label == "mismatched" {
			d.statSel.Store(int32(i))
		}
	}
	scope, ok := d.selectedScope()
	if !ok {
		t.Fatal("no scope")
	}
	_, lines, _, _ := d.actionModalContent(scope)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "filter: mismatched") ||
		!strings.Contains(joined, "1 of 3 files in this folder match") {
		t.Fatalf("filter not described in the action modal:\n%s", joined)
	}
}

func TestBandFocusOpensFileDetailsWithActions(t *testing.T) {
	d, files := actionFixture(t)
	d.focus.Store(focusBand)
	scope, ok := d.selectedScope()
	if !ok || scope.folder || scope.path != files[0].Path {
		t.Fatalf("band scope = %+v, %v", scope, ok)
	}
	title, lines, buttons, acts := d.actionModalContent(scope)
	if title != "file details" {
		t.Fatalf("title = %q", title)
	}
	if !contains(lines, strings.Repeat("a", 64)) {
		t.Fatalf("file details lost the recorded digest:\n%s", strings.Join(lines, "\n"))
	}
	if !strings.Contains(strings.Join(buttons, " "), "Recreate") || len(acts) != len(buttons) {
		t.Fatalf("file details have no actions: %v", buttons)
	}
}

func TestContextMenuKeepsTheDashboardVisible(t *testing.T) {
	d, _ := actionFixture(t)
	devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	d.screen = NewScreen(devnull, 30, 100)
	d.screen.Enter()
	defer d.screen.Leave()

	d.setMenu(menuState{
		open: true, title: "folder actions",
		lines:   []string{"a folder", "with details"},
		buttons: []string{"Rescan", "Close"},
	})
	frame := d.renderDashboard(30, 100)
	if len(frame) != 30 {
		t.Fatalf("frame has %d rows, want 30", len(frame))
	}
	for i, row := range frame {
		if w := visibleLen(row); w > 100 {
			t.Errorf("row %d is %d cells wide", i, w)
		}
	}
	joined := strings.Join(frame, "\n")
	if !strings.Contains(joined, "folder actions") || !strings.Contains(joined, "[ Rescan ]") {
		t.Fatalf("menu not drawn:\n%s", joined)
	}
	if !strings.Contains(frame[0], "treecheck") {
		t.Fatal("context menu erased the dashboard header")
	}
	if !strings.Contains(joined, "needs attention") {
		t.Fatal("context menu covered the problem band")
	}
	menuRow := -1
	for i, row := range frame {
		if strings.Contains(row, "folder actions") {
			menuRow = i
			break
		}
	}
	if menuRow < 0 || !strings.HasPrefix(frame[menuRow], bV) {
		t.Fatalf("menu broke the pane border at row %d: %q", menuRow, frame[menuRow])
	}
	if menuRow > 0 && strings.Contains(frame[menuRow-1], "vault-") {
		t.Errorf("no blank row before the menu: %q", frame[menuRow-1])
	}
}

func TestBandFocusMenuLeavesBandVisible(t *testing.T) {
	d, _ := actionFixture(t)
	d.focus.Store(focusBand)
	d.setMenu(menuState{
		open: true, title: "file details",
		lines:   []string{"a file", "with evidence"},
		buttons: []string{"Rescan", "Close"},
	})
	frame := d.renderDashboard(30, 100)
	joined := strings.Join(frame, "\n")
	if !strings.Contains(joined, "needs attention") {
		t.Fatal("menu covered the problem band")
	}
	for i, row := range frame {
		if strings.Contains(row, "file details") {
			if i < 8 {
				t.Fatalf("menu anchored at row %d, away from the selected band row", i)
			}
			return
		}
	}
	t.Fatal("menu not drawn")
}

func TestFileDetailsShowCreatedAndModified(t *testing.T) {
	d, _ := actionFixture(t)
	path := filepath.Join(t.TempDir(), "f.bin")
	if err := os.WriteFile(path, []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	lines := d.detailPane(0, 80, Failure{Path: path, Outcome: OutcomeMismatch})
	joined := strings.Join(lines, "\n")
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// The platforms offer different second timestamps, each under its own name.
	_, label := fileBirth(fi)
	if !strings.Contains(joined, " "+padRight(label, 8)+"  2") || !strings.Contains(joined, " modified  2") {
		t.Fatalf("dates are missing:\n%s", joined)
	}
	if strings.Contains(joined, "mode ") {
		t.Fatalf("uninteresting mode still shown:\n%s", joined)
	}
}

// scannedFixture is a display over real files, each holding "abc", scanned
// once. sidecars gives each file's sidecar contents; nil means no sidecar.
func scannedFixture(t *testing.T, sidecars []*string) (*Display, []File) {
	t.Helper()
	root := t.TempDir()
	files := make([]File, len(sidecars))
	for i, sc := range sidecars {
		files[i] = File{Path: filepath.Join(root, "f"+string(rune('a'+i))+".bin"), Size: 3}
		if err := os.WriteFile(files[i].Path, []byte("abc"), 0o644); err != nil {
			t.Fatal(err)
		}
		if sc != nil {
			if err := os.WriteFile(files[i].Path+hashExt, []byte(*sc), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { devnull.Close() })
	d := NewDisplay(NewRenderer(devnull), newColors(false), 4, len(files), int64(3*len(files)),
		[]string{root}, "Verify only", true)
	d.BuildTree(files, []string{root})
	counts := &Counters{}
	for _, f := range files {
		v := checkFile(context.Background(), f, checkOpts{}, make([]byte, 64), nil, nil)
		counts.Add(v)
		d.CommitVerdict(v, v.Render(d.c))
	}
	d.ShowResults(results{counts: counts, roots: d.roots,
		status: counts.ExitCode(false, false, false, false)})
	return d, files
}

func names(files []File) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = filepath.Base(f.Path)
	}
	return out
}

func TestActionsTouchOnlyTheFilesTheyCount(t *testing.T) {
	good, wrong, junk, empty := sha256Hex("abc"), sha256Hex("old"), "not a digest", ""
	d, files := scannedFixture(t, []*string{&good, &wrong, &junk, &empty, nil})
	s := actionScope{path: d.roots[0], files: files, folder: true}
	for act, want := range map[scopeAction][]string{
		scopeRescan:        {"fa.bin", "fb.bin", "fc.bin", "fd.bin", "fe.bin"},
		scopeCreateMissing: {"fd.bin", "fe.bin"},
		scopeRecreate:      {"fb.bin", "fc.bin"},
	} {
		if got := names(d.filesFor(s, act)); !reflect.DeepEqual(got, want) {
			t.Errorf("action %d applies to %v, want %v", act, got, want)
		}
	}

	// A verified file that rots after the scan must keep the digest that
	// proves it when the folder around it is recreated.
	if err := os.WriteFile(files[0].Path, []byte("rot"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.processFiles(d.filesFor(s, scopeRecreate), scopeRecreate)
	for i, want := range []string{good, good, good, empty} {
		if got, err := readSidecar(files[i].Path + hashExt); err != nil || got != want {
			t.Errorf("sidecar %d = %q, %v, want %q", i, got, err, want)
		}
	}
	if _, err := os.Stat(files[4].Path + hashExt); !os.IsNotExist(err) {
		t.Errorf("recreate wrote a sidecar it did not count: %v", err)
	}
	if n := d.res.counts.Created; n != 2 {
		t.Errorf("created = %d, want 2", n)
	}
}

func TestRescanNeverWritesAndUpdatesTheStatus(t *testing.T) {
	good := sha256Hex("abc")
	d, files := scannedFixture(t, []*string{&good, &good})
	if d.res.status != 0 {
		t.Fatalf("clean fixture has status %d", d.res.status)
	}
	wrong := sha256Hex("old")
	if err := os.WriteFile(files[0].Path+hashExt, []byte(wrong), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(files[1].Path + hashExt); err != nil {
		t.Fatal(err)
	}
	// Evidence read before the rescan must not be shown after it.
	d.forensicsFor(Failure{Path: files[1].Path, Outcome: OutcomeMissing})
	if err := os.WriteFile(files[1].Path, []byte("longer"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.processFiles(files, scopeRescan)
	if fo := d.forensicsFor(Failure{Path: files[1].Path, Outcome: OutcomeMissing}); fo.fileSize != 6 {
		t.Errorf("details show the size from before the rescan: %d", fo.fileSize)
	}
	if got, err := readSidecar(files[0].Path + hashExt); err != nil || got != wrong {
		t.Errorf("rescan changed a sidecar: %q, %v", got, err)
	}
	if _, err := os.Stat(files[1].Path + hashExt); !os.IsNotExist(err) {
		t.Errorf("rescan created a sidecar: %v", err)
	}
	if c := d.res.counts; c.Mismatch != 1 || c.Missing != 1 || d.res.status != 1 {
		t.Errorf("after rescan: %+v, status %d", c, d.res.status)
	}
}

func TestCanceledActionKeepsEarlierVerdicts(t *testing.T) {
	good, wrong := sha256Hex("abc"), sha256Hex("old")
	d, files := scannedFixture(t, []*string{&good, &wrong, nil})
	// Sparse, and far more than can be hashed before the cancellation lands,
	// so the action is stopped part-way through this file.
	if err := os.Truncate(files[1].Path, 16<<30); err != nil {
		t.Skipf("no large sparse files here: %v", err)
	}
	quit := make(chan struct{})
	d.quit = quit
	time.AfterFunc(50*time.Millisecond, func() { close(quit) })
	d.processFiles(files, scopeRescan)
	c := d.res.counts
	if c.Scanned != 3 || c.OK != 1 || c.Mismatch != 1 || c.Missing != 1 || c.Unreached != 0 {
		t.Errorf("canceled action changed the counts: %+v", c)
	}
	if got := d.verdicts[files[1].Path].Computed; got != good {
		t.Errorf("the canceled file was hashed to the end: %s", got)
	}
}

func TestCreateMissingKeepsASidecarThatAppearedSinceTheScan(t *testing.T) {
	d, files := scannedFixture(t, []*string{nil})
	wrong := sha256Hex("old")
	if err := os.WriteFile(files[0].Path+hashExt, []byte(wrong), 0o644); err != nil {
		t.Fatal(err)
	}
	d.processFiles(files, scopeCreateMissing)
	if got, err := readSidecar(files[0].Path + hashExt); err != nil || got != wrong {
		t.Errorf("create missing replaced a sidecar: %q, %v", got, err)
	}
	if d.res.counts.Mismatch != 1 {
		t.Errorf("the disagreement was not reported: %+v", d.res.counts)
	}
}

func TestActionKeepsProblemOrderAndSelection(t *testing.T) {
	d, files := scannedFixture(t, make([]*string, 20))
	d.focus.Store(focusBand)
	d.SelectLast()
	d.processFiles(files[:1], scopeRescan)
	for i, f := range d.res.counts.Failures {
		if f.Path != files[i].Path {
			t.Fatalf("problem %d is %s, want %s", i, f.Path, files[i].Path)
		}
	}
	if s, ok := d.selectedScope(); !ok || s.path != files[19].Path {
		t.Fatalf("selection moved to %+v, %v", s, ok)
	}
	// Repairing the selected last row must leave a row Enter can open.
	d.processFiles(files[15:], scopeCreateMissing)
	if s, ok := d.selectedScope(); !ok || s.path != files[14].Path {
		t.Fatalf("selection after the list shrank = %+v, %v", s, ok)
	}
}

func TestPromptNeverHidesWhatItIsAbout(t *testing.T) {
	d, files := actionFixture(t)
	long := filepath.Join("/synthetic", strings.Repeat("deep/", 30), "final-name.bin")
	for _, lines := range [][]string{
		d.detailPane(0, 80, Failure{Path: long, Outcome: OutcomeMismatch}),
		d.fileDetailLines(long),
	} {
		if !strings.Contains(lines[0], "final-name.bin") {
			t.Errorf("prompt cut off the file name: %q", lines[0])
		}
	}
	// Wherever the pane is said to have room, all of the prompt is on screen.
	title, lines, buttons, _ := d.actionModalContent(d.scopeForPath(files[0].Path))
	fitted := 0
	for cols := 60; cols <= 200; cols += 5 {
		for rows := 16; rows <= 60; rows += 4 {
			d.setMenu(menuState{open: true, title: title, lines: lines, buttons: buttons})
			frame := strings.Join(d.renderDashboard(rows, cols), "\n")
			if !d.menuFits(lines, buttons) {
				continue
			}
			fitted++
			for _, want := range append([]string{"[ Close ]"}, lines...) {
				if !strings.Contains(frame, strings.TrimRight(want, " ")) {
					t.Fatalf("%dx%d: prompt lost %q", rows, cols, want)
				}
			}
		}
	}
	if fitted == 0 {
		t.Fatal("the prompt never fits the pane at any size")
	}
}

func TestFullscreenPromptShowsAWholeDigestAt80Columns(t *testing.T) {
	d, files := actionFixture(t)
	title, lines, buttons, _ := d.actionModalContent(d.scopeForPath(files[0].Path))
	frame := strings.Join(modalRows(24, 80, d.c, title, lines, buttons, 0), "\n")
	if !strings.Contains(frame, strings.Repeat("a", 64)) || !strings.Contains(frame, strings.Repeat("b", 64)) {
		t.Fatalf("digest cut off:\n%s", frame)
	}
}

func TestDetailsNameTheCheckedPathBehindAnAlias(t *testing.T) {
	d, _ := actionFixture(t)
	lines := d.detailPane(0, 80, Failure{Path: "/synthetic/alias/f.bin",
		CheckPath: "/synthetic/real/f.bin", Outcome: OutcomeMismatch})
	if !contains(lines, "/synthetic/real/f.bin") {
		t.Errorf("checked path missing:\n%s", strings.Join(lines, "\n"))
	}
	lines = d.detailPane(0, 80, Failure{Path: "/synthetic/f.bin",
		CheckPath: "/synthetic/f.bin", Outcome: OutcomeMismatch})
	if contains(lines, "checked ") {
		t.Errorf("redundant checked path:\n%s", strings.Join(lines, "\n"))
	}
}

// placementFixture has enough folders to scroll the tree and enough verdicts,
// some of three lines, to scroll the log.
func placementFixture(t *testing.T) *Display {
	t.Helper()
	d, _ := syntheticTree(t)
	root := d.roots[0]
	var files []File
	for i := 0; i < 40; i++ {
		files = append(files, File{Path: filepath.Join(root, "dir-"+itoa(100+i), "f.bin"), Size: 1})
	}
	d.BuildTree(files, d.roots)
	counts := &Counters{}
	for i, f := range files {
		v := Verdict{Path: f.Path, Token: TokenOK, Size: 1}
		if i%3 == 0 {
			v = Verdict{Path: f.Path, Token: TokenMismatch, Outcome: OutcomeMismatch, Size: 1,
				Detail: []string{"recorded x", "now      y"}}
		}
		counts.Add(v)
		d.tree.begin(v.Path)
		d.tree.finish(v)
		d.CommitVerdict(v, v.Render(d.c))
	}
	d.ShowResults(results{counts: counts, roots: d.roots, status: 1})
	return d
}

func TestPromptLeavesTheSelectedRowVisible(t *testing.T) {
	// Without color the selection is a cursor, with color a highlight.
	for _, on := range []bool{false, true} {
		t.Run("color="+strconv.FormatBool(on), func(t *testing.T) { checkPlacement(t, on) })
	}
}

func checkPlacement(t *testing.T, on bool) {
	d := placementFixture(t)
	d.c = &colors{on: on}
	menu := menuState{open: true, title: "a prompt", lines: []string{"one", "two", "three"},
		buttons: []string{"Rescan", "Close"}}
	for _, tree := range []bool{true, false} {
		d.treeMode.Store(tree)
		for h := len(menu.lines) + contextMenuChrome + 1; h <= 60; h++ {
			for pos := 0; pos < 40; pos++ {
				d.treeSel.Store(int32(pos))
				d.streamOff.Store(int64(pos))
				d.clearMenu()
				plain := d.leftPane(h, 80, true)
				first, last := d.cursorRows(plain)
				if first < 0 {
					t.Fatalf("tree=%v h=%d pos=%d: no selection drawn", tree, h, pos)
				}
				d.setMenu(menu)
				rows := d.leftPane(h, 80, true)
				if len(rows) != h {
					t.Fatalf("tree=%v h=%d pos=%d: %d rows", tree, h, pos, len(rows))
				}
				at, top, bottom := -1, -1, -1
				for i, row := range rows {
					switch {
					case row == plain[first]:
						at = i
					case strings.Contains(row, "a prompt"):
						top = i
					case strings.HasPrefix(row, bBL):
						bottom = i
					}
				}
				if at < 0 || top < 0 || bottom-top != len(menu.lines)+4 {
					t.Fatalf("tree=%v h=%d pos=%d: selection at %d, prompt %d-%d:\n%s",
						tree, h, pos, at, top, bottom, strings.Join(rows, "\n"))
				}
				// Against the selection, not merely somewhere in the pane.
				below, above := top-at-(last-first), at-bottom
				if below != 2 && above != 2 && h > len(menu.lines)+contextMenuChrome+3 {
					t.Fatalf("tree=%v h=%d pos=%d: prompt is %d below, %d above the selection:\n%s",
						tree, h, pos, below, above, strings.Join(rows, "\n"))
				}
			}
		}
	}
}

func TestPromptMakesRoomForAWholeLogVerdict(t *testing.T) {
	d := placementFixture(t)
	d.treeMode.Store(false)
	d.streamOff.Store(int64(len(d.logGroups()) - 1)) // the first, of three lines
	lines, buttons := []string{"one", "two", "three"}, []string{"Rescan", "Close"}
	d.setMenu(menuState{open: true, title: "a prompt", lines: lines, buttons: buttons})
	fitted := 0
	for rows := 16; rows <= 50; rows++ {
		d.renderDashboard(rows, 120)
		if !d.menuFits(lines, buttons) {
			continue
		}
		fitted++
		first, last := d.cursorRows(d.leftPane(int(d.paneH.Load()), int(d.paneW.Load()), true))
		if last-first != 2 {
			t.Errorf("%d rows: the prompt leaves %d of 3 selected lines", rows, last-first+1)
		}
	}
	if fitted == 0 {
		t.Fatal("the prompt never fits")
	}
}

func TestReplacementNeverCreates(t *testing.T) {
	for want, prior := range map[bool]*Verdict{true: {Outcome: OutcomeMissing}, false: {Outcome: OutcomeMismatch}} {
		if got := mayCreate(prior); got != want {
			t.Errorf("mayCreate(%+v) = %v", prior, got)
		}
	}
	if !mayCreate(nil) {
		t.Error("a run from the command line cannot create")
	}
}

func TestHealthyFileDetailsMatchTheFailureView(t *testing.T) {
	good := sha256Hex("abc")
	d, files := scannedFixture(t, []*string{&good})
	joined := strings.Join(d.fileDetailLines(files[0].Path), "\n")
	for _, want := range []string{"size      3 bytes\n", "modified  ", "sidecar   ", "result    ok"} {
		if !strings.Contains(joined, want) {
			t.Errorf("details lack %q:\n%s", want, joined)
		}
	}
}

func TestLongPathDoesNotPushThePromptOutOfThePane(t *testing.T) {
	d := placementFixture(t)
	long := "/synthetic/" + strings.Repeat("deep/", 30) + "final-name"
	d.renderDashboard(40, 106)
	lines := []string{" " + d.menuPath(long), "why"}
	if !strings.HasSuffix(lines[0], "final-name") || !d.menuFits(lines, []string{"OK"}) {
		t.Errorf("prompt does not fit a %d cell pane: %q", d.paneW.Load(), lines[0])
	}
}

func TestRecreateLeavesWhatChangedSinceTheScan(t *testing.T) {
	good, wrong, junk := sha256Hex("abc"), sha256Hex("old"), "not a digest"
	other := sha256Hex("other")
	d, files := scannedFixture(t, []*string{&wrong, &wrong, &wrong, &junk})
	s := actionScope{path: d.roots[0], files: files, folder: true}
	agreed := d.filesFor(s, scopeRecreate)
	if len(agreed) != 4 {
		t.Fatalf("recreate applies to %v", names(agreed))
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(files[0].Path+hashExt, good)  // corrected elsewhere
	write(files[1].Path+hashExt, other) // replaced by another record
	write(files[2].Path, "new")         // the file itself was rewritten
	write(files[3].Path+hashExt, other) // junk became a digest
	d.processFiles(agreed, scopeRecreate)
	for i, want := range []string{good, other, wrong, other} {
		if got, err := readSidecar(files[i].Path + hashExt); err != nil || got != want {
			t.Errorf("sidecar %d = %q, %v, want %q", i, got, err, want)
		}
	}
	if c := d.res.counts; c.OK != 1 || c.Mismatch != 3 || c.Created != 0 {
		t.Errorf("verdicts do not describe what is there now: %+v", c)
	}
	if v := d.verdicts[files[1].Path]; !contains(v.Detail, "no sidecar was written") {
		t.Errorf("nothing says why: %q", v.Detail)
	}
}

func TestFailedRecreateKeepsTheOldDigest(t *testing.T) {
	wrong := sha256Hex("old")
	d, files := scannedFixture(t, []*string{&wrong})
	side := files[0].Path + hashExt
	if err := os.Chmod(side, 0o444); err != nil {
		t.Fatal(err)
	}
	if f, err := os.OpenFile(side, os.O_WRONLY, 0); err == nil {
		f.Close()
		t.Skip("permissions are not enforced for this user")
	}
	s := actionScope{path: files[0].Path, files: files}
	d.processFiles(d.filesFor(s, scopeRecreate), scopeRecreate)
	if d.res.counts.IOErr != 1 {
		t.Fatalf("write did not fail: %+v", d.res.counts)
	}
	if joined := strings.Join(d.fileDetailLines(files[0].Path), "\n"); !strings.Contains(joined, wrong) ||
		strings.Contains(joined, "suspect the device") {
		t.Errorf("details lost the old digest or blamed the file:\n%s", joined)
	}
}

// fakeSidecar fails its first write after accepting some bytes of it, or its
// first truncation.
type fakeSidecar struct {
	body     []byte
	accepts  int
	writeErr error
	truncErr error
	stuck    bool // every write after the first fails too
}

func (f *fakeSidecar) WriteAt(p []byte, off int64) (int, error) {
	err := f.writeErr
	if err != nil {
		p = p[:f.accepts]
		if f.stuck {
			f.accepts = 0
		} else {
			f.writeErr = nil
		}
	}
	if need := int(off) + len(p); need > len(f.body) {
		f.body = append(f.body, make([]byte, need-len(f.body))...)
	}
	n := copy(f.body[off:], p)
	if err != nil {
		n = 0 // as os.File reports it, whatever landed
	}
	return n, err
}

func (f *fakeSidecar) ReadAt(p []byte, off int64) (int, error) {
	n := copy(p, f.body[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (f *fakeSidecar) Truncate(n int64) error {
	if err := f.truncErr; err != nil {
		f.truncErr = nil
		return err
	}
	f.body = f.body[:n]
	return nil
}

func TestFailedWriteLeavesTheOldSidecar(t *testing.T) {
	digest, noSpace := sha256Hex("abc"), errors.New("no space")
	for name, old := range map[string]string{
		"digest": sha256Hex("old") + "\n", "long": strings.Repeat("previous ", 20), "short": "junk", "empty": "",
	} {
		before := []byte(old)
		failures := map[string]*fakeSidecar{"truncate": {truncErr: noSpace}}
		for _, accepts := range []int{0, 2, 32, 64} {
			failures["write "+itoa(accepts)] = &fakeSidecar{accepts: accepts, writeErr: noSpace}
		}
		for what, f := range failures {
			f.body = []byte(old)
			if err := writeDigest(f, before, int64(len(old)), digest); !errors.Is(err, noSpace) || string(f.body) != old {
				t.Errorf("%s, %s failed: left %q, %v", name, what, f.body, err)
			}
		}
		f := &fakeSidecar{body: []byte(old)}
		if err := writeDigest(f, before, int64(len(old)), digest); err != nil || string(f.body) != digest+"\n" {
			t.Errorf("%s: sidecar = %q, %v", name, f.body, err)
		}
	}
	f := &fakeSidecar{body: []byte("junk"), accepts: 2, writeErr: noSpace, stuck: true}
	if err := writeDigest(f, []byte("junk"), 4, digest); err == nil ||
		!strings.Contains(err.Error(), "could not be put back") {
		t.Errorf("a failed restore went unreported: %v", err)
	}
}

func TestFailedReadBackKeepsTheOldDigest(t *testing.T) {
	old, now := sha256Hex("old"), sha256Hex("abc")
	side := filepath.Join(t.TempDir(), "f.bin"+hashExt)
	for name, body := range map[string]string{"gone": "", "junk": "not a digest", "other": sha256Hex("other")} {
		if body != "" {
			if err := os.WriteFile(side, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		v := confirmSidecar(Verdict{Path: "f.bin"}, side, now, []byte("  "+old+"\n"))
		if v.Outcome == OutcomeOK || !contains(v.Detail, old) {
			t.Errorf("%s: %+v", name, v)
		}
		d, _ := actionFixture(t)
		if pane := d.detailPane(0, 80, Failure{Path: "f.bin", Outcome: v.Outcome, Detail: v.Detail,
			Recorded: v.Recorded, Computed: v.Computed}); !contains(pane, old) {
			t.Errorf("%s: details do not show the old digest: %q", name, pane)
		}
		_ = os.Remove(side)
	}
}

func TestForceDoesNotReplaceASidecarItCannotRead(t *testing.T) {
	old := sha256Hex("old")
	d, files := scannedFixture(t, []*string{&old})
	side := files[0].Path + hashExt
	if err := os.Chmod(side, 0o200); err != nil {
		t.Fatal(err)
	}
	if f, err := os.Open(side); err == nil {
		f.Close()
		t.Skip("permissions are not enforced for this user")
	}
	if r := runCLI(t, "-c", "-f", "-n", d.roots[0]); r.code != 1 {
		t.Errorf("exit %d, want 1\n%s", r.code, r.stdout)
	}
	if err := os.Chmod(side, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := readSidecar(side); err != nil || got != old {
		t.Errorf("unreadable sidecar was replaced: %q, %v", got, err)
	}
}

func TestFileThatBecameAFIFODoesNotBlock(t *testing.T) {
	good := sha256Hex("abc")
	d, files := scannedFixture(t, []*string{&good})
	if err := os.Remove(files[0].Path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(files[0].Path, 0o644); err != nil {
		t.Skipf("no FIFOs here: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.processFiles(files, scopeRescan)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("rescan is blocked on a FIFO")
	}
	if d.res.counts.IOErr != 1 {
		t.Errorf("counts = %+v", d.res.counts)
	}
}

func TestCollapsedRootStaysCollapsedAfterAnAction(t *testing.T) {
	good := sha256Hex("abc")
	d, files := scannedFixture(t, []*string{&good})
	d.tree.toggle(d.roots[0])
	d.processFiles(files, scopeRescan)
	if rows := d.tree.rows(nil); len(rows) != 1 || rows[0].expanded {
		t.Errorf("rescan opened a closed root: %+v", rows)
	}
}

func TestLogScrollStopsAtTheOldestVerdict(t *testing.T) {
	d := placementFixture(t)
	d.treeMode.Store(false)
	for name, reach := range map[string]func(){"home": d.ScrollHome, "scroll": func() { d.Scroll(-1000) }} {
		reach()
		oldest := d.selectedLogPath()
		d.Scroll(1)
		if d.selectedLogPath() == oldest {
			t.Errorf("%s: the next step down did nothing", name)
		}
	}
}

func TestActionsSkipFilesThatChangedWithoutADigestToCompare(t *testing.T) {
	junk := "not a digest"
	big := strings.Repeat("x", maxSidecarBytes+1)
	d, files := scannedFixture(t, []*string{&junk, &junk, &big, nil, nil})
	s := actionScope{path: d.roots[0], files: files, folder: true}
	recreate, create := d.filesFor(s, scopeRecreate), d.filesFor(s, scopeCreateMissing)
	if len(create) != 2 {
		t.Fatalf("create missing applies to %v", names(create))
	}
	for path, body := range map[string]string{
		files[0].Path + hashExt: "different junk", // another unusable sidecar
		files[1].Path:           "rewritten",      // the source changed
		files[3].Path:           "successor",      // likewise, with no sidecar
	} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	d.processFiles(create, scopeCreateMissing)
	if _, err := os.Stat(files[3].Path + hashExt); !os.IsNotExist(err) {
		t.Errorf("a file that was never scanned got a sidecar: %v", err)
	}
	if got, err := readSidecar(files[4].Path + hashExt); err != nil || got != sha256Hex("abc") {
		t.Errorf("unchanged file: sidecar = %q, %v", got, err)
	}
	// Offered again on the refreshed verdict, the same file goes through.
	d.processFiles(d.filesFor(s, scopeCreateMissing), scopeCreateMissing)
	if got, err := readSidecar(files[3].Path + hashExt); err != nil || got != sha256Hex("successor") {
		t.Errorf("second attempt: sidecar = %q, %v", got, err)
	}

	d.processFiles(recreate, scopeRecreate)
	for i, want := range []string{"different junk", junk} {
		if got, _ := readSidecar(files[i].Path + hashExt); got != want {
			t.Errorf("sidecar %d = %q, want it left as %q", i, got, want)
		}
	}
	// The oversized sidecar did not change, so it is still replaced.
	if got, err := readSidecar(files[2].Path + hashExt); err != nil || got != sha256Hex("abc") {
		t.Errorf("unchanged oversized sidecar = %q, %v", got, err)
	}
}

func TestRescanDoesNotFollowAFileThatBecameALink(t *testing.T) {
	wrong, good := sha256Hex("old"), sha256Hex("abc")
	d, files := scannedFixture(t, []*string{&wrong})
	// A healthy pair elsewhere, linked into place of the damaged one.
	elsewhere := filepath.Join(t.TempDir(), "healthy.bin")
	for path, body := range map[string]string{elsewhere: "abc", elsewhere + hashExt: good} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, suffix := range []string{"", hashExt} {
		if err := os.Remove(files[0].Path + suffix); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere+suffix, files[0].Path+suffix); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	d.processFiles(files, scopeRescan)
	if d.res.counts.OK != 0 || d.res.status != 1 {
		t.Errorf("a link to another file was reported clean: %+v, status %d", d.res.counts, d.res.status)
	}
}

func TestDigestPresentInTheRecordedStateIsNotOverwritten(t *testing.T) {
	junk, valid := "not a digest", sha256Hex("other")
	d, files := scannedFixture(t, []*string{&junk})
	agreed := d.filesFor(actionScope{path: files[0].Path, files: files}, scopeRecreate)
	// The digest landed after the scan read the sidecar and before it recorded
	// the sidecar's state, so the state alone matches.
	if err := os.WriteFile(files[0].Path+hashExt, []byte(valid), 0o644); err != nil {
		t.Fatal(err)
	}
	agreed[0].Prior.sideState = stateOf(files[0].Path + hashExt)
	d.processFiles(agreed, scopeRecreate)
	if got, err := readSidecar(files[0].Path + hashExt); err != nil || got != valid {
		t.Errorf("valid digest was overwritten: %q, %v", got, err)
	}
}

func TestNarrowPromptShowsEverythingItHolds(t *testing.T) {
	digest := strings.Repeat("0123456789abcdef", 4)
	c := newColors(true)
	lines := []string{" file  x", "", " previous  " + c.red(digest)}
	buttons := []string{"Rescan 20", "Create missing 2", "Recreate 2", "Close"}
	for _, cols := range []int{30, 40, 60, 79, 100} {
		for sel := range buttons {
			var text strings.Builder
			for _, row := range modalRows(24, cols, c, "file details", lines, buttons, sel) {
				if visibleLen(row) > cols {
					t.Fatalf("%d cols: row is %d wide", cols, visibleLen(row))
				}
				plain := ansiPattern.ReplaceAllString(row, "")
				if i := strings.Index(plain, bV); i >= 0 {
					plain = strings.Trim(plain[i:strings.LastIndex(plain, bV)], bV+" ")
					text.WriteString(plain)
				}
			}
			if !strings.Contains(text.String(), digest) {
				t.Errorf("%d cols: digest is cut: %s", cols, text.String())
			}
			for _, b := range buttons {
				if !strings.Contains(text.String(), "[ "+b+" ]") {
					t.Errorf("%d cols: button %q is cut: %s", cols, b, text.String())
				}
			}
		}
	}
}

var ansiPattern = regexp.MustCompile("\033\\[[0-9;]*[A-Za-z]")

func TestRefusedReplacementSaysWhy(t *testing.T) {
	d, _ := actionFixture(t)
	why := "changed since the scan, so no sidecar was written"
	pane := strings.Join(d.detailPane(0, uncut, Failure{Path: "/synthetic/f.bin", Outcome: OutcomeIOError,
		Err:    &os.PathError{Op: "open", Path: "/synthetic/f.bin" + hashExt, Err: syscall.EACCES},
		Detail: []string{"sidecar could not be read", previousDigest + sha256Hex("old"), why}}), "\n")
	if !strings.Contains(pane, why) || strings.Count(pane, sha256Hex("old")) != 1 ||
		!strings.Contains(pane, "permission denied") {
		t.Errorf("details are incomplete or repeated:\n%s", pane)
	}
}

// inLimitedProcess runs the calling test again in a process of its own, where
// it may lower resource limits. In the shared process a file-size limit also
// stops the test framework from writing its log.
func inLimitedProcess(t *testing.T) bool {
	t.Helper()
	if os.Getenv("TREECHECK_LIMITED") != "" {
		return true
	}
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	cmd.Env = append(os.Environ(), "TREECHECK_LIMITED=1")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()) {
		t.Errorf("%v\n%s", err, out)
	}
	return false
}

// withFileSizeLimit makes writes stop after limit bytes, as a quota would.
func withFileSizeLimit(t *testing.T, limit uint64, f func()) {
	t.Helper()
	var old syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &old); err != nil {
		t.Fatal(err)
	}
	low := old
	low.Cur = limit
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &low); err != nil {
		t.Fatal(err)
	}
	f()
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &old); err != nil {
		t.Fatal(err)
	}
}

func TestFailedCreationIsReported(t *testing.T) {
	if !inLimitedProcess(t) {
		return
	}
	empty := ""
	for _, limit := range []uint64{0, 32} {
		d, files := scannedFixture(t, []*string{nil, &empty})
		withFileSizeLimit(t, limit, func() {
			d.processFiles(d.filesFor(actionScope{path: d.roots[0], files: files}, scopeCreateMissing), scopeCreateMissing)
		})
		if c := d.res.counts; c.IOErr != 2 || c.Created != 0 {
			t.Errorf("limit %d: %+v", limit, c)
		}
		if got, err := readSidecar(files[0].Path + hashExt); err != nil || got != "" ||
			!contains(d.verdicts[files[0].Path].Detail, "left behind") {
			t.Errorf("limit %d: %q, %v, %+v", limit, got, err, d.verdicts[files[0].Path])
		}
		// One that was there already, though empty, is not this run's to remove.
		if fi, err := os.Lstat(files[1].Path + hashExt); err != nil || fi.Size() != 0 {
			t.Errorf("limit %d: the existing empty sidecar changed: %v, %v", limit, fi, err)
		}
	}
}

func TestFreshSidecarNeverOpensAnExistingOne(t *testing.T) {
	side := filepath.Join(t.TempDir(), "f.bin"+hashExt)
	if err := os.WriteFile(side, []byte("another writer"), 0o644); err != nil {
		t.Fatal(err)
	}
	if f, err := openSidecarForWrite(side, true); !os.IsExist(err) {
		f.Close()
		t.Errorf("opened a sidecar that had appeared: %v", err)
	}
}

func TestPartialWriteRestoresTheRealSidecar(t *testing.T) {
	if !inLimitedProcess(t) {
		return
	}
	old := sha256Hex("old")
	d, files := scannedFixture(t, []*string{&old})
	agreed := d.filesFor(actionScope{path: files[0].Path, files: files}, scopeRecreate)
	// Half a digest fits, and then the write fails.
	withFileSizeLimit(t, 32, func() { d.processFiles(agreed, scopeRecreate) })
	v := d.verdicts[files[0].Path]
	if v.Outcome != OutcomeIOError || !contains(v.Detail, old) {
		t.Errorf("verdict = %+v", v)
	}
	if v.Err == nil || strings.Contains(v.Err.Error(), "could not be put back") {
		t.Errorf("restore reported as failed: %v", v.Err)
	}
	if got, err := readSidecar(files[0].Path + hashExt); err != nil || got != old {
		t.Errorf("sidecar = %q, %v, want the old digest", got, err)
	}
}

func TestLastLookBeforeReplacing(t *testing.T) {
	old, other := sha256Hex("old"), sha256Hex("other")
	for name, c := range map[string]struct {
		before string
		force  bool
		prior  *Verdict
		want   bool
	}{
		"fill an empty sidecar":          {"", false, nil, true},
		"fill one of only whitespace":    {" \n", false, nil, true},
		"filled by another writer":       {other, false, nil, false},
		"forced":                         {other, true, nil, true},
		"confirmed digest":               {old + "\n", true, &Verdict{Recorded: old}, true},
		"confirmed, then replaced":       {other, true, &Verdict{Recorded: old}, false},
		"confirmed without a digest":     {"junk", true, &Verdict{}, true},
		"create missing, filled by then": {other, false, &Verdict{}, false},
	} {
		if err := mayReplace([]byte(c.before), c.force, c.prior); (err == nil) != c.want {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRescanInACreateRunDoesNotExcuseALostSidecar(t *testing.T) {
	good, wrong := sha256Hex("abc"), sha256Hex("old")
	for _, strict := range []bool{false, true} {
		d, files := scannedFixture(t, []*string{&wrong, &good})
		d.res.create, d.res.strict = true, strict
		if err := os.Remove(files[0].Path + hashExt); err != nil {
			t.Fatal(err)
		}
		d.processFiles(files[1:], scopeRescan)
		if d.res.status != 1 {
			t.Fatalf("strict=%v: status %d with a mismatch outstanding", strict, d.res.status)
		}
		d.processFiles(files[:1], scopeRescan)
		want := 2
		if strict {
			want = 1
		}
		if d.res.counts.Mismatch != 0 || d.res.status != want {
			t.Errorf("strict=%v: status %d, want %d: %+v", strict, d.res.status, want, d.res.counts)
		}
		d.processFiles(d.filesFor(actionScope{files: files[:1]}, scopeCreateMissing), scopeCreateMissing)
		if d.res.status != 0 {
			t.Errorf("strict=%v: status %d once the sidecar was created again", strict, d.res.status)
		}
	}
}

func TestRefusedActionInACreateRunIsNotClean(t *testing.T) {
	wrong, junk := sha256Hex("old"), "not a digest"
	for _, strict := range []bool{false, true} {
		want := 2
		if strict {
			want = 1
		}
		// The sidecar goes before the confirmed replacement gets to it.
		d, files := scannedFixture(t, []*string{&wrong, nil})
		d.res.create, d.res.strict = true, strict
		s := actionScope{path: d.roots[0], files: files, folder: true}
		agreed := d.filesFor(s, scopeRecreate)
		if err := os.Remove(files[0].Path + hashExt); err != nil {
			t.Fatal(err)
		}
		d.processFiles(agreed, scopeRecreate)
		if d.res.counts.Created != 0 || d.res.status != want {
			t.Errorf("recreate, strict=%v: status %d, want %d: %+v", strict, d.res.status, want, d.res.counts)
		}
		// An unusable sidecar appears before one is created for a file a
		// rescan found without.
		d, files = scannedFixture(t, []*string{nil})
		d.res.create, d.res.strict = true, strict
		d.processFiles(files, scopeRescan)
		agreed = d.filesFor(actionScope{files: files}, scopeCreateMissing)
		if err := os.WriteFile(files[0].Path+hashExt, []byte(junk), 0o644); err != nil {
			t.Fatal(err)
		}
		d.processFiles(agreed, scopeCreateMissing)
		if d.res.counts.Created != 0 || d.res.status != 1 {
			t.Errorf("create, strict=%v: status %d, want 1: %+v", strict, d.res.status, d.res.counts)
		}
	}
}

func TestFilePromptIsAboutOneFile(t *testing.T) {
	d, files := actionFixture(t)
	_, _, buttons, _ := d.actionModalContent(d.scopeForPath(files[0].Path))
	if want := []string{"Rescan", "Create sidecar", "Recreate sidecar", "Close"}; !reflect.DeepEqual(buttons, want) {
		t.Errorf("buttons = %q, want %q", buttons, want)
	}
	// What cannot be done says why, about this file.
	for i, c := range []struct {
		act  scopeAction
		want string
	}{
		{scopeCreateMissing, "already has a sidecar"}, // mismatched
		{scopeRecreate, "no sidecar yet"},             // missing
		{scopeRecreate, "already matches"},            // verified
	} {
		if got := d.noActionReason(c.act, d.scopeForPath(files[i].Path)); !strings.Contains(got, c.want) {
			t.Errorf("file %d: %q does not say %q", i, got, c.want)
		}
	}
	// A review of a printed log knows the path but has no file to act on.
	if _, _, buttons, _ := d.actionModalContent(actionScope{path: "/synthetic/x"}); !reflect.DeepEqual(buttons, []string{"Close"}) {
		t.Errorf("buttons without a file list = %q", buttons)
	}
}

func TestDetailTimestampsLineUp(t *testing.T) {
	old := time.Local
	time.Local = time.FixedZone("elsewhere", 9*3600)
	defer func() { time.Local = old }()
	if got := localTime(time.Date(2026, 3, 4, 20, 5, 6, 0, time.UTC)); got != "05 Mar 2026, 05:05:06" {
		t.Errorf("localTime = %q", got)
	}
	good := sha256Hex("abc")
	d, files := scannedFixture(t, []*string{&good})
	at := map[int]bool{}
	n := 0
	for _, l := range d.fileDetailLines(files[0].Path) {
		if i := strings.Index(l, ", "); i > 0 && strings.Count(l, ":") == 2 {
			at[i] = true
			n++
		}
	}
	if n != 3 || len(at) != 1 {
		t.Errorf("%d timestamps at %d different columns:\n%s", n, len(at), strings.Join(d.fileDetailLines(files[0].Path), "\n"))
	}
}

func TestAssessmentClaimsOnlyWhatItCanKnow(t *testing.T) {
	now := time.Now()
	at := func(file, side time.Time) forensics {
		return forensics{fileOK: true, sideOK: true, fileMod: file, sideMod: side}
	}
	digest := Failure{Outcome: OutcomeMismatch, Recorded: sha256Hex("old")}
	for name, c := range map[string]struct {
		f    Failure
		fo   forensics
		want string
	}{
		"edited since":         {digest, at(now, now.Add(-90*time.Minute)), "modified 1h30m after"},
		"sidecar written last": {digest, at(now.Add(-time.Hour), now), "or the sidecar was wrong from the start"},
		"written together":     {digest, at(now, now), "or the sidecar was wrong from the start"},
		"not a digest":         {Failure{Outcome: OutcomeMismatch}, at(now, now), "does not hold a SHA-256 digest"},
	} {
		got := strings.Join(assess(c.f, c.fo), "\n")
		if !strings.Contains(got, c.want) {
			t.Errorf("%s: %q lacks %q", name, got, c.want)
		}
		if strings.Contains(got, "-c") || strings.Contains(got, "newer than") {
			t.Errorf("%s: names a flag or an odd comparison: %q", name, got)
		}
	}
}

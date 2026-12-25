package main

import (
	"context"
	"fmt"
	"sort"
	"sync/atomic"
)

// actionScope is what Enter acts on: one file, or every file under a folder.
type actionScope struct {
	path   string
	files  []File
	folder bool
}

// selectedScope resolves Enter's target from whichever pane has focus. The
// problem band selects a file just as the tree and log do.
func (d *Display) selectedScope() (actionScope, bool) {
	switch d.focus.Load() {
	case focusStats:
		// The filter is a control, not a file list. It has nothing to open.
		return actionScope{}, false
	case focusBand:
		d.mu.Lock()
		fs := d.visibleFailuresLocked()
		if d.sel < 0 || d.sel >= len(fs) {
			d.mu.Unlock()
			return actionScope{}, false
		}
		path := fs[d.sel].Path
		d.mu.Unlock()
		return d.scopeForPath(path), true
	default:
		if d.treeMode.Load() && d.tree != nil {
			row, ok := d.selectedTreeRow()
			if !ok {
				return actionScope{}, false
			}
			if row.isFile {
				return d.scopeForPath(row.path), true
			}
			return actionScope{path: row.path, files: d.filesUnder(row.path), folder: true}, true
		}
		path := d.selectedLogPath()
		if path == "" {
			return actionScope{}, false
		}
		return d.scopeForPath(path), true
	}
}

func (d *Display) scopeForPath(path string) actionScope {
	for _, f := range d.files {
		if f.Path == path {
			return actionScope{path: path, files: []File{f}}
		}
	}
	// A standalone log review has no file list. Details still render from the
	// verdicts gathered for the run; actions report that the index is gone.
	return actionScope{path: path}
}

// filesFor is the files an action changes or reads: what its button counts,
// what its confirmation states and what it processes are all this one list.
//
// Recreating is limited to sidecars that are wrong. Rewriting one that already
// matches gains nothing, and if the file has rotted since the scan it would
// replace the only evidence of that.
func (d *Display) filesFor(s actionScope, act scopeAction) []File {
	if act == scopeRescan {
		return s.files
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	var files []File
	for _, f := range s.files {
		v, ok := d.verdicts[f.Path]
		if !ok {
			continue
		}
		unusable := v.Outcome == OutcomeMissing && len(v.Detail) > 0 && v.Detail[0] == detailNotDigest
		switch {
		case act == scopeCreateMissing && v.Outcome == OutcomeMissing && !unusable,
			act == scopeRecreate && (v.Outcome == OutcomeMismatch || unusable):
			f.Prior = &v
			files = append(files, f)
		}
	}
	return files
}

// actionModalContent is the one content model behind both presentations. The
// stats are in the lines, not behind a button.
func (d *Display) actionModalContent(s actionScope) (title string, lines, buttons []string, acts []scopeAction) {
	if s.folder {
		title = "folder actions"
		lines = d.folderLines(s.path)
	} else {
		title = "file details"
		lines = d.fileDetailLines(s.path)
	}
	buttons = []string{
		fmt.Sprintf("Rescan %d", len(d.filesFor(s, scopeRescan))),
		fmt.Sprintf("Create missing %d", len(d.filesFor(s, scopeCreateMissing))),
		fmt.Sprintf("Recreate %d", len(d.filesFor(s, scopeRecreate))),
		"Close",
	}
	acts = []scopeAction{scopeRescan, scopeCreateMissing, scopeRecreate, scopeClose}
	return title, lines, buttons, acts
}

// uncut asks for lines at their full length. The prompt decides how to show
// them: it wraps what does not fit rather than dropping the end.
const uncut = 1 << 16

func (d *Display) fileDetailLines(path string) []string {
	d.mu.Lock()
	var failure *Failure
	if d.res.counts != nil {
		for i := range d.res.counts.Failures {
			if d.res.counts.Failures[i].Path == path {
				failure = &d.res.counts.Failures[i]
				break
			}
		}
	}
	v, hasVerdict := d.verdicts[path]
	d.mu.Unlock()
	if failure != nil {
		return d.detailPane(0, uncut, *failure)
	}
	// The same reading as a failure gets, so a healthy file can be compared
	// with a damaged one.
	lines := d.detailPane(0, uncut, Failure{Path: path, CheckPath: v.CheckPath, Outcome: v.Outcome})
	if hasVerdict {
		lines = append(lines, "", " result    "+v.Token)
		for _, detail := range v.Detail {
			lines = append(lines, "           "+displayPath(detail))
		}
	}
	return lines
}

func (d *Display) openSelectedDetails() {
	scope, ok := d.selectedScope()
	if !ok {
		return
	}
	title, lines, buttons, acts := d.actionModalContent(scope)
	choice := d.ask(title, lines, buttons)
	if choice < 0 || choice >= len(acts) {
		d.repaint()
		return
	}

	act := acts[choice]
	if act == scopeClose {
		d.repaint()
		return
	}
	files := d.filesFor(scope, act)
	if len(files) == 0 {
		d.noActionModal(act, scope)
		d.repaint()
		return
	}
	if act == scopeRecreate && !d.confirmRecreate(scope, len(files)) {
		d.repaint()
		return
	}
	d.processFiles(files, act)
}

// actionProgress follows a scoped action across its workers.
type actionProgress struct {
	totalFiles int
	totalBytes int64
	files      atomic.Int64
	bytes      atomic.Int64
	inflight   []atomic.Int64
}

func (p *actionProgress) Begin(worker int, _ string, _ int64) { p.inflight[worker].Store(0) }
func (p *actionProgress) Progress(worker int, done int64)     { p.inflight[worker].Store(done) }
func (p *actionProgress) Finish(worker int, v Verdict) {
	p.inflight[worker].Store(0)
	if v.Token == "" {
		return
	}
	p.bytes.Add(v.Size)
	p.files.Add(1)
}

func (p *actionProgress) lines() []string {
	seen := p.bytes.Load()
	for i := range p.inflight {
		seen += p.inflight[i].Load()
	}
	frac := 0.0
	if p.totalBytes > 0 {
		frac = float64(seen) / float64(p.totalBytes)
	}
	return []string{
		fmt.Sprintf("%d of %s", p.files.Load(), fileCount(p.totalFiles)),
		// Fixed width, or the box resizes around the numbers as they grow.
		fmt.Sprintf("%s %3d%%  %9s / %s", bar(frac, maxBarWidth), minInt(int(frac*100), 100),
			humanBytes(seen), humanBytes(p.totalBytes)),
	}
}

// processFiles runs one action over files with the run's own workers, behind a
// prompt that shows progress and can cancel it. Stopping keeps the verdicts
// already reached; a file that was not reached keeps the one it had.
//
// The run's own -f and -n are deliberately not inherited. A rescan only ever
// reads, whatever flags the run was started with, and overwriting happens only
// through the action that asks first.
func (d *Display) processFiles(files []File, act scopeAction) {
	if len(files) == 0 {
		return
	}
	o := &options{
		jobs:   minInt(maxInt(len(d.slots), 1), len(files)),
		create: act == scopeCreateMissing || act == scopeRecreate,
		force:  act == scopeRecreate,
	}
	p := &actionProgress{totalFiles: len(files), inflight: make([]atomic.Int64, o.jobs)}
	for _, f := range files {
		p.totalBytes += f.Size
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var verdicts []Verdict
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for v := range runWorkers(ctx, files, o, p, &pauseGate{}) {
			if v.Token != "" {
				verdicts = append(verdicts, v)
			}
		}
	}()
	go func() {
		select {
		case <-d.quit:
			cancel()
		case <-finished:
		}
	}()
	if d.Screen() != nil {
		title := map[scopeAction]string{
			scopeRescan:        "rescanning",
			scopeCreateMissing: "creating sidecars",
			scopeRecreate:      "recreating sidecars",
		}[act]
		switch d.prompt(title, p.lines, []string{"Cancel"}, true, finished) {
		case choiceInterrupted, choiceUnavailable:
			// Finished, or nobody could be asked: neither is a cancellation.
		default:
			cancel()
		}
	}
	<-finished

	sort.Slice(verdicts, func(i, j int) bool { return verdicts[i].Index < verdicts[j].Index })
	for _, v := range verdicts {
		// The run did write this sidecar, whatever a later look at it found.
		d.mu.Lock()
		v.Created = v.Created || d.verdicts[v.Path].Created
		v.rescanned = act == scopeRescan
		// The evidence was read before the action and may no longer hold.
		delete(d.forensics, v.Path)
		d.mu.Unlock()
		d.CommitVerdict(v, v.Render(d.c))
	}
	d.refreshResults()
}

func (d *Display) noActionModal(act scopeAction, s actionScope) {
	var why string
	switch act {
	case scopeCreateMissing:
		why = "no file in this scope is missing a sidecar"
	case scopeRecreate:
		why = "no sidecar in this scope is wrong"
	default:
		why = "there are no files in this scope"
	}
	_ = d.ask("nothing to do",
		[]string{"scope: " + d.menuPath(s.path), why, "No files were changed."}, []string{"OK"})
}

const (
	contextMenuMaxCols = 110

	// Borders, the blank rows inside the box, the buttons, and a blank row
	// above and below it.
	contextMenuChrome = 7
)

// ask presents a question about the selected row and waits for the answer.
func (d *Display) ask(title string, lines, buttons []string) int {
	return d.prompt(title, func() []string { return lines }, buttons, false, d.quit)
}

// prompt draws inside the left pane when all of it fits there, and as a
// fullscreen modal when it does not. Every level of a prompt uses this, so a
// confirmation cannot hide the screen that led to it. The choice is made per
// frame, since the terminal can be resized while the prompt is open.
func (d *Display) prompt(title string, lines func() []string, buttons []string, live bool, cancel <-chan struct{}) int {
	sc := d.Screen()
	if sc == nil {
		return choiceDismissed
	}
	choice := askModalCustom(sc, buttons, func(sel int) []string {
		text := lines()
		d.setMenu(menuState{
			open: true, title: title, lines: text, buttons: buttons, sel: sel,
		})
		frame := d.renderDashboard(sc.rows, sc.cols)
		if !d.menuFits(text, buttons) {
			return modalRows(sc.rows, sc.cols, d.c, title, text, buttons, sel)
		}
		return frame
	}, live, cancel)
	d.clearMenu()
	d.repaint()
	return choice
}

// menuFits reports whether the left pane can show the whole prompt. Anything
// cut off would be evidence or a button the reader does not know is missing.
func (d *Display) menuFits(lines, buttons []string) bool {
	w := visibleLen(modalButtonRow(buttons, nil, 0))
	for _, line := range lines {
		w = maxInt(w, visibleLen(line))
	}
	return int(d.paneW.Load()) >= w+4 && int(d.paneH.Load()) >= len(lines)+contextMenuChrome
}

func menuWidth(cols int, title string, lines, buttons []string) int {
	w := 44
	for _, line := range lines {
		if n := visibleLen(line) + 4; n > w {
			w = n
		}
	}
	if n := visibleLen(modalButtonRow(buttons, nil, 0)) + 4; n > w {
		w = n
	}
	if n := visibleLen(title) + 6; n > w {
		w = n
	}
	if cols < w {
		w = cols
	}
	if w > contextMenuMaxCols {
		w = contextMenuMaxCols
	}
	if w < 2 {
		w = 2
	}
	return w
}

// menuPath shortens a path from the front: the end names the file or folder
// being acted on, and a prompt that cuts it off does not say what it is about.
// It is cut to the pane where that leaves something readable, so a long path
// does not push the prompt out of the pane and over the row it is about.
func (d *Display) menuPath(path string) string {
	const label = 7 // "scope: "
	w := 72
	if room := int(d.paneW.Load()) - 4 - label; room >= 40 && room < w {
		w = room
	}
	return tailRunes(displayPath(path), w)
}

func fileCount(n int) string {
	if n == 1 {
		return "1 file"
	}
	return fmt.Sprintf("%d files", n)
}

// confirmRecreate asks twice, each time defaulting to No. Recreating replaces
// the only record of what a file hashed to, so one confirmation is not enough.
func (d *Display) confirmRecreate(s actionScope, n int) bool {
	scope := "scope: " + d.menuPath(s.path)
	first := d.ask("recreate sidecars?",
		[]string{
			scope,
			fmt.Sprintf("This overwrites the sidecars of %s.", fileCount(n)),
			"Only continue when the files are known to be good.",
		}, []string{"No", "Yes, continue"})
	if first != 1 {
		return false
	}
	second := d.ask("final confirmation",
		[]string{
			scope,
			fmt.Sprintf("The recorded digests of %s will be replaced.", fileCount(n)),
			"This cannot be undone.",
		}, []string{"No", "Yes, recreate"})
	return second == 1
}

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
		switch {
		case act == scopeCreateMissing && v.Outcome == OutcomeMissing,
			act == scopeRecreate && v.Outcome == OutcomeMismatch:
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
	switch {
	case len(s.files) == 0:
		// A review of a printed log has no file list to act on.
		return title, lines, []string{"Close"}, []scopeAction{scopeClose}
	case s.folder:
		buttons = []string{
			fmt.Sprintf("Rescan %d", len(s.files)),
			"Create " + sidecarCount(len(d.filesFor(s, scopeCreateMissing))),
			"Recreate " + sidecarCount(len(d.filesFor(s, scopeRecreate))),
			"Close",
		}
	default:
		buttons = []string{"Rescan", "Create sidecar", "Recreate sidecar", "Close"}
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
	choice := d.ask(title, "", lines, buttons, 0)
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
		switch d.prompt(title, "", p.lines, []string{"Cancel"}, 0, true, finished) {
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
		v.fromAction = true
		// The evidence was read before the action and may no longer hold.
		delete(d.forensics, v.Path)
		d.mu.Unlock()
		d.CommitVerdict(v, v.Render(d.c))
	}
	d.refreshResults()
}

func (d *Display) noActionModal(act scopeAction, s actionScope) {
	_ = d.ask("nothing to do", d.menuPath(s.path), []string{d.noActionReason(act, s)}, []string{"OK"}, 0)
}

func (d *Display) noActionReason(act scopeAction, s actionScope) string {
	if s.folder {
		if act == scopeCreateMissing {
			return "No file in this folder is missing a sidecar."
		}
		return "No sidecar in this folder is wrong."
	}
	d.mu.Lock()
	v, ok := d.verdicts[s.path]
	d.mu.Unlock()
	switch {
	case ok && v.Outcome == OutcomeMissing:
		return "This file has no sidecar yet. Create one instead."
	case ok && v.Outcome == OutcomeOK && act == scopeRecreate:
		return "The sidecar already matches this file."
	case ok && (v.Outcome == OutcomeOK || v.Outcome == OutcomeMismatch):
		return "This file already has a sidecar."
	}
	return "This file has not been checked. Rescan it first."
}

const (
	contextMenuMaxCols = 110

	// Borders, the blank rows inside the box, and a blank row above and below
	// it. The buttons come on top.
	contextMenuChrome = 6
)

// ask presents a question about the selected row and waits for the answer.
// about names that row, for a prompt that has to cover it. selected is the
// button that starts out selected.
func (d *Display) ask(title, about string, lines, buttons []string, selected int) int {
	return d.prompt(title, about, func() []string { return lines }, buttons, selected, false, d.quit)
}

// prompt draws inside the left pane when all of it fits there, and as a
// fullscreen modal when it does not. Every level of a prompt uses this, so a
// confirmation cannot hide the screen that led to it. The choice is made per
// frame, since the terminal can be resized while the prompt is open.
func (d *Display) prompt(title, about string, lines func() []string, buttons []string, selected int, live bool, cancel <-chan struct{}) int {
	sc := d.Screen()
	if sc == nil {
		return choiceDismissed
	}
	choice := askModalCustom(sc, buttons, selected, func(sel int) []string {
		text := lines()
		d.setMenu(menuState{
			open: true, title: title, lines: text, buttons: buttons, sel: sel,
		})
		frame := d.renderDashboard(sc.rows, sc.cols)
		if d.menuFits(text, buttons) {
			return frame
		}
		if about != "" {
			text = append([]string{about, ""}, text...)
		}
		return modalRows(sc.rows, sc.cols, d.c, title, text, buttons, sel)
	}, live, cancel)
	d.clearMenu()
	d.repaint()
	return choice
}

// menuFits reports whether the left pane can show the whole prompt. Anything
// cut off would be evidence or a button the reader does not know is missing.
func (d *Display) menuFits(lines, buttons []string) bool {
	w := int(d.paneW.Load())
	need := 0
	for _, line := range lines {
		need = maxInt(need, visibleLen(line))
	}
	for i := range buttons {
		need = maxInt(need, visibleLen(modalButtonRow(buttons[i:i+1], nil, -1)))
	}
	rows := modalButtonRows(buttons, nil, 0, menuWidth(w, "", lines, buttons)-4)
	return w >= need+4 && int(d.paneH.Load()) >= len(lines)+contextMenuChrome+len(rows)+d.selectionExtra()
}

// selectionExtra is how many rows the selection takes beyond the first. A log
// verdict can span several, and all of them stay in view beside a prompt.
func (d *Display) selectionExtra() int {
	if d.focus.Load() != focusStream || d.treeMode.Load() && d.tree != nil {
		return 0
	}
	g, _, ok := d.selectedLogGroup()
	if !ok {
		return 0
	}
	return g.end - g.start - 1
}

func menuWidth(cols int, title string, lines, buttons []string) int {
	w := 44
	for _, line := range lines {
		w = maxInt(w, visibleLen(line)+4)
	}
	w = maxInt(w, visibleLen(modalButtonRow(buttons, nil, 0))+4)
	w = maxInt(w, visibleLen(title)+6)
	return maxInt(minInt(minInt(w, cols), contextMenuMaxCols), 2)
}

// menuPath shortens a path from the front: the end names the file or folder
// being acted on, and a prompt that cuts it off does not say what it is about.
// It is cut to the pane where that leaves something readable, so a long path
// does not push the prompt out of the pane and over the row it is about.
func (d *Display) menuPath(path string) string {
	w := 72
	if room := int(d.paneW.Load()) - 5; room >= 40 && room < w {
		w = room
	}
	return tailRunes(displayPath(path), w)
}

func fileCount(n int) string    { return counted(n, "file") }
func sidecarCount(n int) string { return counted(n, "sidecar") }

func counted(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return fmt.Sprintf("%d %s", n, what)
}

// confirmRecreate asks twice, each time with No selected. Recreating replaces
// the only record of what a file hashed to, so one confirmation is not enough.
func (d *Display) confirmRecreate(s actionScope, n int) bool {
	overwrites, good := "This overwrites the digest recorded for this file.", "Only continue if the file is known to be good."
	gone := "The old digest will be gone."
	if s.folder {
		gone = "The old digests will be gone."
		overwrites = fmt.Sprintf("This overwrites %s in this folder.", sidecarCount(n))
		good = "Only continue if the files are known to be good."
	}
	about := d.menuPath(s.path)
	return d.ask("recreate sidecar?", about, []string{overwrites, good},
		[]string{"Yes, continue", "No"}, 1) == 0 &&
		d.ask("final confirmation", about, []string{gone + " This cannot be undone."},
			[]string{"Yes, recreate", "No"}, 1) == 0
}

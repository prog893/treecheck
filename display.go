package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// slot is one worker's view of what it is doing right now. Bytes hashed is
// tracked per file, which is what lets a 50 GiB original show a moving bar
// instead of a row that sits unchanged for several minutes. That needs the
// hashing to happen in-process: an external hasher reports nothing until it
// is finished.
type slot struct {
	active atomic.Bool
	path   atomic.Value // string
	size   atomic.Int64
	done   atomic.Int64
	start  atomic.Int64 // unix nanos
}

// Display owns the live view. Everything it reads is either an atomic or
// guarded here, so the hashing workers never block on the terminal.
type Display struct {
	r     *Renderer
	c     *colors
	slots []*slot

	total      int
	totalBytes int64

	doneFiles atomic.Int64
	doneBytes atomic.Int64
	nOK       atomic.Int64
	nMismatch atomic.Int64
	nMissing  atomic.Int64
	nIOErr    atomic.Int64

	start    time.Time
	expanded atomic.Bool
	// dash is fixed for the run. The two views are not interchangeable at
	// runtime: the full-screen one deliberately writes nothing to stdout, and
	// the scrolling one is nothing but writes to stdout.
	dash   bool
	stop   chan struct{}
	wg     sync.WaitGroup
	screen *Screen

	// The frame keeps its shape before and after the scan finishes; only what
	// the panes hold changes. Switching to a differently shaped screen at the
	// moment a run ends makes the reader re-find everything they were already
	// looking at.
	done atomic.Bool
	// showBand toggles the lower band: worker rows while running, the problem
	// list once finished.
	showBand atomic.Bool
	// focus is which pane the arrow keys act on. One set of keys doing
	// different things depending on where you are is how a two-pane view
	// stays navigable without a key per pane.
	focus atomic.Int32
	// streamOff scrolls the verdict stream back from its newest line.
	streamOff atomic.Int64
	// statSel picks a counter in the statistics pane, which filters the
	// stream and the problem list to that category.
	statSel atomic.Int32
	// Heights of the panes as last drawn, so a page key moves by what is
	// actually on screen rather than by a number picked in advance. A page
	// that is not a screenful is not a page.
	paneH atomic.Int32
	paneW atomic.Int32
	bandH atomic.Int32
	gate  *pauseGate

	// Results, set once when the scan finishes. Guarded by mu. Forensics are
	// gathered when a problem is first selected rather than during the run,
	// so a scan pays nothing for a screen it may never show.
	res       results
	sel       int
	forensics map[string]forensics
	// final is the last live reading, taken when the scan ended.
	final *statsSnapshot
	// The estimate as last shown, and when it was computed.
	etaText string
	etaAt   time.Time

	// Descriptive fields for the dashboard header, fixed for the run.
	roots []string
	mode  string
	// tree is the per-folder tally behind the tree view. Built before any
	// worker starts, then updated from Begin and Finish.
	tree     *fileTree
	treeMode atomic.Bool
	treeSel  atomic.Int32
	files    []File
	verdicts map[string]Verdict

	// quit is closed when a signal asks the results view to end.
	quit <-chan struct{}

	// Guarded by mu: the recent-verdict ring and the throughput history. The
	// ring keeps each line's outcome and the verdict it belongs to, so the
	// stream can be filtered to one category and can treat the several lines
	// of one verdict as one thing to select and scroll past.
	recent    []recentLine
	nextGroup int
	rateHist  []int64
	lastB     int64
	lastT     time.Time
	menu      menuState

	// paintMu serializes painting. It is never held while composing a frame,
	// which takes mu.
	paintMu sync.Mutex

	// rate is smoothed over the whole run rather than sampled per tick: an
	// instantaneous rate on a mix of huge and tiny files swings hard enough
	// to make the remaining estimate useless. The sparkline is the opposite:
	// it wants the per-second variation, which is what shows a device
	// stalling, so it keeps its own short history.
	mu sync.Mutex
}

// recentCap is the ring the dashboard's stream pane draws from.
const recentCap = 200

// statsSnapshot is one consistent read of everything the panes display. Taking
// it once per frame stops a frame showing a file count from after a completion
// beside a byte count from before it.
type statsSnapshot struct {
	doneFiles, doneBytes         int64
	ok, mismatch, missing, ioerr int64
	inflight                     int64
	rate, average                int64
	elapsed, wall                int64
	paused                       bool
	frac                         float64
	eta                          string
	hist                         []int64
}

func (d *Display) snapshot() statsSnapshot {
	// Frozen once the run is over. Every reading here is derived from the wall
	// clock, so recomputing them on a repaint made elapsed climb and
	// throughput fall while the reader did nothing but scroll: a finished run
	// appeared to keep getting slower.
	if d.done.Load() {
		d.mu.Lock()
		final := d.final
		d.mu.Unlock()
		if final != nil {
			return *final
		}
	}
	var st statsSnapshot
	st.doneFiles = d.doneFiles.Load()
	st.doneBytes = d.doneBytes.Load()
	st.ok = d.nOK.Load()
	st.mismatch = d.nMismatch.Load()
	st.missing = d.nMissing.Load()
	st.ioerr = d.nIOErr.Load()
	for _, s := range d.slots {
		if s.active.Load() {
			st.inflight += s.done.Load()
		}
	}
	elapsed := time.Since(d.start)
	st.wall = int64(elapsed.Seconds())
	if d.gate != nil {
		st.paused = d.gate.paused()
		// Excluded from the elapsed that feeds the rate and the estimate: a
		// run paused for ten minutes has not slowed down, and an estimate
		// that says otherwise is worse than no estimate. The wall clock is
		// kept separately, since that is what a watch shows.
		elapsed -= d.gate.pausedFor()
		if elapsed < 0 {
			elapsed = 0
		}
	}
	st.elapsed = int64(elapsed.Seconds())

	// In-flight bytes count toward progress. Without them a single very large
	// file leaves the bar frozen for minutes while real work is happening.
	seen := st.doneBytes + st.inflight
	switch {
	case d.totalBytes > 0:
		st.frac = float64(seen) / float64(d.totalBytes)
	case d.total > 0:
		st.frac = float64(st.doneFiles) / float64(d.total)
	}
	// Clamped, because the sizes are a weighting heuristic rather than a
	// measurement: a file that grew between the walk and the hash makes the
	// in-flight sum overshoot the total, and a bar reading 270% is worse
	// than one that sits at full while the last file finishes.
	if st.frac > 1 {
		st.frac = 1
	}
	if st.frac < 0 {
		st.frac = 0
	}
	if elapsed > 0 {
		st.average = int64(float64(seen) / elapsed.Seconds())
	}
	// The displayed rate is the recent one, so it falls to zero when the work
	// does. A run average cannot: it would still read 4GiB/s several minutes
	// into a pause, which is the opposite of what the number is for. The
	// estimate keeps using the average, because smoothing is what an estimate
	// wants.
	st.rate = st.average
	d.mu.Lock()
	if n := len(d.rateHist); n > 0 {
		k := n
		if k > 3 {
			k = 3
		}
		var sum int64
		for _, v := range d.rateHist[n-k:] {
			sum += v
		}
		st.rate = sum / int64(k)
	}
	d.mu.Unlock()
	if st.paused {
		st.rate = 0
	}
	st.eta = d.estimate(seen, st.average)
	d.mu.Lock()
	st.hist = append([]int64(nil), d.rateHist...)
	d.mu.Unlock()
	return st
}

// etaEvery is how often the estimate may change. Recomputed every frame from a
// rate that moves every frame, it flickered between neighbouring values faster
// than it could be read, which made it look less certain than it is.
const etaEvery = 2 * time.Second

func (d *Display) estimate(seen, average int64) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.etaText != "" && time.Since(d.etaAt) < etaEvery {
		return d.etaText
	}
	eta := "--"
	if average > 0 && d.totalBytes > 0 {
		if remain := d.totalBytes - seen; remain > 0 {
			eta = fmtDur(remain / average)
		} else {
			eta = "0s"
		}
	}
	d.etaText, d.etaAt = eta, time.Now()
	return eta
}

// sampleRate records one point of instantaneous throughput for the sparkline.
func (d *Display) sampleRate() {
	now := time.Now()
	seen := d.doneBytes.Load()
	for _, s := range d.slots {
		if s.active.Load() {
			seen += s.done.Load()
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lastT.IsZero() {
		d.lastT, d.lastB = now, seen
		return
	}
	dt := now.Sub(d.lastT).Seconds()
	if dt < 0.5 {
		return
	}
	if d.gate != nil && d.gate.paused() {
		// Frozen, not sampled as zero. The sparkline exists to show how the
		// device behaved, and a long pause would push every real sample off
		// the end and leave a flat line saying nothing about the run. The
		// throughput reading is reported as zero separately, which is the
		// number that should track reality moment to moment.
		d.lastT, d.lastB = now, seen
		return
	}
	// Sampled whether or not the run is paused, so the recent rate decays to
	// zero instead of freezing at whatever it was when the pause began.
	d.rateHist = append(d.rateHist, int64(float64(seen-d.lastB)/dt))
	if len(d.rateHist) > 240 {
		d.rateHist = d.rateHist[len(d.rateHist)-240:]
	}
	d.lastT, d.lastB = now, seen
}

func NewDisplay(r *Renderer, c *colors, jobs, total int, totalBytes int64, roots []string, mode string, dash bool) *Display {
	d := &Display{
		r:          r,
		c:          c,
		slots:      make([]*slot, jobs),
		total:      total,
		totalBytes: totalBytes,
		start:      time.Now(),
		stop:       make(chan struct{}),
		roots:      roots,
		mode:       mode,
		dash:       dash,
		verdicts:   make(map[string]Verdict),
	}
	for i := range d.slots {
		s := &slot{}
		s.path.Store("")
		d.slots[i] = s
	}
	d.expanded.Store(true)
	d.showBand.Store(true)
	d.treeMode.Store(true)
	return d
}

// BuildTree seeds the folder tree from the same file list the workers will
// check, so a folder's totals are known before the first file is read.
func (d *Display) BuildTree(files []File, roots []string) {
	d.files = append([]File(nil), files...)
	d.tree = newFileTree(files, roots)
}

// RelPath names a file relative to the root that actually contains it. With
// several roots, resolving against the wrong one produced "../" paths in the
// problem list.
func (d *Display) RelPath(path string) string {
	for _, root := range d.roots {
		if rel, err := filepath.Rel(root, path); err == nil &&
			!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != ".." {
			return rel
		}
	}
	return path
}

// attentionPath keeps problem rows distinct when multiple roots contain the
// same relative path. Root basenames are enough unless two roots share one.
func (d *Display) attentionPath(path string) string {
	rel := d.RelPath(path)
	if len(d.roots) < 2 {
		return rel
	}
	root := ""
	for _, candidate := range d.roots {
		r, err := filepath.Rel(candidate, path)
		if err == nil && !strings.HasPrefix(r, ".."+string(filepath.Separator)) &&
			r != ".." && r != "." {
			root = candidate
			break
		}
	}
	if root == "" {
		return path
	}
	label := filepath.Base(root)
	for _, candidate := range d.roots {
		if candidate != root && sameName(filepath.Base(candidate), label) {
			label = root
			break
		}
	}
	return filepath.Join(label, rel)
}

// HeaderPath is the run's name in the header. Many roots are named by count;
// one keeps the path as before.
func (d *Display) HeaderPath() string {
	if len(d.roots) == 1 {
		return displayPath(d.roots[0])
	}
	return fmt.Sprintf("%d dirs", len(d.roots))
}

func (d *Display) Begin(worker int, path string, size int64) {
	s := d.slots[worker]
	s.path.Store(path)
	s.size.Store(size)
	s.done.Store(0)
	s.start.Store(time.Now().UnixNano())
	s.active.Store(true)
	if d.tree != nil {
		d.tree.begin(path)
	}
}

func (d *Display) Progress(worker int, done int64) { d.slots[worker].done.Store(done) }

// Abandon releases a worker's row without counting anything. A file the run
// was cancelled part-way through produced no verdict, and counting it as
// finished, with the zero Outcome, reported it as verified.
func (d *Display) Abandon(worker int) {
	p, _ := d.slots[worker].path.Load().(string)
	d.slots[worker].active.Store(false)
	d.slots[worker].path.Store("")
	if d.tree != nil && p != "" {
		d.tree.abandon(p)
	}
}

func (d *Display) Finish(worker int, v Verdict) {
	if d.tree != nil {
		d.tree.finish(v)
	}
	// A verdict with no token is a file the run was cancelled part-way
	// through. Counting it as finished, with the zero Outcome, reported it as
	// verified. Checked here rather than at the call site, so the rule holds
	// however Finish is reached.
	if v.Token == "" {
		d.Abandon(worker)
		return
	}
	d.slots[worker].active.Store(false)
	d.slots[worker].path.Store("")
	d.doneFiles.Add(1)
	d.doneBytes.Add(v.Size)
	switch v.Outcome {
	case OutcomeOK:
		d.nOK.Add(1)
	case OutcomeMismatch:
		d.nMismatch.Add(1)
	case OutcomeMissing:
		d.nMissing.Add(1)
	case OutcomeIOError:
		d.nIOErr.Add(1)
	}
}

// footerHeight must agree with frame() exactly. A mismatch makes the first
// SetFooter tear the scrolling region down and re-establish it at a different
// size, which scrolls the screen a second time and loses a line of output.
//
//	blank + headline + stats + counts                       = 4
//	blank + headline + blank + N slots + blank + stats + counts = N + 6
func (d *Display) footerHeight() int {
	if !d.expanded.Load() {
		return 4
	}
	return len(d.slots) + 6
}

// Run drives the frame loop until Close. 20fps is fast enough that a bar reads
// as moving and slow enough that the cost stays invisible next to hashing.
func (d *Display) Run() {
	// Started synchronously, before the caller launches anything that reads
	// the terminal. Start asks the terminal where the cursor is and waits for
	// the reply on the same input stream keystrokes arrive on, so a key
	// watcher running concurrently takes the reply and the block falls back
	// to pinning itself to the bottom of an otherwise empty screen.
	//
	// Only the log view owns a scrolling region. Starting one while the
	// dashboard is up would scroll the primary screen behind it.
	if !d.dash {
		d.r.Start(d.footerHeight(), d.repaint)
	}
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		t := time.NewTicker(50 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-d.stop:
				return
			case <-t.C:
				d.sampleRate()
				d.repaint()
			}
		}
	}()
}

// repaint draws whichever view is current. The two are mutually exclusive
// owners of the terminal: the log view holds a scrolling region with a pinned
// footer, the dashboard holds the alternate buffer, and switching hands the
// terminal from one to the other rather than layering them.
func (d *Display) repaint() {
	// One painter at a time. The frame loop and the key handler both call
	// this, and they share the screen's cached frame; two of them interleaving
	// corrupts the diff that decides which rows to write. This is its own
	// mutex because composing a frame takes d.mu.
	d.paintMu.Lock()
	defer d.paintMu.Unlock()
	if d.dash {
		// Asked of the terminal every frame, not cached.
		//
		// The scrolling view learns about a resize from SIGWINCH, which is
		// registered by Renderer.Start; the full-screen view never calls
		// Start, so it had no handler at all and went on drawing at whatever
		// size the terminal happened to be when the process began. Resizing
		// the window left the frame at the old geometry: borders off the edge
		// of the screen, rows from the taller frame stranded below the shorter
		// one. An ioctl per frame at twenty frames a second costs nothing
		// next to hashing, and needs no signal handling to get right.
		rows, cols := terminalSize(d.r.out)
		d.mu.Lock()
		sc := d.screen
		fresh := sc == nil
		if fresh {
			sc = NewScreen(d.r.out, rows, cols)
			d.screen = sc
		}
		d.mu.Unlock()
		// Claiming the alternate buffer is what makes the screen drawable;
		// Draw is a no-op until then. Enter is idempotent, so a repaint
		// after a view switch re-enters rather than needing its own path.
		sc.Enter()
		if !fresh {
			sc.Resize(rows, cols)
		}
		sc.Draw(d.renderDashboard(rows, cols))
		return
	}
	d.r.SetFooter(d.frame())
}

// Close stops the frame loop. In full-screen mode the screen itself is left
// alone, because the caller goes on using it for the results view.
func (d *Display) Close() {
	close(d.stop)
	d.wg.Wait()
	if !d.dash {
		d.r.Stop()
	}
}

// Screen is the alternate-screen buffer the full-screen view draws into, so the
// results view can carry on using it rather than tearing it down and opening
// another, which flashes the primary screen in between.
func (d *Display) Screen() *Screen {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.screen
}

func (d *Display) setMenu(m menuState) {
	d.mu.Lock()
	d.menu = m
	d.mu.Unlock()
}

func (d *Display) clearMenu() {
	d.mu.Lock()
	d.menu = menuState{}
	d.mu.Unlock()
}

func (d *Display) menuCopy() menuState {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.menu
}

// Commit records finished verdicts. In the scrolling view they are written to
// stdout above the status block. In the full-screen view they feed the stream
// pane and go nowhere else: that view owns the terminal and leaves it as it
// found it, so writing to stdout would leave behind output nobody asked to keep.
func (d *Display) Commit(lines []string) { d.commit(OutcomeOK, "", lines) }

// CommitVerdict records a verdict's lines along with the outcome they carry, so
// the stream can be filtered later.
func (d *Display) CommitVerdict(v Verdict, lines []string) {
	d.mu.Lock()
	d.verdicts[v.Path] = v
	d.mu.Unlock()
	d.commit(v.Outcome, v.Path, lines)
}

func (d *Display) commit(o Outcome, path string, lines []string) {
	d.mu.Lock()
	g := d.nextGroup
	d.nextGroup++
	for i, l := range lines {
		d.recent = append(d.recent, recentLine{outcome: o, path: path, text: l, group: g, first: i == 0})
	}
	if len(d.recent) > recentCap {
		d.recent = d.recent[len(d.recent)-recentCap:]
	}
	d.mu.Unlock()
	if !d.dash {
		d.r.Commit(lines)
	}
}

// ToggleExpanded shows or hides the worker rows, and does nothing once the
// scan has finished: the band then holds the problems, which are what the
// screen exists to show.
func (d *Display) ToggleExpanded() {
	if d.done.Load() {
		return
	}
	d.expanded.Store(!d.expanded.Load())
	d.showBand.Store(!d.showBand.Load())
	// Focus cannot stay on a pane that is no longer drawn.
	if !d.showBand.Load() && d.focus.Load() == focusBand {
		d.focus.Store(focusStream)
	}
	d.repaint()
}

// ToggleView switches the left pane between the tree and verdict log.
func (d *Display) ToggleView() {
	if !d.dash || d.tree == nil {
		return
	}
	d.treeMode.Store(!d.treeMode.Load())
	d.treeSel.Store(0)
	d.repaint()
}

// treeRows is the current filtered, expanded view of the folder tree.
func (d *Display) treeRows() []treeRow {
	if d.tree == nil {
		return nil
	}
	match, filtered := d.filter()
	if !filtered {
		match = nil
	}
	return d.tree.rows(match)
}

// MoveTree steps the folder selection.
func (d *Display) MoveTree(n int) {
	rows := d.treeRows()
	if len(rows) == 0 {
		return
	}
	sel := int(d.treeSel.Load()) + n
	if sel < 0 {
		sel = 0
	}
	if sel >= len(rows) {
		sel = len(rows) - 1
	}
	if sel > 1<<30 {
		sel = 1 << 30
	}
	d.treeSel.Store(int32(sel))
	d.repaint()
}

func (d *Display) selectedTreeRow() (treeRow, bool) {
	rows := d.treeRows()
	sel := int(d.treeSel.Load())
	if sel < 0 || sel >= len(rows) {
		return treeRow{}, false
	}
	return rows[sel], true
}

func (d *Display) selectedLogPath() string {
	g, _, ok := d.selectedLogGroup()
	if !ok {
		return ""
	}
	return g.path
}

// TreeRight opens the selected folder.
func (d *Display) TreeRight() {
	if row, ok := d.focusedTreeRow(); ok && !row.isFile && !row.expanded {
		d.tree.toggle(row.path)
		d.repaint()
	}
}

// TreeLeft closes the selected folder if it is open. From anything else it goes
// to the folder that holds it, without closing that one yet.
func (d *Display) TreeLeft() {
	row, ok := d.focusedTreeRow()
	if !ok {
		return
	}
	if !row.isFile && row.expanded {
		d.tree.toggle(row.path)
		d.repaint()
		return
	}
	rows := d.treeRows()
	for i := minInt(int(d.treeSel.Load()), len(rows)-1); i >= 0; i-- {
		if rows[i].depth < row.depth {
			d.treeSel.Store(int32(i))
			d.repaint()
			return
		}
	}
}

// focusedTreeRow is the selected row while the arrow keys belong to the tree.
func (d *Display) focusedTreeRow() (treeRow, bool) {
	if d.focus.Load() != focusStream || !d.treeMode.Load() || d.tree == nil {
		return treeRow{}, false
	}
	return d.selectedTreeRow()
}

// refreshResults recomputes every reading from the current verdicts.
func (d *Display) refreshResults() {
	d.mu.Lock()
	// In walk order: ranging over the map would shuffle the problem list
	// under the selection each time.
	verdicts := make([]Verdict, 0, len(d.verdicts))
	for _, f := range d.files {
		if v, ok := d.verdicts[f.Path]; ok {
			verdicts = append(verdicts, v)
		}
	}
	res := d.res
	d.mu.Unlock()

	counts := &Counters{}
	var bytes int64
	var okCount, mismatch, missing, ioerr int64
	expanded := make(map[string]bool)
	if d.tree != nil {
		expanded = d.tree.expansion()
	}
	tree := newFileTree(d.files, d.roots)
	tree.restoreExpansion(expanded)
	for _, v := range verdicts {
		counts.Add(v)
		bytes += v.Size
		tree.begin(v.Path)
		tree.finish(v)
		switch v.Outcome {
		case OutcomeOK:
			okCount++
		case OutcomeMismatch:
			mismatch++
		case OutcomeMissing:
			missing++
		case OutcomeIOError:
			ioerr++
		}
	}
	counts.Unreached = len(d.files) - counts.Scanned
	res.counts = counts
	create := res.create
	for _, v := range verdicts {
		if v.fromAction && v.Outcome == OutcomeMissing {
			create = false
		}
	}
	res.status = counts.ExitCode(res.walkFailed, false, res.strict, create)

	d.nOK.Store(okCount)
	d.nMismatch.Store(mismatch)
	d.nMissing.Store(missing)
	d.nIOErr.Store(ioerr)
	d.doneFiles.Store(int64(counts.Scanned))
	d.doneBytes.Store(bytes)
	d.totalBytes = bytes
	d.tree = tree

	d.mu.Lock()
	d.res = res
	if d.final != nil {
		final := *d.final
		final.doneFiles = int64(counts.Scanned)
		final.doneBytes = bytes
		final.ok, final.mismatch, final.missing, final.ioerr = okCount, mismatch, missing, ioerr
		d.final = &final
	}
	// The lists can have shrunk under their selections. A selection past the
	// end still draws a cursor on the last row, but Enter resolves to nothing.
	d.sel = clampIndex(d.sel, len(d.visibleFailuresLocked()))
	d.mu.Unlock()
	d.treeSel.Store(int32(clampIndex(int(d.treeSel.Load()), len(d.treeRows()))))
	d.streamOff.Store(0)
	d.repaint()
}

func clampIndex(i, n int) int {
	if i >= n {
		i = n - 1
	}
	if i < 0 {
		return 0
	}
	return i
}

// ShowResults moves the view into its results state without changing its shape.
func (d *Display) ShowResults(res results) {
	// Taken before the done flag is set, so it is a live reading rather than
	// the frozen one it is about to become.
	final := d.snapshot()
	d.mu.Lock()
	d.res = res
	d.sel = 0
	d.final = &final
	d.mu.Unlock()
	d.done.Store(true)
	d.repaint()
}

// Move steps the problem selection, and does nothing while the scan is running.
func (d *Display) Move(n int) { d.selectBy(n, false) }

func (d *Display) SelectFirst() { d.selectBy(0, true) }
func (d *Display) SelectLast()  { d.selectBy(1<<30, true) }

func (d *Display) selectBy(i int, absolute bool) {
	if !d.done.Load() {
		return
	}
	d.mu.Lock()
	if total := len(d.visibleFailuresLocked()); total > 0 {
		if absolute {
			d.sel = i
		} else {
			d.sel += i
		}
		if d.sel >= total {
			d.sel = total - 1
		}
		if d.sel < 0 {
			d.sel = 0
		}
	}
	d.mu.Unlock()
	d.repaint()
}

// TogglePause is only meaningful while the scan is running.
func (d *Display) TogglePause() {
	if d.done.Load() || d.gate == nil {
		return
	}
	d.gate.toggle()
	d.repaint()
}

// bar renders a proportional bar in block characters. Eighth-blocks give the
// bar sub-cell resolution, so it advances smoothly on a narrow terminal
// instead of jumping a whole cell at a time.
func bar(frac float64, width int) string {
	if width <= 0 {
		return ""
	}
	if frac < 0 {
		frac = 0
	}
	if frac > 1 {
		frac = 1
	}
	eighths := int(frac * float64(width) * 8)
	full := eighths / 8
	rem := eighths % 8
	var b strings.Builder
	b.WriteString(strings.Repeat("█", full))
	if full < width {
		if rem > 0 {
			b.WriteRune([]rune(" ▏▎▍▌▋▊▉")[rem])
			full++
		}
		if full < width {
			b.WriteString(strings.Repeat("·", width-full))
		}
	}
	return b.String()
}

// The frame fills the terminal. What gets capped is the elements inside it: a
// 300-column terminal is not a reason to draw a 100-cell progress bar, or to
// push a size column three hundred cells from the bar it belongs to, because
// the eye cannot associate them across that gap. Capping the frame instead
// leaves a band of dead terminal down one side, which is worse.
const (
	maxBarWidth   = 24
	maxStatsWidth = 38
	minStatsWidth = 32
	maxPathWidth  = 72
)

func capAt(v, max int) int {
	if v > max {
		return max
	}
	return v
}

func uiWidth(cols int) int {
	if cols < 20 {
		return 20
	}
	return cols
}

func (d *Display) frame() []string {
	_, cols := d.r.Size()
	cols = uiWidth(cols)
	done := d.doneFiles.Load()
	dBytes := d.doneBytes.Load()
	elapsed := time.Since(d.start)
	secs := int64(elapsed.Seconds())

	// In-flight bytes count toward the bar. Without them a single very large
	// file leaves the bar frozen for minutes while real work is happening.
	var inflight int64
	for _, s := range d.slots {
		if s.active.Load() {
			inflight += s.done.Load()
		}
	}

	frac := 0.0
	if d.totalBytes > 0 {
		frac = float64(dBytes+inflight) / float64(d.totalBytes)
	} else if d.total > 0 {
		frac = float64(done) / float64(d.total)
	}

	var rate int64
	if elapsed > 0 {
		rate = int64(float64(dBytes+inflight) / elapsed.Seconds())
	}
	eta := "--"
	if rate > 0 && d.totalBytes > 0 {
		remain := d.totalBytes - dBytes - inflight
		if remain > 0 {
			eta = fmtDur(remain / rate)
		} else {
			eta = "0s"
		}
	}

	var rows []string
	rows = append(rows, "")

	// Headline bar.
	head := fmt.Sprintf(" %s %3.0f%%  %s / %s",
		bar(frac, maxInt(10, cols/3)), frac*100,
		humanBytes(dBytes+inflight), humanBytes(d.totalBytes))
	rows = append(rows, truncVisible(head, cols-1))

	if d.expanded.Load() {
		rows = append(rows, "")
		for i, s := range d.slots {
			rows = append(rows, truncVisible(d.slotRow(i, s, cols), cols-1))
		}
		rows = append(rows, "")
	}

	stats := fmt.Sprintf(" %s/s · %d/%d files · %s elapsed · eta %s",
		humanBytes(rate), done, d.total, fmtDur(secs), eta)
	rows = append(rows, truncVisible(stats, cols-1))

	counts := fmt.Sprintf(" %s %d   %s %d   %s %d   %s %d",
		d.c.green("ok"), d.nOK.Load(),
		d.c.red("mismatch"), d.nMismatch.Load(),
		d.c.yellow("missing"), d.nMissing.Load(),
		d.c.yellow("io"), d.nIOErr.Load())
	hint := "[space] detail  [q] quit"
	if pad := cols - 1 - visibleLen(counts) - len(hint); pad > 0 {
		counts += strings.Repeat(" ", pad) + d.c.dim(hint)
	}
	rows = append(rows, truncVisible(counts, cols-1))
	return rows
}

func (d *Display) slotRow(i int, s *slot, cols int) string {
	label := fmt.Sprintf(" %2d ", i+1)
	if !s.active.Load() {
		return label + d.c.dim("idle")
	}
	p, _ := s.path.Load().(string)
	size := s.size.Load()
	dn := s.done.Load()
	frac := 0.0
	if size > 0 {
		frac = float64(dn) / float64(size)
	}
	const bw, sizeW = 10, 9
	sizeStr := humanBytes(size)
	// Fixed columns first, filename gets whatever is left.
	fixed := len([]rune(label)) + bw + len(" 100%  ") + sizeW + 2
	nameW := capAt(cols-1-fixed, maxPathWidth)
	if nameW < 8 {
		nameW = 8
	}
	return fmt.Sprintf("%s%s %3.0f%%  %s  %s",
		label, d.c.cyan(bar(frac, bw)), frac*100,
		padRight(tailRunes(displayPath(p), nameW), nameW),
		d.c.dim(padRight(sizeStr, sizeW)))
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// recentLine is one rendered output line plus the outcome it belongs to.
// Lines from one verdict share a group, so a three-line mismatch is one thing
// to point at and one step of the scroll rather than three.
type recentLine struct {
	outcome Outcome
	path    string
	text    string
	group   int
	first   bool // the line that holds the outcome and the path
}

// menuState is the prompt drawn inside the left pane. Rendering it as pane
// content rather than overlaying whole terminal rows keeps the pane borders
// intact, which is what makes a contextual menu look like part of the screen.
type menuState struct {
	open    bool
	title   string
	lines   []string
	buttons []string
	sel     int
}

type logGroup struct {
	group int
	start int
	end   int // exclusive
	path  string
}

// logGroups is the filtered stream grouped by verdict. streamOff indexes these
// groups, not the rendered lines, so scrolling moves from file to file.
func (d *Display) logGroups() []logGroup {
	match, filtered := d.filter()
	d.mu.Lock()
	defer d.mu.Unlock()
	groups := make([]logGroup, 0, len(d.recent))
	n := 0
	for _, l := range d.recent {
		if filtered && !match(l.outcome) {
			continue
		}
		if k := len(groups); k > 0 && groups[k-1].group == l.group {
			groups[k-1].end = n + 1
		} else {
			groups = append(groups, logGroup{group: l.group, start: n, end: n + 1, path: l.path})
		}
		n++
	}
	return groups
}

// oldestLogOffset is the offset that selects the first verdict in the log.
func (d *Display) oldestLogOffset() int64 {
	return int64(maxInt(len(d.logGroups())-1, 0))
}

func (d *Display) selectedLogGroup() (logGroup, int, bool) {
	groups := d.logGroups()
	if len(groups) == 0 {
		return logGroup{}, 0, false
	}
	off := int(d.streamOff.Load())
	if off >= len(groups) {
		off = len(groups) - 1
	}
	if off < 0 {
		off = 0
	}
	return groups[len(groups)-1-off], off, true
}

// Panes the arrow keys can act on.
const (
	focusStream int32 = iota
	focusStats
	focusBand
	focusCount
)

// statFilters are the counters the statistics pane offers, in the order drawn.
//
// "all" is first so there is always a way back, and "needs attention" groups
// the three outcomes that want a decision above its own subcategories. It is
// not called failures: a missing sidecar is a file nobody has checked yet, not
// one found wrong. Reading "5 problems"
// and then having to add three numbers together to check is the sort of
// arithmetic a summary exists to save, and wanting everything that went wrong
// without caring how it went wrong is the common case on a large volume.
var statFilters = []struct {
	label string
	depth int
	// match reports whether an outcome belongs to this category. Nil means
	// everything, which is not the same as a predicate that always returns
	// true: it also means "apply no filter at all".
	match func(Outcome) bool
}{
	{label: "all", depth: 0},
	{label: "verified", depth: 1, match: func(o Outcome) bool { return o == OutcomeOK }},
	{label: "needs attention", depth: 1, match: isProblem},
	{label: "mismatched", depth: 2, match: func(o Outcome) bool { return o == OutcomeMismatch }},
	{label: "missing sidecar", depth: 2, match: func(o Outcome) bool { return o == OutcomeMissing }},
	{label: "io errors", depth: 2, match: func(o Outcome) bool { return o == OutcomeIOError }},
}

// isProblem is every outcome that means something needs attention. Unverified
// is deliberately not one: a sidecar written but not read back is a thing the
// run chose not to check, not a thing it found wrong.
func isProblem(o Outcome) bool {
	switch o {
	case OutcomeMismatch, OutcomeMissing, OutcomeIOError:
		return true
	}
	return false
}

// CycleFocus moves the arrow keys to the next pane. The band is skipped while
// it is hidden, so tab never parks focus somewhere invisible.
func (d *Display) CycleFocus() {
	next := d.focus.Load()
	// At most one full cycle: if nothing else is focusable, focus stays put.
	for i := int32(0); i < focusCount; i++ {
		next = (next + 1) % focusCount
		if d.focusable(next) {
			break
		}
	}
	d.focus.Store(next)
	d.repaint()
}

// focusable reports whether a pane is drawn and has something to point at. A
// clean run's band holds no problems, so tab must not offer it: a focus you
// cannot see and keys that do nothing is worse than two panes.
func (d *Display) focusable(f int32) bool {
	switch f {
	case focusBand:
		if !d.showBand.Load() {
			return false
		}
		if !d.done.Load() {
			// Worker rows have nothing to select and nothing to scroll: they
			// are as long as the worker count and change on their own. A
			// focus stop whose keys do nothing is worse than one pane fewer.
			return false
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		return len(d.visibleFailuresLocked()) > 0
	default:
		return true
	}
}

// pageSize is one screenful of whatever has focus.
func (d *Display) pageSize() int {
	h := int(d.paneH.Load())
	if d.focus.Load() == focusBand {
		h = int(d.bandH.Load())
	}
	if h < 1 {
		h = 1
	}
	return h
}

// Scroll moves whatever has focus.
func (d *Display) Scroll(n int) {
	switch d.focus.Load() {
	case focusStats:
		sel := d.statSel.Load() + int32(n)
		if sel < 0 {
			sel = 0
		}
		if int(sel) >= len(statFilters) {
			sel = int32(len(statFilters) - 1)
		}
		if sel != d.statSel.Load() {
			// Back to the newest line and the first file. A filter changes
			// how many lines and how many files exist, so an offset or an
			// index carried over from the previous one points at nothing in
			// particular: the stream appeared to jump, or to empty itself,
			// with no visible cause, and the selection landed on a file the
			// list no longer showed.
			d.streamOff.Store(0)
			d.treeSel.Store(0)
			d.mu.Lock()
			d.sel = 0
			d.mu.Unlock()
		}
		d.statSel.Store(sel)
	case focusBand:
		d.selectBy(n, false)
		return
	default:
		if d.treeMode.Load() && d.tree != nil {
			d.MoveTree(n)
			return
		}
		// One step is one verdict, even when it rendered as several lines.
		off := d.streamOff.Load() - int64(n)
		if off < 0 {
			off = 0
		}
		if oldest := d.oldestLogOffset(); off > oldest {
			off = oldest
		}
		d.streamOff.Store(off)
	}
	d.repaint()
}

// ScrollHome and ScrollEnd jump the focused pane to its ends.
func (d *Display) ScrollHome() {
	switch d.focus.Load() {
	case focusStats:
		d.statSel.Store(0)
		d.streamOff.Store(0)
		d.treeSel.Store(0)
		d.mu.Lock()
		d.sel = 0
		d.mu.Unlock()
	case focusBand:
		d.selectBy(0, true)
		return
	default:
		if d.treeMode.Load() && d.tree != nil {
			d.MoveTree(-1 << 30)
			return
		}
		d.streamOff.Store(d.oldestLogOffset())
	}
	d.repaint()
}

func (d *Display) ScrollEnd() {
	switch d.focus.Load() {
	case focusStats:
		d.statSel.Store(int32(len(statFilters) - 1))
		d.streamOff.Store(0)
		d.treeSel.Store(0)
		d.mu.Lock()
		d.sel = 0
		d.mu.Unlock()
	case focusBand:
		d.selectBy(1<<30, true)
		return
	default:
		if d.treeMode.Load() && d.tree != nil {
			d.MoveTree(1 << 30)
			return
		}
		d.streamOff.Store(0)
	}
	d.repaint()
}

// visibleFailuresLocked is the failure list as filtered, which is what the
// band lists, what the selection indexes, and what the detail pane reads.
// Callers hold d.mu.
//
// One list for all three. The band used to filter a local copy while the
// selection still indexed the unfiltered one, so with a filter applied the
// cursor marked one row and the evidence pane described a different file.
func (d *Display) visibleFailuresLocked() []Failure {
	if d.res.counts == nil {
		return nil
	}
	fs := d.res.counts.Failures
	match, filtered := d.filter()
	if !filtered {
		return fs
	}
	kept := make([]Failure, 0, len(fs))
	for _, f := range fs {
		if match(f.Outcome) {
			kept = append(kept, f)
		}
	}
	return kept
}

// filter is the predicate the stream and the problem list are limited to. The
// second return says whether any limit applies.
func (d *Display) filter() (func(Outcome) bool, bool) {
	f := statFilters[int(d.statSel.Load())%len(statFilters)]
	return f.match, f.match != nil
}

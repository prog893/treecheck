// treecheck verifies files against SHA-256 sidecars to catch silent corruption.
//
// When it reports clean, the data is intact. Every bug worth fixing here is one
// that breaks that promise without being visible in the output, so the design
// rule throughout is that a run which checked less than it claims must never be
// able to reach the clean verdict by any path.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

var version = "2.0.0"

type options struct {
	dirs     []string
	create   bool
	force    bool
	noVerify bool
	strict   bool
	verbose  bool
	jobs     int
	maxDepth int
	exclude  []string
	// noDefaultExcludes turns off the built-in hidden-entry prune. An
	// explicitly empty -e value sets it for the whole run.
	noDefaultExcludes bool
	dash              bool
	log               bool
	review            bool
	noReview          bool
}

func usage(w *os.File) {
	_, _ = fmt.Fprint(w, `Usage: treecheck [OPTIONS] <directory> [directory...]

Walks every named directory and checks each file against its .sha256
sidecar, reporting anything whose contents no longer match. Recursive by default.
Never modifies, moves or deletes your data.

OPTIONS:
  -c              Create missing sidecars, and verify the ones that exist
  -f              Overwrite existing sidecars (use with -c)
  -n              Skip verification (create only; requires -c)
  -e DIRS         Exclude directories, comma-separated; -e "" scans hidden entries
  -j N, --jobs N  Hash across N parallel workers (default: one per CPU, up to 8)
  -v              Verbose (report how many files were skipped)
  --no-recurse    Only the named directory (same as --max-depth 1)
  --max-depth N   Descend at most N levels
  --strict        Treat missing sidecars as a failure too
  --log           Print verdicts to stdout instead of taking over the screen
  --review        With --log, show the results view when the run ends
  --no-review     Never show the results view
  -V, --version   Print version and exit
  -h              Show this help

EXIT STATUS:
  0   clean
  1   verification failed: a mismatch, an I/O error, or a failed walk
  2   nothing corrupt, but some files have no usable sidecar yet
  130 interrupted: only the files reported as scanned were checked

KEYS (on a terminal, unless --log):
  tab             Move focus between the log, the filter and the file list
  up, down, j, k  Scroll or select in the focused pane (PgUp, PgDn, g, G too)
  space           Show or hide the worker rows while scanning
  left, right     Collapse or expand a folder in tree view
  enter           Details and actions for the selected row, once finished
  p               Pause or resume the hashing
  v               Toggle between tree and log views
  q               Stop and exit

EXAMPLES:
  treecheck /data/vol1                       Verify the whole tree
  treecheck -c /data/vol1                    Create missing sidecars, verify rest
  treecheck -cn /data/vol1                   Create only, skip verification
  treecheck --no-recurse /data/vol1          Top level only
  treecheck -e "temp,cache" /data/vol1       Skip those directories
  treecheck --strict /data/vol1              Missing sidecars are failures too
  treecheck /data/vol1 /data/vol2            Check two roots in one view
`)
}

func parseArgs(argv []string, stdout, stderr *os.File) (*options, int) {
	o := &options{jobs: -1}
	fail := func(format string, args ...any) {
		fmt.Fprintf(stderr, "ERROR: %s\n", displayPath(fmt.Sprintf(format, args...)))
	}
	i := 0
	needInt := func(flag string) (int, bool) {
		i++
		if i >= len(argv) {
			fail("%s needs a positive integer, got: <missing>", flag)
			return 0, false
		}
		n, err := strconv.Atoi(argv[i])
		if err != nil || n < 1 {
			fail("%s needs a positive integer, got: %s", flag, argv[i])
			return 0, false
		}
		return n, true
	}
	for ; i < len(argv); i++ {
		a := argv[i]
		switch {
		case a == "-h" || a == "--help":
			usage(stdout)
			return nil, 0
		case a == "-V" || a == "--version":
			fmt.Fprintf(stdout, "treecheck %s\n", version)
			return nil, 0
		case a == "--strict":
			o.strict = true
		case a == "--dash":
			// Kept as a no-op: it named the default before the default
			// became the default, and silently rejecting it would break
			// anyone's muscle memory for nothing.
			o.dash = true
		case a == "--log":
			o.log = true
		case a == "--review":
			o.review = true
		case a == "--no-review":
			o.noReview = true
		case a == "--no-recurse":
			o.maxDepth = 1
		case a == "--max-depth":
			n, ok := needInt("--max-depth")
			if !ok {
				return nil, 1
			}
			o.maxDepth = n
		case a == "-j" || a == "--jobs":
			n, ok := needInt(a)
			if !ok {
				return nil, 1
			}
			o.jobs = n
		case a == "-e":
			i++
			if i >= len(argv) {
				fail("-e needs a comma-separated list of directories")
				return nil, 1
			}
			// An empty value is a sticky sentinel: it disables the built-in
			// hidden-entry prune for the whole run. Other -e values still
			// exclude their directories, whatever the order of the flags.
			if strings.TrimSpace(argv[i]) == "" {
				o.noDefaultExcludes = true
			} else {
				o.exclude = append(o.exclude, strings.Split(argv[i], ",")...)
			}
		case strings.HasPrefix(a, "--"):
			fail("Unknown option: %s", a)
			usage(stdout)
			return nil, 1
		case strings.HasPrefix(a, "-") && len(a) > 1:
			// Clustered short flags, so -cn works like -c -n.
			for _, r := range a[1:] {
				switch r {
				case 'c':
					o.create = true
				case 'f':
					o.force = true
				case 'n':
					o.noVerify = true
				case 'v':
					o.verbose = true
				default:
					fail("Unknown: -%c", r)
					usage(stdout)
					return nil, 1
				}
			}
		default:
			o.dirs = append(o.dirs, a)
		}
	}
	if len(o.dirs) == 0 {
		fail("No directory specified")
		usage(stdout)
		return nil, 1
	}
	if o.noVerify && !o.create {
		// Not an error: -n is a valid flag that, without -c, asks for nothing.
		// Reported on stdout and exiting 0, because a no-op ran correctly and
		// a caller scripting on the exit status should not see a failure.
		fmt.Fprintln(stdout, "Nothing to do: verify mode with skip-verify flag")
		return nil, 0
	}
	for _, d := range o.dirs {
		fi, err := os.Stat(d)
		if err != nil || !fi.IsDir() {
			fail("Directory not found: %s", d)
			return nil, 1
		}
	}
	if o.jobs < 1 {
		o.jobs = defaultJobs()
	}
	return o, -1
}

// defaultJobs caps the worker count well below the core count on purpose.
//
// One worker hashes at roughly 2 GiB/s here, so eight of them muster more
// hashing capacity than any single NVMe can feed, and past that point the
// workers contend for the disk rather than sharing it. Measured on a 24-core
// M2 Ultra across three workload shapes, wall clock against worker count:
//
//	-j       2000 tiny   6x400MiB   300x384KiB
//	 1          0.514      1.261        0.179
//	 8          0.074      0.228        0.041
//	24          0.132      0.229        0.040
//	32          0.136      0.230        0.042
//
// Eight is at or within noise of the best time in every column, and the tiny
// file case degrades by 80% by the time the count reaches the core count. One
// worker per core is the right default only for a design that pays a process
// spawn per file and needs the concurrency to hide it; nothing here pays that,
// so the default follows the measurement instead.
//
// -j overrides this, and is the right knob for a device that genuinely wants
// more in flight.
func defaultJobs() int {
	if n := runtime.NumCPU(); n < 8 {
		return n
	}
	return 8
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(argv []string, stdout, stderr *os.File) int {
	o, code := parseArgs(argv, stdout, stderr)
	if o == nil {
		return code
	}

	fail := func(format string, args ...any) {
		fmt.Fprintf(stderr, "ERROR: %s\n", displayPath(fmt.Sprintf(format, args...)))
	}
	tty := isTerminal(stdout)

	// An interactive terminal gets a full-screen view that owns the terminal
	// and hands it back exactly as it found it. Nothing is written to stdout
	// in that mode, deliberately: a scan is something you watch and then act
	// on, not a wall of "ok" lines to leave behind in the scrollback. The
	// findings are inspected in the results view before it exits.
	//
	// Output that is genuinely wanted as text goes through a pipe or a
	// redirect, neither of which is a terminal, and both of which take the
	// plain path below unchanged. --log asks for that path on a terminal too.
	// Diagnostics for things that should not happen at all, a failed walk
	// above all, keep going to stderr, which survives the screen being
	// restored.
	fullScreen := tty && !o.log
	// out writes only when something is expected to be left on the screen.
	out := func(format string, args ...any) {
		if !fullScreen {
			fmt.Fprintf(stdout, format, args...)
		}
	}
	c := newColors(tty)
	start := time.Now()

	mode := "Verify only"
	switch {
	case o.create && o.noVerify:
		mode = "Create only"
	case o.create:
		mode = "Create + Verify"
	}
	scope := "Depth: unlimited"
	if o.maxDepth > 0 {
		scope = fmt.Sprintf("Depth: %d", o.maxDepth)
	}

	// Set by a signal at any point, including while a prompt owns the
	// terminal. An interrupt takes precedence over an affirmative answer.
	var interrupted atomic.Bool

	// Planning and walking form one loop. A retry replans from the command
	// line so it cannot inherit a fold or a directory identity decided before
	// a walk failed.
	var roots []rootSpec
	var rootNames []string
	var walkRes []walkResult
	var planned []rootSpec
	walkFailed := false
	for {
		roots = resolveRoots(o.dirs)
		for _, r := range roots {
			if r.err != nil {
				fail("could not resolve %s: %v", displayPath(r.given), r.err)
				return 1
			}
		}
		// A retry is authorized against the operands as they stood when the
		// prompt was shown. If any of them changed while the prompt was open,
		// the authorization no longer applies to the new directories.
		if planned != nil {
			prev := make(map[string]rootSpec, len(planned))
			for _, r := range planned {
				prev[r.given] = r
			}
			if len(prev) != len(roots) {
				fail("root set changed while Retry was pending")
				return 1
			}
			for _, r := range roots {
				p, ok := prev[r.given]
				if !ok || p.resolved != r.resolved || p.info == nil || r.info == nil ||
					!os.SameFile(p.info, r.info) {
					fail("%s changed while Retry was pending", displayPath(r.given))
					return 1
				}
			}
		}
		planned = roots
		var nested []rootSpec
		roots, nested = foldRoots(roots, o.exclude, o.maxDepth, o.noDefaultExcludes)
		if len(nested) > 0 {
			folds := make([]foldPair, 0, len(nested))
			for _, d := range nested {
				keeper := ""
				for _, k := range roots {
					if walkCovers(k.resolved, d.resolved,
						o.exclude, o.maxDepth, o.noDefaultExcludes) {
						keeper = k.given
						break
					}
				}
				if keeper == "" && len(roots) > 0 {
					keeper = roots[0].given
				}
				folds = append(folds, foldPair{keep: keeper, drop: d.given})
			}
			if fullScreen {
				choice := confirmChoice(stdout, c, "nested roots",
					func(rows int) []string { return foldLines(folds, rows) },
					[]string{"OK", "Cancel"}, &interrupted)
				if interrupted.Load() {
					return 130
				}
				if choice != 0 {
					if choice == choiceInterrupted {
						return 130
					}
					return 1
				}
			} else {
				for _, l := range foldLines(folds, 2*len(folds)+4) {
					fmt.Fprintf(stderr, "WARNING: %s\n", l)
				}
			}
		}
		// A folded child is never walked on its own. Confirm it still exists
		// with the identity the fold was approved against.
		for _, d := range nested {
			if _, err := os.Lstat(d.clean); err != nil {
				fail("nested root %s changed before the walk", displayPath(d.given))
				return 1
			}
			resolved, err := filepath.EvalSymlinks(d.clean)
			if err != nil || filepath.Clean(resolved) != d.resolved {
				fail("nested root %s changed before the walk", displayPath(d.given))
				return 1
			}
			fi, err := os.Stat(d.resolved)
			if err != nil || d.info == nil || !os.SameFile(fi, d.info) {
				fail("nested root %s changed before the walk", displayPath(d.given))
				return 1
			}
		}
		rootNames = make([]string, len(roots))
		for i, r := range roots {
			rootNames[i] = r.shown
		}

		// Roots are isolated, so they are walked in parallel. The merge is
		// sorted globally before indices are assigned, or the reorder buffer
		// and the byte-order contract would no longer agree.
		walkRes = walkRoots(roots, o)

		// A fold hands a named root to another root's walk. If that walk did
		// not enter it, whatever the reason, nothing in it was checked.
		for _, i := range unreachedFolds(nested, walkRes) {
			fail("nested root %s was not reached by the walk that covers it",
				displayPath(nested[i].given))
			return 1
		}

		failed := -1
		for i := range walkRes {
			if walkRes[i].Err != nil {
				failed = i
				break
			}
		}
		if failed < 0 {
			break
		}
		if !fullScreen {
			for i := range roots {
				if walkRes[i].Err != nil {
					fail("could not walk %s: %v",
						roots[i].given, walkRes[i].Err)
				}
			}
			// A create run must not write from a partial plan. Verification
			// can still report the evidence from reachable files, marked
			// partial by the exit status and the diagnostic above.
			if o.create {
				return 1
			}
			walkFailed = true
			break
		}
		msg := fmt.Sprintf("%s could not be read: %v",
			roots[failed].given, walkRes[failed].Err)
		choice := confirmChoice(stdout, c, "walk failed",
			func(int) []string { return []string{displayPath(msg)} }, []string{"Retry", "Exit"}, &interrupted)
		if interrupted.Load() {
			return 130
		}
		if choice != 0 {
			if choice == choiceInterrupted {
				return 130
			}
			return 1
		}
	}

	if len(rootNames) == 1 {
		out("Mode: %s | Dir: %s | %s\n", mode, displayPath(rootNames[0]), scope)
	} else {
		out("Mode: %s | %d dirs | %s\n", mode, len(rootNames), scope)
	}
	if len(o.exclude) > 0 {
		out("Excluding: %s\n", strings.Join(o.exclude, " "))
	}
	if o.jobs > 1 {
		out("Workers: %d (parallel hashing)\n", o.jobs)
	}
	out("\n")

	var w walkResult
	seenFiles := make(map[string]bool)
	seenSidecars := make(map[string]bool)
	for _, wr := range walkRes {
		for _, f := range wr.Files {
			// Two roots can name the same physical file by different paths.
			// Checking it twice would publish two sidecars from two workers.
			path := f.CheckPath
			if path == "" {
				path = f.Path
			}
			key := f.DestKey
			if key == "" {
				key = path
			}
			if seenFiles[key] {
				continue
			}
			seenFiles[key] = true
			w.Files = append(w.Files, f)
		}
		for key := range wr.Sidecars {
			seenSidecars[key] = true
		}
	}
	w.Total = len(w.Files) + len(seenSidecars)
	w.Bytes = 0
	for _, f := range w.Files {
		w.Bytes += f.Size
	}
	sort.Slice(w.Files, func(i, j int) bool { return w.Files[i].Path < w.Files[j].Path })

	if o.verbose {
		if skipped := w.Total - len(w.Files); skipped > 0 {
			out("Skipping %d file(s): sidecars and excluded paths\n\n", skipped)
		}
	}

	if o.jobs > len(w.Files) && len(w.Files) > 0 {
		o.jobs = len(w.Files)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Stopping early is one concept with two triggers: a signal, and the quit
	// key. Both mark the run interrupted and cancel the context the workers
	// observe, so the scan actually stops rather than merely remembering that
	// it was asked to. Keeping them separate is how pressing q came to report
	// "Completed with errors": the run had not failed, it had been stopped.
	//
	// The flag is read by the parent that observes the result, never by a
	// handler that might be running somewhere its writes are discarded.
	gate := &pauseGate{}
	// Stopping early, however it was asked for, ends the run: it does not
	// divert into the results view. Ctrl-C means stop, and a q labelled quit
	// that instead moves to another screen is not one. Both also leave the
	// results partial, which is not a list worth holding a terminal open on.
	stop := func() {
		// A paused run must still stop: release the gate before cancelling so
		// nothing is left blocked on it while the rest waits for the workers.
		gate.release()
		interrupted.Store(true)
		cancel()
	}

	sigc := make(chan os.Signal, 1)
	signal.Notify(sigc, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		if _, ok := <-sigc; ok {
			stop()
		}
	}()

	stopKeys := func() {}
	var disp *Display
	if tty && len(w.Files) > 0 {
		disp = NewDisplay(NewRenderer(stdout), c, o.jobs, len(w.Files), w.Bytes,
			rootNames, mode, fullScreen)
		disp.BuildTree(w.Files, rootNames)
		disp.gate = gate
		disp.Run()
		// The key watcher gets its own cancellation, separate from the run's.
		// Two readers on one terminal means whoever blocks on it first takes
		// the keystroke, so the watcher has to be shut down before the review
		// screen opens rather than merely when the process exits.
		kctx, kstop := context.WithCancel(ctx)
		kdone := make(chan struct{})
		stopKeys = func() {
			kstop()
			<-kdone
		}
		go watchKeys(kctx, disp, stop, kdone)
	}

	if o.jobs > 1 {
		// Not in the full-screen view: the frame's title already names the
		// worker count, and repeating it in the verdict stream says the same
		// thing twice in the same glance. A log has no frame, and this line is
		// what records how the run was parallelised.
		out("Hashing with %d parallel workers...\n", o.jobs)
	}

	// Assigned only when there is a display: a nil *Display in the interface
	// would not compare equal to nil.
	var obs workObserver
	if disp != nil {
		obs = disp
	}
	verdicts := runWorkers(ctx, w.Files, o, obs, gate)

	// Emitted in walk order, always, whether the destination is a terminal or
	// a pipe. Results arrive in completion order; a reorder buffer holds the
	// early ones so two runs over one tree produce diffable output without
	// giving up liveness.
	var counts Counters
	emit := func(v Verdict, lines []string) {
		if disp != nil {
			disp.CommitVerdict(v, lines)
			return
		}
		for _, l := range lines {
			out("%s\n", l)
		}
	}
	pending := map[int]Verdict{}
	next := 0
	for v := range verdicts {
		pending[v.Index] = v
		for {
			nv, ok := pending[next]
			if !ok {
				break
			}
			delete(pending, next)
			next++
			if nv.Token == "" {
				continue // never reached; counted below
			}
			counts.Add(nv)
			emit(nv, nv.Render(c))
		}
	}
	// Anything still buffered belongs to an interrupted run: its index never
	// completed, so the records after it were never drained.
	ids := make([]int, 0, len(pending))
	for k := range pending {
		ids = append(ids, k)
	}
	sort.Ints(ids)
	for _, k := range ids {
		v := pending[k]
		if v.Token == "" {
			continue
		}
		counts.Add(v)
		emit(v, v.Render(c))
	}
	counts.Unreached = len(w.Files) - counts.Scanned

	if disp != nil {
		disp.Close()
	}
	// Released before anything else may want the terminal.
	stopKeys()
	signal.Stop(sigc)

	elapsed := int64(time.Since(start).Seconds())
	if !fullScreen {
		fmt.Fprintln(stdout)
		counts.Write(stdout, c, o.create, elapsed)
	}

	rc := counts.ExitCode(walkFailed, interrupted.Load(), o.strict, o.create)

	// Opened only for a terminal, and never when the run was stopped: an
	// interrupted scan's problem list is a partial one, and holding the
	// terminal open on it invites reading it as complete. A pipe, a
	// redirected log and a script all take the path they always took.
	// The full-screen view does not end when the scan does. It stays up with
	// the results, because the whole reason to watch a scan is to act on what
	// it found, and a screen that vanishes the moment it has something to say
	// makes you re-run to read it.
	if fullScreen && disp != nil {
		if interrupted.Load() || o.noReview {
			// Asked to leave, so leave. The screen is handed back untouched.
			disp.Screen().Leave()
			return rc
		}
		// An action can repair a file or find new damage, so the status is the
		// one the results view ended on, not the one it opened with.
		return runResults(disp, results{
			counts: &counts, roots: rootNames, mode: mode, elapsed: elapsed, status: rc,
			walkFailed: walkFailed, strict: o.strict, create: o.create,
		})
	}

	switch rc {
	case 0:
		fmt.Fprintln(stdout, c.green("✓ Completed successfully"))
	case 2:
		fmt.Fprintln(stdout, c.yellow("Completed: nothing corrupt, but some files have no sidecar"))
	case 130:
		fmt.Fprintln(stdout, c.yellow("Interrupted: the counters above cover only the files reached"))
	default:
		fail("Completed with errors")
	}

	// On a terminal in --log mode the results view is opt-in, since the run
	// has already printed everything it knows.
	if tty && !o.noReview && !interrupted.Load() && (o.review || len(counts.Failures) > 0) {
		runReviewStandalone(stdout, c, o.jobs, results{
			counts: &counts, roots: rootNames, mode: mode, elapsed: elapsed, status: rc,
			walkFailed: walkFailed, strict: o.strict, create: o.create,
		})
	}
	return rc
}

// maxWalks bounds how many roots are walked at once. Each walk holds up to
// maxHeldDirs handles, so without a bound here many deep roots together could
// still exhaust the process's descriptors.
const maxWalks = 4

func walkRoots(roots []rootSpec, o *options) []walkResult {
	res := make([]walkResult, len(roots))
	slots := make(chan struct{}, maxWalks)
	var wg sync.WaitGroup
	for i := range roots {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			res[i] = walkTree(roots[i].shown, roots[i].walk,
				roots[i].info, o.maxDepth, o.exclude, o.noDefaultExcludes, hashExt)
		}(i)
	}
	wg.Wait()
	return res
}

// workObserver is told what each worker is doing. The live view is one; the
// progress prompt of a scoped action is another.
type workObserver interface {
	Begin(worker int, path string, size int64)
	Progress(worker int, done int64)
	Finish(worker int, v Verdict)
}

// runWorkers dispatches the walk across goroutines. Every cross-goroutine fact
// travels on a channel: there is no scratch directory, no per-record result
// file and no event log, because workers share an address space. Nothing is
// written to disk except the sidecars themselves.
func runWorkers(ctx context.Context, files []File, o *options, obs workObserver, gate *pauseGate) <-chan Verdict {
	out := make(chan Verdict, o.jobs*4)
	type job struct {
		idx int
		f   File
	}
	jobs := make(chan job, o.jobs*2)
	publish := &publishLocks{}

	var wg sync.WaitGroup
	for wi := 0; wi < o.jobs; wi++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			buf := make([]byte, 1<<20)
			opts := checkOpts{create: o.create, force: o.force,
				noVerify: o.noVerify, publish: publish}
			for j := range jobs {
				select {
				case <-ctx.Done():
					return
				default:
				}
				if err := gate.wait(ctx); err != nil {
					return
				}
				var prog progressFn
				if obs != nil {
					obs.Begin(worker, j.f.Path, j.f.Size)
					prog = func(n int64) { obs.Progress(worker, n) }
				}
				checking := j.f
				if checking.CheckPath != "" {
					checking.Path = checking.CheckPath
				}
				v := checkFile(ctx, checking, opts, buf, prog, gate)
				v.Path = j.f.Path
				v.CheckPath = j.f.CheckPath
				v.Index = j.idx
				if obs != nil {
					obs.Finish(worker, v)
				}
				out <- v
			}
		}(wi)
	}

	go func() {
		defer close(jobs)
		for i, f := range files {
			select {
			case <-ctx.Done():
				return
			case jobs <- job{idx: i, f: f}:
			}
		}
	}()
	go func() { wg.Wait(); close(out) }()
	return out
}

package main

import (
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// treeNode is one entry in the folder tree. Directory nodes hold children;
// file nodes hold the counters for one File.Path. A directory's counters cover
// its whole subtree, whether or not that subtree is currently visible.
type treeNode struct {
	name                         string
	path                         string
	isFile                       bool
	expanded                     bool
	children                     []*treeNode
	parent                       *treeNode
	total                        int
	done                         int
	inflight                     int
	bytesTotal                   int64
	bytesDone                    int64
	ok, mismatch, missing, ioerr int
}

// treeRow is one fully copied line of the tree view. It holds no node pointer,
// so a caller can keep a row after the tree changes.
type treeRow struct {
	depth    int
	name     string
	path     string
	isFile   bool
	expanded bool
	matched  int
	bang     int
	question int
	unproc   int
	total    int
	done     int
	pct      float64
	glyph    byte
	plus     bool
}

type directoryStats struct {
	total, done, inflight        int
	ok, mismatch, missing, ioerr int
	matched                      int
}

// fileTree keeps one root node per display root. The mutex covers every
// counter and every expansion flag, so rows sees one instant of state.
type fileTree struct {
	mu       sync.Mutex
	roots    []*treeNode
	nodes    map[string]*treeNode
	outcomes map[string]Outcome
}

// bestRoot finds the display root containing p. String prefix alone is not
// enough: the relative path must not climb out of the root. When roots overlap,
// the longer one wins, so a nested display root owns its own files.
func bestRoot(roots []*treeNode, p string) (*treeNode, string) {
	var best *treeNode
	var relBest string
	for _, r := range roots {
		rel, err := filepath.Rel(r.path, p)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if best == nil || len(r.path) > len(best.path) {
			best, relBest = r, rel
		}
	}
	return best, relBest
}

// newFileTree seeds the tree from the walk's files. A file such as
// vol/setA/group1/f1.bin under the display root vol creates directory nodes for
// setA and group1 before the file node itself. Every node on that chain gets
// the file's weight. Roots start expanded; deeper directories start collapsed.
func newFileTree(files []File, roots []string) *fileTree {
	t := &fileTree{
		roots:    make([]*treeNode, 0, len(roots)),
		nodes:    make(map[string]*treeNode, len(files)+len(roots)),
		outcomes: make(map[string]Outcome, len(files)),
	}
	for _, root := range roots {
		clean := filepath.Clean(root)
		n := &treeNode{name: filepath.Base(clean), path: clean, expanded: true}
		t.roots = append(t.roots, n)
		t.nodes[clean] = n
	}
	// Two roots can share a base name. Their nodes stay distinct by path, and
	// the names then show enough of the path to tell them apart.
	names := make(map[string]int, len(t.roots))
	for _, n := range t.roots {
		names[n.name]++
	}
	for _, n := range t.roots {
		if names[n.name] > 1 {
			n.name = displayPath(n.path)
		}
	}
	for _, f := range files {
		root, rel := bestRoot(t.roots, f.Path)
		if root == nil {
			continue
		}
		cur := root
		if dir := filepath.Dir(rel); dir != "." {
			for _, comp := range strings.Split(dir, string(filepath.Separator)) {
				if comp == "" || comp == "." {
					continue
				}
				p := filepath.Join(cur.path, comp)
				n, ok := t.nodes[p]
				if !ok {
					n = &treeNode{name: comp, path: p, parent: cur}
					cur.children = append(cur.children, n)
					t.nodes[p] = n
				}
				cur = n
			}
		}
		n, ok := t.nodes[f.Path]
		if !ok {
			n = &treeNode{name: filepath.Base(f.Path), path: f.Path, isFile: true, parent: cur}
			cur.children = append(cur.children, n)
			t.nodes[f.Path] = n
		}
		for x := n; x != nil; x = x.parent {
			x.total++
			x.bytesTotal += f.Size
		}
	}
	for _, n := range t.nodes {
		sort.Slice(n.children, func(i, j int) bool { return n.children[i].name < n.children[j].name })
	}
	return t
}

// begin marks a file in flight. The file and all its ancestors move together.
func (t *fileTree) begin(path string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	n, ok := t.nodes[path]
	if !ok {
		return
	}
	for x := n; x != nil; x = x.parent {
		x.inflight++
	}
}

// abandon undoes a begin, for a file that will not produce a verdict.
func (t *fileTree) abandon(path string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	n, ok := t.nodes[path]
	if !ok {
		return
	}
	for x := n; x != nil; x = x.parent {
		x.inflight--
	}
}

// toggle flips the expansion of the node at path. Unknown paths are ignored.
func (t *fileTree) toggle(path string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if n, ok := t.nodes[path]; ok {
		n.expanded = !n.expanded
	}
}

// expansion records whether each directory is open. Closed ones are included,
// since a rebuilt tree starts with its roots open. A rebuild
// after an action must restore it: a folder that was open before the action
// closing underneath the reader hides the result of what they just did.
func (t *fileTree) expansion() map[string]bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	m := make(map[string]bool, len(t.nodes))
	for path, n := range t.nodes {
		if !n.isFile {
			m[path] = n.expanded
		}
	}
	return m
}

func (t *fileTree) restoreExpansion(m map[string]bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for path, expanded := range m {
		if n, ok := t.nodes[path]; ok && !n.isFile {
			n.expanded = expanded
		}
	}
}

func (t *fileTree) stats(path string, match func(Outcome) bool) (directoryStats, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	n, ok := t.nodes[path]
	if !ok || n.isFile {
		return directoryStats{}, false
	}
	s := directoryStats{
		total: n.total, done: n.done, inflight: n.inflight,
		ok: n.ok, mismatch: n.mismatch, missing: n.missing, ioerr: n.ioerr,
	}
	if match == nil {
		s.matched = n.total
	} else {
		s.matched = t.matchedUnder(n, match, make(map[*treeNode]matchedCounts, len(t.nodes))).matched
	}
	return s, true
}

// finish records a verdict on the file and its ancestors. A verdict with an
// empty token was interrupted and is ignored entirely. An unverified file is
// done and contributes its bytes, but counts as none of the four outcomes.
func (t *fileTree) finish(v Verdict) {
	if v.Token == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	n, ok := t.nodes[v.Path]
	if !ok {
		return
	}
	for x := n; x != nil; x = x.parent {
		x.inflight--
		x.done++
		x.bytesDone += v.Size
		switch v.Outcome {
		case OutcomeOK:
			x.ok++
		case OutcomeMismatch:
			x.mismatch++
		case OutcomeMissing:
			x.missing++
		case OutcomeIOError:
			x.ioerr++
		}
	}
	t.outcomes[v.Path] = v.Outcome
}

// matchedCounts is the aggregate of the files under a node that pass a filter.
type matchedCounts struct {
	matched, bang, question int
}

// rows returns a depth-first snapshot as values. A directory shows its
// children only when expanded. With a filter, a node appears only when some
// descendant file passes it; ancestors of a match stay, empty directories go.
func (t *fileTree) rows(match func(Outcome) bool) []treeRow {
	t.mu.Lock()
	defer t.mu.Unlock()
	// A collapsed tree shows a handful of rows. Sizing for every node made a
	// 50 ms repaint allocate the whole scan on each frame.
	out := make([]treeRow, 0, 16)
	if match == nil {
		for _, root := range t.roots {
			t.allRows(root, 0, &out)
		}
		return out
	}
	memo := make(map[*treeNode]matchedCounts, len(t.nodes))
	for _, root := range t.roots {
		t.matchingRows(root, 0, match, memo, &out)
	}
	return out
}

func (t *fileTree) allRows(n *treeNode, depth int, out *[]treeRow) {
	*out = append(*out, rowFromNode(n, depth, matchedCounts{}, false))
	if n.isFile || !n.expanded {
		return
	}
	for _, c := range n.children {
		t.allRows(c, depth+1, out)
	}
}

func (t *fileTree) matchingRows(n *treeNode, depth int, match func(Outcome) bool, memo map[*treeNode]matchedCounts, out *[]treeRow) {
	m := t.matchedUnder(n, match, memo)
	if m.matched == 0 {
		return
	}
	*out = append(*out, rowFromNode(n, depth, m, true))
	if n.isFile || !n.expanded {
		return
	}
	for _, c := range n.children {
		t.matchingRows(c, depth+1, match, memo, out)
	}
}

func (t *fileTree) matchedUnder(n *treeNode, match func(Outcome) bool, memo map[*treeNode]matchedCounts) matchedCounts {
	if m, ok := memo[n]; ok {
		return m
	}
	var m matchedCounts
	if n.isFile {
		if o, ok := t.outcomeOf(n); ok && match(o) {
			m.matched = 1
			switch o {
			case OutcomeMismatch, OutcomeIOError:
				m.bang = 1
			case OutcomeMissing:
				m.question = 1
			}
		}
	} else {
		for _, c := range n.children {
			cm := t.matchedUnder(c, match, memo)
			m.matched += cm.matched
			m.bang += cm.bang
			m.question += cm.question
		}
	}
	memo[n] = m
	return m
}

// outcomeOf prefers the recorded verdict. The counter fallback keeps a tree
// built by hand usable when no verdict map was populated.
func (t *fileTree) outcomeOf(n *treeNode) (Outcome, bool) {
	if o, ok := t.outcomes[n.path]; ok {
		return o, true
	}
	switch {
	case n.mismatch > 0:
		return OutcomeMismatch, true
	case n.ioerr > 0:
		return OutcomeIOError, true
	case n.missing > 0:
		return OutcomeMissing, true
	case n.ok > 0:
		return OutcomeOK, true
	}
	return OutcomeUnverified, false
}

func rowFromNode(n *treeNode, depth int, m matchedCounts, filtered bool) treeRow {
	r := treeRow{
		depth:    depth,
		name:     n.name,
		path:     n.path,
		isFile:   n.isFile,
		expanded: n.expanded,
		total:    n.total,
		done:     n.done,
	}
	if filtered {
		r.matched, r.bang, r.question = m.matched, m.bang, m.question
	} else {
		r.matched = n.total
		r.bang = n.mismatch + n.ioerr
		r.question = n.missing
		r.unproc = n.total - n.done
	}
	switch {
	case r.bang > 0:
		r.glyph = '!'
	case r.question > 0:
		r.glyph = '?'
	case r.unproc > 0:
		r.glyph = '-'
	default:
		r.glyph = '.'
	}
	r.plus = r.glyph == '!' && r.question > 0
	r.pct = rowPercent(n)
	return r
}

func rowPercent(n *treeNode) float64 {
	var f float64
	switch {
	case n.bytesTotal > 0:
		f = float64(n.bytesDone) / float64(n.bytesTotal)
	case n.total > 0:
		f = float64(n.done) / float64(n.total)
	}
	if f < 0 {
		return 0
	}
	if f > 1 {
		return 1
	}
	return f
}

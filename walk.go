package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// File is one entry the walk decided to check. Size comes from the walk's own
// stat rather than a separate pass.
//
// This is the logical size, not the allocated one that `du` reports. The two
// diverge in both directions: block rounding makes a one-byte file weigh a
// whole block, a sparse file's holes are hashed but never allocated, and `du`
// reports a second path to an already-counted inode as having no size at
// all. The logical size has none of those problems: it is the number of bytes
// the hash will actually read.
type File struct {
	Path      string
	Rel       string
	Size      int64
	CheckPath string
}

type walkResult struct {
	Files    []File
	Sidecars []string
	// Total counts every file the walk could have reached, so subtracting
	// the number checked reports what was passed over and why.
	Total int
	Bytes int64
	// Err is set when the traversal itself failed. A failed walk must never
	// be indistinguishable from an empty directory: reporting success over
	// whatever subset happened to be reachable is the exact failure this
	// tool exists to prevent.
	Err error
}

// walkTree enumerates one root's files to check, in byte order. displayRoot
// is the path the caller named; walkRoot is the path actually traversed, which
// differs only when the named root is a symbolic link.
//
// Hidden entries are pruned, not filtered after the fact, unless the caller
// passed an explicitly empty -e value. Descending into .Trashes,
// .DocumentRevisions-V100 and friends is what breaks on a real volume: they
// are unreadable, which turns an ordinary scan into a reported walk failure.
// The root itself is never pruned, however it is named, so `treecheck ~/.config`
// still walks.
func walkTree(displayRoot, walkRoot string, rootInfo os.FileInfo, maxDepth int, exclude []string, noDefaultExcludes bool, hashExt string) walkResult {
	var res walkResult
	rootClean := filepath.Clean(walkRoot)
	displayClean := filepath.Clean(displayRoot)

	excl := make(map[string]bool, len(exclude))
	for _, e := range exclude {
		if e = strings.TrimSpace(e); e != "" {
			excl[e] = true
		}
	}

	var firstErr error
	err := filepath.WalkDir(rootClean, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			// The root failing is fatal; anything deeper is a partial
			// traversal, which is still a failure but lets the rest be
			// reported. Either way the run cannot come back clean.
			if firstErr == nil {
				firstErr = err
			}
			if p == rootClean {
				return err
			}
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if p == rootClean {
			// Use the entry WalkDir actually classified. A second lookup that
			// follows links would accept a root the walker will not descend.
			if d == nil || !d.IsDir() {
				if firstErr == nil {
					firstErr = fmt.Errorf("root is not a directory: %s", rootClean)
				}
				return fs.SkipAll
			}
			if rootInfo != nil {
				fi, serr := d.Info()
				if serr != nil || !os.SameFile(rootInfo, fi) {
					if firstErr == nil {
						firstErr = fmt.Errorf("root changed: %s", rootClean)
					}
					return fs.SkipAll
				}
			}
			return nil
		}
		name := d.Name()
		if !noDefaultExcludes && strings.HasPrefix(name, ".") && len(name) > 1 {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		rel, rerr := filepath.Rel(rootClean, p)
		if rerr != nil {
			return nil
		}
		depth := len(strings.Split(rel, string(filepath.Separator)))
		if d.IsDir() {
			if excl[name] {
				return fs.SkipDir
			}
			// This prune is what enforces --max-depth, not merely an
			// optimization on top of a second check: a directory at the
			// limit is never entered, so nothing below it is visited.
			// Filtering files by depth afterwards would give the same
			// answer while still descending the whole tree, and two
			// checks enforcing one rule means either can rot unnoticed.
			if maxDepth > 0 && depth >= maxDepth {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		res.Total++
		if strings.HasSuffix(name, hashExt) {
			res.Sidecars = append(res.Sidecars, p)
			return nil
		}
		// A failed Info leaves the file in the walk with no weight at all,
		// which skews the percentage and the estimate. The stat is worth one
		// retry before accepting that.
		var size int64
		if info, ierr := d.Info(); ierr == nil {
			size = info.Size()
		} else {
			size = statSize(p)
		}
		// A symlink root is walked through its target, but the path printed
		// and grouped must still begin with the root the caller named.
		shown := p
		if displayClean != rootClean {
			shown = filepath.Join(displayClean, rel)
		}
		res.Files = append(res.Files, File{
			Path: shown, Rel: rel, Size: size, CheckPath: shown,
		})
		res.Bytes += size
		return nil
	})
	if err != nil && firstErr == nil {
		firstErr = err
	}
	res.Err = firstErr

	// Byte order, matching LC_ALL=C, so two runs over one tree can be diffed
	// against each other and both engines stay in step.
	sort.Slice(res.Files, func(i, j int) bool { return res.Files[i].Path < res.Files[j].Path })
	return res
}

// statSize is used by the checker when the walk could not stat an entry.
func statSize(p string) int64 {
	fi, err := os.Stat(p)
	if err != nil {
		return 0
	}
	return fi.Size()
}

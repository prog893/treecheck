package main

import (
	"fmt"
	"io"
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
	// DestKey identifies the sidecar destination by the directory handle
	// used during enumeration and the entry name, not by a later path lookup.
	DestKey string
	// Prior is the verdict an action was offered on. Only the results view
	// sets it: a run from the command line does not rest on an earlier reading.
	Prior *Verdict
}

type walkResult struct {
	Files    []File
	Sidecars map[string]bool
	// Entered holds the identity of every directory that was listed, so a
	// root folded into this walk can be confirmed rather than assumed.
	Entered map[string]bool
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
// is the path the caller named; walkRoot is the path actually traversed.
//
// Entries are read through open directory handles whose identity is checked
// at open time. A directory replaced after the root was approved cannot swap
// its contents into the inventory.
func walkTree(displayRoot, walkRoot string, rootInfo os.FileInfo, maxDepth int, exclude []string, noDefaultExcludes bool, hashExt string) walkResult {
	var res walkResult
	res.Sidecars = make(map[string]bool)
	res.Entered = make(map[string]bool)
	rootClean := filepath.Clean(walkRoot)
	displayClean := filepath.Clean(displayRoot)

	excl := make(map[string]bool, len(exclude))
	for _, e := range exclude {
		if e = strings.TrimSpace(e); e != "" {
			excl[e] = true
		}
	}

	var firstErr error
	note := func(err error) {
		if firstErr == nil {
			firstErr = err
		}
	}

	root, err := openNoFollow(rootClean)
	if err != nil {
		res.Err = err
		return res
	}
	defer root.Close()
	fi, err := root.Stat()
	if err != nil || !fi.IsDir() {
		res.Err = fmt.Errorf("root is not a directory: %s", rootClean)
		return res
	}
	if rootInfo != nil && !os.SameFile(rootInfo, fi) {
		res.Err = fmt.Errorf("root changed: %s", rootClean)
		return res
	}

	var visit func(string, *os.File, int)
	visit = func(dirPath string, dir *os.File, depth int) {
		dfi, serr := dir.Stat()
		if serr != nil {
			note(serr)
			return
		}
		dirKey := fileKey(dfi)
		entries, err := dir.ReadDir(-1)
		if err != nil {
			note(err)
			return
		}
		res.Entered[dirKey] = true
		// Listing leaves a second descriptor behind on Darwin until the
		// directory is closed. Rewinding releases it.
		_, _ = dir.Seek(0, io.SeekStart)
		sort.Slice(entries, func(i, j int) bool {
			return entries[i].Name() < entries[j].Name()
		})
		for _, e := range entries {
			name := e.Name()
			p := filepath.Join(dirPath, name)
			if strings.HasPrefix(name, ".") && len(name) > 1 && !noDefaultExcludes {
				continue
			}
			// Links are never followed: this is what makes cycles impossible.
			if e.Type()&os.ModeSymlink != 0 {
				continue
			}
			if e.IsDir() {
				if excl[name] || (maxDepth > 0 && depth+1 >= maxDepth) {
					continue
				}
				// Open through the validated parent handle so a replacement
				// at the pathname cannot swap the subtree after the check.
				child, err := openChild(dir, name, p)
				if err != nil {
					note(err)
					continue
				}
				cfi, err := child.Stat()
				entryInfo, infoErr := e.Info()
				if err != nil || !cfi.IsDir() || infoErr != nil || !os.SameFile(cfi, entryInfo) {
					child.Close()
					note(fmt.Errorf("directory changed: %s", p))
					continue
				}
				// One handle per level would let a deep enough tree exhaust
				// the process's descriptors. Past a fixed depth the parent is
				// closed for the descent and reopened, by identity, after it.
				release := depth >= maxHeldDirs
				if release {
					dir.Close()
				}
				visit(p, child, depth+1)
				child.Close()
				if release {
					if dir, err = reopenDir(dirPath, dfi); err != nil {
						note(err)
						return
					}
					defer dir.Close()
				}
				continue
			}
			if !e.Type().IsRegular() {
				continue
			}
			res.Total++
			if strings.HasSuffix(name, hashExt) {
				res.Sidecars[dirKey+":"+name] = true
				continue
			}
			var size int64
			if info, ierr := e.Info(); ierr == nil {
				size = info.Size()
			} else {
				size = statSize(p)
			}
			rel, rerr := filepath.Rel(rootClean, p)
			if rerr != nil {
				continue
			}
			shown := p
			if displayClean != rootClean {
				shown = filepath.Join(displayClean, rel)
			}
			res.Files = append(res.Files, File{
				Path: shown, Rel: rel, Size: size, CheckPath: p,
				DestKey: dirKey + ":" + name,
			})
			res.Bytes += size
		}
	}
	visit(rootClean, root, 0)

	res.Err = firstErr
	// Byte order, matching LC_ALL=C, so two runs over one tree can be diffed
	// against each other and both engines stay in step.
	sort.Slice(res.Files, func(i, j int) bool { return res.Files[i].Path < res.Files[j].Path })
	return res
}

// maxHeldDirs is how many levels of one walk keep their handle open. Below
// that a parent is reopened by identity, which a volume without stable inode
// numbers can fail, so it is set deeper than trees normally go.
const maxHeldDirs = 48

// reopenDir opens a directory again and requires it to be the same one.
func reopenDir(path string, was os.FileInfo) (*os.File, error) {
	dir, err := openNoFollow(path)
	if err != nil {
		return nil, err
	}
	if fi, err := dir.Stat(); err != nil || !os.SameFile(fi, was) {
		dir.Close()
		return nil, fmt.Errorf("directory changed: %s", path)
	}
	return dir, nil
}

// statSize is used by the checker when the walk could not stat an entry.
func statSize(p string) int64 {
	fi, err := os.Stat(p)
	if err != nil {
		return 0
	}
	return fi.Size()
}

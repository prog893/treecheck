package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// rootSpec is one command-line root after resolution.
//
// given is kept for verdict lines: it is the byte sequence the caller typed.
// clean is the lexical absolute path. resolved is the path after following
// links in every component, and is the identity used for deduplication and
// containment. walk is the path handed to the walk; it always equals resolved
// so that enumeration and the files opened by workers have one identity.
type rootSpec struct {
	given    string
	clean    string
	resolved string
	walk     string
	err      error
	info     os.FileInfo
}

// resolveRoots normalizes every argument and rejects anything that is not a
// directory. A root that is itself a symbolic link is resolved once so that
// the walk descends into its target; links found inside the tree are still
// left alone by WalkDir.
func resolveRoots(given []string) []rootSpec {
	out := make([]rootSpec, 0, len(given))
	for _, g := range given {
		abs, err := filepath.Abs(g)
		if err != nil {
			out = append(out, rootSpec{given: g, clean: g, resolved: g, walk: g, err: err})
			continue
		}
		clean := filepath.Clean(abs)
		// A dot operand may arrive spelled through PWD. Use the physical
		// directory so a logical working directory is not read as a link root.
		if g == "." {
			if physical, perr := filepath.EvalSymlinks(clean); perr == nil {
				clean = physical
			}
		}
		li, lerr := os.Lstat(clean)
		if lerr != nil {
			out = append(out, rootSpec{given: g, clean: clean, resolved: clean,
				walk: clean, err: lerr})
			continue
		}
		if li.Mode()&os.ModeSymlink != 0 {
			out = append(out, rootSpec{given: g, clean: clean, resolved: clean,
				walk: clean, err: fmt.Errorf("symbolic link root is not supported")})
			continue
		}
		resolved, err := filepath.EvalSymlinks(clean)
		if err != nil {
			// A process inside a tree need not be able to search every
			// ancestor from the root. Keep the lexical path in that case.
			resolved = clean
		} else {
			resolved = filepath.Clean(resolved)
		}
		fi, serr := os.Stat(resolved)
		if serr != nil || !fi.IsDir() || !os.SameFile(li, fi) {
			spec := rootSpec{given: g, clean: clean, resolved: resolved, walk: resolved}
			spec.err = serr
			if serr == nil {
				spec.err = os.ErrInvalid
			}
			out = append(out, spec)
			continue
		}
		// Different spellings can name one directory on a case-insensitive
		// volume. Compare the directories themselves, not their strings, so
		// two jobs can never claim the same sidecar.
		same := false
		for _, prev := range out {
			if prev.clean == clean {
				same = true
				break
			}
		}
		if same {
			continue
		}
		out = append(out, rootSpec{
			given: g, clean: clean, resolved: resolved, walk: resolved, info: fi,
		})
	}
	return out
}

// rootContains reports whether child lies inside parent, comparing whole path
// components so that /a/bc is never read as a child of /a/b.
func rootContains(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." &&
		!strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// walkCovers reports whether walking parent would actually reach child. A
// named child is exempt from pruning when it is a root, but folding it into a
// parent makes it a descendant, where depth, exclusion and the hidden-entry
// default all apply.
func walkCovers(parent, child string, exclude []string, maxDepth int, noDefaultExcludes bool) bool {
	if !rootContains(parent, child) {
		return false
	}
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	// With a depth limit, a child's own walk reaches levels the parent walk
	// prunes. Keep both roots rather than silently dropping those files.
	if maxDepth > 0 {
		return false
	}
	comps := strings.Split(rel, string(filepath.Separator))
	for _, c := range comps {
		for _, e := range exclude {
			if sameName(strings.TrimSpace(e), c) {
				return false
			}
		}
		if !noDefaultExcludes && strings.HasPrefix(c, ".") && len(c) > 1 {
			return false
		}
	}
	return true
}

// foldRoots keeps the highest parent of any nested set. Containment is tested
// on resolved paths: a named child reached through a symlink that the parent's
// walk does not follow resolves outside the parent and is retained.
func foldRoots(roots []rootSpec, exclude []string, maxDepth int, noDefaultExcludes bool) (kept, dropped []rootSpec) {
	order := append([]rootSpec(nil), roots...)
	sort.SliceStable(order, func(i, j int) bool {
		return len(order[i].resolved) < len(order[j].resolved)
	})
	folded := make([]bool, len(order))
	for i := 1; i < len(order); i++ {
		for j := 0; j < i; j++ {
			if folded[j] || order[j].resolved == order[i].resolved {
				continue
			}
			if walkCovers(order[j].resolved, order[i].resolved,
				exclude, maxDepth, noDefaultExcludes) {
				folded[i] = true
				break
			}
		}
	}
	for i, r := range order {
		if folded[i] {
			dropped = append(dropped, r)
		} else {
			kept = append(kept, r)
		}
	}
	return kept, dropped
}

package main

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// rootSpec is one command-line root after resolution.
//
// given is kept for verdict lines: it is the byte sequence the caller typed.
// clean is the lexical identity used for deduplication and containment. walk
// is the path handed to the walk, which differs from clean only when the root
// itself is a symbolic link.
type rootSpec struct {
	given string
	clean string
	walk  string
	err   error
}

// resolveRoots normalizes every argument and rejects anything that is not a
// directory. A root that is itself a symbolic link is resolved once so that
// the walk descends into its target; links found inside the tree are still
// left alone by WalkDir.
func resolveRoots(given []string) []rootSpec {
	out := make([]rootSpec, 0, len(given))
	seen := make(map[string]bool, len(given))
	for _, g := range given {
		abs, err := filepath.Abs(g)
		if err != nil {
			out = append(out, rootSpec{given: g, clean: g, walk: g, err: err})
			continue
		}
		clean := filepath.Clean(abs)
		if seen[clean] {
			continue
		}
		seen[clean] = true
		spec := rootSpec{given: g, clean: clean, walk: clean}
		fi, err := os.Stat(clean)
		if err != nil || !fi.IsDir() {
			spec.err = err
			if err == nil {
				spec.err = os.ErrInvalid
			}
			out = append(out, spec)
			continue
		}
		if li, lerr := os.Lstat(clean); lerr == nil && li.Mode()&os.ModeSymlink != 0 {
			target, serr := filepath.EvalSymlinks(clean)
			if serr != nil {
				spec.err = serr
			} else {
				spec.walk = filepath.Clean(target)
			}
		}
		out = append(out, spec)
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

// foldRoots keeps the highest parent of any nested set. Exact duplicates are
// removed by resolveRoots, so a root here is either kept or strictly contained
// in one that is kept.
func foldRoots(roots []rootSpec) (kept, dropped []rootSpec) {
	order := append([]rootSpec(nil), roots...)
	sort.SliceStable(order, func(i, j int) bool {
		return len(order[i].clean) < len(order[j].clean)
	})
	// Shallower paths are considered first, so a chain folds to its top.
	folded := make([]bool, len(order))
	for i := 1; i < len(order); i++ {
		for j := 0; j < i; j++ {
			if folded[j] || order[j].clean == order[i].clean {
				continue
			}
			if rootContains(order[j].clean, order[i].clean) {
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

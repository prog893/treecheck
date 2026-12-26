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
// given is the byte sequence the caller typed. shown is what verdict lines are
// built from: given, unless cleaning it as text would name another directory.
// A shown path always opens the root it belongs to, so two roots can never
// share one, and a verdict can be stored under the path it is printed with.
// clean is the lexical absolute path. resolved is the path after following
// links in every component, and is the identity used for deduplication and
// containment. walk is the path handed to the walk; it always equals resolved
// so that enumeration and the files opened by workers have one identity.
type rootSpec struct {
	given    string
	shown    string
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
		clean, err := absoluteOperand(g)
		if err != nil {
			out = append(out, rootSpec{given: g, clean: g, resolved: g, walk: g, err: err})
			continue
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
		// The plan must lead to the directory the operand itself opens. A
		// mistake above would otherwise verify some other tree and call it
		// clean.
		if typed, terr := os.Stat(g); terr != nil || !os.SameFile(typed, fi) {
			if terr == nil {
				terr = fmt.Errorf("it does not lead to %s", resolved)
			}
			out = append(out, rootSpec{given: g, clean: clean, resolved: resolved,
				walk: resolved, err: terr})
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
		shown := g
		if si, err := os.Stat(filepath.Clean(g)); err != nil || !os.SameFile(si, fi) {
			shown = resolved
		}
		out = append(out, rootSpec{
			given: g, shown: shown, clean: clean, resolved: resolved, walk: resolved, info: fi,
		})
	}
	return out
}

// absoluteOperand spells an operand as an absolute path to the directory the
// kernel would open for it.
//
// filepath.Abs does not: it starts from PWD, which can name the working
// directory through a link, and it removes ".." as text. Inside a linked
// directory that made ".." the parent of the link, so a scan of the parent
// verified a different tree. Links before a ".." are followed first instead.
// A final component that is itself a link is kept, for the caller to refuse.
func absoluteOperand(g string) (string, error) {
	full := g
	if !filepath.IsAbs(g) {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		if physical, err := filepath.EvalSymlinks(wd); err == nil {
			wd = physical
		}
		full = wd + string(filepath.Separator) + g
	}
	dots := false
	for _, c := range strings.Split(full, string(filepath.Separator)) {
		dots = dots || c == ".."
	}
	if !dots {
		return filepath.Clean(full), nil
	}
	dir, last := filepath.Split(strings.TrimRight(full, string(filepath.Separator)))
	if last == ".." || last == "." {
		return filepath.EvalSymlinks(full)
	}
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, last), nil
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

// unreachedFolds returns the folded roots that no walk entered. A walk that
// failed is left to its own diagnostic, which says more.
func unreachedFolds(nested []rootSpec, walks []walkResult) []int {
	var missed []int
	for i, d := range nested {
		reached := false
		for _, w := range walks {
			reached = reached || w.Err != nil || w.Entered[fileKey(d.info)]
		}
		if !reached {
			missed = append(missed, i)
		}
	}
	return missed
}

// foldStillHolds reports whether a folded root is still the directory whose
// fold was approved. The operand is looked up as it was typed as well: a link
// inside it can have moved while the prompt was open.
func foldStillHolds(d rootSpec) bool {
	if d.info == nil {
		return false
	}
	if _, err := os.Lstat(d.clean); err != nil {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(d.clean); err != nil || filepath.Clean(resolved) != d.resolved {
		return false
	}
	for _, path := range []string{d.resolved, d.given} {
		if fi, err := os.Stat(path); err != nil || !os.SameFile(fi, d.info) {
			return false
		}
	}
	return true
}

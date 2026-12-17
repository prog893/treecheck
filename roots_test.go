package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRootContainsUsesWholeComponents(t *testing.T) {
	base := filepath.Join(t.TempDir(), "a")
	if !rootContains(base, filepath.Join(base, "b", "c")) {
		t.Error("a child directory was not recognized")
	}
	sibling := base + "b"
	if rootContains(base, sibling) {
		t.Errorf("%s was read as inside %s", sibling, base)
	}
	if rootContains(base, base) {
		t.Error("a root was read as strictly inside itself")
	}
}

func TestResolveRootsDeduplicatesAndFolds(t *testing.T) {
	base := t.TempDir()
	child := filepath.Join(base, "child")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, ".", "child")
	roots := resolveRoots([]string{base, child, alias})
	if len(roots) != 2 {
		t.Fatalf("got %d roots, want 2 after dedup: %+v", len(roots), roots)
	}
	kept, dropped := foldRoots(roots, nil, 0, false)
	if len(kept) != 1 || len(dropped) != 1 {
		t.Fatalf("fold = %d kept, %d dropped", len(kept), len(dropped))
	}
	if kept[0].clean != base {
		t.Errorf("kept %s, want parent %s", kept[0].clean, base)
	}
}

func TestResolveRootsSymlinkRoot(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "alias")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	roots := resolveRoots([]string{link})
	if len(roots) != 1 || roots[0].err != nil {
		t.Fatalf("resolve failed: %+v", roots)
	}
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	if roots[0].clean != link || roots[0].walk != resolved {
		t.Errorf("clean = %s, walk = %s; want %s and %s",
			roots[0].clean, roots[0].walk, link, resolved)
	}
}

func TestResolveRootsDedupesCaseVariantsOnInsensitiveVolumes(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "dir")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	upper := filepath.Join(base, "DIR")
	if _, err := os.Stat(upper); err != nil {
		t.Skip("volume is case sensitive")
	}
	roots := resolveRoots([]string{dir, upper})
	if len(roots) != 1 {
		t.Fatalf("got %d roots, want 1: %+v", len(roots), roots)
	}
}

func TestFoldKeepsRootReachedThroughUnfollowedLink(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()
	child := filepath.Join(outside, "child")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	kept, dropped := foldRoots(resolveRoots([]string{base, filepath.Join(link, "child")}),
		nil, 0, false)
	if len(kept) != 2 || len(dropped) != 0 {
		t.Fatalf("fold = %d kept, %d dropped; want both roots kept", len(kept), len(dropped))
	}
}

func TestResolveRootsDedupesTargetAndAlias(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "alias")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	roots := resolveRoots([]string{target, link})
	if len(roots) != 1 {
		t.Fatalf("got %d roots, want 1: %+v", len(roots), roots)
	}
}

func TestFoldKeepsChildTheParentWalkWouldPrune(t *testing.T) {
	base := t.TempDir()
	child := filepath.Join(base, "cache")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	roots := resolveRoots([]string{base, child})
	kept, dropped := foldRoots(roots, []string{"cache"}, 0, false)
	if len(kept) != 2 || len(dropped) != 0 {
		t.Fatalf("excluded child was folded: %d kept, %d dropped", len(kept), len(dropped))
	}
	kept, dropped = foldRoots(roots, nil, 1, false)
	if len(kept) != 2 || len(dropped) != 0 {
		t.Fatalf("out-of-depth child was folded: %d kept, %d dropped", len(kept), len(dropped))
	}
}

func TestFoldRootsKeepsHighestParentOfChain(t *testing.T) {
	base := t.TempDir()
	a := filepath.Join(base, "a")
	b := filepath.Join(a, "b")
	c := filepath.Join(b, "c")
	for _, d := range []string{a, b, c} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	kept, dropped := foldRoots(resolveRoots([]string{c, b, a}), nil, 0, false)
	if len(kept) != 1 || kept[0].clean != a || len(dropped) != 2 {
		t.Fatalf("fold = %+v kept, %+v dropped", kept, dropped)
	}
	for _, d := range dropped {
		if !strings.HasPrefix(d.clean, a) {
			t.Errorf("dropped %s is not under %s", d.clean, a)
		}
	}
}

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
	if len(roots) != 1 || roots[0].err == nil {
		t.Fatalf("symlink root was accepted: %+v", roots)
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
	if len(roots) != 2 {
		t.Fatalf("got %d roots, want both spellings retained: %+v", len(roots), roots)
	}
	if !os.SameFile(roots[0].info, roots[1].info) {
		t.Errorf("case variants do not name one directory: %+v", roots)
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
	if len(roots) != 2 || roots[1].err == nil {
		t.Fatalf("alias root was not rejected: %+v", roots)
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

// linkedCwd is a directory reached through a link, whose real parent holds a
// corrupt file and whose lexical parent holds an intact one.
func linkedCwd(t *testing.T) (logical, real string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	logical = filepath.Join(base, "logical")
	real = filepath.Join(base, "real", "parent")
	if err := os.MkdirAll(filepath.Join(real, "cwd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(logical, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(real, "cwd"), filepath.Join(logical, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	for path, recorded := range map[string]string{
		filepath.Join(logical, "decoy.bin"): sha256Hex("abc"),
		filepath.Join(real, "damaged.bin"):  sha256Hex("old"),
	} {
		if err := os.WriteFile(path, []byte("abc"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+hashExt, []byte(recorded), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return logical, real
}

// chdir enters dir and sets PWD to that spelling, as a shell does.
func chdir(t *testing.T, dir string) {
	t.Helper()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PWD", dir)
	t.Cleanup(func() { _ = os.Chdir(old) })
}

func TestParentOperandScansTheRealParent(t *testing.T) {
	logical, real := linkedCwd(t)
	link := filepath.Join(logical, "link")
	chdir(t, link)
	for _, operand := range []string{"..", "../", "../../parent", "./..", link + "/.."} {
		roots := resolveRoots([]string{operand})
		if len(roots) != 1 || roots[0].err != nil || roots[0].resolved != real {
			t.Errorf("%q resolved to %+v, want %s", operand, roots, real)
			continue
		}
		r := runCLI(t, operand)
		if r.code != 1 || !strings.Contains(r.stdout, "damaged.bin") ||
			strings.Contains(r.stdout, "decoy.bin") {
			t.Errorf("%q: exit %d\n%s", operand, r.code, r.stdout)
		}
	}
}

func TestDotIsNotALinkRootInsideALinkedDirectory(t *testing.T) {
	logical, real := linkedCwd(t)
	chdir(t, filepath.Join(logical, "link"))
	if roots := resolveRoots([]string{"."}); roots[0].err != nil ||
		roots[0].resolved != filepath.Join(real, "cwd") {
		t.Errorf("working directory resolved to %+v", roots)
	}
}

func TestParentOperandStillRefusesALinkRoot(t *testing.T) {
	logical, _ := linkedCwd(t)
	chdir(t, filepath.Join(logical, "link"))
	if roots := resolveRoots([]string{logical + "/../logical/link"}); roots[0].err == nil {
		t.Errorf("a link root was accepted behind a parent component: %+v", roots)
	}
}

func TestFoldedRootMustBeEntered(t *testing.T) {
	base := t.TempDir()
	child := filepath.Join(base, "child")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	_, nested := foldRoots(resolveRoots([]string{base, child}), nil, 0, false)
	if len(nested) != 1 {
		t.Fatalf("child was not folded: %+v", nested)
	}
	walk := func(exclude ...string) []walkResult {
		return []walkResult{walkTree(base, base, nil, 0, exclude, false, hashExt)}
	}
	if missed := unreachedFolds(nested, walk()); len(missed) != 0 {
		t.Errorf("an entered child was reported as missed: %v", missed)
	}
	if missed := unreachedFolds(nested, walk("child")); len(missed) != 1 {
		t.Errorf("a pruned child was not noticed: %v", missed)
	}
}

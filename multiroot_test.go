package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMultipleRootsInOneRun(t *testing.T) {
	a := tree{
		files: map[string]string{"alpha.bin": "one"},
		seed:  []string{"alpha.bin"},
	}.build(t)
	b := tree{
		files: map[string]string{"beta.bin": "two"},
		seed:  []string{"beta.bin"},
	}.build(t)

	r := runCLI(t, "-j", "1", a, b)
	if r.code != 0 {
		t.Fatalf("exit = %d, want 0\n%s\n%s", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stdout, "2 dirs") {
		t.Errorf("no multi-root header in:\n%s", r.stdout)
	}
	if got := r.counter(t, "Scanned"); got != "2 files" {
		t.Errorf("Scanned = %q, want 2 files", got)
	}
	if got := r.counter(t, "Verified"); got != "2" {
		t.Errorf("Verified = %q, want 2", got)
	}
	for _, name := range []string{"alpha.bin", "beta.bin"} {
		if !strings.Contains(r.stdout, name) {
			t.Errorf("%s missing from:\n%s", name, r.stdout)
		}
	}
	if strings.Index(r.stdout, "alpha.bin") > strings.Index(r.stdout, "beta.bin") {
		t.Error("verdicts are not in global path order")
	}
}

func TestCaseVariantRootsDoNotDuplicateJobs(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "alpha")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "f1.bin"), []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "f1.bin"+hashExt),
		[]byte(sha256Hex("one")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	upper := filepath.Join(base, strings.ToUpper(filepath.Base(root)))
	if upper == root {
		t.Fatal("fixture did not produce distinct case spellings")
	}
	if _, err := os.Stat(upper); err != nil {
		t.Skip("volume is case sensitive")
	}
	r := runCLI(t, "-j", "1", root, upper)
	if r.code != 0 {
		t.Fatalf("exit = %d, want 0\n%s\n%s", r.code, r.stdout, r.stderr)
	}
	if got := r.counter(t, "Scanned"); got != "1 file" {
		t.Errorf("Scanned = %q, want 1 file", got)
	}
}

func TestNestedRootsAreFoldedWithAWarning(t *testing.T) {
	root := tree{
		dirs:  []string{"child"},
		files: map[string]string{"top.bin": "t", "child/in.bin": "i"},
		seed:  []string{"top.bin", "child/in.bin"},
	}.build(t)
	child := filepath.Join(root, "child")

	r := runCLI(t, "-j", "1", root, child)
	if r.code != 0 {
		t.Fatalf("exit = %d, want 0\n%s\n%s", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stderr, "WARNING: keep") || !strings.Contains(r.stderr, "WARNING: drop") {
		t.Errorf("no fold warning in stderr:\n%s", r.stderr)
	}
	if !strings.Contains(r.stdout, "Dir: ") {
		t.Errorf("folded run should name one root in:\n%s", r.stdout)
	}
	if got := r.counter(t, "Scanned"); got != "2 files" {
		t.Errorf("Scanned = %q, want 2 files (no duplicate)", got)
	}
}

func TestCreateDoesNotOverwriteSidecarHardLink(t *testing.T) {
	base := t.TempDir()
	f := filepath.Join(base, "f.bin")
	if err := os.WriteFile(f, []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, f+hashExt); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}

	r := runCLI(t, "-c", "-f", "-j", "1", base)
	if r.code != 1 {
		t.Fatalf("exit = %d, want 1\n%s\n%s", r.code, r.stdout, r.stderr)
	}
	body, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "old" {
		t.Errorf("write followed the hard link: %q", body)
	}
	written, err := os.ReadFile(f + hashExt)
	if err != nil {
		t.Fatal(err)
	}
	if string(written) != "old" {
		t.Errorf("hard-linked sidecar was replaced: %q", written)
	}
}

func TestCreateRefusesSidecarSymlink(t *testing.T) {
	base := t.TempDir()
	f := filepath.Join(base, "f.bin")
	if err := os.WriteFile(f, []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, f+hashExt); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	r := runCLI(t, "-c", "-f", "-j", "1", base)
	if r.code != 1 {
		t.Fatalf("exit = %d, want 1\n%s\n%s", r.code, r.stdout, r.stderr)
	}
	body, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "keep" {
		t.Errorf("sidecar write followed the link: %q", body)
	}
}

func TestTargetAndAliasDoNotCreateTwoJobs(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "one.bin"), []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "one.bin"+hashExt),
		[]byte(sha256Hex("one")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "alias")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	r := runCLI(t, "-j", "1", target, link)
	if r.code != 1 || !strings.Contains(r.stderr, "symbolic link root") {
		t.Fatalf("alias root was not rejected: exit %d\n%s\n%s", r.code, r.stdout, r.stderr)
	}
}

func TestSymlinkRootIsScanned(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "one.bin"), []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "one.bin"+hashExt),
		[]byte(sha256Hex("one")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "alias")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	r := runCLI(t, "-j", "1", link)
	if r.code != 1 || !strings.Contains(r.stderr, "symbolic link root") {
		t.Fatalf("symlink root was not rejected: exit %d\n%s\n%s", r.code, r.stdout, r.stderr)
	}
}

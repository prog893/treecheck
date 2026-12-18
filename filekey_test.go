package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHardLinkedFilesKeepSeparateSidecars(t *testing.T) {
	base := t.TempDir()
	first := filepath.Join(base, "first.bin")
	if err := os.WriteFile(first, []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(base, "second.bin")
	if err := os.Link(first, second); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if err := os.WriteFile(first+hashExt,
		[]byte(sha256Hex("one")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second+hashExt,
		[]byte(strings.Repeat("0", 64)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	r := runCLI(t, "-j", "1", base)
	if r.code != 1 {
		t.Fatalf("exit = %d, want 1\n%s\n%s", r.code, r.stdout, r.stderr)
	}
	for _, name := range []string{"first.bin", "second.bin"} {
		if !strings.Contains(r.stdout, name) {
			t.Errorf("%s has no verdict:\n%s", name, r.stdout)
		}
	}
	if got := r.counter(t, "Mismatched"); !strings.HasPrefix(got, "1") {
		t.Errorf("Mismatched = %q, want 1", got)
	}
}

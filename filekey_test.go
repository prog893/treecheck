package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSidecarKeysKeepHardLinksDistinct(t *testing.T) {
	base := t.TempDir()
	first := filepath.Join(base, "first.bin")
	if err := os.WriteFile(first, []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(base, "second.bin")
	if err := os.Link(first, second); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	if sidecarNameKey(filepath.Dir(first), filepath.Base(first)) ==
		sidecarNameKey(filepath.Dir(second), filepath.Base(second)) {
		t.Error("two hard-linked names share one sidecar key")
	}
	a, err := os.Stat(filepath.Dir(first))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.Stat(filepath.Dir(second))
	if err != nil {
		t.Fatal(err)
	}
	if fileKey(a) != fileKey(b) {
		t.Error("one directory has two identities")
	}
}

func TestFileKeyMatchesCaseVariants(t *testing.T) {
	base := t.TempDir()
	lower := filepath.Join(base, "f.bin")
	if err := os.WriteFile(lower, []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	upper := filepath.Join(base, "F.BIN")
	if _, err := os.Stat(upper); err != nil {
		t.Skip("volume is case sensitive")
	}
	a, err := os.Stat(lower)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.Stat(upper)
	if err != nil {
		t.Fatal(err)
	}
	if fileKey(a) != fileKey(b) {
		t.Errorf("keys differ for one file: %s and %s", fileKey(a), fileKey(b))
	}
}

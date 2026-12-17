package main

import (
	"os"
	"path/filepath"
	"testing"
)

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

//go:build darwin

package main

import (
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// sameName compares directory entry names the way the default volume does.
func sameName(a, b string) bool { return strings.EqualFold(a, b) }

// sidecarNameKey keeps distinct names distinct on a case-sensitive volume and
// folds them on one that cannot hold both spellings.
func sidecarNameKey(dir, name string) string {
	if caseInsensitiveDir(dir) {
		return strings.ToLower(name)
	}
	return name
}

func caseInsensitiveDir(dir string) bool {
	base := []rune(filepath.Base(dir))
	flipped := false
	for i, r := range base {
		switch {
		case unicode.IsLower(r):
			base[i] = unicode.ToUpper(r)
			flipped = true
		case unicode.IsUpper(r):
			base[i] = unicode.ToLower(r)
			flipped = true
		}
		if flipped {
			break
		}
	}
	if !flipped {
		return false
	}
	a, err := os.Stat(dir)
	if err != nil {
		return false
	}
	b, err := os.Stat(filepath.Join(filepath.Dir(dir), string(base)))
	if err != nil {
		return false
	}
	return os.SameFile(a, b)
}

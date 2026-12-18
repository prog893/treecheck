//go:build darwin

package main

import "strings"

// sameName compares directory entry names the way the default volume does.
// A conservative match keeps a root that could have been folded rather than
// losing coverage of files under a differently cased spelling.
func sameName(a, b string) bool { return strings.EqualFold(a, b) }

// sidecarNameKey is the case-folded file name used to identify a sidecar
// destination within one directory. Two hard links keep different keys.
func sidecarNameKey(name string) string { return strings.ToLower(name) }

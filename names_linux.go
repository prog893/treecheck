//go:build linux

package main

func sameName(a, b string) bool { return a == b }

func sidecarNameKey(dir, name string) string { return name }

package main

import (
	"path/filepath"

	"golang.org/x/sys/unix"
)

func systemVersion() string {
	v, _ := unix.Sysctl("kern.osproductversion")
	return "macOS " + v
}

// clockSays nothing: only an administrator may ask.
func clockSays() string { return "" }

func desktopFolder(home string) string { return filepath.Join(home, "Desktop") }

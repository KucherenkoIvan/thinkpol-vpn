//go:build !darwin && !windows

package main

import (
	"os"
	"runtime"
	"strings"
)

func systemVersion() string {
	about, _ := os.ReadFile("/etc/os-release")
	for l := range strings.Lines(string(about)) {
		if name, ok := strings.CutPrefix(l, "PRETTY_NAME="); ok {
			return strings.Trim(name, "\"\n")
		}
	}
	return runtime.GOOS
}

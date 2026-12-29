package main

import (
	"os"
	"os/exec"
	"strings"

	"golang.org/x/sys/unix"
)

func systemVersion() string {
	about, _ := os.ReadFile("/etc/os-release")
	for l := range strings.Lines(string(about)) {
		if name, ok := strings.CutPrefix(l, "PRETTY_NAME="); ok {
			return strings.Trim(name, "\"\n")
		}
	}
	return "Linux"
}

func clockSays() string {
	switch state, err := unix.Adjtimex(&unix.Timex{}); {
	case err != nil:
		return ""
	case state == unix.TIME_ERROR:
		return ", not synchronised"
	}
	return ", synchronised"
}

func desktopFolder(string) string {
	dir, _ := exec.Command("xdg-user-dir", "DESKTOP").Output()
	return strings.TrimSpace(string(dir))
}

//go:build !windows

package main

import "os"

func main() {
	_, _ = os.Stderr.WriteString("thinkpol-probe runs on Windows only\n")
	os.Exit(1)
}

package main

import "golang.org/x/sys/unix"

func systemVersion() string {
	v, _ := unix.Sysctl("kern.osproductversion")
	return "macOS " + v
}

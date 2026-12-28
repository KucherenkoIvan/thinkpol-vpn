//go:build unix && !android

package folder

import "golang.org/x/sys/unix"

// intoPlace gives the file tmp its name if nothing has it.
func intoPlace(dirfd int, tmp, name string) error { return unix.Linkat(dirfd, tmp, dirfd, name, 0) }

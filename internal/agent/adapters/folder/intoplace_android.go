package folder

import "golang.org/x/sys/unix"

// intoPlace gives the file tmp its name if nothing has it. Android lets an app make no
// hard links.
func intoPlace(dirfd int, tmp, name string) error {
	return unix.Renameat2(dirfd, tmp, dirfd, name, unix.RENAME_NOREPLACE)
}

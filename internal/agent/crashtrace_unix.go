//go:build unix

package agent

import (
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

const noFollow = syscall.O_NOFOLLOW

// fixCrashTraceFile is needed because launchd and systemd create the file with
// their own umask, 0644 as a rule. It says what it changed.
func fixCrashTraceFile(f *os.File, fi os.FileInfo) (string, error) {
	var fixed string
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
		if err := f.Chown(os.Geteuid(), os.Getegid()); err != nil {
			return "", fmt.Errorf("making it root's: %w", err)
		}
		fixed = fmt.Sprintf("owner uid %d made root's", st.Uid)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		if err := f.Chmod(0o600); err != nil {
			return "", fmt.Errorf("making it 0600: %w", err)
		}
		if fixed != "" {
			fixed += ", "
		}
		fixed += fmt.Sprintf("mode %#o made 0600", perm)
	}
	return fixed, nil
}

func linkCount(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink)
	}
	return 1
}

func detachStderr(f *os.File) error {
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer func() { _ = null.Close() }()
	return unix.Dup2(int(null.Fd()), int(f.Fd()))
}

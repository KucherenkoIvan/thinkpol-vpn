//go:build unix

package service

import (
	"io/fs"
	"os"
	"syscall"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
)

// binaryPerm is an installed binary's mode, as Lstat shows it.
const binaryPerm = 0o755

func makeBinaryDir(dir string) error { return os.MkdirAll(dir, 0o755) }

func checkTrusted(dir string) error {
	d, err := trusteddir.Open(dir)
	if err != nil {
		return err
	}
	return d.Close()
}

func ownedSafely(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && rootsOwn(fi)
}

func rootsOwn(fi fs.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && fi.Mode().IsRegular() && int(st.Uid) == os.Geteuid() && fi.Mode().Perm()&0o022 == 0
}

// own is Windows': what root makes is root's.
func own(string) error { return nil }

// removeBinaryDir is Windows': the directory here is the system's.
func removeBinaryDir(string) error { return nil }

func removeAtBoot(path string) error { return os.Remove(path) }

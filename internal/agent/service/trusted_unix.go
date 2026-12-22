//go:build unix

package service

import (
	"io/fs"
	"os"
	"syscall"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
)

func checkTrusted(dir string) error {
	d, err := trusteddir.Open(dir)
	if err != nil {
		return err
	}
	return d.Close()
}

func ownedSafely(fi fs.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && fi.Mode().IsRegular() && int(st.Uid) == os.Geteuid() && fi.Mode().Perm()&0o022 == 0
}

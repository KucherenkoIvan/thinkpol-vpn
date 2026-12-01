//go:build linux || darwin

package service

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// openJournal opens (making it, root's 0600) and locks the journal at
// path, failing with ErrUpdateRunning while another update holds it. The
// lock is the open file's: it goes with the process, however it ends.
func openJournal(path string) (*journal, error) {
	unsafe := fmt.Errorf("%s isn't a file only root can read and change: move it away", journalPath)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if errors.Is(err, syscall.ELOOP) {
		return nil, unsafe // a symlink
	}
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*journal, error) { _ = f.Close(); return nil, err }
	fi, err := f.Stat()
	if err != nil {
		return fail(err)
	}
	if !ownedSafely(fi) || fi.Mode().Perm()&0o077 != 0 {
		return fail(unsafe)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return fail(fmt.Errorf("%w (it holds %s): try again once it ends", ErrUpdateRunning, journalPath))
		}
		return fail(err)
	}
	return &journal{f: f}, nil
}

// openRegular opens path for reading if it is a regular file, never
// following a symlink at the end and never blocking on a FIFO.
func openRegular(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = fmt.Errorf("%s isn't a regular file", path)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// syncDir makes the renames, links and removals in dir durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

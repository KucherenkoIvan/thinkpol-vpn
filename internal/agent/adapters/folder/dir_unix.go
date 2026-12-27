//go:build unix

package folder

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
)

// Dir is a directory whose files a node may believe, checked by package
// trusteddir. Files are opened relative to its descriptor, without following a
// symlink and without blocking on a FIFO, and checked on the open descriptor.
type Dir struct {
	f    *os.File
	path string
}

func OpenDir(path string) (*Dir, error) { return trust(trusteddir.Open(path)) }

// MakeDir makes what is missing on the way, 0700.
func MakeDir(path string) (*Dir, error) { return trust(trusteddir.Make(path)) }

func trust(f *os.File, err error) (*Dir, error) {
	if err != nil {
		return nil, Refused(err)
	}
	return &Dir{f: f, path: f.Name()}, nil
}

// OpenPrivateDir also refuses a directory others can look into.
func OpenPrivateDir(path string) (*Dir, error) {
	d, err := OpenDir(path)
	if err != nil {
		return nil, err
	}
	fi, err := d.f.Stat()
	if err == nil && fi.Mode().Perm()&0o077 != 0 {
		err = &ConfigError{fmt.Errorf("%s: mode %04o lets others read it; chmod 700 it", d.path, fi.Mode().Perm())}
	}
	if err != nil {
		_ = d.Close()
		return nil, err
	}
	return d, nil
}

// Refused makes a failed check a ConfigError. A file that is missing or can't be
// opened stays an fs.PathError.
func Refused(err error) error {
	if err == nil || errors.As(err, new(*fs.PathError)) {
		return err
	}
	return &ConfigError{err}
}

func (d *Dir) Close() error { return d.f.Close() }

func (d *Dir) Names() ([]string, error) {
	return d.f.Readdirnames(-1)
}

func (d *Dir) Read(name string, limit int64) ([]byte, os.FileInfo, error) {
	data, fi, err := d.readFile(name, limit)
	return data, fi, Refused(err)
}

func (d *Dir) readFile(name string, limit int64) ([]byte, os.FileInfo, error) {
	path := d.path + string(os.PathSeparator) + name
	fd, err := unix.Openat(int(d.f.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return nil, nil, fmt.Errorf("%s: a symlink is refused", path)
		}
		return nil, nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s: not a regular file", path)
	}
	if err := trusted(path, fi); err != nil {
		return nil, nil, err
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(b)) > limit {
		return nil, nil, fmt.Errorf("%s: larger than %d bytes", path, limit)
	}
	return b, fi, nil
}

func trusted(path string, fi os.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s: no owner", path)
	}
	if uid := int(st.Uid); uid != 0 && uid != os.Geteuid() {
		return fmt.Errorf("%s: owned by uid %d, not by this user or root", path, uid)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("%s: mode %04o lets others read or change it; chmod 600 it", path, perm)
	}
	return nil
}

// Write makes the file 0600. It is atomic and synced, so a crash leaves the old
// file or the new one, never a part.
func (d *Dir) Write(name string, data []byte) error {
	dirfd := int(d.f.Fd())
	tmp, err := d.writeAside("."+name+".new", data)
	if err == nil {
		err = unix.Renameat(dirfd, tmp, dirfd, name)
	}
	if err != nil {
		_ = unix.Unlinkat(dirfd, tmp, 0)
		return fmt.Errorf("%s: %w", d.path+string(os.PathSeparator)+name, err)
	}
	return d.f.Sync()
}

// Create is Write for a file that must not be there yet: anything of that name, a
// symlink too, is fs.ErrExist and stays as it is. The name aside is random, so two
// at once, in two containers of one volume with the same pid too, can't write into
// each other's.
func (d *Dir) Create(name string, data []byte) error {
	dirfd := int(d.f.Fd())
	tmp, err := d.writeAside("."+name+"."+rand.Text()+".new", data)
	if err == nil {
		err = unix.Linkat(dirfd, tmp, dirfd, name, 0)
	}
	_ = unix.Unlinkat(dirfd, tmp, 0)
	if err != nil {
		return fmt.Errorf("%s: %w", d.path+string(os.PathSeparator)+name, err)
	}
	return d.f.Sync()
}

// writeAside returns tmp for the caller to move into place or remove, on an error
// too.
func (d *Dir) writeAside(tmp string, data []byte) (string, error) {
	dirfd := int(d.f.Fd())
	_ = unix.Unlinkat(dirfd, tmp, 0)
	fd, err := unix.Openat(dirfd, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return tmp, &os.PathError{Op: "create", Path: d.path + string(os.PathSeparator) + tmp, Err: err}
	}
	f := os.NewFile(uintptr(fd), tmp)
	err = errors.Join(func() error { _, err := f.Write(data); return err }(), f.Chmod(0o600), f.Sync())
	return tmp, errors.Join(err, f.Close())
}

func (d *Dir) Remove(name string) error {
	return trusteddir.RemoveEntry(d.f, name)
}

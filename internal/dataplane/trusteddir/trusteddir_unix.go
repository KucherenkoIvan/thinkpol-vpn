//go:build unix

package trusteddir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func Open(path string) (*os.File, error) { return walk(path, false, os.Geteuid(), false) }

// Make is Open, making each missing directory on the way (0700, less the umask).
func Make(path string) (*os.File, error) { return walk(path, true, os.Geteuid(), false) }

// OpenOwnedBy is Open for a directory of user uid's, never root's; those on the
// way are uid's or root's. It is for root writing what a user keeps.
func OpenOwnedBy(path string, uid int) (*os.File, error) { return walk(path, false, uid, true) }

// walk wants each directory on the way root's or uid's; with lastUID, the last one
// uid's alone.
func walk(path string, create bool, uid int, lastUID bool) (*os.File, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	components := strings.Split(strings.TrimPrefix(abs, "/"), "/")
	if abs == "/" {
		components = nil
	}
	mode := func(at int) int {
		if at < len(components) {
			return openOnTheWay
		}
		return unix.O_RDONLY
	}
	fd, err := unix.Open("/", mode(0)|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: "/", Err: err}
	}
	walked := "/"
	for i := 0; ; i++ {
		last := i == len(components)
		if err := check(fd, walked, last, uid, last && lastUID); err != nil {
			_ = unix.Close(fd)
			return nil, err
		}
		if last {
			break
		}
		walked = filepath.Join(walked, components[i])
		next, err := openDir(fd, components[i], mode(i+1))
		if create && errors.Is(err, unix.ENOENT) {
			if err = unix.Mkdirat(fd, components[i], 0o700); err == nil || errors.Is(err, unix.EEXIST) {
				next, err = openDir(fd, components[i], mode(i+1))
			}
		}
		_ = unix.Close(fd)
		if err != nil {
			if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
				return nil, fmt.Errorf("%s: not a directory (a symlink is refused)", walked)
			}
			return nil, &os.PathError{Op: "open", Path: walked, Err: err}
		}
		fd = next
	}
	return os.NewFile(uintptr(fd), abs), nil
}

func openDir(dirfd int, name string, mode int) (int, error) {
	return unix.Openat(dirfd, name, mode|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
}

func check(fd int, path string, last bool, uid int, onlyUID bool) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if !last && int(st.Uid) == systemUID {
		return nil
	}
	if owner := int(st.Uid); owner != uid && (owner != 0 || onlyUID) {
		return fmt.Errorf("%s: owned by uid %d, not by uid %d", path, owner, uid)
	}
	perm := os.FileMode(st.Mode) & os.ModePerm
	if perm&0o022 != 0 && (last || st.Mode&unix.S_ISVTX == 0) {
		return fmt.Errorf("%s: mode %04o lets others change it; chmod go-w it", path, perm)
	}
	return nil
}

// Lock takes an exclusive flock on name in dir (made if missing), held until the
// returned file is closed or the process ends. The descriptor is close-on-exec,
// so no process this one starts holds the lock after it.
func Lock(dir *os.File, name string) (*os.File, error) {
	f, err := openRegular(dir, name, unix.O_RDWR|unix.O_CREAT, 0o600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, fmt.Errorf("%s: %w", f.Name(), ErrLocked)
		}
		return nil, &os.PathError{Op: "flock", Path: f.Name(), Err: err}
	}
	return f, nil
}

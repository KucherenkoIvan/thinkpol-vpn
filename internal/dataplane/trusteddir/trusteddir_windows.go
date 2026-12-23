package trusteddir

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// private is what this package makes: Administrators', whoever of the two trusted
// users makes it, and nobody else's. Without the owner named, an elevated user's
// file could be that user's own.
const private = "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"

func Open(path string) (*os.File, error) { return walk(path, false) }

// Make is Open, making each missing directory on the way.
func Make(path string) (*os.File, error) { return walk(path, true) }

func walk(path string, create bool) (*os.File, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	walked := filepath.VolumeName(abs) + `\`
	components := strings.FieldsFunc(abs[len(walked)-1:], func(r rune) bool { return r == '\\' })
	for i := 0; ; i++ {
		last := i == len(components)
		dir, err := openDir(walked, last)
		if create && errors.Is(err, os.ErrNotExist) {
			if err = makeDir(walked); err == nil || errors.Is(err, os.ErrExist) {
				dir, err = openDir(walked, last)
			}
		}
		if err != nil || last {
			return dir, err
		}
		_ = dir.Close()
		walked = filepath.Join(walked, components[i])
	}
}

func makeDir(path string) error {
	sa, err := privateAttributes()
	if err != nil {
		return err
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err := windows.CreateDirectory(name, sa); err != nil {
		return &os.PathError{Op: "mkdir", Path: path, Err: err}
	}
	return nil
}

func privateAttributes() (*windows.SecurityAttributes, error) {
	sd, err := windows.SecurityDescriptorFromString(private)
	if err != nil {
		return nil, err
	}
	return &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}, nil
}

// openDir follows links, then refuses a path that isn't the directory's own: one
// through a junction, a symlink or a drive that stands for a directory, or with a
// short (8.3) name.
func openDir(path string, last bool) (*os.File, error) {
	f, info, err := openChecked(path, windows.GENERIC_READ, windows.OPEN_EXISTING, 0, last)
	if err != nil {
		return nil, err
	}
	own, err := finalPath(windows.Handle(f.Fd()))
	switch {
	case err != nil:
		err = &os.PathError{Op: "resolve", Path: path, Err: err}
	case info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0:
		err = fmt.Errorf("%s: not a directory", path)
	case !strings.EqualFold(own, `\\?\`+path):
		err = fmt.Errorf("%s: really %s (a link is refused)", path, own)
	default:
		return f, nil
	}
	_ = f.Close()
	return nil, err
}

func finalPath(h windows.Handle) (string, error) {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
	if err != nil {
		return "", err
	}
	return windows.UTF16ToString(buf[:n]), nil
}

// openChecked opens path and refuses it if anyone but the trusted can change it,
// judged on the handle. A file it makes is private.
func openChecked(path string, access, disposition, flags uint32, last bool) (*os.File, *windows.ByHandleFileInformation, error) {
	sa, err := privateAttributes()
	if err != nil {
		return nil, nil, err
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, nil, err
	}
	// FILE_FLAG_BACKUP_SEMANTICS lets it open a directory.
	h, err := windows.CreateFile(name, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		sa, disposition, windows.FILE_FLAG_BACKUP_SEMANTICS|flags, 0)
	if err != nil {
		return nil, nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(h), path)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		_ = f.Close()
		return nil, nil, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	d, err := describe(h)
	if err == nil {
		err = d.check(last)
	}
	if err != nil {
		_ = f.Close()
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	return f, &info, nil
}

func describe(h windows.Handle) (descriptor, error) {
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return descriptor{}, fmt.Errorf("its security descriptor: %w", err)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return descriptor{}, fmt.Errorf("its owner: %w", err)
	}
	d := descriptor{owner: owner.String()}
	acl, _, err := sd.DACL()
	if errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND) || err == nil && acl == nil {
		d.noDACL = true
		return d, nil
	}
	if err != nil {
		return descriptor{}, fmt.Errorf("its access list: %w", err)
	}
	for i := range uint32(acl.AceCount) {
		var e *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, i, &e); err != nil {
			return descriptor{}, fmt.Errorf("its access list, entry %d: %w", i, err)
		}
		a := ace{kind: e.Header.AceType, flags: e.Header.AceFlags, mask: uint32(e.Mask)}
		if a.kind == allowACE {
			a.sid = (*windows.SID)(unsafe.Pointer(&e.SidStart)).String()
		}
		d.aces = append(d.aces, a)
	}
	return d, nil
}

// openRegular refuses a file others can change too: a file moved into the directory
// keeps the access list it had.
func openRegular(dir *os.File, name string, access, disposition uint32) (*os.File, error) {
	f, info, err := openChecked(filepath.Join(dir.Name(), name), access, disposition, windows.FILE_FLAG_OPEN_REPARSE_POINT, true)
	if err != nil {
		return nil, err
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT) != 0 {
		_ = f.Close()
		return nil, fmt.Errorf("%s: %w", f.Name(), ErrNotRegular)
	}
	return f, nil
}

// CheckFile refuses what isn't a regular file, or one others can change.
func CheckFile(dir *os.File, name string) error {
	f, err := openRegular(dir, name, windows.GENERIC_READ, windows.OPEN_EXISTING)
	if err != nil {
		return err
	}
	return f.Close()
}

// Lock takes an exclusive lock on name in dir (made if missing), held until the
// returned file is closed or the process ends. No process this one starts inherits
// the handle.
func Lock(dir *os.File, name string) (*os.File, error) {
	f, err := openRegular(dir, name, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.OPEN_ALWAYS)
	if err != nil {
		return nil, err
	}
	err = windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, new(windows.Overlapped))
	if err != nil {
		_ = f.Close()
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return nil, fmt.Errorf("%s: %w", f.Name(), ErrLocked)
		}
		return nil, &os.PathError{Op: "lock", Path: f.Name(), Err: err}
	}
	return f, nil
}

// OpenFile opens a file for reading. It never follows a link (ErrNotRegular); a
// missing file is fs.ErrNotExist.
func OpenFile(dir *os.File, name string) (*os.File, error) {
	return openRegular(dir, name, windows.GENERIC_READ, windows.OPEN_EXISTING)
}

// ReadFile opens as OpenFile does.
func ReadFile(dir *os.File, name string) ([]byte, error) {
	f, err := OpenFile(dir, name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(f)
}

// WriteFile replaces the file name in dir with data, through name+".tmp", which is
// reserved for this. Callers serialise their writes to one name. The replacement is
// atomic for readers and across a crash of the process, not durable across a power
// loss.
func WriteFile(dir *os.File, name string, data []byte) error {
	tmp := name + ".tmp"
	if err := Remove(dir, tmp); err != nil {
		return err
	}
	f, err := openRegular(dir, tmp, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.CREATE_NEW)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	err = errors.Join(err, f.Sync())
	err = errors.Join(err, f.Close())
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(dir.Name(), name))
	}
	if err != nil {
		_ = Remove(dir, tmp)
		return fmt.Errorf("%s: %w", filepath.Join(dir.Name(), name), err)
	}
	return nil
}

// Remove takes a missing file as no error.
func Remove(dir *os.File, name string) error {
	path := filepath.Join(dir.Name(), name)
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err := windows.DeleteFile(p); err != nil && !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return &os.PathError{Op: "remove", Path: path, Err: err}
	}
	return nil
}

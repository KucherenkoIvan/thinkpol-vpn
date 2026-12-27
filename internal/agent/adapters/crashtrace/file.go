// Package crashtrace is the file that the service of a node which doesn't run closed off
// sends the agent's stderr to, and nothing of the agent's own: a panic's trace, a fatal
// error's, SIGQUIT's goroutine dump, or the error that `thinkpol up` exits with. The service
// manager opens it for each run, appending (package service, "The definitions"). When it is
// read, emptied or dropped is for usecases.CrashTraceCommands to say.
//
// It is in the data directory and not in the runtime one (/run on Linux): it survives a
// reboot, so a crash just before one is still there, and the manager can open it before
// the agent has made any directory of its own.
//
// What a [File] changes, it changes through stderr itself, so that is the file this run
// writes to, whatever replaced the name meanwhile. Whatever has to go by the name is first
// checked to be the same file.
package crashtrace

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	//archcheck:ignore adapter-imports the file is in the data directory, which package folder alone makes
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
)

// File is ports.CrashTraceGateway.
type File struct {
	path   string
	stderr *os.File
	file   os.FileInfo // nil: stderr is something else
}

// At takes stderr as it is; nil is one that is no file.
func At(path string, stderr *os.File) *File {
	f := &File{path: path, stderr: stderr}
	if stderr == nil {
		return f
	}
	is, err := stderr.Stat()
	if err != nil {
		return f
	}
	if there, err := os.Lstat(path); err == nil && there.Mode().IsRegular() && os.SameFile(is, there) {
		f.file = is
	}
	return f
}

func (f *File) IsStderr() bool { return f.file != nil }

func (f *File) StderrIsFile() bool {
	if f.stderr == nil {
		return false
	}
	fi, err := f.stderr.Stat()
	return err == nil && fi.Mode().IsRegular()
}

func (f *File) Links() uint64 { return linkCount(f.file) }

func (f *File) Claim() (fixed string, err error) {
	fixed, err = claim(f.stderr, f.file)
	return fixed, f.failed("", err)
}

func (f *File) failed(doing string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("crash trace %s: %s%w", f.path, doing, err)
}

// Head opens the file again: stderr's descriptor is write-only.
func (f *File) Head(limit int) ([]byte, error) { return head(f.path, f.file, limit) }

func head(path string, want os.FileInfo, limit int) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|noFollow, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if fi, err := f.Stat(); err != nil {
		return nil, err
	} else if !os.SameFile(fi, want) {
		return nil, errors.New("the file was replaced while it was read")
	}
	return io.ReadAll(io.LimitReader(f, int64(limit)))
}

func (f *File) Cut(limit int64) error {
	if fi, err := f.stderr.Stat(); err != nil || fi.Size() > limit {
		if err := f.stderr.Truncate(limit); err != nil {
			return f.failed("cutting it: ", err)
		}
	}
	// A descriptor opened without O_APPEND would write at its old offset, past
	// the end or over the trace.
	_, err := f.stderr.Seek(0, io.SeekEnd)
	return f.failed("", err)
}

func (f *File) Detach() error { return f.failed("detaching stderr: ", detach(f.stderr)) }

func (f *File) Remove() error {
	if !f.inPlace() {
		return nil
	}
	return f.failed("", os.Remove(f.path))
}

func (f *File) Renew() error {
	if !f.inPlace() {
		return nil
	}
	return f.failed("making it anew: ", Create(f.path))
}

func (f *File) inPlace() bool {
	fi, err := os.Lstat(f.path)
	return err == nil && os.SameFile(fi, f.file)
}

// Create makes the file 0600 before the service manager opens it: one
// the manager creates has its own mode, which another user could open in the
// moment before the agent fixes it. On a machine that never ran thinkpol it makes
// the data directory too.
func Create(path string) error {
	dataDir := filepath.Dir(path)
	// A Mac has no /private/var/lib, and it isn't thinkpol's alone.
	if err := os.MkdirAll(filepath.Dir(dataDir), 0o755); err != nil {
		return err
	}
	d, err := folder.MakeDir(dataDir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|noFollow, 0o600)
	if err != nil {
		return err
	}
	// The umask can only narrow 0600, but say it outright.
	return errors.Join(f.Chmod(0o600), f.Close())
}

func Exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// Read is for when no agent runs: it leaves the file as it is.
func Read(path string) domain.LastRun {
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return domain.LastRun{}
	case err != nil:
		return domain.LastRun{Unreadable: err.Error()}
	case !fi.Mode().IsRegular():
		return domain.LastRun{Unreadable: "not a regular file, not read"}
	case linkCount(fi) != 1:
		return domain.LastRun{Unreadable: "the trace file has more than one link, not read"}
	}
	b, err := head(path, fi, domain.CrashTraceLimit+1)
	if err != nil {
		return domain.LastRun{Unreadable: err.Error()}
	}
	return domain.LastRunOf(b)
}

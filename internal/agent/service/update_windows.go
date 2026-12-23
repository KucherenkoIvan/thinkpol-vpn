package service

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// openJournal opens the journal shared with no one. That is the lock: it lasts
// until every process that has the handle, those that inherited it too, has ended.
func openJournal(path string) (*journal, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_ALWAYS,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return nil, fmt.Errorf("%w (it holds %s): try again once it ends", ErrUpdateRunning, journalPath)
	}
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return &journal{f: os.NewFile(uintptr(h), path)}, nil
}

func openRegular(path string) (*os.File, error) {
	f, err := os.Open(path)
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

// syncDir has nothing to do: NTFS logs renames, links and removals in order, so a
// power loss may undo the last ones but never keeps a later one without an earlier,
// and each write of the journal flushes that log.
func syncDir(string) error { return nil }

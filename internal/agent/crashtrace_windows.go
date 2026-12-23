package agent

import (
	"os"

	"golang.org/x/sys/windows"
)

const noFollow = 0

// fixCrashTraceFile: the file's directory is closed to everyone else.
func fixCrashTraceFile(*os.File, os.FileInfo) (string, error) { return "", nil }

func linkCount(os.FileInfo) uint64 { return 1 }

// detachStderr also closes f: Windows removes no file its own process holds open.
func detachStderr(f *os.File) error {
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if err := windows.SetStdHandle(windows.STD_ERROR_HANDLE, windows.Handle(null.Fd())); err != nil {
		return err
	}
	os.Stderr = null
	return f.Close()
}

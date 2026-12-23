package service

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

var (
	programDir   = filepath.Join(programFiles(), "thinkpol")
	BinaryPath   = filepath.Join(programDir, "thinkpol"+exe)
	PreviousPath = filepath.Join(programDir, "thinkpol.previous"+exe)
	besideBinary = []string{filepath.Join(programDir, "wintun.dll")}
)

const exe = ".exe"

// programFiles is Windows' own answer: anyone can set %ProgramFiles% for a program
// they start.
func programFiles() string {
	dir, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil {
		return `C:\Program Files`
	}
	return dir
}

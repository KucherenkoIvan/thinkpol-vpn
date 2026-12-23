package service

import (
	"path/filepath"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/winhost"
)

var (
	programDir   = filepath.Join(winhost.ProgramFiles(), "thinkpol")
	BinaryPath   = filepath.Join(programDir, "thinkpol"+exe)
	PreviousPath = filepath.Join(programDir, "thinkpol.previous"+exe)
	besideBinary = []string{filepath.Join(programDir, "wintun.dll")}
)

const exe = ".exe"

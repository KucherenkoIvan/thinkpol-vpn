package winhost

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sys/windows"
)

// Err names the call that failed and Windows' number for why: the text alone
// may be in the system's language.
func Err(call string, err error) error {
	var n windows.Errno
	switch {
	case err == nil:
		return nil
	case !errors.As(err, &n):
		return fmt.Errorf("%s: %w", call, err)
	case n > 0xffff:
		return fmt.Errorf("%s: %w (Windows error %#x)", call, err, uint32(n))
	}
	return fmt.Errorf("%s: %w (Windows error %d)", call, err, uint32(n))
}

func Elevated() bool { return windows.GetCurrentProcessToken().IsElevated() }

// Tool is a program of Windows itself, whatever the PATH and the current
// directory hold: the agent runs as an administrator.
func Tool(name string) (string, error) {
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return "", Err("GetSystemDirectory", err)
	}
	return filepath.Join(dir, name), nil
}

// PowerShell's error carries what the script wrote to stderr.
func PowerShell(ctx context.Context, script string) (string, error) {
	path, err := Tool(`WindowsPowerShell\v1.0\powershell.exe`)
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, path, "-NoProfile", "-NonInteractive", "-Command",
		"$ErrorActionPreference = 'Stop'; [Console]::OutputEncoding = [Text.Encoding]::UTF8; "+script)
	// Not the caller's console: the script changes its encoding, and Ctrl+C there
	// would reach the script before ctx ends.
	cmd.SysProcAttr = &windows.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		err = fmt.Errorf("%w: %s", err, strings.Join(strings.Fields(string(exit.Stderr)), " "))
	}
	if err != nil {
		return "", Err("powershell.exe", err)
	}
	return string(out), nil
}

// ProgramData and ProgramFiles fall back to the usual place, where a wrong guess
// fails trusteddir's checks or finds nothing: it never makes the caller trust
// more. Windows is asked, since anyone can set %ProgramData% for a program they
// start.
var (
	ProgramData  = sync.OnceValue(func() string { return knownFolder(windows.FOLDERID_ProgramData, `C:\ProgramData`) })
	ProgramFiles = sync.OnceValue(func() string { return knownFolder(windows.FOLDERID_ProgramFiles, `C:\Program Files`) })
)

func knownFolder(id *windows.KNOWNFOLDERID, usual string) string {
	dir, err := windows.KnownFolderPath(id, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return usual
	}
	return dir
}

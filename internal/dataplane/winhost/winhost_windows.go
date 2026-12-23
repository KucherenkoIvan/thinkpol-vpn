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
	out, err := exec.CommandContext(ctx, path, "-NoProfile", "-NonInteractive", "-Command",
		"$ErrorActionPreference = 'Stop'; [Console]::OutputEncoding = [Text.Encoding]::UTF8; "+script).Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		err = fmt.Errorf("%w: %s", err, strings.Join(strings.Fields(string(exit.Stderr)), " "))
	}
	if err != nil {
		return "", Err("powershell.exe", err)
	}
	return string(out), nil
}

// ProgramData falls back to the usual place, where a wrong guess fails
// trusteddir's checks or finds nothing: it never makes the caller trust more.
var ProgramData = sync.OnceValue(func() string {
	dir, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return `C:\ProgramData`
	}
	return dir
})

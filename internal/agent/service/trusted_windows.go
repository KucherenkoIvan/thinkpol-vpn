package service

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"

	"golang.org/x/sys/windows"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/winhost"
)

const binaryPerm = 0o666 // what Lstat says of any file that isn't read-only

// programRights: Administrators' and SYSTEM's to change, everyone's to run. It is
// spelled out for the directory and each file because an elevated user's file may be
// that user's own, and what is moved in keeps the rights it had.
const programRights = "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)"

// makeBinaryDir changes the rights only of a directory no one else could change.
func makeBinaryDir(dir string) error {
	d, err := trusteddir.Make(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Close(), own(dir))
}

func own(path string) error {
	sd, err := windows.SecurityDescriptorFromString(programRights)
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	err = windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, owner, nil, dacl, nil)
	if err != nil {
		return &os.PathError{Op: "set the rights of", Path: path, Err: err}
	}
	return nil
}

func checkTrusted(dir string) error {
	d, err := trusteddir.Open(dir)
	if err != nil {
		return err
	}
	return d.Close()
}

func ownedSafely(path string) bool {
	d, err := trusteddir.Open(filepath.Dir(path))
	if err != nil {
		return false
	}
	defer func() { _ = d.Close() }()
	return trusteddir.CheckFile(d, filepath.Base(path)) == nil
}

// removeBinaryDir leaves a directory that holds someone's file.
func removeBinaryDir(dir string) error {
	if err := os.Remove(dir); err == nil || errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	removeOnceEnded(dir)
	return removeAtBoot(dir)
}

// removeOnceEnded has another program remove this one and its directory, which Windows
// doesn't let it do itself. What that can't is left for the restart.
func removeOnceEnded(dir string) {
	shell, err := winhost.Tool(`WindowsPowerShell\v1.0\powershell.exe`)
	if err != nil {
		return
	}
	cmd := exec.Command(shell, "-NoProfile", "-NonInteractive", "-Command", fmt.Sprintf(
		"Wait-Process -Id %d -ErrorAction SilentlyContinue; Remove-Item -Force -Path (Join-Path %s %s); [IO.Directory]::Delete(%[2]s)",
		os.Getpid(), quoted(dir), quoted(displacedPattern)))
	cmd.Dir = filepath.Dir(shell)
	cmd.SysProcAttr = &windows.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	_ = cmd.Start()
}

// removeAtBoot takes effect at a restart, not at a "Shut down" with Fast Startup. A
// directory goes only if it is empty then.
func removeAtBoot(path string) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(p, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
}

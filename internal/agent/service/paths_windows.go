package service

import (
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/winhost"
)

var (
	programDir   = filepath.Join(winhost.ProgramFiles(), "thinkpol")
	BinaryPath   = filepath.Join(programDir, "thinkpol"+exe)
	PreviousPath = filepath.Join(programDir, "thinkpol.previous"+exe)
	shortPath    = filepath.Join(programDir, "tpol.cmd")
	besideBinary = []string{filepath.Join(programDir, "wintun.dll")}
)

const exe = ".exe"

// shortScript names the binary in full: a script run as "tpol", in quotes, may take
// the current directory for its own (%~dp0).
func shortScript() string { return `@"` + BinaryPath + `" %*` + "\r\n" }

func (in Installer) makeShort(path string) error {
	return replaceFile(path, []byte(shortScript()), 0o755, in.move)
}

func isShort(path string) bool {
	data, err := os.ReadFile(path)
	return err == nil && string(data) == shortScript()
}

// editMachinePath reads the value unexpanded and writes it back with the type it had.
func editMachinePath(edit func(string) string) (changed bool, err error) {
	const key, name = `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`, "Path"
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, key, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return false, fmt.Errorf("opening it in the registry: %w", err)
	}
	defer func() { _ = k.Close() }()
	old, kind, err := k.GetStringValue(name)
	if err != nil {
		return false, fmt.Errorf("reading it from the registry: %w", err)
	}
	value := edit(old)
	if value == old {
		return false, nil
	}
	if kind == registry.EXPAND_SZ {
		err = k.SetExpandStringValue(name, value)
	} else {
		err = k.SetStringValue(name, value)
	}
	if err != nil {
		return false, fmt.Errorf("writing it to the registry: %w", err)
	}
	tellEnvironmentChanged()
	return true, nil
}

var sendMessageTimeout = windows.NewLazySystemDLL("user32.dll").NewProc("SendMessageTimeoutW")

// tellEnvironmentChanged has Explorer give what it starts from now on the new PATH.
func tellEnvironmentChanged() {
	const (
		broadcast     = 0xffff // HWND_BROADCAST
		settingChange = 0x1a   // WM_SETTINGCHANGE
		abortIfHung   = 0x2    // SMTO_ABORTIFHUNG
		perWindowMs   = 1000
	)
	what, err := windows.UTF16PtrFromString("Environment")
	if err != nil {
		return
	}
	_, _, _ = sendMessageTimeout.Call(broadcast, settingChange, 0, uintptr(unsafe.Pointer(what)), abortIfHung, perWindowMs, 0)
}

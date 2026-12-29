package service

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/winhost"
)

// onceInGroup: the members are read at each call.
const onceInGroup = ""

var appDir = filepath.Join(programDir, "app")

const (
	linkKey      = `SOFTWARE\Classes\thinkpol`
	installedKey = `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\thinkpol`
)

// registerApp makes the app every user's: in the Start menu, what opens thinkpol://
// links, and among the installed apps in Windows' settings. The keys are the machine's,
// which only administrators can change.
func registerApp(program, version string) error {
	for _, v := range [][3]string{
		{linkKey, "", "URL:thinkpol"},
		{linkKey, "URL Protocol", ""},
		{linkKey + `\shell\open\command`, "", `"` + program + `" --link "%1"`},
		{installedKey, "DisplayName", "thinkpol"},
		{installedKey, "DisplayVersion", version},
		{installedKey, "DisplayIcon", program},
		{installedKey, "UninstallString", `"` + program + `" --uninstall`},
	} {
		k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, v[0], registry.SET_VALUE)
		if err != nil {
			return winhost.Err("RegCreateKeyEx", err)
		}
		if err := errors.Join(k.SetStringValue(v[1], v[2]), k.Close()); err != nil {
			return winhost.Err("RegSetValueEx", err)
		}
	}
	shortcut, err := appShortcut()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_, err = winhost.PowerShell(ctx, "$s = (New-Object -ComObject WScript.Shell).CreateShortcut("+quoted(shortcut)+
		"); $s.TargetPath = "+quoted(program)+"; $s.Save()")
	return err
}

func quoted(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func unregisterApp() error {
	shortcut, err := appShortcut()
	if err == nil {
		err = os.Remove(shortcut)
	}
	errs := []error{err}
	// The last two are where the boot has its name (trusteddir.BootSession).
	for _, key := range []string{linkKey + `\shell\open\command`, linkKey + `\shell\open`, linkKey + `\shell`, linkKey, installedKey,
		`SOFTWARE\thinkpol\Boot`, `SOFTWARE\thinkpol`} {
		errs = append(errs, registry.DeleteKey(registry.LOCAL_MACHINE, key))
	}
	// What the app keeps for each user who is signed in: the others' can't be reached.
	users, _ := registry.USERS.ReadSubKeyNames(-1)
	for _, user := range users {
		errs = append(errs, registry.DeleteKey(registry.USERS, user+`\Software\thinkpol`))
	}
	for i, err := range errs {
		if errors.Is(err, fs.ErrNotExist) {
			errs[i] = nil
		}
	}
	return errors.Join(errs...)
}

func appShortcut() (string, error) {
	programs, err := windows.KnownFolderPath(windows.FOLDERID_CommonPrograms, 0)
	return filepath.Join(programs, "thinkpol.lnk"), err
}

// endApp ends the app for every user who is signed in: its files are about to change or
// go. One that can't be ended keeps them, under other names (eraseOrLater).
func endApp() {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return
	}
	defer func() { _ = windows.CloseHandle(snapshot) }()
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		endIfApp(entry.ProcessID)
	}
}

func endIfApp(pid uint32) {
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return
	}
	defer func() { _ = windows.CloseHandle(p) }()
	path := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(path))
	if err := windows.QueryFullProcessImageName(p, 0, &path[0], &n); err != nil ||
		!strings.EqualFold(filepath.Dir(windows.UTF16ToString(path[:n])), appDir) {
		return
	}
	if windows.TerminateProcess(p, 0) == nil {
		_, _ = windows.WaitForSingleObject(p, 5000)
	}
}

var sendMessage = windows.NewLazySystemDLL("wtsapi32.dll").NewProc("WTSSendMessageW")

// Say has Windows show it, until it is closed or for five minutes, which is an error.
// A window of this program's own could stay hidden, as the app starts it hidden.
func Say(text string, failed bool) error {
	const currentSession, timedOut = 0xffffffff, 32000 // WTS_CURRENT_SESSION, IDTIMEOUT
	style := uint32(windows.MB_SETFOREGROUND | windows.MB_TOPMOST | windows.MB_ICONINFORMATION)
	if failed {
		style = windows.MB_SETFOREGROUND | windows.MB_TOPMOST | windows.MB_ICONERROR
	}
	title, says := windows.StringToUTF16("thinkpol"), windows.StringToUTF16(strings.ReplaceAll(text, "\x00", ""))
	var answer uint32
	ok, _, err := sendMessage.Call(0, currentSession, uintptr(unsafe.Pointer(&title[0])), uintptr(2*len(title)),
		uintptr(unsafe.Pointer(&says[0])), uintptr(2*len(says)), uintptr(style), 5*60, uintptr(unsafe.Pointer(&answer)), 1)
	if ok == 0 {
		return err
	}
	if answer == timedOut {
		return errors.New("nobody closed the message")
	}
	return nil
}

// RemoveSpaces removes what Uninstall leaves of the node: its keys, maps and settings,
// and the group.
func RemoveSpaces(ctx context.Context) error {
	err := os.RemoveAll(agent.DefaultDataDir)
	_, gerr := runTool(ctx, "net.exe", "localgroup", Group, "/delete")
	return errors.Join(err, gerr)
}

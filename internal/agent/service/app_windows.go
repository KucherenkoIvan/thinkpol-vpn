package service

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/winhost"
)

// onceInGroup: the members are read at each call.
const onceInGroup = ""

var appDir = filepath.Join(programDir, "app")

const linkKey = `SOFTWARE\Classes\thinkpol`

// registerApp makes the app every user's: in the Start menu, and what opens
// thinkpol:// links. The key is the machine's, which only administrators can change.
func registerApp(program string) error {
	for _, v := range [][3]string{
		{linkKey, "", "URL:thinkpol"},
		{linkKey, "URL Protocol", ""},
		{linkKey + `\shell\open\command`, "", `"` + program + `" --link "%1"`},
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
	quoted := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_, err = winhost.PowerShell(ctx, "$s = (New-Object -ComObject WScript.Shell).CreateShortcut("+quoted(shortcut)+
		"); $s.TargetPath = "+quoted(program)+"; $s.Save()")
	return err
}

func unregisterApp() error {
	shortcut, err := appShortcut()
	if err == nil {
		err = os.Remove(shortcut)
	}
	errs := []error{err}
	for _, sub := range []string{`\shell\open\command`, `\shell\open`, `\shell`, ""} {
		errs = append(errs, registry.DeleteKey(registry.LOCAL_MACHINE, linkKey+sub))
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

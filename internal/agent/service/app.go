package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
)

// App is the desktop app, installed from the folder that its setup unpacked it to. Others
// may be able to write there, so each file is checked as it was read, against what the
// setup said when it asked for the install: List is the SHA-256 of files.sha256, which
// has every other file's. Version is for the system's list of what is installed.
type App struct{ Dir, List, Version string }

const (
	appList    = "files.sha256"
	appProgram = "thinkpol-tray.exe"
)

// installApp returns the thinkpol.exe that the app came with, to be the service's: the
// one that runs may have another in its place by now.
func (in Installer) installApp(a App) ([]byte, error) {
	list, err := a.read(appList, a.List)
	if err != nil {
		return nil, err
	}
	binary := filepath.Base(BinaryPath)
	sums := map[string]string{appProgram: "", binary: ""} // refused if the list doesn't have them
	for line := range strings.Lines(string(list)) {
		sum, name, _ := strings.Cut(strings.TrimSpace(line), "  ")
		sums[name] = sum
	}
	files := map[string][]byte{}
	for name, sum := range sums {
		if files[name], err = a.read(name, sum); err != nil {
			return nil, err
		}
	}
	service := files[binary]
	delete(files, binary)
	endApp()
	if err := in.clearApp(files); err != nil {
		return nil, err
	}
	for name, data := range files {
		to := filepath.Join(in.path(appDir), filepath.FromSlash(name))
		if err := makeBinaryDir(filepath.Dir(to)); err != nil {
			return nil, err
		}
		if err := replaceFile(to, data, 0o755, in.move); err != nil {
			return nil, err
		}
	}
	return service, registerApp(filepath.Join(appDir, appProgram), a.Version)
}

func (a App) read(name, sum string) ([]byte, error) {
	path := filepath.Join(a.Dir, filepath.FromSlash(name))
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if got := sha256.Sum256(data); !strings.EqualFold(hex.EncodeToString(got[:]), sum) {
		return nil, fmt.Errorf("%s isn't the file that the setup had", path)
	}
	return data, nil
}

// clearApp removes every file but those to keep: the app loads libraries from its
// folder, and an older version's may be there. One that runs gets a name that nothing
// loads, and Windows removes it at a restart.
func (in Installer) clearApp(keep map[string][]byte) error {
	root := in.path(appDir)
	var dirs []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			dirs = append(dirs, path)
			return nil
		}
		if name, err := filepath.Rel(root, path); err != nil || keep[filepath.ToSlash(name)] != nil {
			return err
		}
		return in.eraseOrLater(path)
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	for i := len(dirs) - 1; i >= 0 && err == nil && keep == nil; i-- {
		err = removeBinaryDir(dirs[i])
	}
	return err
}

func (in Installer) removeApp() error {
	if _, err := os.Lstat(in.path(appDir)); appDir == "" || errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	endApp()
	if err := unregisterApp(); err != nil {
		in.say("warning: the app's place in the Start menu, its links, its opening at login or its entry among the installed apps stay: %v", err)
	}
	return in.clearApp(nil)
}

// RemoveSpaces removes what Uninstall leaves on Windows: the node's keys, maps and
// settings, and the group.
func (in Installer) RemoveSpaces(ctx context.Context) error {
	err := os.RemoveAll(in.path(agent.DefaultDataDir))
	_, gerr := in.Run(ctx, "net.exe", "localgroup", Group, "/delete")
	if err := errors.Join(err, gerr); err != nil {
		return fmt.Errorf("the service is removed, but not all of its spaces, keys and settings: %w", err)
	}
	in.say("removed the group %s, and this node's spaces, keys and settings", Group)
	return nil
}

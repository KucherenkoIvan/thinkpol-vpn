package service

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// App is the desktop app, installed from the folder it was unpacked to. Others may be
// able to write there, so each file is checked as it was read, against what the app
// said when it asked for the install: List is the SHA-256 of files.sha256, which has
// every other file's, and Program is the app's own, which no list of its own can have.
type App struct{ Dir, List, Program string }

const (
	appList    = "files.sha256"
	appProgram = "thinkpol-tray.exe"
)

func (in Installer) installApp(a App) error {
	list, err := a.read(appList, a.List)
	if err != nil {
		return err
	}
	sums := map[string]string{appProgram: a.Program}
	for line := range strings.Lines(string(list)) {
		sum, name, _ := strings.Cut(strings.TrimSpace(line), "  ")
		if !filepath.IsLocal(name) || strings.ContainsAny(name, `\:`) {
			return fmt.Errorf("%s names %q, which isn't a file beside it", appList, name)
		}
		sums[name] = sum
	}
	delete(sums, filepath.Base(BinaryPath)) // installed as the service
	files := map[string][]byte{}
	for name, sum := range sums {
		if files[name], err = a.read(name, sum); err != nil {
			return err
		}
	}
	if err := in.clearApp(files); err != nil {
		return err
	}
	for name, data := range files {
		to := filepath.Join(in.path(appDir), filepath.FromSlash(name))
		if err := makeBinaryDir(filepath.Dir(to)); err != nil {
			return err
		}
		if err := replaceFile(to, data, 0o755, in.move); err != nil {
			return err
		}
	}
	return registerApp(filepath.Join(appDir, appProgram))
}

func (a App) read(name, sum string) ([]byte, error) {
	path := filepath.Join(a.Dir, filepath.FromSlash(name))
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if got := sha256.Sum256(data); !strings.EqualFold(hex.EncodeToString(got[:]), sum) {
		return nil, fmt.Errorf("%s isn't the file that the app came with", path)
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
	if err := unregisterApp(); err != nil {
		in.say("warning: the app's place in the Start menu or its links stay: %v", err)
	}
	return in.clearApp(nil)
}

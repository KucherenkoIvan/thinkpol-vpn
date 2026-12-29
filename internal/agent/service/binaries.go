package service

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Windows refuses to replace or remove a program that runs, but lets it be renamed:
// what is in the way is then moved to a name of its own.
var displacedPattern = ".thinkpol.displaced-*" + exe

func (in Installer) osRename(from, to string) error {
	if in.rename != nil {
		return in.rename(from, to)
	}
	return os.Rename(from, to)
}

func (in Installer) osRemove(path string) error {
	if in.remove != nil {
		return in.remove(path)
	}
	return os.Remove(path)
}

func (in Installer) binaryFiles(pattern string) []string {
	files, _ := filepath.Glob(filepath.Join(in.path(filepath.Dir(BinaryPath)), pattern))
	return files
}

// move renames from over to. Where that takes two renames, a run killed between
// them leaves nothing at to, which the next install puts right.
func (in Installer) move(from, to string) error {
	err := in.osRename(from, to)
	if err == nil {
		return nil
	}
	displaced, ok := in.displace(to)
	if !ok {
		return err
	}
	if err := in.osRename(from, to); err != nil {
		return errors.Join(err, in.osRename(displaced, to))
	}
	return nil
}

// erase removes path. One that runs is moved out of the way and returned.
func (in Installer) erase(path string) (displaced string, err error) {
	err = in.osRemove(path)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if displaced, ok := in.displace(path); ok {
		return displaced, nil
	}
	return "", err
}

func (in Installer) displace(path string) (string, bool) {
	if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() {
		return "", false
	}
	to := filepath.Join(filepath.Dir(path), ".thinkpol.displaced-"+rand.Text()+exe)
	return to, in.osRename(path, to) == nil
}

// removeBinaries removes the binary, the previous one and what updates left.
func (in Installer) removeBinaries() error {
	files := in.binaryFiles(".thinkpol.*")
	for _, p := range append([]string{BinaryPath, PreviousPath}, besideBinary...) {
		files = append(files, in.path(p))
	}
	for _, p := range files {
		if err := in.eraseOrLater(p); err != nil {
			return err
		}
	}
	return removeBinaryDir(in.path(filepath.Dir(BinaryPath)))
}

func (in Installer) eraseOrLater(path string) error {
	displaced, err := in.erase(path)
	if err != nil || displaced == "" {
		return err
	}
	if err := removeAtBoot(displaced); err != nil {
		return fmt.Errorf("%s runs, so it is now %s: remove it once it doesn't: %w", path, displaced, err)
	}
	in.say("%s runs: it goes once it has ended, or at the next restart", path)
	return nil
}

package folder

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// LeftDir is what the space directory is called once the machine has left its space.
const LeftDir = "left"

// Leave is one rename: before it the machine is a node, after it it is in no space, and
// [Folder.Forget] does the rest at the next start.
func (f Folder) Leave() error {
	// There is one if a crash came before Forget and the files of a space were put back by hand.
	if err := os.RemoveAll(filepath.Join(f.Data, LeftDir)); err != nil {
		return err
	}
	d, err := OpenDir(f.Data)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.rename(SpaceDir, LeftDir)
}

// Forget removes what is left of the space after Leave: its keys, map and link memory, its
// lists, and what its member chose for it, which names its nodes. With no other space left
// that is all that was chosen and every list. LeftDir itself goes last, so that after a crash
// the next start goes on.
func (f Folder) Forget(lists string) error {
	left := filepath.Join(f.Data, LeftDir)
	if _, err := os.Lstat(left); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	others, err := f.Others()
	if err != nil {
		return err
	}
	// A crash in the middle of saving a join record leaves the one aside, with its keys.
	paths := []string{filepath.Join(left, NodeKeyFile), f.joinPath(), filepath.Join(f.Data, "."+JoinFile+".new")}
	if len(others) == 0 {
		paths = append(paths, filepath.Join(f.Data, PreferencesFile), lists)
	} else {
		if err := f.stripChoices(); err != nil {
			return err
		}
		if d, err := OpenDir(left); err == nil {
			if trust, err := d.trust(); err == nil {
				paths = append(paths, filepath.Join(lists, trust.SpaceID.String()))
			}
			_ = d.Close()
		}
	}
	return removeAll(append(paths, left)...)
}

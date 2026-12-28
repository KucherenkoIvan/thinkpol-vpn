package folder

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// Other is the folder of a space that isn't active.
func (f Folder) Other(id netmap.SpaceID) Folder {
	dir := filepath.Join(SpacesDir, id.String())
	return Folder{Data: f.Data, Map: filepath.Join(f.Data, dir, MapFileName), other: dir}
}

// Others are the spaces that aren't active. What else is there isn't theirs.
func (f Folder) Others() (ids []netmap.SpaceID, err error) {
	d, err := OpenPrivateDir(filepath.Join(f.Data, SpacesDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = d.Close() }()
	names, err := d.Names()
	for _, name := range names {
		if id, err := netmap.ParseSpaceID(name); err == nil {
			ids = append(ids, id)
		}
	}
	return ids, err
}

// Switch makes to the active space, or none for the zero one, and has the one that was wait
// in SpacesDir. Nothing may write to either meanwhile. It is two renames: a crash or an error
// between them leaves the machine in no space, with both waiting.
func (f Folder) Switch(to netmap.SpaceID) error {
	d, err := OpenDir(f.Data)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	if f.OutsideSpace() {
		err = f.dropUnfinished()
	} else {
		err = f.putAside(d)
	}
	if err != nil || to == (netmap.SpaceID{}) {
		return err
	}
	return d.rename(filepath.Join(SpacesDir, to.String()), SpaceDir)
}

// Trust is what the space's maps are verified against.
func (f Folder) Trust() (netmap.Trust, error) {
	d, err := OpenPrivateDir(f.space())
	if err != nil {
		return netmap.Trust{}, err
	}
	defer func() { _ = d.Close() }()
	return d.trust()
}

func (f Folder) putAside(d *Dir) error {
	trust, err := f.Trust()
	if err != nil {
		return err
	}
	if err := f.separateChoices(); err != nil {
		return err
	}
	spaces, err := MakeDir(filepath.Join(f.Data, SpacesDir))
	if err != nil {
		return err
	}
	_ = spaces.Close()
	return d.rename(SpaceDir, filepath.Join(SpacesDir, trust.SpaceID.String()))
}

// LeaveOther removes a space that isn't active, its keys first. After a crash what is left of
// it is a space that doesn't read, to leave again.
func (f Folder) LeaveOther(id netmap.SpaceID, lists string) error {
	dir := f.Other(id).space()
	if err := removeAll(filepath.Join(dir, NodeKeyFile), filepath.Join(lists, id.String()), dir); err != nil {
		return err
	}
	_ = os.Remove(filepath.Dir(dir)) // if it was the last
	return nil
}

// removeAll removes one after the other, until one fails.
func removeAll(paths ...string) error {
	for _, path := range paths {
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	return nil
}

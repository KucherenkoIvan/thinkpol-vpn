package folder

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/join"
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

// Activate has the next start go on in that space.
func (f Folder) Activate(id netmap.SpaceID) error {
	return write(filepath.Join(f.Data, ActiveFile), []byte(id.String()))
}

// PutInPlace does at a start, before anything runs, what the last run was asked for: the space
// that Activate named goes to space/, and a join link to another space has space/ wait among
// the others. A crash leaves the rest to the next start; after an error the machine goes on
// from what is there.
func (f Folder) PutInPlace() error {
	d, err := OpenDir(f.Data)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	if r, err := f.StoppedJoin(); err == nil {
		if l, err := join.ParseLink(r.Link); err != nil || !time.Now().Before(l.Until) {
			if err := d.Remove(StoppedJoinFile); err != nil {
				return err
			}
		}
	}
	r, err := f.JoinRecord()
	byLink := err == nil && r.Link != "" // a record that doesn't read is for who joins by it
	b, _, err := d.Read(ActiveFile, keyFileLimit)
	switch {
	case errors.Is(err, fs.ErrNotExist) && byLink && !f.OutsideSpace():
		return f.makeRoom(d, r.Link)
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err == nil:
		err = f.moveIn(d, string(b))
	}
	if err != nil {
		return errors.Join(err, d.Remove(ActiveFile)) // no start does it unasked later
	}
	if byLink {
		if err := d.putJoinAside(); err != nil {
			return err
		}
	}
	return d.Remove(ActiveFile)
}

func (f Folder) makeRoom(d *Dir, link string) error {
	to, err := join.ParseLink(link)
	if err != nil {
		return err
	}
	if trust, err := f.trust(); err == nil && trust.SpaceID == to.Space {
		return f.RemoveJoinRecord() // it has joined
	}
	return f.putAside(d)
}

func (f Folder) moveIn(d *Dir, id string) error {
	to, err := netmap.ParseSpaceID(id)
	if err != nil {
		return err
	}
	if trust, err := f.trust(); err == nil && trust.SpaceID == to {
		return nil // before a crash
	}
	from := f.Other(to).other
	if _, err := os.Lstat(filepath.Join(f.Data, from)); err != nil {
		return err
	}
	if err := f.putAside(d); err != nil {
		return err
	}
	return d.rename(from, SpaceDir)
}

// putAside has space/ wait among the other spaces, or go if it is of an unfinished joining.
func (f Folder) putAside(d *Dir) error {
	if f.OutsideSpace() {
		return removeAll(filepath.Join(f.space(), NodeKeyFile), f.space())
	}
	trust, err := f.trust()
	if err != nil {
		return err
	}
	spaces, err := MakeDir(filepath.Join(f.Data, SpacesDir))
	if err != nil {
		return err
	}
	_ = spaces.Close()
	return d.rename(SpaceDir, f.Other(trust.SpaceID).other)
}

func (f Folder) trust() (netmap.Trust, error) {
	d, err := OpenPrivateDir(f.space())
	if err != nil {
		return netmap.Trust{}, err
	}
	defer func() { _ = d.Close() }()
	return d.trust()
}

// LeaveOther removes a space that isn't active, its keys first. After a crash what is left of
// it is a space that doesn't read, to leave again.
func (f Folder) LeaveOther(id netmap.SpaceID, lists string) error {
	dir := f.Other(id).space()
	return removeAll(filepath.Join(dir, NodeKeyFile), filepath.Join(lists, id.String()), dir)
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

package folder

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
)

// Dir is a directory whose files a node may believe: package trusteddir
// checks each open directory and file, and what it makes is private.
type Dir struct {
	f    *os.File
	path string
}

func OpenDir(path string) (*Dir, error) { return trust(trusteddir.Open(path)) }

// MakeDir makes what is missing on the way, private.
func MakeDir(path string) (*Dir, error) { return trust(trusteddir.Make(path)) }

func trust(f *os.File, err error) (*Dir, error) {
	if err != nil {
		return nil, Refused(err)
	}
	return &Dir{f: f, path: f.Name()}, nil
}

// OpenPrivateDir can't tell who may read it: what trusteddir makes no one else can,
// and that is where these directories come from.
func OpenPrivateDir(path string) (*Dir, error) { return OpenDir(path) }

// Refused makes a failed check a ConfigError. A file that is missing or can't be
// opened stays an fs.PathError.
func Refused(err error) error {
	if err == nil || errors.As(err, new(*fs.PathError)) {
		return err
	}
	return &ConfigError{err}
}

func (d *Dir) Close() error { return d.f.Close() }

func (d *Dir) Names() ([]string, error) { return d.f.Readdirnames(-1) }

func (d *Dir) Read(name string, limit int64) ([]byte, os.FileInfo, error) {
	f, err := trusteddir.OpenFile(d.f, name)
	if err != nil {
		return nil, nil, Refused(err)
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(b)) > limit {
		return nil, nil, Refused(fmt.Errorf("%s: larger than %d bytes", f.Name(), limit))
	}
	return b, fi, nil
}

func (d *Dir) Write(name string, data []byte) error {
	return trusteddir.WriteFile(d.f, name, data)
}

// Create is Write for a file that must not be there yet: anything of that name is
// fs.ErrExist and stays as it is.
func (d *Dir) Create(name string, data []byte) error {
	path := filepath.Join(d.path, name)
	if _, err := os.Lstat(path); err == nil {
		return &os.PathError{Op: "create", Path: path, Err: fs.ErrExist}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return d.Write(name, data)
}

func (d *Dir) Remove(name string) error { return trusteddir.Remove(d.f, name) }

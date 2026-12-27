package folder

import (
	"errors"
	"io/fs"
	"os"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
)

// Dir is a directory whose files a node may believe: package trusteddir checks it, and
// each file is checked once it is open. What it makes is private.
type Dir struct {
	f    *os.File
	path string
}

func OpenDir(path string) (*Dir, error) { return trust(trusteddir.Open(path)) }

// MakeDir makes what is missing on the way, private.
func MakeDir(path string) (*Dir, error) { return trust(trusteddir.Make(path)) }

func trust(f *os.File, err error) (*Dir, error) {
	if err != nil {
		return nil, AsConfigError(err)
	}
	return &Dir{f: f, path: f.Name()}, nil
}

// AsConfigError makes a failed check a ConfigError. A file that is missing or can't be
// opened stays an fs.PathError.
func AsConfigError(err error) error {
	if err == nil || errors.As(err, new(*fs.PathError)) {
		return err
	}
	return &ConfigError{err}
}

func (d *Dir) Close() error { return d.f.Close() }

func (d *Dir) Names() ([]string, error) { return d.f.Readdirnames(-1) }

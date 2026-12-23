package agent

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
)

// trustedDir is a directory whose files a node may believe: package trusteddir
// checks each open directory and file, and what it makes is private.
type trustedDir struct {
	f    *os.File
	path string
}

func openTrustedDir(path string) (*trustedDir, error) { return trust(trusteddir.Open(path)) }

// makeTrustedDir makes what is missing on the way, private.
func makeTrustedDir(path string) (*trustedDir, error) { return trust(trusteddir.Make(path)) }

func trust(f *os.File, err error) (*trustedDir, error) {
	if err != nil {
		return nil, refused(err)
	}
	return &trustedDir{f: f, path: f.Name()}, nil
}

// openPrivateDir can't tell who may read it: what trusteddir makes no one else can,
// and that is where these directories come from.
func openPrivateDir(path string) (*trustedDir, error) { return openTrustedDir(path) }

// refused makes a failed check a ConfigError. A file that is missing or can't be
// opened stays an fs.PathError.
func refused(err error) error {
	if err == nil || errors.As(err, new(*fs.PathError)) {
		return err
	}
	return &ConfigError{err}
}

func (d *trustedDir) Close() error { return d.f.Close() }

func (d *trustedDir) names() ([]string, error) { return d.f.Readdirnames(-1) }

func (d *trustedDir) read(name string, limit int64) ([]byte, os.FileInfo, error) {
	f, err := trusteddir.OpenFile(d.f, name)
	if err != nil {
		return nil, nil, refused(err)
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
		return nil, nil, refused(fmt.Errorf("%s: larger than %d bytes", f.Name(), limit))
	}
	return b, fi, nil
}

func (d *trustedDir) write(name string, data []byte) error {
	return trusteddir.WriteFile(d.f, name, data)
}

// create is write for a file that must not be there yet: anything of that name is
// fs.ErrExist and stays as it is.
func (d *trustedDir) create(name string, data []byte) error {
	path := filepath.Join(d.path, name)
	if _, err := os.Lstat(path); err == nil {
		return &os.PathError{Op: "create", Path: path, Err: fs.ErrExist}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return d.write(name, data)
}

func (d *trustedDir) remove(name string) error { return trusteddir.Remove(d.f, name) }

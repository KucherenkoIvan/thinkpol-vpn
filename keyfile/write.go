package keyfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

// Contents is a key file to write with [Write].
type Contents struct {
	Path    string
	Comment string // one line for people, without its full stop, at the file's top
	Layout  File
	Values  map[Field]string // without prefixes, exactly one for each of Layout's fields
}

// Write writes all the files or none. It fails if one of them exists, creates missing
// directories with mode 0700, and removes what it has written if a later file fails. Once it
// returns nil the files survive a power cut. It takes the values as they are: whether they are
// good hex is for the caller.
func Write(files ...Contents) (err error) {
	for _, f := range files {
		if _, err := os.Lstat(f.Path); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s exists; keys are never replaced", f.Path)
		}
		if len(f.Values) != len(f.Layout.fields) {
			return fmt.Errorf("%s: %d values for %s's %d fields", f.Path, len(f.Values), f.Layout.Name, len(f.Layout.fields))
		}
		for _, field := range f.Layout.fields {
			if _, ok := f.Values[field]; !ok {
				return fmt.Errorf("%s: no value for %s", f.Path, field.Name)
			}
		}
	}
	var written []string
	defer func() {
		if err != nil {
			for _, p := range written {
				_ = os.Remove(p)
			}
		}
	}()
	dirs := map[string]bool{}
	for _, f := range files {
		dir := filepath.Dir(f.Path)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		dirs[dir] = true
		if err := writeNew(f.Path, f.Layout.Text(f.Comment, f.Values)); err != nil {
			return err
		}
		written = append(written, f.Path)
	}
	for dir := range dirs {
		if err := syncDir(dir); err != nil {
			return err
		}
	}
	return nil
}

// Text returns the file's text as [Write] writes it. values are without prefixes; a field
// without a value gets an empty one, which no reader takes.
func (f File) Text(comment string, values map[Field]string) []byte {
	b := []byte("# thinkpol keys. " + comment + ".\n")
	for _, field := range f.fields {
		b = fmt.Appendf(b, "%s: %q\n", field.Name, field.format(values[field]))
	}
	return b
}

// writeNew creates path 0600: a node takes no file others can read.
func writeNew(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}

// syncDir makes a directory's new entries durable. Windows can't sync a
// directory, and doesn't need to.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}

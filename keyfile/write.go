package keyfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Contents is a key file to write.
type Contents struct {
	Path    string
	Comment string // the file's first line
	Layout  File
	Values  map[Field]string // one for each of the layout's fields, as Field.Format takes it
}

// Write is all or nothing: no file is replaced, and nothing is left behind on
// failure. The files are durable once it returns.
func Write(files ...Contents) (err error) {
	for _, f := range files {
		if _, err := os.Lstat(f.Path); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s exists; keys are never replaced", f.Path)
		}
		if len(f.Values) != len(f.Layout.fields) {
			return fmt.Errorf("%s: %d values for %s's %d fields", f.Path, len(f.Values), f.Layout.Name, len(f.Layout.fields))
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
		var b strings.Builder
		b.WriteString("# thinkpol development keys. " + f.Comment + ".\n")
		for _, field := range f.Layout.fields {
			v, ok := f.Values[field]
			if !ok {
				return fmt.Errorf("%s: no value for %s", f.Path, field.Name)
			}
			fmt.Fprintf(&b, "%s: %q\n", field.Name, field.Format(v))
		}
		if err := writeNew(f.Path, []byte(b.String())); err != nil {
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

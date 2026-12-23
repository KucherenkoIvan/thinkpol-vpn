package service

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// addShort makes `tpol` say what `thinkpol` does. An install goes on without it.
func (in Installer) addShort() {
	p := in.path(shortPath)
	if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
		if err := in.makeShort(p); err != nil {
			in.say("warning: no `tpol` command: %v", err)
		}
	} else if !isShort(p) {
		in.say("warning: %s isn't thinkpol's, so it stays as it is: use `thinkpol`", shortPath)
	}
	dir := filepath.Dir(BinaryPath)
	changed, err := editMachinePath(func(value string) string { return withDir(value, dir) })
	if err != nil {
		in.say("warning: %s isn't in the machine's PATH: %v", dir, err)
	} else if changed {
		in.say("added %s to the machine's PATH: a new window finds `thinkpol` and `tpol`", dir)
	}
}

func (in Installer) removeShort() {
	if p := in.path(shortPath); isShort(p) {
		if err := in.osRemove(p); err != nil {
			in.say("warning: %s stays: %v", shortPath, err)
		}
	}
	dir := filepath.Dir(BinaryPath)
	if _, err := editMachinePath(func(value string) string { return withoutDir(value, dir) }); err != nil {
		in.say("warning: %s may still be in the machine's PATH: %v", dir, err)
	}
}

// withDir is Windows' PATH value with dir at its end, unless it is there already.
func withDir(value, dir string) string {
	switch {
	case withoutDir(value, dir) != value:
		return value
	case value == "":
		return dir
	}
	return value + ";" + dir
}

// withoutDir keeps every other entry as it is written, empty ones included.
func withoutDir(value, dir string) string {
	var kept []string
	for e := range strings.SplitSeq(value, ";") {
		if !strings.EqualFold(strings.TrimRight(e, `\`), dir) {
			kept = append(kept, e)
		}
	}
	return strings.Join(kept, ";")
}

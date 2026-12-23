//go:build !windows

package service

import (
	"os"
	"path/filepath"
)

const (
	// BinaryPath's directory must be root's, writable by no one else.
	BinaryPath = "/usr/local/bin/thinkpol"
	// PreviousPath is the binary the last update or rollback replaced.
	PreviousPath = BinaryPath + ".previous"
	exe          = ""
	shortPath    = "/usr/local/bin/tpol"
)

// besideBinary is what the agent itself writes there.
var besideBinary []string

// The link is relative, so it is right under any root and after any update.
func (Installer) makeShort(path string) error { return os.Symlink(filepath.Base(BinaryPath), path) }

func isShort(path string) bool {
	to, err := os.Readlink(path)
	return err == nil && to == filepath.Base(BinaryPath)
}

// editMachinePath is Windows': the directory here is in everyone's PATH.
func editMachinePath(func(string) string) (changed bool, err error) { return false, nil }

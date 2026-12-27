package agent

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/winhost"
)

var ErrPrepareNeedsRoot = &NeedsRootError{Why: "prepare writes under Program Files and ProgramData"}

// PlaceBinary copies the running program to a folder only administrators can
// change, where `up` takes it, and returns where.
func PlaceBinary() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", winhost.Err("GetModuleFileName", err)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		return "", err
	}
	const name = "thinkpol.exe"
	path := filepath.Join(winhost.ProgramFiles(), "thinkpol", name)
	d, err := folder.MakeDir(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	defer func() { _ = d.Close() }()
	have, _, err := d.Read(name, 1<<30)
	switch {
	case err == nil && bytes.Equal(have, data):
		return path, nil
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return "", err
	}
	if err := d.Write(name, data); err != nil {
		return "", fmt.Errorf("%w (Windows replaces no program that runs: stop thinkpol first)", err)
	}
	return path, nil
}

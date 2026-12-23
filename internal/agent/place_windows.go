package agent

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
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
	d, err := makeTrustedDir(filepath.Join(winhost.ProgramFiles(), "thinkpol"))
	if err != nil {
		return "", err
	}
	defer func() { _ = d.Close() }()
	const name = "thinkpol.exe"
	path := filepath.Join(d.path, name)
	have, err := trusteddir.ReadFile(d.f, name)
	switch {
	case err == nil && bytes.Equal(have, data):
		return path, nil
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return "", refused(err)
	}
	if err := d.write(name, data); err != nil {
		return "", fmt.Errorf("%w (Windows replaces no program that runs: stop thinkpol first)", err)
	}
	return path, nil
}

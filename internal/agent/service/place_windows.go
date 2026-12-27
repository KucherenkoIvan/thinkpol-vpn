package service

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
	d, err := folder.MakeDir(programDir)
	if err != nil {
		return "", err
	}
	defer func() { _ = d.Close() }()
	name := filepath.Base(BinaryPath)
	have, _, err := d.Read(name, 1<<30)
	switch {
	case err == nil && bytes.Equal(have, data):
		return BinaryPath, nil
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return "", err
	}
	if err := d.Write(name, data); err != nil {
		return "", fmt.Errorf("%w (Windows replaces no program that runs: stop thinkpol first)", err)
	}
	return BinaryPath, nil
}

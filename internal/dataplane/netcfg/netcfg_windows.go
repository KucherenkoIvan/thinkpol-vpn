package netcfg

import (
	"errors"
	"fmt"
	"path/filepath"

	"golang.org/x/sys/windows"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/winhost"
)

// StateDir holds what belongs to one boot of the machine.
func StateDir() string { return filepath.Join(winhost.ProgramData(), "thinkpol", "run") }

// LockDir holds each owner's lock.
func LockDir() string { return filepath.Join(StateDir(), "netcfg") }

func New(owner Owner) (Configurator, error) {
	if owner != OwnerOverlay && owner != OwnerRouteTable {
		return nil, fmt.Errorf("netcfg: %v on windows: %w", owner, errors.ErrUnsupported)
	}
	dir, err := trusteddir.Make(LockDir())
	if err != nil {
		return nil, fmt.Errorf("netcfg: %v: %w", owner, err)
	}
	defer func() { _ = dir.Close() }()
	lock, err := lockOwner(dir, owner)
	if err != nil {
		return nil, fmt.Errorf("netcfg: %v: %w", owner, err)
	}
	return newWindows(owner, osKernel{}, lock), nil
}

func gone(err error) bool {
	return errors.Is(err, errNoInterface) || errors.Is(err, windows.ERROR_NOT_FOUND) || errors.Is(err, windows.ERROR_FILE_NOT_FOUND)
}

func exists(err error) bool {
	return errors.Is(err, windows.ERROR_OBJECT_ALREADY_EXISTS) || errors.Is(err, windows.ERROR_ALREADY_EXISTS)
}

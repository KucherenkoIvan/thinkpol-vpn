//go:build (!linux || android) && !darwin

package service

import (
	"context"
	"errors"
	"io"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
)

// HostInstaller refuses on this OS: the Windows service is TP-047's.
func HostInstaller(io.Writer, agent.Platform) (Installer, error) {
	return Installer{}, errors.ErrUnsupported
}

// HostUpdater refuses on this OS.
func HostUpdater(io.Writer, func(context.Context) (AgentState, error)) (Updater, error) {
	return Updater{}, errors.ErrUnsupported
}

// CheckRoot refuses on this OS.
func CheckRoot() error { return errors.ErrUnsupported }

// InstallingUser is no one on this OS.
func InstallingUser() string { return "" }

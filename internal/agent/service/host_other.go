//go:build (!linux || android) && !darwin

package service

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
)

func HostInstaller(io.Writer, agent.Platform) (Installer, error) {
	return Installer{}, errors.ErrUnsupported
}

func HostUpdater(io.Writer, func(context.Context) (AgentState, error), time.Duration) (Updater, error) {
	return Updater{}, errors.ErrUnsupported
}

func CheckRoot() error { return errors.ErrUnsupported }

func InstallingUser() string { return "" }

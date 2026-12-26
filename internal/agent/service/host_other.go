//go:build (!linux || android) && !darwin && !windows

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

func InstallingUser() string { return "" }

func AnswerStart(context.Context, io.Writer) error { return errors.ErrUnsupported }

func RequestStart(context.Context) (string, error) { return "", errors.ErrUnsupported }

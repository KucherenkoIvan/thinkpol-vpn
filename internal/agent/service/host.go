//go:build (linux && !android) || darwin || windows

package service

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
)

const (
	updatePoll = 500 * time.Millisecond
	// updateSettle is how long the agent must stay back before the update
	// holds: one that crashes right after it is up isn't taken.
	updateSettle = 3 * time.Second
)

// toolTimeout leaves room for stopping the agent, up to StopTimeoutSeconds.
const toolTimeout = 2 * StopTimeoutSeconds * time.Second

func HostInstaller(out io.Writer, plat agent.Platform) (Installer, error) {
	exe, err := os.Executable()
	if err != nil {
		return Installer{}, err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return Installer{}, err
	}
	return Installer{
		Root:        hostRoot,
		System:      hostSystem(),
		Run:         runTool,
		Executable:  exe,
		Prepare:     prepareNode,
		CrashTrace:  agent.CrashTracePath(),
		LockHost:    plat.LockHost,
		ClearHost:   plat.ClearHost,
		RuntimeDirs: runtimeDirs(),
		Out:         out,
	}, nil
}

// HostUpdater is the Updater for this host; wait is how long the agent is
// waited on.
func HostUpdater(out io.Writer, readAgent func(context.Context) (AgentState, error), wait time.Duration) (Updater, error) {
	return Updater{
		Installer: Installer{Root: hostRoot, System: hostSystem(), CrashTrace: agent.CrashTracePath(), Out: out},
		RunBinary: runBinary,
		ReadAgent: readAgent,
		Platform:  runtime.GOOS + "/" + runtime.GOARCH,
		Wait:      wait,
		Settle:    updateSettle,
		Poll:      updatePoll,
	}, nil
}

func prepareNode(init *agent.ConfigInit) (agent.Mode, string, error) {
	return agent.PrepareService(agent.DefaultConfig(), init)
}

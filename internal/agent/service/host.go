//go:build (linux && !android) || darwin

package service

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
)

// toolDirs are where the host's tools are looked up, never $PATH: install
// runs as root.
var toolDirs = []string{"/usr/sbin", "/usr/bin", "/sbin", "/bin"}

const (
	// updatePoll is how often an update's wait reads the agent.
	updatePoll = 500 * time.Millisecond
	// updateSettle is how long the agent must stay back before the update
	// holds: one that crashes right after it is up isn't taken.
	updateSettle = 3 * time.Second
)

// toolTimeout bounds one tool's run; stopping the agent can take
// StopTimeoutSeconds.
const toolTimeout = 2 * StopTimeoutSeconds * time.Second

// HostInstaller is the Installer for this host: its service manager, the
// running binary, the node's default state directory, the host's agent
// lock and plat's cleanup of a crashed agent, and the agent's runtime
// directories.
func HostInstaller(out io.Writer, plat agent.Platform) (Installer, error) {
	exe, err := os.Executable()
	if err != nil {
		return Installer{}, err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return Installer{}, err
	}
	return Installer{
		Root:        "/",
		System:      hostSystem(),
		Run:         runTool,
		Executable:  exe,
		Prepare:     prepareNode,
		CrashTrace:  agent.CrashTracePath(),
		LockHost:    plat.LockHost,
		ClearHost:   plat.ClearHost,
		RuntimeDirs: []string{agent.HostLockDir(), filepath.Dir(agent.DefaultAPISocket())},
		Out:         out,
	}, nil
}

// HostUpdater is the Updater for this host: its service manager, the
// binaries run as root with the tools' environment (no SUDO_USER, so an
// install adds no one to the group), readAgent, the running agent's
// state through the local API, and wait, how long the agent is waited
// on.
func HostUpdater(out io.Writer, readAgent func(context.Context) (AgentState, error), wait time.Duration) (Updater, error) {
	return Updater{
		Installer: Installer{Root: "/", System: hostSystem(), CrashTrace: agent.CrashTracePath(), Out: out},
		RunBinary: runBinary,
		ReadAgent: readAgent,
		Platform:  runtime.GOOS + "/" + runtime.GOARCH,
		Wait:      wait,
		Settle:    updateSettle,
		Poll:      updatePoll,
	}, nil
}

// runBinary runs a thinkpol binary, as runTool runs a tool, in a process
// group of its own: a Ctrl-C at the terminal reaches the update, which
// decides what to do, not an install halfway through its stop and start.
// lock, the update's locked journal, is the child's fd 3: the flock is
// the open file's, so the child holds it for as long as it lives, past
// an update killed meanwhile. The tools the child runs inherit it too
// (an inherited descriptor isn't close-on-exec); the agent the service
// manager starts doesn't (it is launchd's or systemd's child).
func runBinary(ctx context.Context, lock *os.File, path string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = []string{"PATH=" + strings.Join(toolDirs, ":"), "LANG=C", "LC_ALL=C"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if lock != nil {
		cmd.ExtraFiles = []*os.File{lock}
	}
	// A child it started that keeps the output open doesn't hold the
	// update past ctx.
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w: %s", path, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// CheckRoot refuses unless the process runs as root: the service is
// installed for the whole host.
func CheckRoot() error {
	if os.Geteuid() != 0 {
		return ErrNeedsRoot
	}
	return nil
}

// InstallingUser is who ran sudo, to be added to the group: sudo's
// SUDO_USER, unless that is root.
func InstallingUser() string {
	if u := os.Getenv("SUDO_USER"); u != "root" {
		return u
	}
	return ""
}

// prepareNode writes the node's config.json from init if it has none, in its
// default state directory, and checks that directory as `thinkpol up` would
// read it: without keys and a map, or with no config.json or one it refuses,
// the service would only restart (agent.PrepareService).
func prepareNode(init *agent.ConfigInit) (agent.Mode, string, error) {
	return agent.PrepareService(agent.DefaultStateDir, init)
}

func runTool(ctx context.Context, tool string, args ...string) (string, error) {
	path, err := findTool(tool)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, toolTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = []string{"PATH=" + strings.Join(toolDirs, ":"), "LANG=C", "LC_ALL=C"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %w: %s", tool, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func findTool(name string) (string, error) {
	for _, dir := range toolDirs {
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", fmt.Errorf("%s: not found in %s", name, strings.Join(toolDirs, ", "))
}

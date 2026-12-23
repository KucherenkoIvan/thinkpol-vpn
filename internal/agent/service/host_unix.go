//go:build (linux && !android) || darwin

package service

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
)

const hostRoot = "/"

func runtimeDirs() []string {
	return []string{agent.HostLockDir(), filepath.Dir(agent.DefaultAPISocket())}
}

// Tools are never looked up in $PATH: install runs as root.
var toolDirs = []string{"/usr/sbin", "/usr/bin", "/sbin", "/bin"}

// runBinary runs a thinkpol binary in a process group of its own: a Ctrl-C at
// the terminal reaches the update, not an install halfway through its stop and
// start. The child inherits lock, whose flock is the open file's: it holds until the child
// ends, past an update killed meanwhile.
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

func InstallingUser() string {
	if u := os.Getenv("SUDO_USER"); u != "root" {
		return u
	}
	return ""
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

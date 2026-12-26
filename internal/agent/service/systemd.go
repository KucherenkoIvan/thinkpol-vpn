package service

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
)

type Systemd struct{}

var errNoSystemd = errors.New("this host doesn't run systemd (no /run/systemd/system): run thinkpol up under your own service manager")

// Present looks for the directory sd_booted(3) checks.
func (Systemd) Present(root string) error {
	if fi, err := os.Stat(filepath.Join(root, "/run/systemd/system")); err != nil || !fi.IsDir() {
		return errNoSystemd
	}
	return nil
}

func (Systemd) DefinitionPath() string { return UnitPath }

func (Systemd) files(d Definition) []file {
	return []file{{UnitPath, SystemdUnit(d)}, {startSocketPath, systemdStartSocket()}, {startServicePath, systemdStartService(d)}}
}

func (s Systemd) Render(d Definition) []byte { return render(s.files(d)) }

func (Systemd) Installed(root string) ([]byte, error) {
	return installed(root, UnitPath, startSocketPath, startServicePath)
}

func (s Systemd) Define(_ context.Context, _ Runner, root string, d Definition) error {
	return define(root, s.files(d))
}

// Start enables the socket with the unit (its Also=).
func (Systemd) Start(ctx context.Context, run Runner) error {
	for _, args := range [][]string{{"daemon-reload"}, {"enable", UnitName}, {"restart", UnitName}, {"restart", startSocketUnit}} {
		if _, err := run(ctx, "systemctl", args...); err != nil {
			return err
		}
	}
	return nil
}

// StartInstalled starts the service unless it runs. It never takes the place of a
// stop systemd has under way (an install's, a shutdown's).
func (Systemd) StartInstalled(ctx context.Context, run Runner) error {
	_, err := run(ctx, "systemctl", "start", "--job-mode=fail", UnitName)
	return err
}

// Stop closes the socket first: nobody starts the service in the middle of an
// install. It counts a unit systemd doesn't have as stopped. An install that died
// before its daemon-reload is fine too: systemd (252) loads the unit file for
// the stop and answers 0.
func (Systemd) Stop(ctx context.Context, run Runner) error {
	if err := stopped(run(ctx, "systemctl", "stop", startSocketUnit)); err != nil {
		return err
	}
	return stopped(run(ctx, "systemctl", "stop", UnitName))
}

func (Systemd) Remove(ctx context.Context, run Runner) error {
	if err := stopped(run(ctx, "systemctl", "stop", startSocketUnit)); err != nil {
		return err
	}
	return stopped(run(ctx, "systemctl", "disable", "--now", UnitName))
}

func stopped(out string, err error) error {
	if err == nil || notLoaded(out, err) {
		return nil
	}
	return err
}

// notLoaded: exit status 5 is systemctl's answer for a unit it doesn't have;
// the text counts only when no exit status is known.
func notLoaded(out string, err error) bool {
	var x *exec.ExitError
	if errors.As(err, &x) {
		return x.ExitCode() == 5
	}
	return strings.Contains(out+" "+err.Error(), " not loaded")
}

// State: is-enabled and is-active print the state with a non-zero exit too, on
// the last line (a warning may come before it), so only a word systemd uses for
// that read counts.
func (Systemd) State(ctx context.Context, run Runner) string {
	read := func(verb string, words []string) (string, bool) {
		out, _ := run(ctx, "systemctl", verb, UnitName)
		lines := strings.Split(strings.TrimSpace(out), "\n")
		last := strings.TrimSpace(lines[len(lines)-1])
		return last, slices.Contains(words, last)
	}
	enabled, okEnabled := read("is-enabled", enabledStates)
	active, okActive := read("is-active", activeStates)
	switch {
	case !okEnabled && !okActive:
		return "systemd couldn't be asked about the unit"
	case !okEnabled:
		return fmt.Sprintf("systemd reports the unit %s; whether it is enabled couldn't be read", active) + retried(active)
	case !okActive:
		return fmt.Sprintf("systemd reports the unit %s; whether it runs couldn't be read", enabled)
	}
	return fmt.Sprintf("systemd reports the unit %s and %s", enabled, active) + retried(active)
}

func retried(active string) string {
	if active == "activating" {
		return " (Restart=always retries it)"
	}
	return ""
}

var (
	enabledStates = []string{"enabled", "enabled-runtime", "linked", "linked-runtime", "alias", "masked", "masked-runtime",
		"static", "indirect", "disabled", "generated", "transient", "bad", "not-found"}
	activeStates = []string{"active", "reloading", "inactive", "failed", "activating", "deactivating", "maintenance", "refreshing"}
)

// Forget also drops a failed state the unit had.
func (Systemd) Forget(ctx context.Context, run Runner, root string) error {
	if err := forget(root, UnitPath, startSocketPath, startServicePath); err != nil {
		return err
	}
	if _, err := run(ctx, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	_, _ = run(ctx, "systemctl", "reset-failed", UnitName)
	return nil
}

// EnsureGroup: -f succeeds if the group exists. The units have its name.
func (Systemd) EnsureGroup(ctx context.Context, run Runner, group string) (string, error) {
	_, err := run(ctx, "groupadd", "-f", "-r", group)
	return "", err
}

// AddToGroup: without -a, the user would lose their other groups.
func (Systemd) AddToGroup(ctx context.Context, run Runner, user, group string) error {
	_, err := run(ctx, "usermod", "-a", "-G", group, user)
	return err
}

// dropInDirs are the system unit search path, in systemd's order
// (systemd.unit(5)), and /lib/systemd/system where /lib isn't /usr/lib.
var dropInDirs = []string{
	"/etc/systemd/system.control",
	"/run/systemd/system.control",
	"/run/systemd/transient",
	"/run/systemd/generator.early",
	"/etc/systemd/system",
	"/etc/systemd/system.attached",
	"/run/systemd/system",
	"/run/systemd/system.attached",
	"/run/systemd/generator",
	"/usr/local/lib/systemd/system",
	"/usr/lib/systemd/system",
	"/lib/systemd/system",
	"/run/systemd/generator.late",
}

// HostDropIns lists the drop-ins for the service's unit: they are unsupported.
func HostDropIns() agent.DropInReport { return dropIns("/") }

// dropIns includes service.d's, which apply to every service; distributions ship
// some there.
func dropIns(root string) agent.DropInReport {
	var r agent.DropInReport
	var unreadable []string
	seen := map[string]bool{}
	for _, dir := range dropInDirs {
		for _, name := range []string{UnitName + ".d", "service.d"} {
			d := filepath.Join(dir, name)
			// /lib is /usr/lib on most distributions: a directory is listed
			// once. One that can't be resolved is left to ReadDir to report.
			resolved, err := filepath.EvalSymlinks(filepath.Join(root, d))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err == nil {
				if seen[resolved] {
					continue
				}
				seen[resolved] = true
			}
			entries, err := os.ReadDir(filepath.Join(root, d))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				unreadable = append(unreadable, fmt.Sprintf("%s: %v", d, err))
				continue
			}
			for _, e := range entries {
				if strings.HasSuffix(e.Name(), ".conf") {
					r.Paths = append(r.Paths, filepath.Join(d, e.Name()))
				}
			}
		}
	}
	if len(unreadable) > 0 {
		return agent.DropInReport{Unreadable: strings.Join(unreadable, "; ")}
	}
	return r
}

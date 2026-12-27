package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type Launchd struct {
	// Poll is how often a stop checks whether the daemon is gone.
	Poll time.Duration
	// StopWait bounds that wait; zero is StopTimeoutSeconds (the plist's
	// ExitTimeOut) and a margin.
	StopWait time.Duration
}

func target(label string) string { return "system/" + label }

func (Launchd) Present(root string) error {
	if fi, err := os.Stat(filepath.Join(root, filepath.Dir(PlistPath))); err != nil || !fi.IsDir() {
		return errors.New("no /Library/LaunchDaemons: this isn't macOS's launchd")
	}
	return nil
}

func (Launchd) DefinitionPath() string { return PlistPath }

func (Launchd) files(d Definition) []file {
	return []file{{PlistPath, LaunchdPlist(d)}, {startPlistPath, launchdStartPlist(d)}}
}

func (l Launchd) Render(d Definition) []byte { return render(l.files(d)) }

func (Launchd) Installed(root string) ([]byte, error) {
	return installed(root, PlistPath, startPlistPath)
}

func (l Launchd) Define(_ context.Context, _ Runner, root string, d Definition) error {
	return define(root, l.files(d))
}

// Start enables a job only if someone disabled it: a fresh install leaves
// no override. The bootstrap starts the daemon (RunAtLoad).
func (l Launchd) Start(ctx context.Context, run Runner) error {
	if err := l.Stop(ctx, run); err != nil {
		return err
	}
	out, err := run(ctx, "launchctl", "print-disabled", "system")
	if err != nil {
		return err
	}
	for _, label := range []string{Label, startLabel} {
		if disabled(out, label) {
			if _, err := run(ctx, "launchctl", "enable", target(label)); err != nil {
				return err
			}
		}
	}
	if err := l.bootstrap(ctx, run, Label, PlistPath); err != nil {
		return err
	}
	return l.bootstrap(ctx, run, startLabel, startPlistPath)
}

func (l Launchd) bootstrap(ctx context.Context, run Runner, label, plist string) error {
	// launchd may refuse a bootstrap just after the job it replaces is
	// gone ("Bootstrap failed: 5: Input/output error"), and may say so of
	// a bootstrap that loaded the job all the same.
	for try := 0; ; try++ {
		out, err := run(ctx, "launchctl", "bootstrap", "system", plist)
		if err == nil || !inputOutputError(out, err) {
			return err
		}
		there, perr := present(ctx, run, label)
		if perr != nil {
			return errors.Join(err, perr)
		}
		if there {
			return nil
		}
		if try == bootstrapTries-1 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(l.Poll):
		}
	}
}

const bootstrapTries = 5

func inputOutputError(out string, err error) bool {
	var x *exec.ExitError
	if errors.As(err, &x) && x.ExitCode() == 5 {
		return true
	}
	return strings.Contains(out+" "+err.Error(), "Input/output error")
}

// disabled reads "=> disabled", or "=> true" on older macOS.
func disabled(out, label string) bool {
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=>")
		if ok && strings.TrimSpace(k) == `"`+label+`"` {
			v = strings.TrimSpace(v)
			return v == "disabled" || v == "true"
		}
	}
	return false
}

// StartInstalled starts the daemon unless it runs.
func (Launchd) StartInstalled(ctx context.Context, run Runner) error {
	_, err := run(ctx, "launchctl", "kickstart", target(Label))
	var x *exec.ExitError
	if errors.As(err, &x) && x.ExitCode() == alreadyRunning {
		return nil
	}
	return err
}

// alreadyRunning is macOS's EALREADY.
const alreadyRunning = 37

// Stop closes the group's socket first: nobody starts the service in the middle
// of an install.
func (l Launchd) Stop(ctx context.Context, run Runner) error {
	if err := l.bootout(ctx, run, startLabel); err != nil {
		return err
	}
	return l.bootout(ctx, run, Label)
}

// bootout waits until launchd no longer has the daemon, whatever bootout said: it
// may return before the job is gone, or fail with a slow exit ("Operation now in
// progress") that ends all the same.
func (l Launchd) bootout(ctx context.Context, run Runner, label string) error {
	there, err := present(ctx, run, label)
	if err != nil || !there {
		return err
	}
	_, bootErr := run(ctx, "launchctl", "bootout", target(label))
	wait := l.StopWait
	if wait == 0 {
		wait = (StopTimeoutSeconds + 15) * time.Second
	}
	deadline := time.Now().Add(wait)
	for {
		there, err := present(ctx, run, label)
		if err != nil || !there {
			return err
		}
		if time.Now().After(deadline) {
			if bootErr != nil {
				return fmt.Errorf("launchd still has %s after %v: %w", label, wait, bootErr)
			}
			return fmt.Errorf("launchd still has %s after %v", label, wait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(l.Poll):
		}
	}
}

// State: a daemon launchd doesn't have is bootstrapped at the next boot unless an
// override disables it.
func (Launchd) State(ctx context.Context, run Runner) string {
	loaded := "can't say whether launchd has the daemon"
	if there, err := present(ctx, run, Label); err == nil {
		loaded = "launchd doesn't have the daemon loaded"
		if there {
			loaded = "launchd has the daemon loaded"
		}
	}
	override := "its overrides couldn't be read"
	if out, err := run(ctx, "launchctl", "print-disabled", "system"); err == nil {
		override = "no override disables it"
		if disabled(out, Label) {
			override = "an override disables it"
		}
	}
	return loaded + ", " + override
}

// Remove is Stop: launchd forgets a booted-out daemon until the next boot.
func (l Launchd) Remove(ctx context.Context, run Runner) error { return l.Stop(ctx, run) }

func present(ctx context.Context, run Runner, label string) (bool, error) {
	out, err := run(ctx, "launchctl", "print", target(label))
	switch {
	case err == nil:
		return true, nil
	case noSuchService(out, err):
		return false, nil
	}
	return false, fmt.Errorf("asking launchd for %s: %w", label, err)
}

// noSuchService: 113 is launchctl's exit status for a service it doesn't have.
func noSuchService(out string, err error) bool {
	var x *exec.ExitError
	if errors.As(err, &x) && x.ExitCode() == 113 {
		return true
	}
	return strings.Contains(strings.ToLower(out+" "+err.Error()), "could not find service")
}

func (Launchd) Forget(_ context.Context, _ Runner, root string) error {
	return forget(root, PlistPath, startPlistPath, launchdStartsAt)
}

// EnsureGroup returns the group's gid: a plist can't name the group.
func (Launchd) EnsureGroup(ctx context.Context, run Runner, group string) (string, error) {
	out, err := run(ctx, "dseditgroup", "-o", "read", group)
	if err != nil {
		if _, err := run(ctx, "dseditgroup", "-o", "create", "-r", "thinkpol local API", group); err != nil {
			return "", err
		}
		if out, err = run(ctx, "dseditgroup", "-o", "read", group); err != nil {
			return "", err
		}
	}
	if m := primaryGroupID.FindStringSubmatch(out); m != nil {
		return m[1], nil
	}
	return "", errors.New("no gid in what Directory Services says of it")
}

var primaryGroupID = regexp.MustCompile(`:PrimaryGroupID\s*-\s+(\d+)\s`)

// AddToGroup checks first: a second add may fail.
func (Launchd) AddToGroup(ctx context.Context, run Runner, user, group string) error {
	if _, err := run(ctx, "dseditgroup", "-o", "checkmember", "-m", user, group); err == nil {
		return nil
	}
	_, err := run(ctx, "dseditgroup", "-o", "edit", "-a", user, "-t", "user", group)
	return err
}

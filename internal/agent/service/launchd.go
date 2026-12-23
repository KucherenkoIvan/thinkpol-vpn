package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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

const target = "system/" + Label

func (Launchd) Present(root string) error {
	if fi, err := os.Stat(filepath.Join(root, filepath.Dir(PlistPath))); err != nil || !fi.IsDir() {
		return errors.New("no /Library/LaunchDaemons: this isn't macOS's launchd")
	}
	return nil
}

func (Launchd) DefinitionPath() string { return PlistPath }

func (Launchd) Render(d Definition) []byte { return LaunchdPlist(d) }

func (Launchd) Installed(root string) ([]byte, error) {
	return os.ReadFile(filepath.Join(root, PlistPath))
}

func (Launchd) Define(_ context.Context, _ Runner, root string, d Definition) error {
	return replaceFile(filepath.Join(root, PlistPath), LaunchdPlist(d), 0o644, os.Rename)
}

// Start enables the daemon only if someone disabled it: a fresh install leaves
// no override. The bootstrap starts it (RunAtLoad).
func (l Launchd) Start(ctx context.Context, run Runner) error {
	if err := l.Stop(ctx, run); err != nil {
		return err
	}
	out, err := run(ctx, "launchctl", "print-disabled", "system")
	if err != nil {
		return err
	}
	if disabled(out) {
		if _, err := run(ctx, "launchctl", "enable", target); err != nil {
			return err
		}
	}
	// launchd may refuse a bootstrap just after the job it replaces is
	// gone ("Bootstrap failed: 5: Input/output error"), and may say so of
	// a bootstrap that loaded the job all the same.
	for try := 0; ; try++ {
		out, err := run(ctx, "launchctl", "bootstrap", "system", PlistPath)
		if err == nil || !inputOutputError(out, err) {
			return err
		}
		there, perr := present(ctx, run)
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
func disabled(out string) bool {
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=>")
		if ok && strings.TrimSpace(k) == `"`+Label+`"` {
			v = strings.TrimSpace(v)
			return v == "disabled" || v == "true"
		}
	}
	return false
}

// Stop waits until launchd no longer has the daemon, whatever bootout said: it
// may return before the job is gone, or fail with a slow exit ("Operation now in
// progress") that ends all the same.
func (l Launchd) Stop(ctx context.Context, run Runner) error {
	there, err := present(ctx, run)
	if err != nil || !there {
		return err
	}
	_, bootErr := run(ctx, "launchctl", "bootout", target)
	wait := l.StopWait
	if wait == 0 {
		wait = (StopTimeoutSeconds + 15) * time.Second
	}
	deadline := time.Now().Add(wait)
	for {
		there, err := present(ctx, run)
		if err != nil || !there {
			return err
		}
		if time.Now().After(deadline) {
			if bootErr != nil {
				return fmt.Errorf("launchd still has %s after %v: %w", target, wait, bootErr)
			}
			return fmt.Errorf("launchd still has %s after %v", target, wait)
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
	if there, err := present(ctx, run); err == nil {
		loaded = "launchd doesn't have the daemon loaded"
		if there {
			loaded = "launchd has the daemon loaded"
		}
	}
	override := "its overrides couldn't be read"
	if out, err := run(ctx, "launchctl", "print-disabled", "system"); err == nil {
		override = "no override disables it"
		if disabled(out) {
			override = "an override disables it"
		}
	}
	return loaded + ", " + override
}

// Remove is Stop: launchd forgets a booted-out daemon until the next boot.
func (l Launchd) Remove(ctx context.Context, run Runner) error { return l.Stop(ctx, run) }

func present(ctx context.Context, run Runner) (bool, error) {
	out, err := run(ctx, "launchctl", "print", target)
	switch {
	case err == nil:
		return true, nil
	case noSuchService(out, err):
		return false, nil
	}
	return false, fmt.Errorf("asking launchd for %s: %w", target, err)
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
	return os.Remove(filepath.Join(root, PlistPath))
}

func (Launchd) EnsureGroup(ctx context.Context, run Runner, group string) error {
	if _, err := run(ctx, "dseditgroup", "-o", "read", group); err == nil {
		return nil
	}
	_, err := run(ctx, "dseditgroup", "-o", "create", "-r", "thinkpol local API", group)
	return err
}

// AddToGroup checks first: a second add may fail.
func (Launchd) AddToGroup(ctx context.Context, run Runner, user, group string) error {
	if _, err := run(ctx, "dseditgroup", "-o", "checkmember", "-m", user, group); err == nil {
		return nil
	}
	_, err := run(ctx, "dseditgroup", "-o", "edit", "-a", user, "-t", "user", group)
	return err
}

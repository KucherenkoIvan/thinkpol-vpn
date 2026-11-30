package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
)

const (
	// PreviousPath is the binary an update or a rollback replaced, root's,
	// with the installed binary's mode: `service update -rollback` puts it
	// back.
	PreviousPath = BinaryPath + ".previous"
	// stagedPath is the binary being installed, copied beside the
	// installed one so that what was checked is what runs, root's;
	// keptPath is the installed binary while an update runs, which becomes
	// PreviousPath once the update holds, or goes back on.
	stagedPath = "/usr/local/bin/.thinkpol.update"
	keptPath   = "/usr/local/bin/.thinkpol.kept"
	// UpdateWait is how long an update waits for the agent to be back
	// as it was. An agent under the service answers its local API about a
	// second after the start, a device is connected a few seconds after
	// (its data plane is local: no handshake is waited on), a server's
	// workers are ready within seconds; a start that fails is retried
	// every RestartAfterSeconds: a minute is about ten such starts.
	UpdateWait = time.Minute
	// UpdateSettle is how long the agent must stay back before the update
	// holds: one that crashes right after it is up isn't taken.
	UpdateSettle = 3 * time.Second
	// versionTimeout bounds `<binary> version`; installTimeout `<binary>
	// service install`, whose stop alone may take StopTimeoutSeconds.
	versionTimeout = 10 * time.Second
	installTimeout = 5 * time.Minute
	// agentReadTimeout bounds one read of the agent's state.
	agentReadTimeout = 5 * time.Second
)

var (
	// ErrSameBinary: the binary to install is the installed one.
	ErrSameBinary = errors.New("it is the installed binary")
	// ErrNoPrevious: no binary to roll back to.
	ErrNoPrevious = errors.New("there is no previous binary to roll back to (" + PreviousPath + "): only an update keeps one")
)

// AgentState is what an update compares of the running agent, before
// and after: as the local API reports it.
type AgentState struct {
	// Version is the agent's `thinkpol version`; "" from an agent that
	// doesn't report it (older than service update).
	Version    string
	Mode       agent.Mode
	Connection agent.Connection
	// ReadySpaces are the spaces whose worker is ready (a server's).
	ReadySpaces []string
}

// Updater replaces the service's binary with another and back.
type Updater struct {
	// Root is where the host's paths are: "/" (a test's: a temporary
	// directory).
	Root string
	// System is the host's service manager, for its definition's path.
	System System
	// Binary runs a thinkpol binary (by its full path) with args, as root,
	// and returns what it printed; a non-zero exit is an error that
	// carries it.
	Binary func(ctx context.Context, path string, args ...string) (string, error)
	// Agent reads the running agent's state through the local API.
	Agent func(ctx context.Context) (AgentState, error)
	// Platform is this host's GOOS/GOARCH, as `thinkpol version` prints
	// it: what a new binary must be built for when the installed one
	// doesn't say.
	Platform string
	// Wait bounds the wait for the agent (UpdateWait); Settle is how long
	// it must stay back (UpdateSettle); Poll how often it is read.
	Wait, Settle, Poll time.Duration
	// Out hears what was done.
	Out io.Writer
}

func (u Updater) path(p string) string { return filepath.Join(u.Root, p) }

func (u Updater) say(format string, args ...any) {
	if u.Out != nil {
		_, _ = fmt.Fprintf(u.Out, format+"\n", args...)
	}
}

// binaryVersion is what `thinkpol version` printed: "thinkpol <version>
// <go version> <os>/<arch>".
type binaryVersion struct {
	version, platform string
}

// versionOf runs path's `version`.
func (u Updater) versionOf(ctx context.Context, path string) (binaryVersion, error) {
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	out, err := u.Binary(ctx, path, "version")
	if err != nil {
		return binaryVersion{}, err
	}
	line, _, _ := strings.Cut(out, "\n")
	f := strings.Fields(line)
	if len(f) != 4 || f[0] != "thinkpol" || !strings.Contains(f[3], "/") {
		return binaryVersion{}, fmt.Errorf("its version isn't thinkpol's: %q", line)
	}
	return binaryVersion{version: f[1], platform: f[3]}, nil
}

// Update installs the binary at candidate as the service's, keeping the
// installed one at PreviousPath, and waits until the agent is back as it
// was; if it isn't, it puts the installed one back. It refuses, changing
// nothing, without a service, a candidate that doesn't run `version` or
// is built for another platform than the installed binary (this host's,
// when that one doesn't say), and the installed binary itself unless
// force.
func (u Updater) Update(ctx context.Context, candidate string, force bool) error {
	if err := u.checkInstalled(); err != nil {
		return err
	}
	if err := stage(candidate, u.path(stagedPath)); err != nil {
		return fmt.Errorf("copying the new binary beside the installed one: %w", err)
	}
	defer u.remove(stagedPath)
	next, err := u.versionOf(ctx, u.path(stagedPath))
	if err != nil {
		return fmt.Errorf("the new binary doesn't run here: %w", err)
	}
	installed, ierr := u.versionOf(ctx, u.path(BinaryPath))
	want := u.Platform
	if ierr == nil {
		want = installed.platform
	}
	if next.platform != want {
		return fmt.Errorf("the new binary is built for %s, the service runs %s", next.platform, want)
	}
	same, err := sameContents(u.path(stagedPath), u.path(BinaryPath))
	if err != nil {
		return err
	}
	if same && !force {
		return fmt.Errorf("%w (%s): nothing to update; -force installs it again", ErrSameBinary, next.version)
	}
	return u.replace(ctx, "update", installed, ierr, next, same)
}

// Rollback installs PreviousPath as the service's binary, as Update does
// (the installed one becomes the previous, so a second rollback undoes
// the first).
func (u Updater) Rollback(ctx context.Context) error {
	if err := u.checkInstalled(); err != nil {
		return err
	}
	if _, err := os.Lstat(u.path(PreviousPath)); errors.Is(err, os.ErrNotExist) {
		return ErrNoPrevious
	}
	if err := stage(u.path(PreviousPath), u.path(stagedPath)); err != nil {
		return fmt.Errorf("copying the previous binary: %w", err)
	}
	defer u.remove(stagedPath)
	prev, err := u.versionOf(ctx, u.path(stagedPath))
	if err != nil {
		return fmt.Errorf("the previous binary (%s) doesn't run here: %w", PreviousPath, err)
	}
	same, err := sameContents(u.path(stagedPath), u.path(BinaryPath))
	if err != nil {
		return err
	}
	if same {
		return fmt.Errorf("the previous binary (%s) %w (%s): nothing to roll back", PreviousPath, ErrSameBinary, prev.version)
	}
	installed, ierr := u.versionOf(ctx, u.path(BinaryPath))
	return u.replace(ctx, "rollback", installed, ierr, prev, false)
}

// replace installs the staged binary (next) over the installed one
// (installed; ierr: why its version wasn't read) and waits for the agent;
// on success the installed one becomes PreviousPath, on failure it is
// installed again, with the same wait, and PreviousPath stays as it was.
func (u Updater) replace(ctx context.Context, what string, installed binaryVersion, ierr error, next binaryVersion, same bool) error {
	before, berr := u.readAgent(ctx)
	if berr != nil {
		u.say("the agent doesn't answer now (%v): the %s waits only for it to answer", berr, what)
	}
	if err := keep(u.path(BinaryPath), u.path(keptPath)); err != nil {
		return fmt.Errorf("keeping the installed binary: %w", err)
	}
	from := installed.version
	if ierr != nil {
		from = "the installed binary (its version: " + ierr.Error() + ")"
	}
	to, note := next.version, ""
	if same {
		note = " (the same binary)"
	} else if ierr == nil && next.version == installed.version {
		note = " (another build)"
	}
	u.say("%s: %s → %s%s", what, from, to, note)
	failed := u.install(ctx, stagedPath)
	if failed == nil {
		failed = u.waitBack(ctx, before, berr, next.version)
	}
	if failed == nil {
		if err := os.Rename(u.path(keptPath), u.path(PreviousPath)); err != nil {
			return fmt.Errorf("the %s holds, but keeping the replaced binary as %s failed: %w", what, PreviousPath, err)
		}
		u.say("%s done: the agent runs %s, back as it was; %s is the replaced binary (thinkpol service update -rollback)", what, to, PreviousPath)
		return nil
	}
	u.say("%s failed: %v; putting %s back", what, failed, from)
	defer u.remove(keptPath)
	// The failures are told, not wrapped: a local API refusal in one
	// (the service down) would decide the exit status, which is the
	// update's failure.
	if err := u.install(ctx, keptPath); err != nil {
		return fmt.Errorf("%s to %s failed: %v; putting the binary it replaced back failed too: %v", what, to, failed, err)
	}
	if err := u.waitBack(ctx, before, berr, installed.version); err != nil {
		return fmt.Errorf("%s to %s failed: %v; the binary it replaced is installed again, but its agent isn't back either: %v", what, to, failed, err)
	}
	return fmt.Errorf("%s to %s failed: %v; rolled back: the binary it replaced runs again, back as it was", what, to, failed)
}

// checkInstalled refuses without an installed service: its definition
// and its binary, a regular file, in a directory no one else can change
// (the staged binary is checked, then run, from there).
func (u Updater) checkInstalled() error {
	if _, err := os.Lstat(u.path(u.System.DefinitionPath())); errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w (no %s): thinkpol service install installs it", ErrNotInstalled, u.System.DefinitionPath())
	}
	fi, err := os.Lstat(u.path(BinaryPath))
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w (no %s): thinkpol service install installs it", ErrNotInstalled, BinaryPath)
	}
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s isn't a regular file: thinkpol service install replaces it with one", BinaryPath)
	}
	if err := checkTrusted(filepath.Dir(u.path(BinaryPath))); err != nil {
		return fmt.Errorf("the service's binary is in a directory others can change: %w", err)
	}
	return nil
}

// install runs the binary at p's `service install`, which copies itself
// over BinaryPath, writes its own definition and restarts the agent. No
// one is added to the group: the child gets no SUDO_USER.
func (u Updater) install(ctx context.Context, p string) error {
	ctx, cancel := context.WithTimeout(ctx, installTimeout)
	defer cancel()
	out, err := u.Binary(ctx, u.path(p), "service", "install")
	if s := strings.TrimSpace(out); s != "" && err == nil {
		u.say("  %s", strings.ReplaceAll(s, "\n", "\n  "))
	}
	if err != nil {
		return fmt.Errorf("installing it failed: %w", err)
	}
	return nil
}

// readAgent reads the agent's state, bounded.
func (u Updater) readAgent(ctx context.Context) (AgentState, error) {
	ctx, cancel := context.WithTimeout(ctx, agentReadTimeout)
	defer cancel()
	return u.Agent(ctx)
}

// waitBack waits, up to Wait, until the agent answers back as it was
// (before; berr: it wasn't read, so answering is enough) running version,
// and stays so for Settle.
func (u Updater) waitBack(ctx context.Context, before AgentState, berr error, version string) error {
	deadline := time.Now().Add(u.Wait)
	var backSince time.Time
	for {
		st, err := u.readAgent(ctx)
		if err == nil {
			err = back(before, berr == nil, st, version)
		} else {
			err = fmt.Errorf("its local API doesn't answer: %w", err)
		}
		now := time.Now()
		switch {
		case err != nil:
			backSince = time.Time{}
		case backSince.IsZero():
			backSince = now
		}
		if err == nil && now.Sub(backSince) >= u.Settle {
			return nil
		}
		if now.After(deadline) {
			if err == nil {
				err = errors.New("it hadn't stayed so for " + u.Settle.String())
			}
			return fmt.Errorf("the agent wasn't back as it was within %s: %w", u.Wait, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(u.Poll):
		}
	}
}

// back says why the agent (now) isn't back as it was (before, if known),
// running version, nil if it is: a device as connected or disconnected as
// it was (one meant to be connected but not yet, connecting, may come
// back connected), a server serving if it served, with every space whose
// worker was ready ready again. An agent that doesn't report its version
// is taken for any.
func back(before AgentState, known bool, now AgentState, version string) error {
	if now.Version != "" && version != "" && now.Version != version {
		return fmt.Errorf("the agent answering runs %s, not %s", now.Version, version)
	}
	if !known {
		return nil
	}
	if now.Mode != before.Mode {
		return fmt.Errorf("it runs as a %s, it was a %s", now.Mode, before.Mode)
	}
	ok := now.Connection == before.Connection ||
		before.Connection == agent.Connecting && (now.Connection == agent.Connected || now.Connection == agent.Serving)
	if !ok {
		return fmt.Errorf("it is %s, it was %s", now.Connection, before.Connection)
	}
	for _, s := range before.ReadySpaces {
		if !slices.Contains(now.ReadySpaces, s) {
			return fmt.Errorf("space %s's worker isn't ready, it was", s)
		}
	}
	return nil
}

// stage copies src to dst, replacing it, 0755: a file of this process's
// user (root's) that no one else can change while it is checked and run.
func stage(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return replaceFile(dst, data, 0o755)
}

// keep copies the installed binary to dst with its mode.
func keep(src, dst string) error {
	fi, err := os.Stat(src)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return replaceFile(dst, data, fi.Mode().Perm())
}

func sameContents(a, b string) (bool, error) {
	da, err := os.ReadFile(a)
	if err != nil {
		return false, err
	}
	db, err := os.ReadFile(b)
	if err != nil {
		return false, err
	}
	return bytes.Equal(da, db), nil
}

func (u Updater) remove(p string) {
	if err := os.Remove(u.path(p)); err != nil && !errors.Is(err, os.ErrNotExist) {
		u.say("warning: %s stays: %v", p, err)
	}
}

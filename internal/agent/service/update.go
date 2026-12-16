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
	// PreviousPath is the binary an update or a rollback replaced:
	// `service update -rollback` puts it back.
	PreviousPath = BinaryPath + ".previous"
	// UpdateWait is how long an update waits for the agent to be back
	// as it was. An agent under the service answers its local API about a
	// second after the start, a device is connected a few seconds after
	// (its data plane is local: no handshake is waited on), a server's
	// workers are ready within seconds; a start that fails is retried
	// every RestartAfterSeconds: a minute is about ten such starts.
	UpdateWait = time.Minute
	// versionTimeout bounds `<binary> version`; installTimeout `<binary>
	// service install`, whose stop alone may take StopTimeoutSeconds.
	versionTimeout = 10 * time.Second
	installTimeout = 5 * time.Minute
	// agentReadTimeout bounds one read of the agent's state.
	agentReadTimeout = 5 * time.Second
)

// The update's own files, beside BinaryPath in its trusted directory,
// root's: journalPath, 0600, is both the lock two updates take and the
// record of the one in flight; asidePath is where PreviousPath waits
// while one runs; a staged binary is a copy of the one to install, 0700,
// named by os.CreateTemp after stagedPattern.
var (
	binaryDir     = filepath.Dir(BinaryPath)
	journalPath   = filepath.Join(binaryDir, ".thinkpol.update.lock")
	asidePath     = filepath.Join(binaryDir, ".thinkpol.previous.aside")
	stagedPattern = ".thinkpol.staged-*"
)

var (
	errSameBinary = errors.New("it is the installed binary")
	errNoPrevious = errors.New("there is no previous binary to roll back to (" + PreviousPath + "): only an update keeps one")
	// ErrNotBack: an update or a rollback failed and the node isn't back
	// as it was: putting the replaced binary back failed, or its agent
	// didn't come back either. The error says what is installed and where
	// the replaced binary is.
	ErrNotBack = errors.New("the node isn't back as it was")
	// ErrUpdateRunning: another update or rollback holds the lock.
	ErrUpdateRunning = errors.New("another thinkpol service update runs on this host")
)

// AgentState is what an update compares of the running agent, before
// and after: as the local API reports it.
type AgentState struct {
	// Version is the agent's `thinkpol version`; "" from an agent that
	// doesn't report it (older than service update).
	Version    string
	Mode       agent.Mode
	Connection agent.Connection
	// ReadySpaces are the spaces whose worker is ready (a server's);
	// WorkerStarts is how many times its workers were started, all told.
	ReadySpaces  []string
	WorkerStarts uint64
	// Crashed: the run before this one under the service crashed (a
	// device's; agent.Status.LastRunCrashed).
	Crashed bool
}

// Updater replaces the service's binary with another and back.
type Updater struct {
	// Installer is where the host's paths are (Root), its service manager
	// (System) and who hears what was done (Out).
	Installer Installer
	// RunBinary runs a thinkpol binary (by its full path) with args, as
	// root, and returns what it printed; a non-zero exit is an error that
	// carries it. lock is the update's locked journal, which the child
	// inherits: another update stays out until the child ends, even if
	// this one is killed first.
	RunBinary func(ctx context.Context, lock *os.File, path string, args ...string) (string, error)
	// ReadAgent reads the running agent's state through the local API.
	ReadAgent func(ctx context.Context) (AgentState, error)
	// Platform is this host's GOOS/GOARCH, as `thinkpol version` prints
	// it: what a new binary must be built for when the installed one
	// doesn't say.
	Platform string
	// Wait bounds the wait for the agent (UpdateWait); Settle is how long
	// it must stay back (updateSettle); Poll how often it is read.
	Wait, Settle, Poll time.Duration
	// step, when set (tests), is called after each step that changes the
	// disk, with its name: a test stops the update there as a crash would.
	step func(name string)
	// lock is the run's journal file once begin has locked it.
	lock *os.File
}

type op string

const (
	opUpdate   op = "update"
	opRollback op = "rollback"
)

func (u Updater) path(p string) string           { return u.Installer.path(p) }
func (u Updater) say(format string, args ...any) { u.Installer.say(format, args...) }
func (u Updater) exists(p string) bool           { _, err := os.Lstat(u.path(p)); return err == nil }
func (u Updater) same(a, b string) (bool, error) { return sameContents(u.path(a), u.path(b)) }
func (u Updater) syncDir() error                 { return syncDir(u.path(binaryDir)) }
func (u Updater) stepped(name string) {
	if u.step != nil {
		u.step(name)
	}
}

// binaryVersion is what `thinkpol version` printed: "thinkpol <version>
// <go version> <os>/<arch>", or why it couldn't be read.
type binaryVersion struct {
	version, platform string
	err               error
}

// String is the version, or, when it couldn't be read, what the binary
// is and why.
func (v binaryVersion) String() string {
	if v.err != nil {
		return "the installed binary (its version: " + v.err.Error() + ")"
	}
	return v.version
}

// versionOf runs path's `version`.
func (u Updater) versionOf(ctx context.Context, path string) binaryVersion {
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	out, err := u.RunBinary(ctx, u.lock, u.path(path), "version")
	if err != nil {
		return binaryVersion{err: err}
	}
	line, _, _ := strings.Cut(out, "\n")
	f := strings.Fields(line)
	if len(f) != 4 || f[0] != "thinkpol" || !strings.Contains(f[3], "/") {
		return binaryVersion{err: fmt.Errorf("its version isn't thinkpol's: %q", line)}
	}
	return binaryVersion{version: f[1], platform: f[3]}
}

// Update installs the binary at candidate as the service's, keeping the
// installed one at PreviousPath, and waits until the agent is back as it
// was; if it isn't, it puts the installed one back. It refuses, changing
// nothing, without a service, while another update runs, after an update
// that was interrupted with its binary installed (a rollback settles
// that), a candidate that doesn't run `version` or is built for another
// platform than the installed binary (this host's, when that one doesn't
// say), and the installed binary itself unless force.
func (u Updater) Update(ctx context.Context, candidate string, force bool) error {
	j, err := u.begin(opUpdate)
	if err != nil {
		return err
	}
	defer j.close()
	u.lock = j.f
	staged, err := u.stage(candidate)
	if err != nil {
		return fmt.Errorf("copying the new binary beside the installed one: %w", err)
	}
	defer u.remove(staged)
	next := u.versionOf(ctx, staged)
	if next.err != nil {
		return fmt.Errorf("the new binary doesn't run here: %w", next.err)
	}
	installed := u.versionOf(ctx, BinaryPath)
	want := u.Platform
	if installed.err == nil {
		want = installed.platform
	}
	if next.platform != want {
		return fmt.Errorf("the new binary is built for %s, the service runs %s", next.platform, want)
	}
	same, err := u.same(staged, BinaryPath)
	if err != nil {
		return err
	}
	if same && !force {
		return fmt.Errorf("%w (%s): nothing to update; -force installs it again", errSameBinary, next.version)
	}
	return u.replace(ctx, j, opUpdate, installed, next, staged)
}

// Rollback installs PreviousPath as the service's binary, as Update does
// (the installed one becomes the previous, so a second rollback undoes
// the first). After an interrupted update or rollback that left its
// binary installed, it puts back the binary that one replaced.
func (u Updater) Rollback(ctx context.Context) error {
	j, err := u.begin(opRollback)
	if err != nil {
		return err
	}
	defer j.close()
	u.lock = j.f
	fi, err := os.Lstat(u.path(PreviousPath))
	if errors.Is(err, os.ErrNotExist) {
		return errNoPrevious
	}
	if err != nil {
		return err
	}
	if !ownedSafely(fi) {
		return fmt.Errorf("the previous binary (%s) isn't a regular file only root can change: not running it", PreviousPath)
	}
	prev := u.versionOf(ctx, PreviousPath)
	if prev.err != nil {
		return fmt.Errorf("the previous binary (%s) doesn't run here: %w", PreviousPath, prev.err)
	}
	same, err := u.same(PreviousPath, BinaryPath)
	if err != nil {
		return err
	}
	if same {
		return fmt.Errorf("the previous binary (%s) %w (%s): nothing to roll back", PreviousPath, errSameBinary, prev.version)
	}
	return u.replace(ctx, j, opRollback, u.versionOf(ctx, BinaryPath), prev, PreviousPath)
}

// begin checks the service is installed, takes the lock and settles what
// an interrupted update or rollback left (recoverFrom).
func (u Updater) begin(o op) (*journal, error) {
	if err := u.checkInstalled(); err != nil {
		return nil, err
	}
	j, err := openJournal(u.path(journalPath))
	if err != nil {
		return nil, err
	}
	if err := u.recoverFrom(j, o); err != nil {
		j.close()
		return nil, err
	}
	return j, nil
}

// replace installs from (the staged candidate, or PreviousPath for a
// rollback) over the installed binary and waits for the agent. The
// replaced binary is made durable before anything is installed: the
// journal records the run, PreviousPath moves aside (asidePath) and the
// installed binary is linked in its place, so from then on the replaced
// bytes are PreviousPath, whatever happens to the process. Once the
// agent is back, the aside copy is dropped; if it isn't, putBack runs.
// The candidate's install runs to its end even when ctx is cancelled:
// killed midway, it would leave the service stopped. A forced update of
// the installed binary itself leaves PreviousPath alone.
func (u Updater) replace(ctx context.Context, j *journal, o op, installed, next binaryVersion, from string) error {
	same, err := u.same(from, BinaryPath)
	if err != nil {
		return err
	}
	before, berr := u.readAgent(ctx)
	if berr != nil {
		u.say("the agent doesn't answer now (%v): the %s waits only for it to answer", berr, o)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%s interrupted before it changed anything: %w", o, err)
	}
	note := ""
	switch {
	case same:
		note = " (the same binary)"
	case installed.err == nil && next.version == installed.version:
		note = " (another build)"
	}
	u.say("%s: %s → %s%s", o, installed, next.version, note)
	if same {
		return u.reinstall(ctx, o, before, berr, next, from)
	}
	hadPrevious := u.exists(PreviousPath)
	if err := u.keepReplaced(j, o, hadPrevious); err != nil {
		return err
	}
	if from == PreviousPath {
		from = asidePath
	}
	failed := u.install(context.WithoutCancel(ctx), from)
	u.stepped("installed")
	if failed == nil {
		failed = u.waitBack(ctx, before, berr, next.version, true)
	}
	if failed != nil {
		return u.putBack(ctx, j, o, before, berr, installed, next, failed)
	}
	u.drop(j, o, hadPrevious)
	u.say("%s done: the agent runs %s, back as it was; %s is the replaced binary (thinkpol service update -rollback)", o, next.version, PreviousPath)
	return nil
}

// drop ends a run that held: the record marked held (the next run then
// clears it rather than take it for one that never saw its agent back),
// the aside copy removed, the record cleared. What fails here is told, not
// returned: the update holds all the same, and the next run finishes it.
func (u Updater) drop(j *journal, o op, hadPrevious bool) {
	if err := j.write(entry{op: o, hadPrevious: hadPrevious, held: true}); err != nil {
		u.say("warning: the %s holds, but recording so in %s failed: %v", o, journalPath, err)
	}
	u.stepped("held")
	if err := u.removeAndSync(asidePath); err != nil {
		u.say("warning: the %s holds, but %v: %s and the record in %s stay (the next update or rollback removes them)", o, err, asidePath, journalPath)
		return
	}
	u.stepped("dropped")
	if err := j.write(entry{}); err != nil {
		u.say("warning: the %s holds, but clearing its record in %s failed: %v (the next update or rollback clears it)", o, journalPath, err)
	}
}

// keepReplaced records the run, then moves PreviousPath aside and links
// the installed binary in its place.
func (u Updater) keepReplaced(j *journal, o op, hadPrevious bool) error {
	// The directory is synced too: a journal made by this run must be on
	// disk before the renames it records are.
	if err := errors.Join(j.write(entry{op: o, hadPrevious: hadPrevious}), u.syncDir()); err != nil {
		return fmt.Errorf("recording the %s in %s: %w", o, journalPath, err)
	}
	u.stepped("journal")
	if hadPrevious {
		if err := os.Rename(u.path(PreviousPath), u.path(asidePath)); err != nil {
			return u.undoKeep(j, fmt.Errorf("moving %s aside: %w", PreviousPath, err))
		}
		u.stepped("aside")
	}
	if err := os.Link(u.path(BinaryPath), u.path(PreviousPath)); err != nil {
		return u.undoKeep(j, fmt.Errorf("keeping the installed binary as %s: %w", PreviousPath, err))
	}
	if err := u.syncDir(); err != nil {
		return u.undoKeep(j, err)
	}
	u.stepped("linked")
	return nil
}

// undoKeep puts back what keepReplaced did before it failed with err,
// nothing installed yet.
func (u Updater) undoKeep(j *journal, err error) error {
	if rerr := u.restorePrevious(j); rerr != nil {
		return fmt.Errorf("%w; putting %s back failed too: %v (the next update or rollback does)", err, PreviousPath, rerr)
	}
	return err
}

// reinstall is a forced update of the installed binary itself: nothing
// to keep, so nothing to put back if it fails. After an install that failed
// the agent may still run (refused before the stop): it is waited on as it
// runs, as putBack does.
func (u Updater) reinstall(ctx context.Context, o op, before AgentState, berr error, next binaryVersion, from string) error {
	failed := u.install(context.WithoutCancel(ctx), from)
	if failed == nil {
		failed = u.waitBack(ctx, before, berr, next.version, true)
	} else if u.waitBack(context.WithoutCancel(ctx), before, berr, next.version, false) == nil {
		return fmt.Errorf("%s of the installed binary itself failed: %v; its agent runs as it did", o, failed)
	}
	if failed != nil {
		return fmt.Errorf("%w: %s of the installed binary itself failed: %v; there is nothing to put back (%s stays as it was)", ErrNotBack, o, failed, PreviousPath)
	}
	u.say("%s done: the agent runs %s, back as it was", o, next.version)
	return nil
}

// putBack puts the replaced binary (PreviousPath, linked there by
// keepReplaced) back after the run failed. It is not cancelled with ctx:
// a Ctrl-C during the wait is what sends an update here. A candidate whose
// install refused before it replaced the installed binary changed nothing
// worth undoing: the agent is waited on as it runs, and installed again
// only if it isn't back. Once the installed binary is the replaced one
// again, PreviousPath is put back as it was; until then the replaced
// binary stays PreviousPath and the run's record stays for the next one.
// The failures are told, not wrapped: a local API refusal in one (the
// service down) would decide the exit status, which is ErrNotBack's or 1.
func (u Updater) putBack(ctx context.Context, j *journal, o op, before AgentState, berr error, installed, next binaryVersion, failed error) error {
	if ctx.Err() != nil {
		failed = fmt.Errorf("interrupted (%v)", failed)
	}
	ctx = context.WithoutCancel(ctx)
	u.say("%s failed: %v; putting %s back", o, failed, installed)
	replaced := !u.sameFile(BinaryPath, PreviousPath)
	var err error
	if replaced {
		err = u.install(ctx, PreviousPath)
		u.stepped("put back")
	}
	if err == nil {
		err = u.waitBack(ctx, before, berr, installed.version, replaced)
	}
	if err != nil && !replaced {
		u.say("its agent isn't back as it was (%v): installing it again", err)
		if err = u.install(ctx, PreviousPath); err == nil {
			err = u.waitBack(ctx, before, berr, installed.version, true)
		}
	}
	holds, serr := u.same(BinaryPath, PreviousPath)
	if serr != nil || !holds {
		why := "it isn't"
		if serr != nil {
			why = serr.Error()
		}
		return fmt.Errorf("%w: %s to %s failed: %v; putting the binary it replaced back failed too: %v (%s); that binary is %s: thinkpol service update -rollback puts it back", ErrNotBack, o, next.version, failed, err, why, PreviousPath)
	}
	if rerr := u.restorePrevious(j); rerr != nil {
		u.say("warning: the replaced binary is installed again, but putting the previous one back as %s failed: %v (the next update or rollback does)", PreviousPath, rerr)
	}
	switch {
	case err != nil:
		return fmt.Errorf("%w: %s to %s failed: %v; the binary it replaced is installed again, but its agent isn't back either: %v", ErrNotBack, o, next.version, failed, err)
	case !replaced:
		return fmt.Errorf("%s to %s failed: %v; the installed binary was never replaced, and its agent is back as it was", o, next.version, failed)
	}
	return fmt.Errorf("%s to %s failed: %v; rolled back: the binary it replaced runs again, back as it was", o, next.version, failed)
}

// restorePrevious undoes keepReplaced once the installed binary is the
// replaced one: the aside copy back as PreviousPath, or, with none, the
// link removed; then the record cleared.
func (u Updater) restorePrevious(j *journal) error {
	var err error
	if u.exists(asidePath) {
		err = os.Rename(u.path(asidePath), u.path(PreviousPath))
	} else if u.exists(PreviousPath) {
		err = os.Remove(u.path(PreviousPath))
	}
	if err = errors.Join(err, u.syncDir()); err != nil {
		return err
	}
	u.stepped("restored")
	return j.write(entry{})
}

// recoverFrom settles what an update or rollback that didn't finish (the
// process killed, the power gone) left, by its record and the disk:
//
//   - it had held (its record says so): the aside copy is removed and the
//     record cleared;
//   - nothing moved yet, or it had put the older previous back (the aside
//     copy gone): its record is cleared;
//   - the installed binary is still the one it replaced (or is it again):
//     PreviousPath is put back as it was;
//   - it installed its binary but never saw the agent back: an update
//     refuses, naming both binaries; a rollback drops the aside copy and
//     goes on, putting back the replaced binary.
//
// Staged copies a killed run left are removed.
func (u Updater) recoverFrom(j *journal, o op) error {
	if left, err := filepath.Glob(filepath.Join(u.path(binaryDir), stagedPattern)); err == nil {
		for _, p := range left {
			_ = os.Remove(p)
		}
	}
	e, err := j.read()
	if err != nil {
		return err
	}
	if e.op == "" {
		return nil
	}
	if e.held {
		if err := u.removeAndSync(asidePath); err != nil {
			return err
		}
		return j.write(entry{})
	}
	if e.hadPrevious && !u.exists(asidePath) {
		return j.write(entry{})
	}
	held := !u.exists(PreviousPath)
	if !held {
		if held, err = u.same(BinaryPath, PreviousPath); err != nil {
			return err
		}
	}
	if held {
		u.say("an interrupted %s hadn't replaced the installed binary: %s is as it was before it", e.op, PreviousPath)
		return u.restorePrevious(j)
	}
	if o == opUpdate {
		return fmt.Errorf("an interrupted %s left the binary it installed in %s without seeing its agent back as it was; %s is the binary it replaced: thinkpol service update -rollback puts that back (and a second -rollback keeps this one)", e.op, BinaryPath, PreviousPath)
	}
	u.say("an interrupted %s left the binary it installed in %s: putting back the one it replaced, %s", e.op, BinaryPath, PreviousPath)
	if err := u.removeAndSync(asidePath); err != nil {
		return err
	}
	return j.write(entry{})
}

// checkInstalled refuses without an installed service: its definition,
// and its binary, a regular file only root can change, in a directory no
// one else can change (the staged binary is checked, then run, from
// there).
func (u Updater) checkInstalled() error {
	in := u.Installer
	if err := in.installed(); errors.Is(err, ErrNotInstalled) {
		return fmt.Errorf("%w (no %s): thinkpol service install installs it", ErrNotInstalled, in.System.DefinitionPath())
	} else if err != nil && !errors.Is(err, ErrDefinitionChanged) {
		return err
	}
	fi, err := os.Lstat(u.path(BinaryPath))
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w (no %s): thinkpol service install installs it", ErrNotInstalled, BinaryPath)
	}
	if err != nil {
		return err
	}
	if !ownedSafely(fi) {
		return fmt.Errorf("%s isn't a regular file only root can change: thinkpol service install replaces it with one", BinaryPath)
	}
	return in.checkBinaryDir()
}

// install runs the binary at p's `service install`, which copies itself
// over BinaryPath, writes its own definition and restarts the agent. No
// one is added to the group: the child gets no SUDO_USER.
func (u Updater) install(ctx context.Context, p string) error {
	ctx, cancel := context.WithTimeout(ctx, installTimeout)
	defer cancel()
	out, err := u.RunBinary(ctx, u.lock, u.path(p), "service", "install")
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
	return u.ReadAgent(ctx)
}

// waitBack waits, up to Wait, until the agent answers back as it was
// (before; berr: it wasn't read, so answering is enough) running version,
// and stays so for Settle, its workers not restarted meanwhile. installed:
// the binary was installed for this wait, which empties the crash trace,
// so a crashed last run is this binary's.
func (u Updater) waitBack(ctx context.Context, before AgentState, berr error, version string, installed bool) error {
	deadline := time.Now().Add(u.Wait)
	var backSince time.Time
	var starts uint64
	for {
		st, err := u.readAgent(ctx)
		if err == nil {
			err = notBackReason(before, berr == nil, st, version, installed)
		} else {
			err = fmt.Errorf("its local API doesn't answer: %w", err)
		}
		now := time.Now()
		switch {
		case err != nil:
			backSince = time.Time{}
		case backSince.IsZero() || st.WorkerStarts != starts:
			backSince, starts = now, st.WorkerStarts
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

// notBackReason says why the agent (now) isn't back as it was (before, if
// known), running version, nil if it is: a device as connected or
// disconnected as it was (one meant to be connected but not yet,
// connecting, may come back connected), a server serving if it served,
// with every space whose worker was ready ready again, and no crash since
// the binary was installed (installed), or since before. An agent that
// doesn't report its version is taken for any.
func notBackReason(before AgentState, known bool, now AgentState, version string, installed bool) error {
	if now.Version != "" && version != "" && now.Version != version {
		return fmt.Errorf("the agent answering runs %s, not %s", now.Version, version)
	}
	if now.Crashed && (installed || !before.Crashed) {
		return errors.New("its agent crashed since it was started")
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

// stage copies src, a regular file (not a FIFO, a device or a symlink),
// to a new file beside BinaryPath, root's 0700, so that what is checked
// is what runs and no one else can change it meanwhile, and returns its
// path under Root's paths.
func (u Updater) stage(src string) (string, error) {
	f, err := openRegular(src)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(f)
	if err != nil {
		return "", err
	}
	dst, err := os.CreateTemp(u.path(binaryDir), stagedPattern)
	if err != nil {
		return "", err
	}
	err = errors.Join(func() error { _, err := dst.Write(data); return err }(), dst.Chmod(0o700), dst.Sync())
	if err = errors.Join(err, dst.Close()); err != nil {
		_ = os.Remove(dst.Name())
		return "", err
	}
	return filepath.Join(binaryDir, filepath.Base(dst.Name())), nil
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

// sameFile says whether a and b are one file (a link of the other).
func (u Updater) sameFile(a, b string) bool {
	fa, err := os.Lstat(u.path(a))
	if err != nil {
		return false
	}
	fb, err := os.Lstat(u.path(b))
	return err == nil && os.SameFile(fa, fb)
}

func (u Updater) removeAndSync(p string) error {
	if err := os.Remove(u.path(p)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("removing %s: %w", p, err)
	}
	return u.syncDir()
}

func (u Updater) remove(p string) {
	if err := os.Remove(u.path(p)); err != nil && !errors.Is(err, os.ErrNotExist) {
		u.say("warning: %s stays: %v", p, err)
	}
}

// entry is the journal's record of the update or rollback in flight: its
// op ("" for none), whether PreviousPath existed when it began, and
// whether its agent was seen back (held).
type entry struct {
	op          op
	hadPrevious bool
	held        bool
}

func (e entry) String() string {
	if e.op == "" {
		return ""
	}
	prev := "none"
	if e.hadPrevious {
		prev = "previous"
	}
	if e.held {
		prev += " held"
	}
	return string(e.op) + " " + prev + "\n"
}

func parseEntry(data []byte) (entry, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return entry{}, nil
	}
	f := strings.Fields(string(data))
	if (len(f) == 2 || len(f) == 3 && f[2] == "held") && (f[0] == string(opUpdate) || f[0] == string(opRollback)) && (f[1] == "previous" || f[1] == "none") {
		return entry{op: op(f[0]), hadPrevious: f[1] == "previous", held: len(f) == 3}, nil
	}
	return entry{}, fmt.Errorf("%s holds %q, not an update's record: move it away once %s and %s are as they should be", journalPath, data, BinaryPath, PreviousPath)
}

// journal is journalPath, open and locked.
type journal struct{ f *os.File }

func (j *journal) read() (entry, error) {
	data, err := io.ReadAll(io.NewSectionReader(j.f, 0, 1<<10))
	if err != nil {
		return entry{}, err
	}
	return parseEntry(data)
}

// write replaces the record with e, durably.
func (j *journal) write(e entry) error {
	if err := j.f.Truncate(0); err != nil {
		return err
	}
	if _, err := j.f.WriteAt([]byte(e.String()), 0); err != nil {
		return err
	}
	return j.f.Sync()
}

// close releases the lock.
func (j *journal) close() { _ = j.f.Close() }

package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/crashtrace"
)

// Runner runs one of the host's tools, looked up by name; a non-zero exit is
// an error that carries the output.
type Runner func(ctx context.Context, tool string, args ...string) (string, error)

// System is a service manager. Its methods change the host only through run.
type System interface {
	Present(root string) error
	// DefinitionPath is where the definition is, for messages.
	DefinitionPath() string
	Render(d Definition) []byte
	// Installed is the definition the manager has now, in Render's form;
	// fs.ErrNotExist without one.
	Installed(root string) ([]byte, error)
	// Define changes nothing about an agent that runs.
	Define(ctx context.Context, run Runner, root string, d Definition) error
	// Start loads the definition just written and (re)starts the service;
	// an agent it ran before has exited first.
	Start(ctx context.Context, run Runner) error
	// Stop keeps the service enabled (it starts at boot) and returns once
	// its agent has exited.
	Stop(ctx context.Context, run Runner) error
	// Remove is Stop, and the service starts no more. launchd forgets a
	// booted-out daemon only until the next boot: uninstall removes its plist.
	Remove(ctx context.Context, run Runner) error
	// State is a sentence for an error; it says what couldn't be read.
	State(ctx context.Context, run Runner) string
	// Forget removes the definition.
	Forget(ctx context.Context, run Runner, root string) error
	// EnsureGroup returns the group's id where a definition needs it.
	EnsureGroup(ctx context.Context, run Runner, group string) (id string, err error)
	AddToGroup(ctx context.Context, run Runner, user, group string) error
}

type Installer struct {
	Root   string
	System System
	Run    Runner
	// Executable is the running thinkpol, copied to BinaryPath.
	Executable string
	// Prepare writes a missing config.json, checks the node can run before
	// anything is installed, and says whether it runs closed off.
	Prepare func(init *agent.ConfigInit) (closedOff bool, note string, err error)
	// CrashTrace is the crash trace file, as the definition names it. A node
	// that runs closed off keeps none.
	CrashTrace string
	// LockHost fails with agent.ErrAnotherAgent while an agent holds the lock.
	LockHost func() (func(), error)
	// ClearHost undoes what a crashed agent left on the host and says what
	// it undid. Called under the host lock.
	ClearHost func() ([]string, error)
	// RuntimeDirs are where the agent keeps its locks and boot records.
	RuntimeDirs []string
	Out         io.Writer
	// rename and remove, when set (tests), stand in for os's.
	rename func(from, to string) error
	remove func(path string) error
}

type Options struct {
	// User is added to Group, so it may use the local API; "" adds no one.
	User string
	// Config is the config.json to write if the node has none.
	Config *agent.ConfigInit
	// App is the desktop app to install too, if it has a Dir.
	App App
}

var (
	ErrNeedsRoot         = &agent.NeedsRootError{Why: "the service is the host's"}
	ErrNotInstalled      = errors.New("the service is not installed")
	ErrDefinitionChanged = errors.New("the service's definition isn't this version's (edited by hand, or written by another version)")
	// errAgentRuns: an agent holds the host lock where none may run.
	errAgentRuns = errors.New("a thinkpol agent runs outside the service (it holds the host lock): stop it, then run this again")
)

func CheckRoot() error {
	if !agent.IsRoot() {
		return ErrNeedsRoot
	}
	return nil
}

func (in Installer) path(p string) string { return filepath.Join(in.Root, p) }

func (in Installer) say(format string, args ...any) {
	if in.Out != nil {
		_, _ = fmt.Fprintf(in.Out, format+"\n", args...)
	}
}

// Install installs the service, or replaces its binary and definition and
// restarts it. Everything that can fail early runs before the stop, so a
// failure there leaves the installed service running: the binary is renamed
// over, so the old agent runs on from its file, and the manager reads the
// definition only at Start. An installed service's own agent holds the host
// lock, so with one the check for a stray agent waits until after the stop. A
// failure after Prepare leaves the config.json it wrote for the next install.
func (in Installer) Install(ctx context.Context, opts Options) error {
	if err := in.System.Present(in.Root); err != nil {
		return err
	}
	defined := in.defined()
	if !defined {
		if err := in.noAgent(); err != nil {
			return err
		}
	}
	if err := in.binaryDirTrusted(); err != nil {
		return err
	}
	closedOff, note, err := in.Prepare(opts.Config)
	if err != nil {
		return fmt.Errorf("this node can't run yet: %w", err)
	}
	if note != "" {
		in.say("%s", note)
	}
	groupID, err := in.System.EnsureGroup(ctx, in.Run, Group)
	if err != nil {
		return fmt.Errorf("group %s: %w", Group, err)
	}
	def := in.definition(closedOff, groupID)
	if err := in.installed(groupID); err != nil && !errors.Is(err, ErrNotInstalled) {
		in.say("warning: %v; installing anew", err)
	}
	if opts.User != "" {
		if err := in.System.AddToGroup(ctx, in.Run, opts.User, Group); err != nil {
			return fmt.Errorf("adding %s to group %s: %w", opts.User, Group, err)
		}
		in.say("%s is in group %s: the local API is theirs%s", opts.User, Group, onceInGroup)
	}
	var binary []byte
	if opts.App.Dir != "" {
		if binary, err = in.installApp(opts.App); err != nil {
			return fmt.Errorf("the app: %w", err)
		}
	}
	if err := in.installBinary(binary); err != nil {
		return err
	}
	in.addShort()
	if err := in.System.Define(ctx, in.Run, in.Root, def); err != nil {
		return err
	}
	if defined {
		if err := in.System.Stop(ctx, in.Run); err != nil {
			return fmt.Errorf("the new binary and definition are on disk; stopping the installed service failed: %w", err)
		}
		if err := in.noAgent(); err != nil {
			return fmt.Errorf("%s: %w", in.leftAfter(ctx, true), err)
		}
	}
	for _, p := range in.binaryFiles(displacedPattern) {
		_ = in.osRemove(p) // one that still runs is the next install's
	}
	// After the stop: an agent crashing before it would write the file anew.
	if def.CrashTrace == "" {
		in.removeCrashTrace()
	} else if err := crashtrace.Create(in.path(def.CrashTrace)); err != nil {
		return fmt.Errorf("%s; making the crash trace %s failed: %w", in.leftAfter(ctx, defined), def.CrashTrace, err)
	}
	if err := in.System.Start(ctx, in.Run); err != nil {
		return fmt.Errorf("%s; starting it failed: %w", in.leftAfter(ctx, defined), err)
	}
	in.say("installed and started %s", in.System.DefinitionPath())
	return nil
}

// leftAfter says what an install that stops short of a start leaves. The state
// read has a timeout of its own, so a wedged manager doesn't hold back the real
// error.
func (in Installer) leftAfter(ctx context.Context, stoppedOne bool) string {
	what := "the definition is on disk"
	if stoppedOne {
		what = "the installed service was stopped and the new definition is on disk"
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stateWait)
	defer cancel()
	return fmt.Sprintf("%s (%s); %s", what, in.System.DefinitionPath(), in.System.State(sctx, in.Run))
}

const stateWait = 5 * time.Second

func (in Installer) noAgent() error {
	unlock, err := in.LockHost()
	if errors.Is(err, agent.ErrAnotherAgent) {
		return errAgentRuns
	}
	if err != nil {
		return err
	}
	unlock()
	return nil
}

// Uninstall removes the service. The group stays (it may be older than the
// service); so do the node's files.
//
// A failed ClearHost stops it with the definition and binary still on disk, so
// the binary is there to try again; launchd loads such a definition at the next
// boot. force goes on: a record the cleanup can't read fails every try.
func (in Installer) Uninstall(ctx context.Context, force bool) error {
	defined := in.defined()
	if err := in.System.Remove(ctx, in.Run); err != nil && defined {
		return fmt.Errorf("stopping the service: %w", err)
	}
	unlock, err := in.LockHost()
	if errors.Is(err, agent.ErrAnotherAgent) {
		return errAgentRuns
	}
	if err != nil {
		return err
	}
	defer unlock()
	undone, err := in.ClearHost()
	for _, u := range undone {
		in.say("undid what a crashed agent left: %s", u)
	}
	if err != nil {
		if left := in.onDisk(defined); left != "" && !force {
			return fmt.Errorf("undoing what a crashed agent left failed: %w\nthe service is stopped, but %s; run this again once that is fixed, or with -force to remove them anyway and leave this on the host", err, left)
		}
		in.say("warning: left on the host, undo it yourself: %v", err)
	}
	if defined {
		if err := in.System.Forget(ctx, in.Run, in.Root); err != nil {
			return err
		}
		in.say("stopped and removed %s", in.System.DefinitionPath())
	}
	in.removeShort()
	if err := in.removeApp(); err != nil {
		return err
	}
	if err := in.removeBinaries(); err != nil {
		return err
	}
	in.removeCrashTrace()
	for _, dir := range in.RuntimeDirs {
		left, err := clearRuntimeDir(in.path(dir))
		if err != nil {
			return err
		}
		if len(left) > 0 {
			in.say("left in %s, not the agent's locks or boot records: %s", dir, strings.Join(left, ", "))
		}
	}
	in.say("the group %s stays; remove it yourself if nothing else uses it", Group)
	return nil
}

func (in Installer) onDisk(defined bool) string {
	var left []string
	if defined {
		left = append(left, fmt.Sprintf("its definition (%s)", in.System.DefinitionPath()))
	}
	if _, err := os.Lstat(in.path(BinaryPath)); err == nil {
		left = append(left, fmt.Sprintf("its binary (%s)", BinaryPath))
	}
	if len(left) == 0 {
		return ""
	}
	verb := "is"
	if len(left) > 1 {
		verb = "are"
	}
	return fmt.Sprintf("%s %s still on disk", strings.Join(left, " and "), verb)
}

// defined also counts a definition that can't be read.
func (in Installer) defined() bool {
	_, err := in.System.Installed(in.Root)
	return !errors.Is(err, fs.ErrNotExist)
}

func (in Installer) installed(groupID string) error {
	data, err := in.System.Installed(in.Root)
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNotInstalled
	}
	if err != nil {
		return err
	}
	// Either: config.json's isolation may have changed since.
	for _, closedOff := range []bool{false, true} {
		if bytes.Equal(data, in.System.Render(in.definition(closedOff, groupID))) {
			return nil
		}
	}
	return fmt.Errorf("%w: %s; install again", ErrDefinitionChanged, in.System.DefinitionPath())
}

func (in Installer) definition(closedOff bool, groupID string) Definition {
	d := Definition{Binary: BinaryPath, GroupID: groupID}
	if !closedOff {
		d.CrashTrace = in.CrashTrace
	}
	return d
}

func (in Installer) removeCrashTrace() {
	if in.CrashTrace == "" {
		return
	}
	err := os.Remove(in.path(in.CrashTrace))
	switch {
	case err == nil:
		in.say("removed the crash trace %s", in.CrashTrace)
	case !errors.Is(err, fs.ErrNotExist):
		in.say("warning: the crash trace %s stays: %v", in.CrashTrace, err)
	}
}

// binaryDirTrusted makes the binary's directory if it is missing and refuses
// one others can change: whoever could replace the binary would run as root.
func (in Installer) binaryDirTrusted() error {
	if err := makeBinaryDir(filepath.Dir(in.path(BinaryPath))); err != nil {
		return err
	}
	return in.checkBinaryDir()
}

func (in Installer) checkBinaryDir() error {
	if err := checkTrusted(filepath.Dir(in.path(BinaryPath))); err != nil {
		return fmt.Errorf("the service's binary is in a directory others can change: %w", err)
	}
	return nil
}

// installBinary installs data or, without any, the running thinkpol.
func (in Installer) installBinary(data []byte) error {
	dst := in.path(BinaryPath)
	if err := in.binaryDirTrusted(); err != nil {
		return err
	}
	if data != nil {
		return replaceFile(dst, data, 0o755, in.move)
	}
	src, err := os.Stat(in.Executable)
	if err != nil {
		return err
	}
	if cur, err := os.Lstat(dst); err == nil && ownedSafely(dst) && cur.Mode().Perm() == binaryPerm && os.SameFile(src, cur) {
		return own(dst)
	}
	if data, err = os.ReadFile(in.Executable); err != nil {
		return err
	}
	return replaceFile(dst, data, 0o755, in.move)
}

// replaceFile moves a new file over path: readers see the old file or the new one,
// whole.
func replaceFile(path string, data []byte, perm os.FileMode, move func(from, to string) error) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	err = errors.Join(func() error { _, err := f.Write(data); return err }(), f.Chmod(perm), f.Sync())
	if err = errors.Join(err, f.Close()); err == nil {
		err = own(tmp)
	}
	if err == nil {
		err = move(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// runtimeFile matches the agent's, netcfg's and the local API's locks and the
// boot's connect record; .tmp is a record's temporary file.
func runtimeFile(name string) bool {
	name = strings.TrimSuffix(name, ".tmp")
	return strings.HasSuffix(name, ".lock") || name == agent.ConnectRecordFile
}

// clearRuntimeDir removes runtime files and sockets, then every directory left
// empty, dir included. Anything else stays and is returned: a crashed run's
// records name what it left on the host.
func clearRuntimeDir(dir string) ([]string, error) {
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return []string{dir}, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var left []string
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		switch {
		case e.IsDir():
			l, err := clearRuntimeDir(p)
			if err != nil {
				return nil, err
			}
			left = append(left, l...)
		case e.Type().IsRegular() && runtimeFile(e.Name()), e.Type() == fs.ModeSocket:
			if err := os.Remove(p); err != nil {
				return nil, err
			}
		default:
			left = append(left, p)
		}
	}
	if len(left) == 0 {
		if err := os.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	slices.Sort(left)
	return left, nil
}

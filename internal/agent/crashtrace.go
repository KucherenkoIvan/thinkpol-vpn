package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
)

// CrashTraceFile, in the data directory, is where the service of a node that doesn't run closed off sends
// the agent's stderr (PRD S2's one exception; package service, "The
// definitions"). A server's service names none.
const CrashTraceFile = "crash-trace"

// CrashTraceLimit keeps the trace's head, where a panic's message and its
// goroutine are: a fatal error's dump of every goroutine can run far longer.
const CrashTraceLimit = 64 << 10

func CrashTracePath() string { return filepath.Join(DefaultDataDir, CrashTraceFile) }

// LastRun is what the runs before under the service left on their stderr: a
// panic's or a fatal error's trace, or the error a start exited with. The zero
// value also stands for a run killed without a word.
type LastRun struct {
	// Trace is valid UTF-8, at most CrashTraceLimit bytes.
	Trace     string
	Truncated bool
	// Unreadable says why the file wasn't read ("" when it was).
	Unreadable string
}

func (r LastRun) Crashed() bool { return r.Trace != "" }

type CrashTrace struct {
	// Tracing: stderr is the trace file, so the agent's log must not go
	// there too (the file would hold the whole run's log, PRD S2).
	Tracing bool
	LastRun LastRun
	// Fixed says what was wrong with the file's owner or mode and was put
	// right, for the log.
	Fixed string

	path    string
	stderr  *os.File
	file    os.FileInfo
	emptied bool
	// keeps: the node is known not to run closed off (DropIfClosedOff).
	keeps bool
}

// TakeCrashTrace reads what the runs before left in the trace file at path when
// stderr is that file: the service manager opened it for this run, appending,
// so it still holds their output. It must run before anything of this run
// writes to stderr. Except when it detaches (below), it empties nothing: a
// start that fails before Release adds its error after the trace instead of
// losing it.
//
// When the file has more than one link, or can't be fixed or cut, stderr is
// detached and the file emptied and removed, so a failed start's error, and
// every restart's after it, lands nowhere instead of growing the file.
func TakeCrashTrace(path string, stderr *os.File) (*CrashTrace, error) {
	ct := &CrashTrace{path: path, stderr: stderr}
	if stderr == nil {
		return ct, nil
	}
	errStat, err := stderr.Stat()
	if err != nil {
		return ct, nil
	}
	fileStat, err := os.Lstat(path)
	if err != nil || !fileStat.Mode().IsRegular() || !os.SameFile(errStat, fileStat) {
		return ct, nil
	}
	ct.Tracing, ct.file = true, errStat
	if n := linkCount(errStat); n != 1 {
		ct.LastRun.Unreadable = fmt.Sprintf("the trace file had %d links, not read: this run's stderr goes nowhere", n)
		return ct, ct.Detach()
	}
	// Through stderr itself, so what is fixed and cut is the file this run
	// writes to, whatever replaced the name meanwhile. Its descriptor is
	// write-only: reading goes through a second open, checked to be the same
	// file.
	if ct.Fixed, err = fixCrashTraceFile(stderr, errStat); err != nil {
		return ct, ct.fail(err)
	}
	ct.LastRun = readCrashTrace(path, errStat)
	if errStat.Size() > CrashTraceLimit {
		if err := stderr.Truncate(CrashTraceLimit); err != nil {
			return ct, ct.fail(fmt.Errorf("cutting it to its head: %w", err))
		}
	}
	// A descriptor opened without O_APPEND would write at its old offset, past
	// the end or over the trace.
	if _, err := stderr.Seek(0, io.SeekEnd); err != nil && !errors.Is(err, fs.ErrInvalid) {
		return ct, ct.fail(err)
	}
	return ct, nil
}

func (ct *CrashTrace) fail(err error) error {
	return errors.Join(fmt.Errorf("crash trace %s: %w", ct.path, err), ct.Detach())
}

// Release empties the trace file, once the node has what the runs before left
// (Node.KeepLastRun).
func (ct *CrashTrace) Release() error {
	if ct == nil || !ct.Tracing || ct.emptied {
		return nil
	}
	if err := ct.stderr.Truncate(0); err != nil {
		return ct.fail(fmt.Errorf("emptying it: %w", err))
	}
	if _, err := ct.stderr.Seek(0, io.SeekStart); err != nil && !errors.Is(err, fs.ErrInvalid) {
		return ct.fail(err)
	}
	ct.emptied = true
	return nil
}

// DropIfClosedOff detaches stderr from the trace file unless the config.json at
// cfg.ConfigPath says the node doesn't run closed off, or the machine is in no space
// yet, and this run doesn't either: a node that runs closed off keeps no trace (PRD S2).
// A mode given only by a flag, or by -no-config, isn't enough: the service's next start
// isn't given it. Call it as soon as cfg is read, before anything that can fail or
// panic, or such a node under a definition with a trace file adds each failed start's
// error to it.
func (ct *CrashTrace) DropIfClosedOff(cfg Config) error {
	if ct == nil || !ct.Tracing {
		return nil
	}
	ct.keeps = !cfg.ClosedOff() && knownNotClosedOff(cfg)
	if ct.keeps {
		return nil
	}
	return ct.Detach()
}

// Detach points stderr at the null device and removes the trace file. Where
// a trace is kept the file is made anew instead, so the service manager's next start
// doesn't create it with its own mode. On a node that runs closed off the service's
// next start opens a new file, and detaches again, until the service is installed anew
// with a definition that has none.
func (ct *CrashTrace) Detach() error { return ct.detach(ct.keeps) }

func (ct *CrashTrace) detach(keeps bool) error {
	if ct == nil || !ct.Tracing {
		return nil
	}
	ct.Tracing = false
	var errs []error
	if !keeps {
		// A file Remove can't remove (an append-only flag, a read-only file
		// system) must not keep the trace either.
		if err := ct.stderr.Truncate(0); err != nil {
			errs = append(errs, fmt.Errorf("emptying it: %w", err))
		}
	}
	errs = append(errs, detachStderr(ct.stderr))
	if fi, err := os.Lstat(ct.path); err == nil && os.SameFile(fi, ct.file) {
		if keeps {
			errs = append(errs, CreateCrashTrace(ct.path))
		} else if err := os.Remove(ct.path); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("crash trace %s: detaching stderr: %w", ct.path, err)
	}
	return nil
}

// LogOutput discards the log also when stderr is any other regular file under
// the service (a definition install didn't write): PRD S2's servers keep no
// disk log.
func (ct *CrashTrace) LogOutput(stderr io.Writer, service bool) io.Writer {
	if ct.Tracing {
		return io.Discard
	}
	if f, ok := stderr.(*os.File); ok && service {
		if fi, err := f.Stat(); err == nil && fi.Mode().IsRegular() {
			return io.Discard
		}
	}
	return stderr
}

// CreateCrashTrace makes the file 0600 before the service manager opens it: one
// the manager creates has its own mode, which another user could open in the
// moment before the agent fixes it. On a machine that never ran thinkpol it makes
// the data directory too.
func CreateCrashTrace(path string) error {
	dataDir := filepath.Dir(path)
	// A Mac has no /private/var/lib, and it isn't thinkpol's alone.
	if err := os.MkdirAll(filepath.Dir(dataDir), 0o755); err != nil {
		return err
	}
	d, err := folder.MakeDir(dataDir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|noFollow, 0o600)
	if err != nil {
		return err
	}
	// The umask can only narrow 0600, but say it outright.
	return errors.Join(f.Chmod(0o600), f.Close())
}

// CleanStop drops a clean stop's cancellation, so its service's stderr (a
// node's trace) gets nothing.
func CleanStop(err error) error {
	if err != nil && onlyCanceled(err) {
		return nil
	}
	return err
}

func onlyCanceled(err error) bool {
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range j.Unwrap() {
			if e != nil && !onlyCanceled(e) {
				return false
			}
		}
		return true
	}
	return errors.Is(err, context.Canceled)
}

// want is stderr's file.
func readCrashTrace(path string, want os.FileInfo) LastRun {
	f, err := os.OpenFile(path, os.O_RDONLY|noFollow, 0)
	if err != nil {
		return LastRun{Unreadable: err.Error()}
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return LastRun{Unreadable: err.Error()}
	}
	if !os.SameFile(fi, want) {
		return LastRun{Unreadable: "the file was replaced while it was read"}
	}
	buf := make([]byte, CrashTraceLimit+1)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return LastRun{Unreadable: err.Error()}
	}
	r := LastRun{Truncated: n > CrashTraceLimit}
	head := buf[:min(n, CrashTraceLimit)]
	if r.Truncated {
		head = cutAtRune(head)
	}
	// Diagnose carries it in proto3 strings, which must be UTF-8: a panic
	// may print any bytes.
	r.Trace = strings.ToValidUTF8(string(head), string(utf8.RuneError))
	return r
}

// cutAtRune drops a character the cut at the end of b split.
func cutAtRune(b []byte) []byte {
	for i := len(b) - 1; i >= 0 && i >= len(b)-utf8.UTFMax; i-- {
		if utf8.RuneStart(b[i]) {
			if !utf8.FullRune(b[i:]) {
				return b[:i]
			}
			break
		}
	}
	return b
}

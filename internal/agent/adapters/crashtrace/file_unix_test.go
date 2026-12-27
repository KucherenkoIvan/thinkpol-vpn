//go:build unix

package crashtrace

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir/trusteddirtest"
)

var _ ports.CrashTraceGateway = (*File)(nil)

const left = "panic: boom\n"

// trace is a trace file that a run left, as a service manager opens it for the next:
// created with the manager's mode, and appended to.
func trace(t *testing.T, content string) (path string, stderr *os.File) {
	t.Helper()
	path = filepath.Join(trusteddirtest.TempDir(t), "crash-trace")
	stderr = open(t, path, os.O_APPEND)
	if _, err := stderr.WriteString(content); err != nil {
		t.Fatal(err)
	}
	if err := stderr.Chmod(0o644); err != nil {
		t.Fatal(err)
	}
	return path, stderr
}

func open(t *testing.T, path string, flags int) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|flags, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func holds(t *testing.T, path, want string) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || string(got) != want {
		t.Fatalf("%s holds %q, %v, want %q", path, got, err, want)
	}
}

func isPrivate(t *testing.T, path string) {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st := fi.Sys().(*syscall.Stat_t); !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 || int(st.Uid) != os.Geteuid() {
		t.Fatalf("%v, uid %d", fi.Mode(), st.Uid)
	}
}

func goesNowhere(t *testing.T, stderr *os.File) {
	t.Helper()
	fi, err := stderr.Stat()
	null, nerr := os.Stat(os.DevNull)
	if err != nil || nerr != nil || !os.SameFile(fi, null) {
		t.Fatalf("stderr is %v (%v, %v)", fi, err, nerr)
	}
}

func do(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// The file is cut and emptied for stderr to go on after what is left, however the manager
// opened it.
func TestTheTraceIsReadCutAndEmptied(t *testing.T) {
	for name, flags := range map[string]int{"appending": os.O_APPEND, "at its start": 0} {
		t.Run(name, func(t *testing.T) {
			path, _ := trace(t, left)
			stderr := open(t, path, flags)
			f := At(path, stderr)
			if !f.IsStderr() || !f.StderrIsFile() || f.Links() != 1 {
				t.Fatalf("stderr %v, a file %v, links %d", f.IsStderr(), f.StderrIsFile(), f.Links())
			}
			fixed, err := f.Claim()
			if err != nil || !strings.Contains(fixed, "0644") {
				t.Fatalf("fixed %q, %v", fixed, err)
			}
			isPrivate(t, path)
			if fixed, err := At(path, stderr).Claim(); fixed != "" || err != nil {
				t.Errorf("fixed again: %q, %v", fixed, err)
			}
			if head, err := f.Head(5); err != nil || string(head) != "panic" {
				t.Fatalf("head %q, %v", head, err)
			}
			write := func(line string) {
				t.Helper()
				_, err := stderr.WriteString(line)
				do(t, err)
			}
			do(t, f.Cut(100))
			write("no map\n")
			holds(t, path, left+"no map\n")
			do(t, f.Cut(5))
			write("!")
			holds(t, path, "panic!")
			do(t, f.Cut(0))
			write("this run's\n")
			holds(t, path, "this run's\n")
		})
	}
}

func TestTheTraceIsRemovedOrMadeAnew(t *testing.T) {
	path, stderr := trace(t, left)
	f := At(path, stderr)
	do(t, f.Detach())
	goesNowhere(t, stderr)
	do(t, f.Renew())
	isPrivate(t, path)
	holds(t, path, "")

	path, stderr = trace(t, left)
	f = At(path, stderr)
	do(t, f.Detach())
	do(t, f.Remove())
	if Exists(path) {
		t.Error("the file stays")
	}
}

// What took the file's name meanwhile isn't thinkpol's to read or remove.
func TestAFileOfTheTracesNameIsLeftAlone(t *testing.T) {
	path, stderr := trace(t, left)
	f := At(path, stderr)
	do(t, os.Rename(path, path+".old"))
	do(t, os.WriteFile(path, []byte("another's\n"), 0o644))
	if head, err := f.Head(100); err == nil {
		t.Errorf("read %q", head)
	}
	do(t, f.Cut(0))
	do(t, f.Detach())
	do(t, f.Renew())
	do(t, f.Remove())
	holds(t, path, "another's\n")
	holds(t, path+".old", "")
}

func TestOnlyTheFileItselfIsTheTrace(t *testing.T) {
	path, stderr := trace(t, left)
	link := path + ".link"
	do(t, os.Symlink(path, link))
	r, w, err := os.Pipe()
	do(t, err)
	defer func() { _, _ = r.Close(), w.Close() }()
	for name, tc := range map[string]struct {
		path   string
		stderr *os.File
		isFile bool
	}{
		"another file":           {path, open(t, path+".other", 0), true},
		"a pipe":                 {path, w, false},
		"none":                   {path, nil, false},
		"by a symlink":           {link, stderr, true},
		"a file no longer there": {path + ".none", stderr, true},
	} {
		if f := At(tc.path, tc.stderr); f.IsStderr() || f.StderrIsFile() != tc.isFile {
			t.Errorf("%s: the trace %v, a file %v", name, f.IsStderr(), f.StderrIsFile())
		}
	}
	do(t, os.Link(path, path+".kept"))
	if n := At(path, stderr).Links(); n != 2 {
		t.Errorf("%d links", n)
	}
}

// install's file replaces whatever was at the path, a symlink too.
func TestCreateReplacesWhatWasThere(t *testing.T) {
	dir := trusteddirtest.TempDir(t)
	path, target := filepath.Join(dir, "crash-trace"), filepath.Join(dir, "target")
	do(t, os.WriteFile(target, []byte("someone's\n"), 0o644))
	do(t, os.Symlink(target, path))
	do(t, Create(path))
	isPrivate(t, path)
	holds(t, path, "")
	holds(t, target, "someone's\n")
}

// Root's diag reads the file as it is.
func TestReadChangesNothing(t *testing.T) {
	long := strings.Repeat("x", domain.CrashTraceLimit+10)
	path, _ := trace(t, long)
	if got := Read(path); len(got.Trace) != domain.CrashTraceLimit || !got.Truncated || got.Unreadable != "" {
		t.Fatalf("read %d bytes, truncated %v, %q", len(got.Trace), got.Truncated, got.Unreadable)
	}
	holds(t, path, long)
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("%v, %v", fi, err)
	}
	if got := Read(path + ".none"); got != (domain.LastRun{}) {
		t.Errorf("no file: %+v", got)
	}
	link, dir := path+".link", t.TempDir()
	do(t, os.Symlink(path, link))
	for _, p := range []string{link, dir} {
		if got := Read(p); got.Crashed() || got.Unreadable == "" {
			t.Errorf("%s: %+v", p, got)
		}
	}
	do(t, os.Link(path, path+".kept"))
	if got := Read(path); got.Crashed() || got.Unreadable == "" {
		t.Errorf("two links: %q", got.Unreadable)
	}
}

// A trace file someone else owns is made root's (needs root: the lab).
func TestTheTraceIsMadeRoots(t *testing.T) {
	if os.Getenv("THINKPOL_LAB") == "" {
		t.Skip("needs the lab")
	}
	path, stderr := trace(t, left)
	do(t, os.Chown(path, 65534, 65534))
	if fixed, err := At(path, stderr).Claim(); err != nil || !strings.Contains(fixed, "uid 65534") {
		t.Fatalf("fixed %q, %v", fixed, err)
	}
	isPrivate(t, path)
	if fi, err := os.Stat(path); err != nil || fi.Sys().(*syscall.Stat_t).Gid != 0 {
		t.Fatalf("%+v, %v", fi.Sys(), err)
	}
}

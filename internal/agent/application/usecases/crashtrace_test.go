package usecases_test

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
)

// traceFile is a crash trace in memory. fails has the errors of its methods.
type traceFile struct {
	text                       string
	links                      uint64
	another                    bool // stderr is another file
	detached, removed, renewed bool
	fails                      map[string]error
}

func (f *traceFile) IsStderr() bool     { return !f.another }
func (f *traceFile) StderrIsFile() bool { return !f.detached }
func (f *traceFile) Links() uint64      { return f.links }

func (f *traceFile) Claim() (string, error) { return "mode 0644 made 0600", f.fails["claim"] }

func (f *traceFile) Head(limit int) ([]byte, error) {
	return []byte(f.text[:min(limit, len(f.text))]), f.fails["head"]
}

func (f *traceFile) Cut(limit int64) error {
	if err := f.fails["cut"]; err != nil || f.detached { // then it cuts the null device
		return err
	}
	f.text = f.text[:min(int(limit), len(f.text))]
	return nil
}

func (f *traceFile) Detach() error { f.detached = true; return nil }

func (f *traceFile) Remove() error {
	if !f.detached {
		return errors.New("Windows removes no open file")
	}
	f.removed = f.fails["remove"] == nil
	return f.fails["remove"]
}

func (f *traceFile) Renew() error { f.renewed, f.text = true, ""; return nil }

const boom = "panic: boom\n"

func taken(t *testing.T, f *traceFile) *usecases.CrashTraceCommands {
	t.Helper()
	c := &usecases.CrashTraceCommands{File: f}
	if err := c.Take(); err != nil || !c.Tracing {
		t.Fatalf("tracing %v, %v", c.Tracing, err)
	}
	return c
}

// What the runs before left stays in the file until the node has it: a start that fails
// adds its error, and the next one reads both.
func TestATraceIsKeptUntilTheNodeHasIt(t *testing.T) {
	f := &traceFile{text: boom, links: 1}
	if c := taken(t, f); c.LastRun != (domain.LastRun{Trace: boom}) || c.Fixed == "" {
		t.Fatalf("took %+v", c)
	}
	f.text += "no map\n"
	c := taken(t, f)
	if err := c.KeepIf(true); err != nil || c.LastRun.Trace != boom+"no map\n" || f.text != boom+"no map\n" {
		t.Fatalf("the next start took %+v, %v, and left %q", c.LastRun, err, f.text)
	}
	if err := c.Release(); err != nil || f.text != "" || f.detached {
		t.Fatalf("released: %q, %v", f.text, err)
	}
	f.text = "this run's"
	if err := c.Release(); err != nil || f.text != "this run's" {
		t.Errorf("released twice: %q, %v", f.text, err)
	}
}

func TestALongTraceIsCutToItsHead(t *testing.T) {
	f := &traceFile{text: string(bytes.Repeat([]byte("x"), 2*domain.CrashTraceLimit)), links: 1}
	if c := taken(t, f); !c.LastRun.Truncated || len(c.LastRun.Trace) != domain.CrashTraceLimit || len(f.text) != domain.CrashTraceLimit {
		t.Errorf("took %d bytes, left %d", len(c.LastRun.Trace), len(f.text))
	}
}

// A server's stderr goes nowhere and its trace is gone, or empty at least.
func TestADroppedTraceLeavesNothing(t *testing.T) {
	stuck := errors.New("a read-only directory")
	for name, fails := range map[string]error{"removed": nil, "can't be removed": stuck} {
		f := &traceFile{text: boom, links: 1, fails: map[string]error{"remove": fails}}
		c := taken(t, f)
		if err := c.KeepIf(false); !errors.Is(err, fails) || f.text != "" || !f.detached || c.Tracing || f.renewed || f.removed != (fails == nil) {
			t.Errorf("%s: %+v, %v", name, f, err)
		}
		if c.LastRun.Trace != boom {
			t.Errorf("%s: the last run is lost: %+v", name, c.LastRun)
		}
	}
	// Its settings are read again once it joined.
	f := &traceFile{text: boom, links: 1}
	c := taken(t, f)
	if err := errors.Join(c.KeepIf(true), c.Release(), c.KeepIf(false)); err != nil || !f.removed || f.renewed {
		t.Errorf("kept, then dropped: %+v, %v", f, err)
	}
}

func TestATraceWithAnotherLinkIsNotRead(t *testing.T) {
	f := &traceFile{text: boom, links: 2}
	c := &usecases.CrashTraceCommands{File: f}
	if err := c.Take(); err != nil || c.Tracing || c.LastRun.Crashed() || c.LastRun.Unreadable == "" || f.text != "" || !f.detached || !f.removed {
		t.Errorf("took %+v, %v, left %+v", c, err, f)
	}
}

// Whatever can't be done to the file stops the start with stderr detached, so that no
// restart's error grows it.
func TestAFileThatCantBeKeptInBoundsIsDetached(t *testing.T) {
	broken := errors.New("broken")
	for _, step := range []string{"claim", "cut"} {
		f := &traceFile{text: boom, links: 1, fails: map[string]error{step: broken}}
		c := &usecases.CrashTraceCommands{File: f}
		if err := c.Take(); !errors.Is(err, broken) || c.Tracing || !f.detached {
			t.Errorf("%s: %v, %+v", step, err, f)
		}
	}
	// A device's is made anew, for the service manager not to.
	f := &traceFile{text: boom, links: 1, fails: map[string]error{}}
	c := taken(t, f)
	f.fails["cut"] = broken
	if err := errors.Join(c.KeepIf(true), c.Release()); !errors.Is(err, broken) || c.Tracing || !f.detached || !f.renewed || f.removed {
		t.Errorf("release: %v, %+v", err, f)
	}
	f = &traceFile{text: boom, links: 1, fails: map[string]error{"head": broken}}
	if c := taken(t, f); c.LastRun.Crashed() || c.LastRun.Unreadable != "broken" {
		t.Errorf("unread: %+v", c.LastRun)
	}
}

// The log goes nowhere while stderr is the trace, any file under the service, or a container's.
func TestTheLogStaysOffTheDisk(t *testing.T) {
	var stderr bytes.Buffer
	for name, tc := range map[string]struct {
		f                           *traceFile
		service, container, discard bool
	}{
		"the trace":                 {&traceFile{links: 1}, false, false, true},
		"a file under the service":  {&traceFile{text: boom, another: true}, true, false, true},
		"a file by hand":            {&traceFile{text: boom, another: true}, false, false, false},
		"no file under the service": {&traceFile{text: boom, another: true, detached: true}, true, false, false},
		"no file in a container":    {&traceFile{text: boom, another: true, detached: true}, false, true, true},
	} {
		c := &usecases.CrashTraceCommands{File: tc.f}
		if err := errors.Join(c.Take(), c.KeepIf(true), c.Release()); err != nil {
			t.Fatal(err)
		}
		if tc.f.another && tc.f.text != boom {
			t.Errorf("%s: the trace that isn't this run's holds %q", name, tc.f.text)
		}
		if got := c.LogOutput(&stderr, tc.service, tc.container); (got == io.Discard) != tc.discard || !tc.discard && got != io.Writer(&stderr) {
			t.Errorf("%s: the log goes to %T", name, got)
		}
	}
}

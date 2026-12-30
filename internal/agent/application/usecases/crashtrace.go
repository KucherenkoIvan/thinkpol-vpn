package usecases

import (
	"errors"
	"fmt"
	"io"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
)

// CrashTraceCommands is a start's handling of the crash trace, in this order: Take before
// anything is written to stderr, KeepIf each time the settings are read and before
// anything else can fail, Release once the node has LastRun.
//
// A start that fails before Release adds its error after the trace instead of losing it.
// Whatever can't be done to the file detaches stderr from it, and the error stops the
// start: a start's error, and every restart's after it, then lands nowhere instead of
// growing the file.
type CrashTraceCommands struct {
	File    ports.CrashTraceGateway
	LastRun domain.LastRun
	// Fixed says what was wrong with the file's owner or mode and was put
	// right, for the log.
	Fixed string
	// Tracing: stderr is the trace file.
	Tracing bool

	keeps, released bool
}

func (c *CrashTraceCommands) Take() error {
	if !c.File.IsStderr() {
		return nil
	}
	c.Tracing = true
	if n := c.File.Links(); n != 1 {
		c.LastRun.Unreadable = fmt.Sprintf("the trace file had %d links, not read: this run's stderr goes nowhere", n)
		return c.detach()
	}
	var err error
	if c.Fixed, err = c.File.Claim(); err != nil {
		return errors.Join(err, c.detach())
	}
	if head, err := c.File.Head(domain.CrashTraceLimit + 1); err != nil {
		c.LastRun.Unreadable = err.Error()
	} else {
		c.LastRun = domain.LastRunOf(head)
	}
	return c.cut(domain.CrashTraceLimit)
}

func (c *CrashTraceCommands) cut(limit int64) error {
	if err := c.File.Cut(limit); err != nil {
		return errors.Join(err, c.detach())
	}
	return nil
}

// KeepIf drops the trace unless the node keeps one (domain.KeepsCrashTrace). On a node that
// runs closed off the service's next start opens a new file, and drops it again, until the
// service is installed anew with a definition that has none.
func (c *CrashTraceCommands) KeepIf(keeps bool) error {
	c.keeps = keeps
	if keeps {
		return nil
	}
	return c.detach()
}

// Release empties the file, once.
func (c *CrashTraceCommands) Release() error {
	if !c.Tracing || c.released {
		return nil
	}
	c.released = true
	return c.cut(0)
}

// detach makes the file anew where a trace is kept, or the service manager's next start
// would create it with a mode of its own.
func (c *CrashTraceCommands) detach() error {
	if !c.Tracing {
		return nil
	}
	c.Tracing = false
	if c.keeps {
		return errors.Join(c.File.Detach(), c.File.Renew())
	}
	// Emptied first: a file that can't be removed must not keep the trace either.
	return errors.Join(c.File.Cut(0), c.File.Detach(), c.File.Remove())
}

// LogOutput is stderr unless that is on the disk: the trace file would hold the whole run's
// log, and so would any other file a service's definition sends it to. In a container
// stderr is a pipe or a terminal whose other end Docker keeps in a file.
func (c *CrashTraceCommands) LogOutput(stderr io.Writer, service, container bool) io.Writer {
	if c.Tracing || container || service && c.File.StderrIsFile() {
		return io.Discard
	}
	return stderr
}

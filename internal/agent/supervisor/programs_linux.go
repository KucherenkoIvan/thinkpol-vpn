//go:build linux && !android

package supervisor

import (
	"maps"
	"net"
	"os"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
)

type programState struct {
	dial func() (net.Conn, error)
	why  string
	// change numbers it among all programs' starts and ends.
	change uint64
}

// SetProgram tells every space's worker that name's program runs, with a connection
// of its own from dial, or, with a nil dial, why it doesn't.
func (s *Supervisor) SetProgram(name string, dial func() (net.Conn, error), why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.programChanges++
	s.programs[name] = programState{dial, why, s.programChanges}
	for _, w := range s.workers {
		w.signal(w.programsChanged)
	}
}

func (sn *session) sendPrograms() error {
	sn.sup.mu.Lock()
	programs := maps.Clone(sn.sup.programs)
	sn.sup.mu.Unlock()
	for _, name := range slices.Sorted(maps.Keys(programs)) {
		p := programs[name]
		if sn.sentPrograms[name] == p.change {
			continue
		}
		var conn *os.File
		if p.dial != nil {
			var err error
			if conn, err = connectionFile(p.dial); err != nil {
				p.why = err.Error() // it is ending, and the next change says so
			}
		}
		err := sn.sendProgram(ipc.Program{Transport: name, Why: p.why}, conn)
		if err != nil {
			return err
		}
		sn.sentPrograms[name] = p.change
	}
	return nil
}

func (sn *session) sendProgram(p ipc.Program, conn *os.File) error {
	if conn != nil {
		defer func() { _ = conn.Close() }()
	}
	m, err := ipc.ProgramMessage(p, conn)
	if err != nil {
		return err
	}
	return sn.control.SendTimeout(m, sn.sup.opts.StopTimeout)
}

func connectionFile(dial func() (net.Conn, error)) (*os.File, error) {
	c, err := dial()
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close() }()
	return c.(*net.UnixConn).File()
}

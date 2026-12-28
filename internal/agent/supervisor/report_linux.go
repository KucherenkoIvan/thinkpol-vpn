//go:build linux && !android

package supervisor

import (
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

const reportTimeout = time.Second

// reportAsk is shared by everyone who wants the report until it comes, so a stuck
// worker has one outstanding however often it is asked.
type reportAsk struct {
	done   chan struct{}
	report []byte // set before done closes
}

// Report is what the space's worker says of its data plane, or ErrNoReport within
// a second. A worker is not trusted: the bytes are its own, up to
// ipc.MaxMessageSize of them.
func (s *Supervisor) Report(space netmap.SpaceID) ([]byte, error) {
	s.mu.Lock()
	w := s.workers[space]
	s.mu.Unlock()
	if w == nil {
		return nil, ErrNoReport
	}
	ask := w.askReport()
	if ask == nil {
		return nil, ErrNoReport
	}
	timer := time.NewTimer(reportTimeout)
	defer timer.Stop()
	select {
	case <-ask.done:
		if ask.report == nil {
			return nil, ErrNoReport
		}
		return ask.report, nil
	case <-timer.C:
		return nil, ErrNoReport
	}
}

// TellProblems has each process of the space's worker told what is wrong with the server.
func (s *Supervisor) TellProblems(space netmap.SpaceID, problems []byte) {
	s.mu.Lock()
	w := s.workers[space]
	s.mu.Unlock()
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if string(w.problems) != string(problems) {
		w.problems = problems
		signal(w.problemsChanged)
	}
}

func (w *worker) currentProblems() []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.problems
}

// askReport is nil while no process is ready.
func (w *worker) askReport() *reportAsk {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.ready {
		return nil
	}
	if w.reportAsk == nil {
		w.reportAsk = &reportAsk{done: make(chan struct{})}
		// The session's loop sends it: a send here could wait for one the
		// worker isn't reading.
		signal(w.reportWanted)
	}
	return w.reportAsk
}

// reported's nil: the process has none to give. A report nobody asked for is
// dropped.
func (w *worker) reported(report []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.reportAsk != nil {
		w.reportAsk.report = report
		close(w.reportAsk.done)
		w.reportAsk = nil
	}
}

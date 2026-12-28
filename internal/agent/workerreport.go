package agent

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/ipc"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/worker"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
)

// DataPlaneError is why a server's Status has no DataPlane though its worker is
// ready.
type DataPlaneError string

const (
	DataPlaneNoAnswer  DataPlaneError = "no_answer"
	DataPlaneBadReport DataPlaneError = "bad_report"
)

// A worker's report is its *dataplane.Status in JSON, null while its data plane is
// down.

// askWorker fills DataPlane from the worker of the node's space. It waits for the
// worker, so nothing may be locked.
func (s *Status) askWorker(workers ports.Workers) {
	for _, w := range s.Workers {
		if w.Space != s.Space || !w.Ready {
			continue
		}
		b, err := workers.Report(w.Space)
		if err != nil {
			s.DataPlaneError = DataPlaneNoAnswer
			return
		}
		var dp *dataplane.Status
		if json.Unmarshal(b, &dp) != nil {
			s.DataPlaneError = DataPlaneBadReport
			return
		}
		s.DataPlane = dp
		return
	}
}

func answerReports(ctx context.Context, s worker.Session, rep *report, log *slog.Logger) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.ReportAsked:
		}
		b, err := json.Marshal(rep.dataPlane())
		if err != nil || 1+len(b) > ipc.MaxMessageSize {
			b = []byte("too large") // read as a bad report
		}
		if err := s.Report(b); err != nil {
			log.Warn("reporting to the supervisor", "err", err)
		}
	}
}

func (p *report) dataPlane() *dataplane.Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.engine == nil {
		return nil
	}
	st := p.engine.Status()
	return &st
}

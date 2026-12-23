//go:build linux && !android

package supervisor_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/worker"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
)

const envReport = "SUPERVISOR_TEST_REPORT" // the worker numbers its reports, holding the second back until its next config

func reportServe(ctx context.Context, s worker.Session) error {
	<-s.Config
	for n := 1; ; n++ {
		select {
		case <-ctx.Done():
			return nil
		case <-s.ReportAsked:
		}
		if n == 2 {
			<-s.Config
		}
		if err := s.Report(fmt.Appendf(nil, "report %d", n)); err != nil {
			return err
		}
	}
}

// A worker that holds its report back holds up no reader for long and isn't
// killed for it, however many ask; once it answers, reports come again.
func TestAWorkerThatHoldsItsReportBlocksNobody(t *testing.T) {
	needsLab(t)
	a := netmap.NewSpaceID()
	s, err := supervisor.New(options([]string{envReport + "=1"}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.SetSpaces([]supervisor.Space{{ID: a, Config: []byte("one")}}); err != nil {
		t.Fatal(err)
	}
	pid := waitReady(t, s, a)[0].PID
	if b, err := s.Report(a); err != nil || string(b) != "report 1" {
		t.Fatalf("%q, %v", b, err)
	}
	start := time.Now()
	got := make(chan error)
	for range 10 {
		go func() { _, err := s.Report(a); got <- err }()
	}
	for range 10 {
		if err := <-got; !errors.Is(err, supervisor.ErrNoReport) {
			t.Errorf("a report held back: %v", err)
		}
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the readers waited %v", d)
	}
	if err := s.SetSpaces([]supervisor.Space{{ID: a, Config: []byte("two")}}); err != nil {
		t.Fatal(err)
	}
	for begin := time.Now(); ; {
		b, err := s.Report(a) // waits for the worker's answer itself
		if err == nil {
			if string(b) != "report 2" && string(b) != "report 3" {
				t.Fatalf("%q", b)
			}
			break
		}
		if time.Since(begin) > 10*time.Second {
			t.Fatalf("no report again: %v", err)
		}
	}
	if w, _ := info(s, a); w.PID != pid {
		t.Errorf("the worker was restarted: %+v", w)
	}
	if _, err := s.Report(netmap.NewSpaceID()); !errors.Is(err, supervisor.ErrNoReport) {
		t.Errorf("a space without a worker: %v", err)
	}
}

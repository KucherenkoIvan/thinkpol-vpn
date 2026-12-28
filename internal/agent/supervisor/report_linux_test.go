//go:build linux && !android

package supervisor_test

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/worker"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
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

const envProblems = "SUPERVISOR_TEST_PROBLEMS" // the worker reports the problems it was told last

func problemsServe(ctx context.Context, s worker.Session) error {
	var told []byte
	for {
		select {
		case <-ctx.Done():
			return nil
		case told = <-s.Problems:
		case <-s.ReportAsked:
			if err := s.Report(append([]byte("told "), told...)); err != nil {
				return err
			}
		}
	}
}

// A worker hears of the server's problems at each change, and a new process of it hears
// of them though nobody says them again.
func TestEachWorkerProcessIsToldTheServersProblems(t *testing.T) {
	needsLab(t)
	a := netmap.NewSpaceID()
	s, err := supervisor.New(options([]string{envProblems + "=1"}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.SetSpaces([]supervisor.Space{{ID: a, Config: []byte("one")}}); err != nil {
		t.Fatal(err)
	}
	hears := func(want string) {
		t.Helper()
		var got []byte
		for begin := time.Now(); time.Since(begin) < 10*time.Second; {
			if got, err = s.Report(a); err == nil && string(got) == "told "+want { // waits for the worker's answer itself
				return
			}
		}
		t.Fatalf("the worker was %q, %v; want %q", got, err, want)
	}
	pid := waitReady(t, s, a)[0].PID
	hears("")
	s.TellProblems(netmap.NewSpaceID(), []byte("another space's"))
	for _, b := range []string{"one", "two"} {
		s.TellProblems(a, []byte(b))
		hears(b)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	supervisor.Await(t, 25*time.Second, "another process", func() error {
		if w, _ := info(s, a); !w.Ready || w.PID == pid {
			return fmt.Errorf("%+v", w)
		}
		return nil
	})
	hears("two")
}

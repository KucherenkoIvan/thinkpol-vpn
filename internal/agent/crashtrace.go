package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/crashtrace"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/usecases"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
)

// CrashTraceFile, in the data directory, is where the service of a node that doesn't run closed off sends
// the agent's stderr (PRD S2's one exception; package crashtrace). A server's service names none.
const CrashTraceFile = "crash-trace"

type (
	CrashTrace = usecases.CrashTraceCommands
	LastRun    = domain.LastRun
)

func CrashTracePath() string { return filepath.Join(DefaultDataDir, CrashTraceFile) }

func TakeCrashTrace(path string, stderr *os.File) (*CrashTrace, error) {
	ct := &CrashTrace{File: crashtrace.At(path, stderr)}
	return ct, ct.Take()
}

func KeepsCrashTrace(cfg Config) bool {
	return domain.KeepsCrashTrace(cfg.ClosedOff(), knownNotClosedOff(cfg))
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

package plugins

import (
	"log/slog"
	"maps"
	"os"
	"slices"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
)

const (
	runDir = "/run/thinkpol-programs"
	// uidBase is the first program's user and group, above the workers'
	// (supervisor.DefaultUIDBase).
	uidBase = 2_000_310_000
	// TrialUID is whom a program runs as before it is installed: another user than any
	// that runs in service: in a container a run first ends what its user has.
	TrialUID = uidBase - 1
)

// Programs has those at paths, by their transports' names, each to run as a user of its
// own.
func Programs(paths map[string]string, log *slog.Logger) map[string]program.Program {
	out := map[string]program.Program{}
	for i, name := range slices.Sorted(maps.Keys(paths)) {
		out[name] = program.Program{Path: paths[name], Dir: runDir, Log: log.With("transport", name),
			UID: uidBase + uint32(i)} //nolint:gosec // a file of 64 KiB names no 4 billion
	}
	return out
}

// ClearRuns removes what a killed thinkpol's programs left: another may have its user now.
func ClearRuns() { _ = os.RemoveAll(runDir) }

// Users are whom n programs run as, and a trial.
func Users(n int) []uint32 {
	users := []uint32{TrialUID}
	for i := range n {
		users = append(users, uidBase+uint32(i)) //nolint:gosec // see Programs
	}
	return users
}

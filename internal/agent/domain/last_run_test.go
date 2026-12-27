package domain_test

import (
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
)

// A trace is valid UTF-8 whatever bytes the run wrote, and the cut at the limit doesn't
// split a character.
func TestALastRunIsTheHeadOfWhatWasWritten(t *testing.T) {
	const limit = domain.CrashTraceLimit
	for name, tc := range map[string]struct {
		file string
		want domain.LastRun
	}{
		"nothing":           {"", domain.LastRun{}},
		"a trace":           {"panic: boom\n", domain.LastRun{Trace: "panic: boom\n"}},
		"raw bytes":         {"panic: \xff\n", domain.LastRun{Trace: "panic: \uFFFD\n"}},
		"just short enough": {strings.Repeat("a", limit), domain.LastRun{Trace: strings.Repeat("a", limit)}},
		"cut mid-character": {strings.Repeat("a", limit-1) + "é", domain.LastRun{Trace: strings.Repeat("a", limit-1), Truncated: true}},
	} {
		if got := domain.LastRunOf([]byte(tc.file)); got != tc.want || got.Crashed() != (tc.file != "") {
			t.Errorf("%s: %d bytes, truncated %v, crashed %v", name, len(got.Trace), got.Truncated, got.Crashed())
		}
	}
}

func TestANodeThatRunsClosedOffKeepsNoCrashTrace(t *testing.T) {
	for _, tc := range []struct{ closedOff, known, keeps bool }{
		{false, true, true}, {false, false, false}, {true, true, false}, {true, false, false},
	} {
		if got := domain.KeepsCrashTrace(tc.closedOff, tc.known); got != tc.keeps {
			t.Errorf("%+v: keeps %v", tc, got)
		}
	}
}

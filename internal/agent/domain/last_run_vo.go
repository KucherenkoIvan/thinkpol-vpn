package domain

import (
	"strings"
	"unicode/utf8"
)

// CrashTraceLimit keeps the trace's head, where a panic's message and its goroutine are: a
// fatal error's dump of every goroutine can run far longer.
const CrashTraceLimit = 64 << 10

// LastRun is what the runs before under the service left on their stderr: a
// panic's or a fatal error's trace, or the error a start exited with. The zero
// value also stands for a run killed without a word.
type LastRun struct {
	// Trace is valid UTF-8, at most CrashTraceLimit bytes.
	Trace     string
	Truncated bool
	// Unreadable says why the file wasn't read ("" when it was).
	Unreadable string
}

func (r LastRun) Crashed() bool { return r.Trace != "" }

// LastRunOf is what a crash trace file says, by its first bytes: more than CrashTraceLimit
// of them if there are.
func LastRunOf(file []byte) LastRun {
	r := LastRun{Truncated: len(file) > CrashTraceLimit}
	if r.Truncated {
		file = cutAtRune(file[:CrashTraceLimit])
	}
	// Whoever shows it needs UTF-8, and a panic may print any bytes.
	r.Trace = strings.ToValidUTF8(string(file), string(utf8.RuneError))
	return r
}

// cutAtRune drops a character the cut at the end of b split.
func cutAtRune(b []byte) []byte {
	for i := len(b) - 1; i >= 0 && i >= len(b)-utf8.UTFMax; i-- {
		if utf8.RuneStart(b[i]) {
			if !utf8.FullRune(b[i:]) {
				return b[:i]
			}
			break
		}
	}
	return b
}

// KeepsCrashTrace is whether a run may leave a trace on the disk: a node that runs closed
// off keeps none, for whoever takes its disk to find. known is whether the node is known not to run so beyond this
// run: how a flag alone has it run isn't enough, the service's next start isn't given it.
func KeepsCrashTrace(closedOff, known bool) bool { return !closedOff && known }

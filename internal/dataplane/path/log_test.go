package path_test

import (
	"bytes"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

// lockedBuffer is a log both nodes write to.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) lines(msg string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for line := range strings.Lines(l.b.String()) {
		if strings.Contains(line, "msg=\""+msg+"\"") {
			out = append(out, line)
		}
	}
	return out
}

// A drop explains itself in a log at info level: the link that went
// quiet closes with its reason and what it last heard, the redial's first
// failure says why (the rest are debug until a link comes up), and the
// link that comes back is logged.
func TestALinksLifeIsLoggedAtInfoLevel(t *testing.T) {
	var log lockedBuffer
	inBubble(t, 0, func(t *testing.T, f *fabric) {
		f.opts.Log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelInfo}))
		f.add("A", "B")
		f.dial("A", "B")
		f.silence("A", "B", true)
		pass(time.Minute) // several redials go unanswered meanwhile
		var closed string // A's
		for _, l := range log.lines("link closed") {
			if strings.Contains(l, "neighbor="+hexID("B")) {
				closed = l
			}
		}
		for _, want := range []string{"reason=\"no answer within T of turning suspect\"", "dialed=true", "proven_for=", "last_in=", "last_answer=", "burst_spacing=", "suspect_for=", "local_port=", "remote="} {
			if !strings.Contains(closed, want) {
				t.Errorf("A's link closed line %q lacks %s", closed, want)
			}
		}
		failed := log.lines("dial failed")
		if len(failed) != 1 || !strings.Contains(failed[0], "failures=1") {
			t.Errorf("dial failed lines %q", failed)
		}

		f.silence("A", "B", false)
		f.waitUp("A", "B")
		var dialed int
		for _, l := range log.lines("link up") {
			if strings.Contains(l, "dialed=true") {
				dialed++
			}
		}
		if dialed != 2 {
			t.Errorf("the dialer logged %d links up, want 2", dialed)
		}
	})
}

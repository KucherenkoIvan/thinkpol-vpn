//go:build unix

package main

import (
	"bytes"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// The first SIGTERM (or SIGINT) ends the update's wait, which puts the
// replaced binary back; a later one doesn't kill that put back halfway,
// and a closed terminal (SIGHUP) or output (SIGPIPE) is ignored.
func TestAnUpdateOutlivesItsSignals(t *testing.T) {
	stderr := &lockedBuffer{}
	ctx, stop := updateSignals(env{stderr: stderr})
	t.Cleanup(func() { stop(); signal.Reset(syscall.SIGHUP, syscall.SIGPIPE) })
	if !signal.Ignored(syscall.SIGHUP) || !signal.Ignored(syscall.SIGPIPE) {
		t.Fatal("SIGHUP or SIGPIPE isn't ignored")
	}
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("SIGTERM didn't end the wait")
	}
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(stderr.String(), "ends by itself") {
		if time.Now().After(deadline) {
			t.Fatalf("the second signal wasn't told: %q", stderr.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

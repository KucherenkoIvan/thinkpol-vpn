//go:build unix

package main

import (
	"os/signal"
	"syscall"
	"testing"
	"time"
)

// lines are what an output is written, as they come.
type lines chan string

func (l lines) Write(p []byte) (int, error) { l <- string(p); return len(p), nil }

// The first SIGTERM (or SIGINT) ends the update's wait, which puts the
// replaced binary back; a later one doesn't kill that put back halfway,
// and a closed terminal (SIGHUP) or output (SIGPIPE) is ignored.
func TestAnUpdateOutlivesItsSignals(t *testing.T) {
	stderr := make(lines, 1)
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
	select {
	case <-stderr:
	case <-time.After(5 * time.Second):
		t.Fatal("the second signal wasn't told")
	}
}

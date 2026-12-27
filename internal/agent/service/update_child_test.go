//go:build (linux || darwin) && !race

package service

import (
	"context"
	"errors"
	"flag"
	"net"
	"os"
	"testing"
)

// Not in race builds: what orders these two is a connection from another
// process, which the detector can't see.

// TestHelperHoldsTheLock is the child of TestAKilledUpdatesChildHoldsTheLock
// when run with "hold <address>": it dials its parent to say it started, and
// lives until killed. Run as a test, it does nothing.
func TestHelperHoldsTheLock(t *testing.T) {
	args := flag.Args()
	if len(args) != 2 || args[0] != "hold" {
		return
	}
	c, err := net.Dial("tcp", args[1])
	if err != nil {
		os.Exit(2)
	}
	_, _ = c.Read(make([]byte, 1))
	os.Exit(0)
}

// A child an update started holds the lock for as long as it lives, past
// the update killed meanwhile (crash matrix, killed during an install):
// the next run exits 75 until the child ends, and then goes on.
func TestAKilledUpdatesChildHoldsTheLock(t *testing.T) {
	v1, v2 := fakeBinary("v1", "linux/amd64", "works"), fakeBinary("v2", "linux/amd64", "works")
	h := newUpdateHost(t, Systemd{}, v1)
	parent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = parent.Close() }()
	child, kill := context.WithCancel(context.Background())
	defer kill()
	ended := make(chan error, 1)
	fake := h.up.RunBinary
	h.up.RunBinary = func(ctx context.Context, lock *os.File, path string, args ...string) (string, error) {
		if args[0] != "service" {
			return fake(ctx, lock, path, args...)
		}
		// The install: a real child, given what the update gives one; the
		// update is killed while it runs (its descriptor closed).
		go func() {
			_, err := runBinary(child, lock, os.Args[0], "-test.run=^TestHelperHoldsTheLock$", "hold", parent.Addr().String())
			_ = parent.Close() // it ended: no use waiting for it
			ended <- err
		}()
		c, err := parent.Accept()
		if err != nil {
			t.Fatal("the child didn't start")
		}
		t.Cleanup(func() { _ = c.Close() })
		panic(crash{})
	}
	h.crashed(func() error { return h.up.Update(context.Background(), h.candidate("v2", v2), false) })
	h.up.RunBinary = fake
	for name, run := range map[string]func() error{
		"update":   func() error { return h.up.Update(context.Background(), h.candidate("v2", v2), false) },
		"rollback": func() error { return h.up.Rollback(context.Background()) },
	} {
		if err := run(); !errors.Is(err, ErrUpdateRunning) {
			t.Fatalf("%s while the child lives: got %v, want ErrUpdateRunning (exit 75)\n%s", name, err, h.out)
		}
	}
	h.expect(v1, v1)
	kill()
	<-ended
	if err := h.up.Update(context.Background(), h.candidate("v2", v2), false); err != nil {
		t.Fatalf("the update once the child ended: %v\n%s", err, h.out)
	}
	h.expect(v2, v1)
	h.noStaging()
}

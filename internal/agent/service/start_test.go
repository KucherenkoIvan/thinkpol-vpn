//go:build linux || darwin

package service

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The start socket is the service's: there and listening after an install, the
// one on disk after a change, closed while an install has the service stopped.
func TestTheStartSocketComesWithTheService(t *testing.T) {
	for name, tc := range map[string]struct {
		sys   System
		path  string
		files func(*fakeHost) []byte
	}{
		"systemd": {Systemd{}, startSocketPath, (*fakeHost).socketUnits},
		"launchd": {Launchd{}, startPlistPath, func(h *fakeHost) []byte { return h.startFiles(startPlistPath) }},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFakeHost(t)
			in, out := h.installer(tc.sys)
			ctx := context.Background()
			listens := func() {
				t.Helper()
				if err := in.installed(testGID); err != nil {
					t.Fatal(err)
				}
				if h.startListening == nil || !bytes.Equal(h.startListening, tc.files(h)) {
					t.Fatalf("listens from\n%s", h.startListening)
				}
			}
			if err := in.Install(ctx, Options{}); err != nil {
				t.Fatal(err)
			}
			listens()
			// Another version's, or none (a version before it).
			if err := os.WriteFile(filepath.Join(h.root, tc.path), []byte("other"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := in.Install(ctx, Options{}); err != nil || !strings.Contains(out.String(), "warning") {
				t.Fatalf("%v\n%s", err, out)
			}
			listens()
			if err := os.Remove(filepath.Join(h.root, tc.path)); err != nil {
				t.Fatal(err)
			}
			if err := in.Install(ctx, Options{}); err != nil {
				t.Fatal(err)
			}
			listens()

			lock := in.LockHost
			in.LockHost = func() (func(), error) {
				if h.startListening != nil {
					t.Error("a member could start the service in the middle of an install")
				}
				return lock()
			}
			if err := in.Install(ctx, Options{}); err != nil {
				t.Fatal(err)
			}
			listens()
		})
	}
}

func TestAStartRequestStartsAServiceThatIsDown(t *testing.T) {
	for name, tc := range map[string]struct {
		sys  System
		quit func(*fakeHost)
		up   func(*fakeHost) bool
	}{
		"systemd": {Systemd{}, func(h *fakeHost) { h.unitRunning = nil }, func(h *fakeHost) bool { return h.unitRunning != nil }},
		"launchd": {Launchd{}, func(h *fakeHost) { h.quit = true }, func(h *fakeHost) bool { return h.loaded && !h.quit }},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFakeHost(t)
			in, _ := h.installer(tc.sys)
			ctx := context.Background()
			start := tc.sys.(interface {
				StartInstalled(context.Context, Runner) error
			}).StartInstalled
			if err := start(ctx, h.run); err == nil {
				t.Fatal("started without a service")
			}
			if err := in.Install(ctx, Options{}); err != nil {
				t.Fatal(err)
			}
			tc.quit(h)
			for range 2 { // the second finds it running
				if err := start(ctx, h.run); err != nil || !tc.up(h) {
					t.Fatalf("%v, up %v", err, tc.up(h))
				}
			}
		})
	}
}

func TestAStartRequestsAnswer(t *testing.T) {
	dir, err := os.MkdirTemp("", "tpstart") // short enough for a socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")
	if _, err := requestStart(context.Background(), socket); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("without a socket: %v", err)
	}
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	request := func(serve func(net.Conn)) (string, error) {
		go func() {
			c, err := l.Accept()
			if err != nil {
				t.Error(err)
				return
			}
			serve(c)
			_ = c.Close()
		}()
		return requestStart(context.Background(), socket)
	}
	answering := func(why error) func(net.Conn) {
		return func(c net.Conn) {
			if err := answerStart(c, why); err != nil {
				t.Error(err)
			}
		}
	}
	if got, err := request(answering(nil)); err != nil || got != "ok" {
		t.Errorf("started: %q, %v", got, err)
	}
	if _, err := request(answering(errors.New("masked"))); err == nil || !strings.Contains(err.Error(), "masked") {
		t.Errorf("not started: %v", err)
	}
	if _, err := request(func(net.Conn) {}); err == nil {
		t.Error("no answer reads as started") // systemd over MaxConnections
	}
	if os.Geteuid() == 0 {
		return
	}
	if err := os.Chmod(socket, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := requestStart(context.Background(), socket); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("outside the group: %v", err)
	}
}

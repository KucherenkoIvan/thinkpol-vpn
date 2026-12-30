//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"google.golang.org/grpc/grpclog"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir/trusteddirtest"
)

// failingNode is node with a map Prepare refuses.
func failingNode(t *testing.T, node string) string {
	t.Helper()
	state, _ := m0Node(t, node)
	if err := os.WriteFile(mapPath(state), []byte("not a map"), 0o600); err != nil {
		t.Fatal(err)
	}
	return state
}

// isPrepareError says err is failingNode's map refused by Prepare.
func isPrepareError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "is not a valid map")
}

// keepUpGlobals restores what runUp sets for the whole process.
func keepUpGlobals(t *testing.T) {
	t.Helper()
	prev := slog.Default()
	t.Cleanup(func() {
		slog.SetDefault(prev)
		grpcErrors.Store(nil)
	})
}

// grpcErrors is where the last runUp has gRPC's errors go.
var grpcErrors atomic.Pointer[slog.Logger]

type grpcLogger struct{ grpclog.LoggerV2 }

func (grpcLogger) Error(args ...any) {
	if l := grpcErrors.Load(); l != nil {
		l.Error(fmt.Sprint(args...))
	}
}

func init() {
	grpclog.SetLoggerV2(grpcLogger{grpclog.NewLoggerV2(io.Discard, io.Discard, io.Discard)})
	setGRPCLogger = grpcErrors.Store
}

// A start of a node that isn't known not to run closed off, under a definition for one
// that doesn't, keeps no trace even when it fails before the node runs:
// the file is gone and its error goes nowhere. A member's node's failed start
// keeps the previous run's trace: one whose config.json has a mode, whatever its map.
// A mode by -no-config doesn't count.
func TestOnlyAKnownDevicesFailedStartKeepsTheTrace(t *testing.T) {
	keepUpGlobals(t)
	withConfig := func(state, file string) string {
		writeConfigFile(t, state, file)
		return state
	}
	for name, tc := range map[string]struct {
		args []string
		kept bool
	}{
		"a server by its flag":        {at(failingNode(t, "device-a"), "-no-config", "-isolation", "container", "-allow", "relay", "-transports", "udp"), false},
		"a server by its config.json": {at(withConfig(failingNode(t, "device-a"), serverSampleConfig)), false},
		"a device by -no-config":      {at(failingNode(t, "device-a"), "-no-config"), false},
		"a device by its config.json": {at(withConfig(failingNode(t, "server-1"), deviceSampleConfig)), true},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(trusteddirtest.TempDir(t), agent.CrashTraceFile)
			crashTracePath = func() string { return path }
			t.Cleanup(func() { crashTracePath = agent.CrashTracePath })
			if err := os.WriteFile(path, []byte("panic: the previous run\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			stderr, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = stderr.Close() }()
			err = runUp(context.Background(), env{stdin: strings.NewReader(""), stdout: io.Discard, stderr: stderr}, append(tc.args, "-api-socket", ""))
			if !isPrepareError(err) {
				t.Fatalf("the start failed with %v, not in Prepare", err)
			}
			got, rerr := os.ReadFile(path)
			switch {
			case tc.kept && string(got) != "panic: the previous run\n":
				t.Fatalf("start failed with %v; file %q, %v", err, got, rerr)
			case !tc.kept && rerr == nil:
				t.Fatalf("start failed with %v; the file is still there: %q", err, got)
			}
		})
	}
}

// A trace that can't be dropped decides up's exit, even after -h or a
// bad flag: those would exit 0 or 64 without a word about it (their
// usage went to the trace file already).
func TestUpExitsByATraceItCouldNotDrop(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes the file from a read-only directory")
	}
	keepUpGlobals(t)
	for _, args := range [][]string{{"-h"}, {"-bogus"}, {"now"}} {
		t.Run(args[0], func(t *testing.T) {
			dir := trusteddirtest.TempDir(t)
			path := filepath.Join(dir, agent.CrashTraceFile)
			crashTracePath = func() string { return path }
			t.Cleanup(func() { crashTracePath = agent.CrashTracePath })
			if err := os.WriteFile(path, []byte("panic: the previous run\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			stderr, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = stderr.Close() }()
			// Not a known device, in a space without a config.json: the file
			// is to be removed, which its directory refuses.
			if err := os.Chmod(dir, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			err = runUp(context.Background(), env{stdin: strings.NewReader(""), stdout: io.Discard, stderr: stderr}, at(failingNode(t, "device-a"), args...))
			if code := exitCode(err); code != exitFailure || err == nil || !strings.Contains(err.Error(), "crash trace") {
				t.Fatalf("up %s: %v, exit %d; want the trace's failure, exit %d", args[0], err, code, exitFailure)
			}
			if left, err := os.ReadFile(path); err != nil || len(left) != 0 {
				t.Errorf("the file that stays holds %q, %v", left, err)
			}
		})
	}
}

// up sends grpc's log to the agent's, and under -service sends nothing
// to a regular file stderr that isn't the trace, and in a container nothing at all: both stay on the disk.
func TestUpRoutesItsLog(t *testing.T) {
	keepUpGlobals(t)
	up := func(t *testing.T, stderr io.Writer, extra ...string) {
		t.Helper()
		// -service needs a socket; the start fails before it is made.
		args := at(failingNode(t, "server-1"), append([]string{"-no-config", "-api-socket", filepath.Join(trusteddirtest.TempDir(t), "api.sock")}, extra...)...)
		if err := runUp(context.Background(), env{stdin: strings.NewReader(""), stdout: io.Discard, stderr: stderr}, args); !isPrepareError(err) {
			t.Fatalf("the start failed with %v, not in Prepare", err)
		}
		grpclog.Error("a grpc failure")
	}
	t.Run("grpc's log", func(t *testing.T) {
		var out bytes.Buffer
		up(t, &out)
		if !strings.Contains(out.String(), "a grpc failure") {
			t.Fatalf("log:\n%s", out.String())
		}
	})
	t.Run("in a container", func(t *testing.T) {
		var out bytes.Buffer
		up(t, &out, "-isolation", "container", "-allow", "relay", "-transports", "udp")
		if out.Len() > 0 {
			t.Fatalf("on stderr:\n%s", out.String())
		}
	})
	for _, service := range []bool{false, true} {
		t.Run(map[bool]string{false: "a file", true: "a file under -service"}[service], func(t *testing.T) {
			path := filepath.Join(trusteddirtest.TempDir(t), "stderr")
			f, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = f.Close() }()
			var extra []string
			if service {
				extra = []string{"-service"}
			}
			up(t, f, extra...)
			got, _ := os.ReadFile(path)
			if logged := strings.Contains(string(got), "a grpc failure"); logged == service {
				t.Fatalf("-service %v, file:\n%s", service, got)
			}
		})
	}
}

// A service with its keys and no map waits, whatever its config.json allows, and starts
// with the first map once told to reload.
func TestTheServiceWaitsForItsFirstMap(t *testing.T) {
	keepUpGlobals(t)
	state, _ := m0Node(t, "server-1")
	// Not in a container: there its log isn't on stderr, which this test reads.
	writeConfigFile(t, state, strings.Replace(serverSampleConfig, `"container"`, `"supervisor"`, 1))
	if err := os.Remove(mapPath(state)); err != nil {
		t.Fatal(err)
	}
	args := at(state, "-api-socket", filepath.Join(state, "api.sock"))
	if err := runUp(t.Context(), env{stdout: io.Discard, stderr: io.Discard}, args); err == nil {
		t.Fatal("run by hand it starts without a map")
	}
	logged, stderr := io.Pipe()
	waits := make(chan struct{})
	go func() {
		in := bufio.NewScanner(logged)
		for in.Scan() {
			if strings.Contains(in.Text(), "waiting for the first one") {
				waits <- struct{}{}
			}
		}
	}()
	ended := make(chan error, 1)
	go func() {
		ended <- runUp(context.Background(), env{stdout: io.Discard, stderr: stderr}, append(args, "-service"))
	}()
	reload := func() {
		t.Helper()
		if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
			t.Fatal(err)
		}
	}
	for _, again := range []func(){reload, func() {}} { // told to reload with nothing there yet
		select {
		case <-waits:
			again()
		case err := <-ended:
			t.Fatalf("it doesn't wait: %v", err)
		}
	}
	if err := os.WriteFile(mapPath(state), []byte("not a map"), 0o600); err != nil {
		t.Fatal(err)
	}
	reload()
	if err := <-ended; !isPrepareError(err) {
		t.Errorf("with a map there it ended with %v, not by reading it", err)
	}
	_ = stderr.Close()
}

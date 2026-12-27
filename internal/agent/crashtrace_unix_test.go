//go:build unix

package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
)

// A stop by a signal is no error, so a device's trace gets nothing.
func TestACleanStopIsNoError(t *testing.T) {
	real := errors.New("listener: address in use")
	for err, want := range map[error]bool{
		nil:              false,
		context.Canceled: false,
		errors.Join(fmt.Errorf("local API: %w", context.Canceled), nil): false,
		errors.Join(fmt.Errorf("node: %w", context.Canceled), real):     true,
		real: true,
	} {
		if got := CleanStop(err); (got != nil) != want {
			t.Errorf("CleanStop(%v) = %v", err, got)
		}
	}
}

// The node empties the trace once it has it; one that a server finds is warned about.
func TestTheNodeTakesTheLastRun(t *testing.T) {
	s := newTestSpace(t)
	for name, server := range map[string]bool{"a server": true, "a device": false} {
		t.Run(name, func(t *testing.T) {
			key, configure := s.b, testConfig
			if server {
				key, configure = s.a, serverConfig
			}
			cfg := configure(s.nodeDir(t, key, 1))
			var log bytes.Buffer
			logs, err := NewLogs("info", &log)
			if err != nil {
				t.Fatal(err)
			}
			n, err := Prepare(cfg, logs, testPlatform())
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(cfg.DataDir, CrashTraceFile)
			writeFile(t, path, []byte("panic: boom\n"), 0o600)
			var stderr *os.File // a server's is another
			if !server {
				if stderr, err = os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0); err != nil {
					t.Fatal(err)
				}
				defer func() { _ = stderr.Close() }()
			}
			ct, err := TakeCrashTrace(path, stderr)
			if err := errors.Join(err, n.KeepLastRun(ct)); err != nil {
				t.Fatal(err)
			}
			if fi, err := os.Stat(path); err != nil || n.Status().LastRunCrashed == server || (fi.Size() == 0) == server {
				t.Errorf("crashed %v, the file: %v, %v", n.Status().LastRunCrashed, fi, err)
			}
			if strings.Contains(log.String(), "a server keeps none of") != server {
				t.Errorf("log:\n%s", log.String())
			}
		})
	}
}

// Somebody kept another name for the file: it holds nothing of the runs before, nor of this one.
func TestATraceWithAnotherNameIsEmptied(t *testing.T) {
	path := filepath.Join(t.TempDir(), CrashTraceFile)
	writeFile(t, path, []byte("panic: boom\n"), 0o600)
	stderr, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stderr.Close() }()
	kept := path + ".kept"
	if err := os.Link(path, kept); err != nil {
		t.Fatal(err)
	}
	ct, err := TakeCrashTrace(path, stderr)
	if err != nil || ct.LastRun.Crashed() || ct.LastRun.Unreadable == "" {
		t.Fatalf("took %+v, %v", ct.LastRun, err)
	}
	_, werr := stderr.WriteString("this run's\n")
	left, rerr := os.ReadFile(kept)
	if err := errors.Join(werr, rerr); err != nil || len(left) != 0 {
		t.Errorf("the other name holds %q, %v", left, err)
	}
	if _, err := os.Lstat(path); err == nil {
		t.Error("the trace file stays")
	}
}

// A mode that config.json doesn't give isn't enough: the service's next start isn't given it.
func TestOnlyAKnownDeviceKeepsATrace(t *testing.T) {
	at := func(file []byte) string { return located(configDir(t, file)).ConfigPath }
	for name, tc := range map[string]struct {
		cfg  Config
		kept bool
	}{
		"a device by its config.json":        {Config{ConfigPath: at([]byte(deviceSample))}, true},
		"a server by its config.json":        {Config{Isolation: supervisor.IsolationContainer, ConfigPath: at([]byte(serverSample))}, false},
		"a server by its flag":               {Config{Isolation: supervisor.IsolationContainer, ConfigPath: at([]byte(deviceSample))}, false},
		"no config.json":                     {Config{ConfigPath: at(nil)}, false},
		"a device by -no-config":             {Config{NoConfig: true, ConfigPath: at(nil)}, false},
		"a device flag over a server's file": {Config{ConfigPath: at([]byte(serverSample))}, false},
		"a config.json up refuses":           {Config{ConfigPath: at([]byte(`{"mode": "tunnel"}`))}, false},
	} {
		if got := KeepsCrashTrace(tc.cfg); got != tc.kept {
			t.Errorf("%s: kept %v", name, got)
		}
	}
}

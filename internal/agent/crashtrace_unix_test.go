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

// A server keeps no trace: under a device's definition it stops writing to the file at its
// start, in its space or removed; a device writes on. A trace file that a server finds
// otherwise is warned about.
func TestAServerKeepsNoTrace(t *testing.T) {
	s := newTestSpace(t)
	const reinstall, unused = "a server under a device's service definition", "holds a crash trace, which a server keeps none of"
	for name, tc := range map[string]struct {
		server, removed, traced bool
		warned                  string
	}{
		"a server":         {server: true, traced: true, warned: reinstall},
		"a removed server": {server: true, removed: true, traced: true, warned: reinstall},
		"a file left":      {server: true, warned: unused},
		"a device":         {traced: true},
	} {
		t.Run(name, func(t *testing.T) {
			key, configure := s.b, testConfig
			if tc.server {
				key, configure = s.a, serverConfig
			}
			cfg := configure(s.nodeDir(t, key, 1))
			if tc.removed {
				writeFile(t, cfg.MapPath(), s.buildWithout(t, 1, key), 0o600)
			}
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
			ct := &CrashTrace{}
			if tc.traced {
				stderr, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = stderr.Close() }()
				if ct, err = TakeCrashTrace(path, stderr); err != nil || !ct.Tracing {
					t.Fatalf("took %+v, %v", ct, err)
				}
			}
			if err := n.KeepLastRun(ct); err != nil {
				t.Fatal(err)
			}
			if n.Status().LastRunCrashed != tc.traced || ct.Tracing == tc.server {
				t.Errorf("crashed %v, tracing %v", n.Status().LastRunCrashed, ct.Tracing)
			}
			fi, err := os.Lstat(path)
			if gone := tc.server && tc.traced; (err != nil) != gone || tc.traced && !gone && fi.Size() != 0 {
				t.Errorf("the file: %v, %v", fi, err)
			}
			for _, warning := range []string{reinstall, unused} {
				if strings.Contains(log.String(), warning) != (tc.warned == warning) {
					t.Errorf("warned of %q or not:\n%s", warning, log.String())
				}
			}
		})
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

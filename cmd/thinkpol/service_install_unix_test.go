//go:build unix

package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/service"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir/trusteddirtest"
)

// An install on a node without a config.json is refused without init's
// flags, before any of the host's tools runs, and with them writes the file
// before the first of them does; the file is one config check takes. An
// install refused for an agent run by hand, or for a binary directory others
// can change, writes none: the next up -no-config would be refused for it.
func TestServiceInstallWritesTheMissingConfig(t *testing.T) {
	state, _ := m0Node(t, "device-a")
	file := configPath(state)
	cfg := agent.Config{ConfigPath: file, DataDir: filepath.Join(state, "data"), CacheDir: filepath.Join(state, "cache")}
	root := trusteddirtest.TempDir(t)
	for _, dir := range []string{"run/systemd/system", "etc/systemd/system"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	exe := filepath.Join(root, "thinkpol")
	if err := os.WriteFile(exe, []byte("the binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	ran := 0
	var lockErr error
	in := service.Installer{
		Root: root, System: service.Systemd{}, Executable: exe, Out: &out,
		Run: func(_ context.Context, tool string, _ ...string) (string, error) {
			if ran++; ran == 1 {
				if _, err := os.Lstat(file); err != nil {
					t.Errorf("%s ran before config.json was written: %v", tool, err)
				}
			}
			return "", nil
		},
		Prepare:  func(init *agent.ConfigInit) (agent.Mode, string, error) { return agent.PrepareService(cfg, init) },
		LockHost: func() (func(), error) { return func() {}, lockErr },
	}
	install := func(args ...string) error {
		fs := flag.NewFlagSet("service install", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		config := agent.BindInitFlags(fs)
		if err := fs.Parse(args); err != nil {
			t.Fatal(err)
		}
		return in.Install(context.Background(), service.Options{Config: config})
	}
	if err := install(); exitCode(err) != exitConfig || !strings.Contains(err.Error(), "thinkpol config init") || ran != 0 {
		t.Fatalf("no file, no flags: %v, %d tools run", err, ran)
	}
	if _, err := os.Lstat(filepath.Join(root, service.UnitPath)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("refused, and a unit: %v", err)
	}
	refusedWithoutAFile := func(want string) {
		t.Helper()
		err := install("-mode", "network")
		if err == nil || !strings.Contains(err.Error(), want) || ran != 0 {
			t.Fatalf("got %v, %d tools run, want %q", err, ran, want)
		}
		if _, err := os.Lstat(file); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("refused (%s), and a config.json: %v", want, err)
		}
	}
	lockErr = agent.ErrAnotherAgent
	refusedWithoutAFile("outside the service")
	lockErr = nil
	binDir := filepath.Join(root, filepath.Dir(service.BinaryPath))
	if err := errors.Join(os.MkdirAll(binDir, 0o755), os.Chmod(binDir, 0o777)); err != nil {
		t.Fatal(err)
	}
	refusedWithoutAFile("others can change")
	if err := os.Chmod(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := install("-mode", "network"); err != nil || ran == 0 || !strings.Contains(out.String(), "wrote "+file) {
		t.Fatalf("no file, init's flags: %v, %d tools run, said\n%s", err, ran, &out)
	}
	mustRunCLI(t, "config", "check", "-config", file)
	if err := install(); err != nil {
		t.Fatalf("with the file: %v", err)
	}
}

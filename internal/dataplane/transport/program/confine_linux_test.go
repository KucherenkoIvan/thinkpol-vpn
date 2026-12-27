//go:build !android

package program_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	pluginv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/plugin/v1"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == program.ConfinedCommand {
		fmt.Fprintln(os.Stderr, program.RunConfined(os.Args[2]))
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// script is a program that only root can change and every user can run.
func script(t *testing.T, text string) string {
	t.Helper()
	dir, err := os.MkdirTemp("/run", "program-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "script")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+text+"\n"), 0o755); err != nil { //nolint:gosec // a program
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // its user runs it
		t.Fatal(err)
	}
	return path
}

// A host's plugin and one in a container on it have the same user, and the host sees
// both. Only without a PID namespace of the program's own is the user all there is to go by.
func TestARunEndsNobodyElsesProcesses(t *testing.T) {
	if os.Getenv("THINKPOL_LAB") == "" {
		t.Skip("needs the lab")
	}
	const uid = 2_000_310_099
	for name, namespace := range map[string]bool{"a namespace of its own": true, "none": false} {
		t.Run(name, func(t *testing.T) {
			other := exec.Command("cat")
			other.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: uid}}
			in, err := other.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			out, err := other.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := other.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = other.Process.Kill(); _ = other.Wait() }()

			path := script(t, "exit 3")
			p := &program.Program{Path: path, Dir: filepath.Join(filepath.Dir(path), "runs"), UID: uid, Log: slog.New(slog.NewTextHandler(t.Output(), nil))}
			ran := make(chan error)
			go func() {
				runtime.LockOSThread() // for good: what follows is this thread's alone
				if !namespace {
					dropSysAdmin(t)
				}
				ran <- p.Run(context.Background(), func(program.Dial, *pluginv1.DescribeResponse) error { return nil })
			}()
			t.Log(<-ran)

			_, _ = io.WriteString(in, "alive\n")
			said, _ := bufio.NewReader(out).ReadString('\n')
			if alive := said == "alive\n"; alive != namespace {
				t.Errorf("another process of the user survived: %v, want %v", alive, namespace)
			}
		})
	}
}

// dropSysAdmin leaves this thread as in a container.
func dropSysAdmin(t *testing.T) {
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var caps [2]unix.CapUserData
	if err := unix.Capget(&hdr, &caps[0]); err != nil {
		t.Error(err)
	}
	caps[0].Effective &^= 1 << unix.CAP_SYS_ADMIN
	if err := unix.Capset(&hdr, &caps[0]); err != nil {
		t.Error(err)
	}
}

func TestAProgramOfAKilledThinkpolDoesNotStart(t *testing.T) {
	for name, gone := range map[string]bool{"there": false, "gone": true} {
		t.Run(name, func(t *testing.T) {
			theirs, ours, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = theirs.Close(); _ = ours.Close() }()
			if gone {
				_ = ours.Close()
			}
			cmd := exec.Command("/proc/self/exe", program.ConfinedCommand, "/bin/true")
			cmd.Stdin, cmd.Stderr = theirs, t.Output()
			if err := cmd.Run(); (err != nil) != gone {
				t.Errorf("thinkpol %s: %v", name, err)
			}
		})
	}
}

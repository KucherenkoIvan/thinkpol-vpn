//go:build linux || darwin

package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
)

// A fake thinkpol binary is a file whose content says what it is:
// "thinkpol <version> <os/arch> <behaviour>". Its `version` prints the
// first three as `thinkpol version` does (a "noexec" one fails, as a
// binary for another OS does); its `service install` is the real
// Installer's, on the fake host, copying that file; and the agent it runs
// once installed and started behaves as the behaviour says:
//
//   - works: answers as the member left it (connected or not; a server
//     serving with its workers ready);
//   - never-connects: answers, but a device stays connecting and a
//     server's workers never get ready;
//   - wont-start: never answers (the service restarts it forever);
//   - dies-soon: answers as it should for two reads, then is gone;
//   - other-cli: isn't thinkpol: its `version` prints something else.
func fakeBinary(version, platform, behaviour string) []byte {
	return []byte(strings.Join([]string{"thinkpol", version, platform, behaviour}, " "))
}

// updateHost is a fake host with a service installed from a fake binary,
// and the agent that binary runs.
type updateHost struct {
	*fakeHost
	sys System
	up  Updater
	out *bytes.Buffer

	mu sync.Mutex
	// The member's state: a device connected or not; a server's spaces.
	mode      agent.Mode
	connected bool
	spaces    []string
	// installs counts the `service install` runs; reads the agent's reads
	// since the binary it runs last changed.
	installs, reads int
	ranBinary       []byte
}

func newUpdateHost(t *testing.T, sys System, installed []byte) *updateHost {
	h := &updateHost{fakeHost: newFakeHost(t), sys: sys, out: &bytes.Buffer{}, mode: agent.ModeDevice, connected: true}
	h.up = Updater{
		Root: h.root, System: sys, Binary: h.binary, Agent: h.agent, Platform: "linux/amd64",
		Wait: 400 * time.Millisecond, Settle: 30 * time.Millisecond, Poll: 2 * time.Millisecond, Out: h.out,
	}
	first := h.candidate("first", installed)
	if _, err := h.binary(context.Background(), first, "service", "install"); err != nil {
		t.Fatal(err)
	}
	h.out.Reset()
	h.installs = 0
	return h
}

// candidate writes a fake binary where a member put it.
func (h *updateHost) candidate(name string, content []byte) string {
	p := filepath.Join(h.root, "home", "alice", name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(p, content, 0o755); err != nil {
		h.t.Fatal(err)
	}
	return p
}

func (h *updateHost) binary(ctx context.Context, path string, args ...string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	f := strings.Fields(string(data))
	if len(f) != 4 || f[0] != "thinkpol" {
		return "", fmt.Errorf("%s: not a fake binary: %q", path, data)
	}
	switch strings.Join(args, " ") {
	case "version":
		switch f[3] {
		case "noexec":
			return "", fmt.Errorf("fork/exec %s: exec format error", path)
		case "other-cli":
			return "other 1.0\n", nil
		}
		return fmt.Sprintf("thinkpol %s go1.26.0 %s\n", f[1], f[2]), nil
	case "service install":
		in, out := h.installer(h.sys)
		in.Executable = path
		h.mu.Lock()
		h.installs++
		h.mu.Unlock()
		err := in.Install(ctx, Options{})
		return out.String(), err
	}
	return "", fmt.Errorf("%s %v: unexpected", path, args)
}

// running says whether the service manager runs the agent now.
func (h *updateHost) running() bool {
	h.fakeHost.mu.Lock()
	defer h.fakeHost.mu.Unlock()
	if _, ok := h.sys.(Launchd); ok {
		return h.loaded
	}
	return h.unitRunning != nil
}

// errRefused is the fake agent's local API not answering.
var errRefused = errors.New("connection refused")

func (h *updateHost) agent(context.Context) (AgentState, error) {
	refused := errRefused
	if !h.running() {
		return AgentState{}, refused
	}
	bin, _, _ := h.file(BinaryPath)
	h.mu.Lock()
	defer h.mu.Unlock()
	if !bytes.Equal(bin, h.ranBinary) {
		h.ranBinary, h.reads = bin, 0
	}
	h.reads++
	f := strings.Fields(string(bin))
	st := AgentState{Version: f[1], Mode: h.mode}
	switch f[3] {
	case "wont-start":
		return AgentState{}, refused
	case "dies-soon":
		if h.reads > 2 {
			return AgentState{}, refused
		}
	}
	works := f[3] != "never-connects"
	switch {
	case h.mode == agent.ModeServer:
		st.Connection = agent.Serving
		if works {
			st.ReadySpaces = h.spaces
		}
	case h.connected && works:
		st.Connection = agent.Connected
	case h.connected:
		st.Connection = agent.Connecting
	}
	return st, nil
}

// installed is the binary the service runs, and the previous one (nil:
// none).
func (h *updateHost) installed() (bin, previous []byte) {
	bin, _, _ = h.file(BinaryPath)
	previous, _, _ = h.file(PreviousPath)
	return bin, previous
}

// noStaging checks the update left none of its own files behind.
func (h *updateHost) noStaging() {
	h.t.Helper()
	for _, p := range []string{stagedPath, keptPath} {
		if _, _, ok := h.file(p); ok {
			h.t.Errorf("%s is left behind", p)
		}
	}
}

var managers = map[string]System{"systemd": Systemd{}, "launchd": Launchd{}}

func TestAnUpdateToABinaryThatWorksHolds(t *testing.T) {
	v1, v2 := fakeBinary("v1", "linux/amd64", "works"), fakeBinary("v2", "linux/amd64", "works")
	for name, sys := range managers {
		t.Run(name, func(t *testing.T) {
			h := newUpdateHost(t, sys, v1)
			def, _, _ := h.file(sys.DefinitionPath())
			if err := h.up.Update(context.Background(), h.candidate("v2", v2), false); err != nil {
				t.Fatalf("%v\n%s", err, h.out)
			}
			bin, prev := h.installed()
			if !bytes.Equal(bin, v2) || !bytes.Equal(prev, v1) {
				t.Fatalf("installed %q, previous %q", bin, prev)
			}
			_, mode, _ := h.file(PreviousPath)
			if mode.Perm() != 0o755 {
				t.Fatalf("the previous binary's mode %v, want the installed one's", mode)
			}
			if now, _, _ := h.file(sys.DefinitionPath()); !bytes.Equal(now, def) {
				t.Fatalf("the definition changed:\n%s", now)
			}
			if st, err := h.agent(context.Background()); err != nil || st.Connection != agent.Connected || st.Version != "v2" {
				t.Fatalf("the agent: %+v, %v", st, err)
			}
			h.noStaging()
			if !strings.Contains(h.out.String(), "update: v1 → v2\n") || !strings.Contains(h.out.String(), "update done: the agent runs v2, back") {
				t.Fatalf("said:\n%s", h.out)
			}
		})
	}
}

func TestAFailedUpdatePutsTheInstalledBinaryBack(t *testing.T) {
	v1 := fakeBinary("v1", "linux/amd64", "works")
	for _, behaviour := range []string{"wont-start", "never-connects", "dies-soon"} {
		for _, mode := range []agent.Mode{agent.ModeDevice, agent.ModeServer} {
			for name, sys := range managers {
				t.Run(behaviour+"/"+string(mode)+"/"+name, func(t *testing.T) {
					h := newUpdateHost(t, sys, v1)
					h.mode, h.spaces = mode, []string{"space-a"}
					// An earlier update's previous binary stays the previous.
					older := fakeBinary("v0", "linux/amd64", "works")
					if err := os.WriteFile(filepath.Join(h.root, PreviousPath), older, 0o755); err != nil {
						t.Fatal(err)
					}
					v2 := fakeBinary("v2", "linux/amd64", behaviour)
					err := h.up.Update(context.Background(), h.candidate("v2", v2), false)
					if err == nil || !strings.Contains(err.Error(), "rolled back") || !strings.Contains(err.Error(), "wasn't back as it was") {
						t.Fatalf("got %v, want a rollback\n%s", err, h.out)
					}
					// The agent's error is told, not wrapped: the CLI's exit
					// status is the update's failure, not the service down.
					if errors.Is(err, errRefused) {
						t.Fatalf("the rollback's error wraps the agent's: %v", err)
					}
					bin, prev := h.installed()
					if !bytes.Equal(bin, v1) || !bytes.Equal(prev, older) {
						t.Fatalf("installed %q, previous %q", bin, prev)
					}
					st, err := h.agent(context.Background())
					want := agent.Connected
					if mode == agent.ModeServer {
						want = agent.Serving
					}
					if err != nil || st.Connection != want || st.Version != "v1" {
						t.Fatalf("the agent after the rollback: %+v, %v", st, err)
					}
					h.noStaging()
				})
			}
		}
	}
}

func TestRollbackToggles(t *testing.T) {
	v1, v2 := fakeBinary("v1", "linux/amd64", "works"), fakeBinary("v2", "linux/amd64", "works")
	h := newUpdateHost(t, Systemd{}, v1)
	ctx := context.Background()
	if err := h.up.Update(ctx, h.candidate("v2", v2), false); err != nil {
		t.Fatal(err)
	}
	for i, want := range [][2][]byte{{v1, v2}, {v2, v1}} {
		h.out.Reset()
		if err := h.up.Rollback(ctx); err != nil {
			t.Fatalf("rollback %d: %v\n%s", i, err, h.out)
		}
		if bin, prev := h.installed(); !bytes.Equal(bin, want[0]) || !bytes.Equal(prev, want[1]) {
			t.Fatalf("rollback %d: installed %q, previous %q", i, bin, prev)
		}
		h.noStaging()
	}
	if !strings.Contains(h.out.String(), "rollback: v1 → v2\n") {
		t.Fatalf("said:\n%s", h.out)
	}
}

// A rollback is waited on as an update is: one to a previous binary that
// doesn't come back puts the installed one back.
func TestAFailedRollbackPutsTheInstalledBinaryBack(t *testing.T) {
	v2 := fakeBinary("v2", "linux/amd64", "works")
	h := newUpdateHost(t, Systemd{}, v2)
	broken := fakeBinary("v1", "linux/amd64", "wont-start")
	if err := os.WriteFile(filepath.Join(h.root, PreviousPath), broken, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := h.up.Rollback(context.Background()); err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("got %v\n%s", err, h.out)
	}
	if bin, prev := h.installed(); !bytes.Equal(bin, v2) || !bytes.Equal(prev, broken) {
		t.Fatalf("installed %q, previous %q", bin, prev)
	}
	h.noStaging()
}

// A member who left the device disconnected gets it back disconnected: a
// connected one wouldn't be "back as it was".
func TestBackAsItWasIsTheMembersState(t *testing.T) {
	h := newUpdateHost(t, Systemd{}, fakeBinary("v1", "linux/amd64", "works"))
	h.connected = false
	if err := h.up.Update(context.Background(), h.candidate("v2", fakeBinary("v2", "linux/amd64", "works")), false); err != nil {
		t.Fatalf("%v\n%s", err, h.out)
	}
	for _, tc := range []struct {
		before, now AgentState
		known       bool
		back        bool
	}{
		{AgentState{Mode: agent.ModeDevice, Connection: agent.Disconnected}, AgentState{Mode: agent.ModeDevice, Connection: agent.Connected}, true, false},
		{AgentState{Mode: agent.ModeDevice, Connection: agent.Connecting}, AgentState{Mode: agent.ModeDevice, Connection: agent.Connected}, true, true},
		{AgentState{Mode: agent.ModeDevice, Connection: agent.Connected}, AgentState{Mode: agent.ModeServer, Connection: agent.Serving}, true, false},
		{AgentState{Mode: agent.ModeDevice, Connection: agent.Connecting}, AgentState{Mode: agent.ModeServer, Connection: agent.Connecting}, true, false},
		{AgentState{Mode: agent.ModeServer, Connection: agent.Serving, ReadySpaces: []string{"a", "b"}},
			AgentState{Mode: agent.ModeServer, Connection: agent.Serving, ReadySpaces: []string{"b"}}, true, false},
		{AgentState{}, AgentState{Mode: agent.ModeDevice, Connection: agent.Disconnected}, false, true},
		{AgentState{}, AgentState{Mode: agent.ModeDevice, Version: "v0"}, false, false},
	} {
		if err := back(tc.before, tc.known, tc.now, "v2"); (err == nil) != tc.back {
			t.Errorf("before %+v (known %v), now %+v: %v, want back %v", tc.before, tc.known, tc.now, err, tc.back)
		}
	}
}

// An agent that didn't answer before the update is waited on only until
// it answers.
func TestAnAgentThatDidntAnswerIsWaitedOnUntilItAnswers(t *testing.T) {
	h := newUpdateHost(t, Systemd{}, fakeBinary("v1", "linux/amd64", "wont-start"))
	if err := h.up.Update(context.Background(), h.candidate("v2", fakeBinary("v2", "linux/amd64", "works")), false); err != nil {
		t.Fatalf("%v\n%s", err, h.out)
	}
	if !strings.Contains(h.out.String(), "waits only for it to answer") {
		t.Fatalf("said:\n%s", h.out)
	}
}

func TestAnUpdateThatCantInstallAndCantPutBackSaysBoth(t *testing.T) {
	h := newUpdateHost(t, Systemd{}, fakeBinary("v1", "linux/amd64", "works"))
	h.failNext["systemctl restart"] = 2
	err := h.up.Update(context.Background(), h.candidate("v2", fakeBinary("v2", "linux/amd64", "works")), false)
	if err == nil || !strings.Contains(err.Error(), "putting the binary it replaced back failed too") {
		t.Fatalf("got %v\n%s", err, h.out)
	}
	h.noStaging()
}

func TestUpdateRefusesBeforeChangingAnything(t *testing.T) {
	v1 := fakeBinary("v1", "linux/amd64", "works")
	for name, tc := range map[string]struct {
		candidate []byte
		rollback  bool
		setup     func(*updateHost)
		want      string
	}{
		"no service": {candidate: fakeBinary("v2", "linux/amd64", "works"), want: "not installed",
			setup: func(h *updateHost) { _ = os.Remove(filepath.Join(h.root, h.sys.DefinitionPath())) }},
		"no binary installed": {candidate: fakeBinary("v2", "linux/amd64", "works"), want: "not installed",
			setup: func(h *updateHost) { _ = os.Remove(filepath.Join(h.root, BinaryPath)) }},
		"a binary that doesn't run": {candidate: fakeBinary("v2", "linux/amd64", "noexec"), want: "doesn't run here"},
		"not a thinkpol binary":     {candidate: fakeBinary("v2", "linux/amd64", "other-cli"), want: "isn't thinkpol's"},
		"another platform":          {candidate: fakeBinary("v2", "linux/arm64", "works"), want: "built for linux/arm64, the service runs linux/amd64"},
		"the installed binary":      {candidate: v1, want: "is the installed binary"},
		"rollback with no previous": {rollback: true, want: "no previous binary"},
		"rollback to a previous that doesn't run": {rollback: true, want: "doesn't run here",
			setup: func(h *updateHost) {
				_ = os.WriteFile(filepath.Join(h.root, PreviousPath), fakeBinary("v0", "linux/amd64", "noexec"), 0o755)
			}},
		"rollback to the installed binary": {rollback: true, want: "is the installed binary",
			setup: func(h *updateHost) { _ = os.WriteFile(filepath.Join(h.root, PreviousPath), v1, 0o755) }},
	} {
		t.Run(name, func(t *testing.T) {
			h := newUpdateHost(t, Systemd{}, v1)
			if tc.setup != nil {
				tc.setup(h)
			}
			bin, prev := h.installed()
			var err error
			if tc.rollback {
				err = h.up.Rollback(context.Background())
			} else {
				err = h.up.Update(context.Background(), h.candidate("v2", tc.candidate), false)
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			if nb, np := h.installed(); !bytes.Equal(nb, bin) || !bytes.Equal(np, prev) || h.installs != 0 {
				t.Fatalf("changed: installed %q, previous %q, %d installs", nb, np, h.installs)
			}
			h.noStaging()
		})
	}
}

// -force installs the installed binary again, as an update.
func TestForceInstallsTheSameBinaryAgain(t *testing.T) {
	v1 := fakeBinary("v1", "linux/amd64", "works")
	h := newUpdateHost(t, Systemd{}, v1)
	if err := h.up.Update(context.Background(), h.candidate("v1", v1), true); err != nil {
		t.Fatalf("%v\n%s", err, h.out)
	}
	if bin, prev := h.installed(); !bytes.Equal(bin, v1) || !bytes.Equal(prev, v1) || h.installs != 1 {
		t.Fatalf("installed %q, previous %q, %d installs", bin, prev, h.installs)
	}
	if !strings.Contains(h.out.String(), "v1 → v1 (the same binary)") {
		t.Fatalf("said:\n%s", h.out)
	}
}

// A binary the installed one doesn't say the platform of is checked
// against this host's.
func TestTheHostsPlatformDecidesWhenTheInstalledBinaryDoesntSay(t *testing.T) {
	h := newUpdateHost(t, Systemd{}, fakeBinary("v1", "linux/amd64", "noexec"))
	h.up.Platform = "darwin/arm64"
	err := h.up.Update(context.Background(), h.candidate("v2", fakeBinary("v2", "linux/amd64", "works")), false)
	if err == nil || !strings.Contains(err.Error(), "the service runs darwin/arm64") {
		t.Fatalf("got %v", err)
	}
}

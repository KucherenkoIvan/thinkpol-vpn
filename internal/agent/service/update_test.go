//go:build linux || darwin

package service

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir/trusteddirtest"
)

// A fake thinkpol binary is a file whose content says what it is:
// "thinkpol <version> <os/arch> <behaviour>". Its `version` prints the
// first three as `thinkpol version` does (a "noexec" one fails, as a
// binary for another OS does); its `service install` is the real
// Installer's, on the fake host, copying that file (a run whose context
// is done is killed, as exec.CommandContext's child would be); and the
// agent it runs once installed and started behaves as the behaviour says:
//
//   - works: answers as the member left it (connected or not; a server
//     serving with its workers ready);
//   - other-unit: works, and installs a definition of its own (another
//     crash trace path), as a version whose unit changed would;
//   - never-connects: answers, but a device stays connecting and a
//     server's workers never get ready;
//   - wont-start: never answers (the service restarts it forever);
//   - dies-soon: answers as it should for two reads, then is gone;
//   - crashed: answers as it should, but says its last run crashed, as
//     one that crash-loops slower than the settle does from its second run;
//   - restarts-workers: a server whose workers are started again at every
//     read;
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
	// refuseInstall, when set, makes the `service install` of the binary
	// at a path (under the root) fail before it changes anything; down
	// makes the agent of a binary not answer; onRead runs at each read of
	// the agent.
	refuseInstall func(path string) bool
	// ready, when set, is an install's check of the node (Installer.Prepare).
	ready  func(*agent.ConfigInit) (agent.Mode, string, error)
	down   func(bin []byte) bool
	onRead func()
}

func newUpdateHost(t *testing.T, sys System, installed []byte) *updateHost {
	t.Helper()
	h := &updateHost{fakeHost: newFakeHost(t), sys: sys, out: &bytes.Buffer{}, mode: agent.ModeDevice, connected: true}
	h.up = Updater{
		Installer: Installer{rename: h.rename, remove: h.remove, Root: h.root, System: h.system(sys), CrashTrace: testCrashTrace, Out: h.out},
		RunBinary: func(ctx context.Context, _ *os.File, path string, args ...string) (string, error) {
			return h.binary(ctx, path, args...)
		},
		ReadAgent: h.agent, Platform: "linux/amd64",
		Wait: 400 * time.Millisecond, Settle: 30 * time.Millisecond, Poll: 2 * time.Millisecond,
	}
	first := h.candidate("first", installed)
	if _, err := h.binary(context.Background(), first, "service", "install", "-user="); err != nil {
		t.Fatal(err)
	}
	h.out.Reset()
	h.installs = 0
	return h
}

// candidate writes a fake binary where a member put it.
func (h *updateHost) candidate(name string, content []byte) string {
	h.t.Helper()
	p := filepath.Join(h.root, "home", "alice", name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(p, content, 0o755); err != nil {
		h.t.Fatal(err)
	}
	return p
}

// write puts content at p under the root, 0755.
func (h *updateHost) write(p string, content []byte) {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.root, p), content, 0o755); err != nil {
		h.t.Fatal(err)
	}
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
	switch cmd := strings.Join(args, " "); cmd {
	case "version":
		switch f[3] {
		case "noexec":
			return "", fmt.Errorf("fork/exec %s: exec format error", path)
		case "other-cli":
			return "other 1.0\n", nil
		}
		return fmt.Sprintf("thinkpol %s go1.26.0 %s\n", f[1], f[2]), nil
	case "service install", "service install -user=":
		if err := ctx.Err(); err != nil {
			return "", fmt.Errorf("%s service install: signal: killed (%w)", path, err)
		}
		h.mu.Lock()
		h.installs++
		refuse := h.refuseInstall != nil && h.refuseInstall(strings.TrimPrefix(path, h.root))
		h.mu.Unlock()
		if refuse {
			return "", fmt.Errorf("%s service install: refused on purpose", path)
		}
		in, out := h.installer(h.sys)
		in.Executable = path
		if h.ready != nil {
			in.Prepare = h.ready
		}
		if f[3] == "other-unit" {
			in.CrashTrace = testCrashTrace + ".other"
		}
		var opts Options
		if cmd == "service install" {
			opts.User = "whoever-runs-it"
		}
		err := in.Install(ctx, opts)
		return out.String(), err
	}
	return "", fmt.Errorf("%s %v: unexpected", path, args)
}

// running says whether the service manager runs the agent now.
func (h *updateHost) running() bool {
	h.fakeHost.mu.Lock()
	defer h.fakeHost.mu.Unlock()
	switch h.sys.(type) {
	case Launchd:
		return h.loaded
	case SCM:
		return h.service != nil && h.service.State == scmRunning
	}
	return h.unitRunning != nil
}

// errRefused is the fake agent's local API not answering.
var errRefused = errors.New("connection refused")

func (h *updateHost) agent(context.Context) (AgentState, error) {
	if h.onRead != nil {
		h.onRead()
	}
	refused := errRefused
	if !h.running() {
		return AgentState{}, refused
	}
	bin, _, _ := h.file(BinaryPath)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.down != nil && h.down(bin) {
		return AgentState{}, refused
	}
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
	case "crashed":
		st.Crashed = true
	case "restarts-workers":
		st.WorkerStarts = uint64(h.reads)
	}
	works := f[3] != "never-connects"
	switch {
	case h.mode == agent.ModeServer:
		st.Connection = agent.ConnectionServing
		if works {
			st.ReadySpaces = h.spaces
		}
	case h.connected && works:
		st.Connection = agent.ConnectionRunning
	case h.connected:
		st.Connection = agent.ConnectionStarting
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

// expect checks the installed and the previous binary.
func (h *updateHost) expect(bin, previous []byte) {
	h.t.Helper()
	if b, p := h.installed(); !bytes.Equal(b, bin) || !bytes.Equal(p, previous) {
		h.t.Fatalf("installed %q, previous %q; want %q, %q\n%s", b, p, bin, previous, h.out)
	}
}

// noStaging checks the update left none of its own files behind but its
// lock, with no run recorded.
func (h *updateHost) noStaging() {
	h.t.Helper()
	if m := h.groups[Group]; len(m) > 0 {
		h.t.Fatalf("an update let %v use the local API", m)
	}
	left := append(h.up.Installer.binaryFiles(stagedPattern), h.up.Installer.binaryFiles(displacedPattern)...)
	if _, _, ok := h.file(asidePath); ok {
		left = append(left, asidePath)
	}
	if len(left) > 0 {
		h.t.Errorf("left behind: %v", left)
	}
	if j, _, _ := h.file(journalPath); len(j) != 0 {
		h.t.Errorf("%s records %q", journalPath, j)
	}
}

var managers = map[string]System{"systemd": Systemd{}, "launchd": Launchd{}, "windows": SCM{}}

func TestAnUpdateToABinaryThatWorksHolds(t *testing.T) {
	v1, v2 := fakeBinary("v1", "linux/amd64", "works"), fakeBinary("v2", "linux/amd64", "works")
	for name, sys := range managers {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newUpdateHost(t, sys, v1)
				def, _, _ := h.file(sys.DefinitionPath())
				if err := h.up.Update(context.Background(), h.candidate("v2", v2), false); err != nil {
					t.Fatalf("%v\n%s", err, h.out)
				}
				h.expect(v2, v1)
				_, mode, _ := h.file(PreviousPath)
				if mode.Perm() != 0o755 {
					t.Fatalf("the previous binary's mode %v, want the installed one's", mode)
				}
				if now, _, _ := h.file(sys.DefinitionPath()); !bytes.Equal(now, def) {
					t.Fatalf("the definition changed:\n%s", now)
				}
				if st, err := h.agent(context.Background()); err != nil || st.Connection != agent.ConnectionRunning || st.Version != "v2" {
					t.Fatalf("the agent: %+v, %v", st, err)
				}
				h.noStaging()
				if !strings.Contains(h.out.String(), "update: v1 → v2\n") || !strings.Contains(h.out.String(), "update done: the agent runs v2, back") {
					t.Fatalf("said:\n%s", h.out)
				}
			})
		})
	}
}

func TestAFailedUpdatePutsTheInstalledBinaryBack(t *testing.T) {
	v1 := fakeBinary("v1", "linux/amd64", "works")
	for _, behaviour := range []string{"wont-start", "never-connects", "dies-soon", "crashed"} {
		for _, mode := range []agent.Mode{agent.ModeDevice, agent.ModeServer} {
			for name, sys := range managers {
				t.Run(behaviour+"/"+string(mode)+"/"+name, func(t *testing.T) {
					t.Parallel() // it waits for the disk
					synctest.Test(t, func(t *testing.T) {
						h := newUpdateHost(t, sys, v1)
						h.mode, h.spaces = mode, []string{"space-a"}
						// An earlier update's previous binary stays the previous.
						older := fakeBinary("v0", "linux/amd64", "works")
						h.write(PreviousPath, older)
						v2 := fakeBinary("v2", "linux/amd64", behaviour)
						err := h.up.Update(context.Background(), h.candidate("v2", v2), false)
						if err == nil || !strings.Contains(err.Error(), "rolled back") || !strings.Contains(err.Error(), "wasn't back as it was") {
							t.Fatalf("got %v, want a rollback\n%s", err, h.out)
						}
						// The agent's error is told, not wrapped: the CLI's exit
						// status is the update's failure, not the service down.
						if errors.Is(err, errRefused) || errors.Is(err, ErrNotBack) {
							t.Fatalf("the rollback's error wraps the agent's or says the node isn't back: %v", err)
						}
						h.expect(v1, older)
						st, err := h.agent(context.Background())
						want := agent.ConnectionRunning
						if mode == agent.ModeServer {
							want = agent.ConnectionServing
						}
						if err != nil || st.Connection != want || st.Version != "v1" {
							t.Fatalf("the agent after the rollback: %+v, %v", st, err)
						}
						h.noStaging()
					})
				})
			}
		}
	}
}

// A server whose workers keep being started again isn't back, however
// long each stays ready.
func TestAnUpdateWhoseWorkersRestartIsntTaken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newUpdateHost(t, Systemd{}, fakeBinary("v1", "linux/amd64", "works"))
		h.mode, h.spaces = agent.ModeServer, []string{"space-a"}
		err := h.up.Update(context.Background(), h.candidate("v2", fakeBinary("v2", "linux/amd64", "restarts-workers")), false)
		if err == nil || !strings.Contains(err.Error(), "rolled back") || !strings.Contains(err.Error(), "hadn't stayed so") {
			t.Fatalf("got %v, want a rollback\n%s", err, h.out)
		}
	})
}

func TestRollbackToggles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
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
			h.expect(want[0], want[1])
			h.noStaging()
		}
		if !strings.Contains(h.out.String(), "rollback: v1 → v2\n") {
			t.Fatalf("said:\n%s", h.out)
		}
	})
}

// Each binary installs itself: a rollback to a binary whose definition
// differs writes that binary's definition back.
func TestARollbackPutsBackTheOldBinarysDefinition(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newUpdateHost(t, Systemd{}, fakeBinary("v1", "linux/amd64", "works"))
		old, _, _ := h.file(UnitPath)
		if err := h.up.Update(context.Background(), h.candidate("v2", fakeBinary("v2", "linux/amd64", "other-unit")), false); err != nil {
			t.Fatalf("%v\n%s", err, h.out)
		}
		if now, _, _ := h.file(UnitPath); bytes.Equal(now, old) || !bytes.Contains(now, []byte(testCrashTrace+".other")) {
			t.Fatalf("the new binary's definition isn't installed:\n%s", now)
		}
		if err := h.up.Rollback(context.Background()); err != nil {
			t.Fatalf("%v\n%s", err, h.out)
		}
		if now, _, _ := h.file(UnitPath); !bytes.Equal(now, old) {
			t.Fatalf("the old binary's definition isn't back:\n%s", now)
		}
	})
}

// A rollback is waited on as an update is: one to a previous binary that
// doesn't come back puts the installed one back.
func TestAFailedRollbackPutsTheInstalledBinaryBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v2 := fakeBinary("v2", "linux/amd64", "works")
		h := newUpdateHost(t, Systemd{}, v2)
		broken := fakeBinary("v1", "linux/amd64", "wont-start")
		h.write(PreviousPath, broken)
		if err := h.up.Rollback(context.Background()); err == nil || !strings.Contains(err.Error(), "rolled back") {
			t.Fatalf("got %v\n%s", err, h.out)
		}
		h.expect(v2, broken)
		h.noStaging()
	})
}

// A member who left the device disconnected gets it back disconnected.
func TestAnUpdateKeepsADisconnectedDeviceDisconnected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newUpdateHost(t, Systemd{}, fakeBinary("v1", "linux/amd64", "works"))
		h.connected = false
		if err := h.up.Update(context.Background(), h.candidate("v2", fakeBinary("v2", "linux/amd64", "works")), false); err != nil {
			t.Fatalf("%v\n%s", err, h.out)
		}
		if st, err := h.agent(context.Background()); err != nil || st.Connection != agent.ConnectionStopped {
			t.Fatalf("the agent: %+v, %v", st, err)
		}
	})
}

// backCase is one row of notBackReason's tests: the agent before (known:
// read), now, and whether the binary was installed for this wait.
type backCase struct {
	before, now AgentState
	known       bool
	installed   bool
	back        bool
}

func checkBack(t *testing.T, cases map[string]backCase) {
	t.Helper()
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if err := notBackReason(tc.before, tc.known, tc.now, "v2", tc.installed); (err == nil) != tc.back {
				t.Errorf("before %+v (known %v), now %+v: %v, want back %v", tc.before, tc.known, tc.now, err, tc.back)
			}
		})
	}
}

func device(c agent.ConnectionState) AgentState {
	return AgentState{Mode: agent.ModeDevice, Connection: c}
}

// A device is back as the member left it: running or stopped as it was; one
// still on its way up may come back anything but stopped; never as a server.
func TestBackAsItWasIsTheDevicesTunnel(t *testing.T) {
	checkBack(t, map[string]backCase{
		"running comes back running":  {before: device(agent.ConnectionRunning), now: device(agent.ConnectionRunning), known: true, back: true},
		"stopped comes back stopped":  {before: device(agent.ConnectionStopped), now: device(agent.ConnectionStopped), known: true, back: true},
		"stopped comes back running":  {before: device(agent.ConnectionStopped), now: device(agent.ConnectionRunning), known: true},
		"running comes back starting": {before: device(agent.ConnectionRunning), now: device(agent.ConnectionStarting), known: true},
		"starting comes back running": {before: device(agent.ConnectionStarting), now: device(agent.ConnectionRunning), known: true, back: true},
		"a device comes back a server": {before: device(agent.ConnectionRunning), now: AgentState{Mode: agent.ModeServer, Connection: agent.ConnectionServing},
			known: true},
		"starting comes back a server starting": {before: device(agent.ConnectionStarting), now: AgentState{Mode: agent.ModeServer, Connection: agent.ConnectionStarting},
			known: true},
	})
}

// A server is back serving with every worker that was ready ready again.
func TestBackAsItWasIsTheServersReadyWorkers(t *testing.T) {
	server := func(ready ...string) AgentState {
		return AgentState{Mode: agent.ModeServer, Connection: agent.ConnectionServing, ReadySpaces: ready}
	}
	checkBack(t, map[string]backCase{
		"every ready worker ready again":   {before: server("a", "b"), now: server("b", "a"), known: true, back: true},
		"a ready worker isn't ready again": {before: server("a", "b"), now: server("b"), known: true},
		"one more worker ready":            {before: server("a"), now: server("a", "b"), known: true, back: true},
	})
}

// An agent that wasn't read before is back once it answers, running the
// new version (any, if it doesn't say); one that crashed since the binary
// was installed, or since before, isn't.
func TestBackAsItWasIsTheVersionAndNoCrash(t *testing.T) {
	crashed := AgentState{Mode: agent.ModeDevice, Connection: agent.ConnectionRunning, Crashed: true}
	checkBack(t, map[string]backCase{
		"unknown before, answering":              {now: device(agent.ConnectionStopped), back: true},
		"unknown before, another version":        {now: AgentState{Mode: agent.ModeDevice, Version: "v0"}},
		"another version":                        {before: device(agent.ConnectionRunning), now: AgentState{Mode: agent.ModeDevice, Connection: agent.ConnectionRunning, Version: "v1"}, known: true},
		"no version reported":                    {before: device(agent.ConnectionRunning), now: device(agent.ConnectionRunning), known: true, back: true},
		"crashed since the install":              {before: device(agent.ConnectionRunning), now: crashed, known: true, installed: true},
		"crashed, and had before, not installed": {before: crashed, now: crashed, known: true, back: true},
		"crashed, not before, not installed":     {before: device(agent.ConnectionRunning), now: crashed, known: true},
	})
}

// An agent that didn't answer before the update is waited on only until
// it answers.
func TestAnAgentThatDidntAnswerIsWaitedOnUntilItAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newUpdateHost(t, Systemd{}, fakeBinary("v1", "linux/amd64", "wont-start"))
		if err := h.up.Update(context.Background(), h.candidate("v2", fakeBinary("v2", "linux/amd64", "works")), false); err != nil {
			t.Fatalf("%v\n%s", err, h.out)
		}
		if !strings.Contains(h.out.String(), "waits only for it to answer") {
			t.Fatalf("said:\n%s", h.out)
		}
	})
}

// The new binary installed and failing, then the old one installed again
// and failing to start too: the node isn't back, but the old binary is
// installed again and the previous as it was.
func TestAnUpdateThatCantInstallAndCantPutBackSaysBoth(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v1, older := fakeBinary("v1", "linux/amd64", "works"), fakeBinary("v0", "linux/amd64", "works")
		h := newUpdateHost(t, Systemd{}, v1)
		h.write(PreviousPath, older)
		h.failNext["systemctl restart"] = 2
		err := h.up.Update(context.Background(), h.candidate("v2", fakeBinary("v2", "linux/amd64", "works")), false)
		if !errors.Is(err, ErrNotBack) || !strings.Contains(err.Error(), "installed again, but its agent isn't back either") {
			t.Fatalf("got %v\n%s", err, h.out)
		}
		h.expect(v1, older)
		h.noStaging()
	})
}

// The old binary installed again, but its agent doesn't come back either.
func TestAPutBackWhoseAgentIsntBackSaysSo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v1, older := fakeBinary("v1", "linux/amd64", "works"), fakeBinary("v0", "linux/amd64", "works")
		h := newUpdateHost(t, Systemd{}, v1)
		h.write(PreviousPath, older)
		h.up.step = func(name string) {
			if name == "installed" {
				h.down = func(bin []byte) bool { return bytes.Equal(bin, v1) }
			}
		}
		err := h.up.Update(context.Background(), h.candidate("v2", fakeBinary("v2", "linux/amd64", "wont-start")), false)
		if !errors.Is(err, ErrNotBack) || !strings.Contains(err.Error(), "its agent isn't back either") {
			t.Fatalf("got %v\n%s", err, h.out)
		}
		h.expect(v1, older)
		h.noStaging()
	})
}

// The replaced binary's own install failing before it changes anything
// (its group, its node check) leaves the new binary installed, the
// replaced one's bytes safe as the previous, and the run recorded: a
// rollback puts the replaced one back.
func TestAPutBackThatFailsKeepsTheReplacedBinary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v1, older := fakeBinary("v1", "linux/amd64", "works"), fakeBinary("v0", "linux/amd64", "works")
		v2 := fakeBinary("v2", "linux/amd64", "wont-start")
		h := newUpdateHost(t, Systemd{}, v1)
		h.write(PreviousPath, older)
		h.refuseInstall = func(p string) bool { return p == PreviousPath }
		err := h.up.Update(context.Background(), h.candidate("v2", v2), false)
		if !errors.Is(err, ErrNotBack) || !strings.Contains(err.Error(), "putting the binary it replaced back failed too") || !strings.Contains(err.Error(), PreviousPath) {
			t.Fatalf("got %v\n%s", err, h.out)
		}
		h.expect(v2, v1)
		h.refuseInstall = nil
		if err := h.up.Update(context.Background(), h.candidate("v3", fakeBinary("v3", "linux/amd64", "works")), false); err == nil || !strings.Contains(err.Error(), "interrupted") {
			t.Fatalf("an update after it: %v, want a refusal naming the interrupted one", err)
		}
		h.expect(v2, v1)
		if err := h.up.Rollback(context.Background()); err != nil {
			t.Fatalf("%v\n%s", err, h.out)
		}
		h.expect(v1, v2)
		h.noStaging()
	})
}

// A candidate whose install refuses before it replaces anything leaves
// the agent running as it was: it isn't installed again, and the update
// doesn't say putting it back failed.
func TestARefusedInstallLeavesTheAgentAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v1, older := fakeBinary("v1", "linux/amd64", "works"), fakeBinary("v0", "linux/amd64", "works")
		h := newUpdateHost(t, Systemd{}, v1)
		h.write(PreviousPath, older)
		h.refuseInstall = func(p string) bool { return strings.Contains(p, ".thinkpol.staged-") }
		err := h.up.Update(context.Background(), h.candidate("v2", fakeBinary("v2", "linux/amd64", "works")), false)
		if err == nil || errors.Is(err, ErrNotBack) || !strings.Contains(err.Error(), "never replaced") {
			t.Fatalf("got %v\n%s", err, h.out)
		}
		if h.installs != 1 {
			t.Fatalf("%d installs, want the candidate's alone", h.installs)
		}
		h.expect(v1, older)
		h.noStaging()
	})
}

// On a node without a config.json an update and a rollback say so, with
// what to run, and the running agent is never stopped: its next start would
// be refused.
func TestAnUpdateWithoutAConfigLeavesTheAgentAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v1, v0 := fakeBinary("v1", "linux/amd64", "works"), fakeBinary("v0", "linux/amd64", "works")
		h := newUpdateHost(t, Systemd{}, v1)
		h.write(PreviousPath, v0)
		dir := trusteddirtest.TempDir(t)
		cfg := agent.Config{ConfigPath: filepath.Join(dir, agent.ConfigFile), DataDir: dir, CacheDir: dir}
		h.ready = func(init *agent.ConfigInit) (agent.Mode, string, error) { return agent.PrepareService(cfg, init) }
		h.onRead = func() {
			if !h.running() {
				t.Error("the agent was stopped")
			}
		}
		for name, run := range map[string]func() error{
			"update": func() error {
				return h.up.Update(context.Background(), h.candidate("v2", fakeBinary("v2", "linux/amd64", "works")), false)
			},
			"update -force": func() error { return h.up.Update(context.Background(), h.candidate("v1", v1), true) },
			"rollback":      func() error { return h.up.Rollback(context.Background()) },
		} {
			h.stops = 0
			err := run()
			if err == nil || errors.Is(err, ErrNotBack) || !strings.Contains(err.Error(), "no "+cfg.ConfigPath+": write one with `thinkpol config init") {
				t.Errorf("%s: %v\n%s", name, err, h.out)
			}
			if h.stops != 0 {
				t.Errorf("%s stopped the agent %d times", name, h.stops)
			}
			h.expect(v1, v0)
		}
	})
}

// Ctrl-C (ctx cancelled) during the wait puts the replaced binary back,
// to its end.
func TestAnUpdateInterruptedDuringTheWaitRollsBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v1, older := fakeBinary("v1", "linux/amd64", "works"), fakeBinary("v0", "linux/amd64", "works")
		h := newUpdateHost(t, Systemd{}, v1)
		h.write(PreviousPath, older)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		h.up.step = func(name string) {
			if name == "installed" {
				h.onRead = func() { cancel() }
			}
		}
		err := h.up.Update(ctx, h.candidate("v2", fakeBinary("v2", "linux/amd64", "never-connects")), false)
		if err == nil || errors.Is(err, ErrNotBack) || !strings.Contains(err.Error(), "interrupted") || !strings.Contains(err.Error(), "rolled back") {
			t.Fatalf("got %v\n%s", err, h.out)
		}
		h.expect(v1, older)
		if st, err := h.agent(context.Background()); err != nil || st.Version != "v1" || st.Connection != agent.ConnectionRunning {
			t.Fatalf("the agent: %+v, %v", st, err)
		}
		h.noStaging()
	})
}

// Ctrl-C once the replaced binary is kept: the candidate's install isn't
// killed halfway, and the replaced binary goes back on.
func TestAnUpdateInterruptedBeforeTheInstallRollsBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v1, older := fakeBinary("v1", "linux/amd64", "works"), fakeBinary("v0", "linux/amd64", "works")
		h := newUpdateHost(t, Systemd{}, v1)
		h.write(PreviousPath, older)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		h.up.step = func(name string) {
			if name == "linked" {
				cancel()
			}
		}
		err := h.up.Update(ctx, h.candidate("v2", fakeBinary("v2", "linux/amd64", "works")), false)
		if err == nil || !strings.Contains(err.Error(), "interrupted") || !strings.Contains(err.Error(), "rolled back: the binary it replaced runs again") {
			t.Fatalf("got %v\n%s", err, h.out)
		}
		if h.installs != 2 {
			t.Fatalf("%d installs, want the candidate's and the put back's", h.installs)
		}
		h.expect(v1, older)
		h.noStaging()
	})
}

// -force installs the installed binary again, as an update, and leaves
// the previous binary alone.
func TestForceInstallsTheSameBinaryAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v1, older := fakeBinary("v1", "linux/amd64", "works"), fakeBinary("v0", "linux/amd64", "works")
		h := newUpdateHost(t, Systemd{}, v1)
		h.write(PreviousPath, older)
		if err := h.up.Update(context.Background(), h.candidate("v1", v1), true); err != nil {
			t.Fatalf("%v\n%s", err, h.out)
		}
		h.expect(v1, older)
		if h.installs != 1 {
			t.Fatalf("%d installs", h.installs)
		}
		if !strings.Contains(h.out.String(), "v1 → v1 (the same binary)") {
			t.Fatalf("said:\n%s", h.out)
		}
		h.noStaging()
	})
}

// A forced install of the installed binary that fails with the agent
// stopped says the node isn't back.
func TestAForcedInstallThatLeavesTheAgentDownSaysSo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v1 := fakeBinary("v1", "linux/amd64", "works")
		h := newUpdateHost(t, Systemd{}, v1)
		h.failNext["systemctl restart"] = 1
		if err := h.up.Update(context.Background(), h.candidate("v1", v1), true); !errors.Is(err, ErrNotBack) {
			t.Fatalf("got %v\n%s", err, h.out)
		}
	})
}

// Two updates at once: the second is refused while the first holds the
// lock, changing nothing.
func TestAnUpdateWaitsForNoOtherUpdate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v1 := fakeBinary("v1", "linux/amd64", "works")
		h := newUpdateHost(t, Systemd{}, v1)
		j, err := openJournal(filepath.Join(h.root, journalPath))
		if err != nil {
			t.Fatal(err)
		}
		defer j.close()
		for name, run := range map[string]func() error{
			"update": func() error {
				return h.up.Update(context.Background(), h.candidate("v2", fakeBinary("v2", "linux/amd64", "works")), false)
			},
			"rollback": func() error { return h.up.Rollback(context.Background()) },
		} {
			if err := run(); !errors.Is(err, ErrUpdateRunning) {
				t.Fatalf("%s: got %v, want ErrUpdateRunning", name, err)
			}
		}
		h.expect(v1, nil)
		if h.installs != 0 {
			t.Fatalf("%d installs", h.installs)
		}
	})
}

// A staged copy a killed update left is removed by the next run.
func TestAKilledUpdatesStagedCopyIsRemoved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newUpdateHost(t, Systemd{}, fakeBinary("v1", "linux/amd64", "works"))
		h.write(filepath.Join(binaryDir, ".thinkpol.staged-123"), fakeBinary("v2", "linux/amd64", "works"))
		if err := h.up.Update(context.Background(), h.candidate("v2", fakeBinary("v2", "linux/amd64", "works")), false); err != nil {
			t.Fatalf("%v\n%s", err, h.out)
		}
		h.noStaging()
	})
}

// crash stops a run at a step, as the process dying there would: the
// lock is released (it goes with the process) and nothing after the step
// runs.
type crash struct{}

func (h *updateHost) crashAt(step string) {
	h.up.step = func(name string) {
		if name == step {
			panic(crash{})
		}
	}
}

func (h *updateHost) crashed(run func() error) {
	h.t.Helper()
	defer func() {
		if r := recover(); r != (crash{}) {
			h.t.Fatalf("the run didn't stop at its step: %v\n%s", r, h.out)
		}
		h.up.step = nil
	}()
	err := run()
	h.t.Fatalf("the run ended (%v) before its step\n%s", err, h.out)
}

// The crash matrix (the ticket's Notes): an update or a rollback stopped
// after each step that changes the disk leaves the node running the old
// binary or the new, the old one's bytes kept, and the next update or
// rollback settles it: back to as it was before, or, where the stopped
// run had installed its binary, a refused update and a rollback that
// puts the replaced binary back.
func TestAnInterruptedRunIsSettledByTheNext(t *testing.T) {
	v0, v1 := fakeBinary("v0", "linux/amd64", "works"), fakeBinary("v1", "linux/amd64", "works")
	v2, v3 := fakeBinary("v2", "linux/amd64", "works"), fakeBinary("v3", "linux/amd64", "wont-start")
	v4 := fakeBinary("v4", "linux/amd64", "works")
	broken := fakeBinary("v2", "linux/amd64", "wont-start")
	type row struct {
		rollback bool   // the run stopped: a rollback from v2 to v1 (else an update from v1 to next)
		previous []byte // PreviousPath before the run
		next     []byte
		step     string
		// installed: the stopped run had put its binary in (the next
		// update refuses; a rollback puts the replaced one back).
		installed bool
	}
	rows := map[string]row{}
	for _, step := range []string{"journal", "aside", "linked", "installed", "held", "dropped"} {
		rows["update/"+step] = row{previous: v0, next: v2, step: step, installed: step == "installed"}
		rows["rollback/"+step] = row{rollback: true, previous: v1, step: step, installed: step == "installed"}
	}
	for _, step := range []string{"put back", "restored"} {
		rows["failed update/"+step] = row{previous: v0, next: broken, step: step}
		rows["failed rollback/"+step] = row{rollback: true, previous: fakeBinary("v1", "linux/amd64", "wont-start"), step: step}
	}
	// With no older previous to drop, only the record's held marker tells
	// a run stopped after the wait from one stopped before it.
	for _, step := range []string{"journal", "linked", "installed", "held", "dropped"} {
		rows["update, no previous/"+step] = row{next: v2, step: step, installed: step == "installed"}
	}
	for _, step := range []string{"put back", "restored"} {
		rows["failed update, no previous/"+step] = row{next: broken, step: step}
	}
	for name, r := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel() // it waits for the disk
			synctest.Test(t, func(t *testing.T) {
				old, next := v1, r.next
				if r.rollback {
					old, next = v2, r.previous
				}
				h := newUpdateHost(t, Systemd{}, old)
				if r.previous != nil {
					h.write(PreviousPath, r.previous)
				}
				h.crashAt(r.step)
				h.crashed(func() error {
					if r.rollback {
						return h.up.Rollback(context.Background())
					}
					return h.up.Update(context.Background(), h.candidate("next", next), false)
				})
				// What is on disk now: the old binary or the new installed, and
				// the old one's bytes there or kept as the previous.
				bin, prev := h.installed()
				if !bytes.Equal(bin, old) && !bytes.Equal(bin, next) {
					t.Fatalf("installed %q: neither the old binary nor the new", bin)
				}
				if !bytes.Equal(bin, old) && !bytes.Equal(prev, old) {
					t.Fatalf("installed %q, previous %q: the old binary's bytes are lost", bin, prev)
				}
				// The next update: one that fails, then (below) one that works.
				h.out.Reset()
				err := h.up.Update(context.Background(), h.candidate("v3", v3), false)
				if r.installed {
					if err == nil || !strings.Contains(err.Error(), "interrupted") || !strings.Contains(err.Error(), PreviousPath) {
						t.Fatalf("the next update: %v, want a refusal naming the interrupted run\n%s", err, h.out)
					}
					h.expect(next, old)
					if err := h.up.Rollback(context.Background()); err != nil {
						t.Fatalf("the rollback after it: %v\n%s", err, h.out)
					}
					h.expect(old, next)
					h.noStaging()
					return
				}
				if err == nil || !strings.Contains(err.Error(), "rolled back") {
					t.Fatalf("the next update, failing: %v, want a rollback\n%s", err, h.out)
				}
				// It settled the stopped run first: the binary that one left
				// installed (the new one if it had held, else the old) and its
				// previous are as they were, the failed update undone.
				want, previous := old, r.previous
				if r.step == "held" || r.step == "dropped" {
					want, previous = next, old
				}
				h.expect(want, previous)
				h.noStaging()
				// And an update that works replaces it.
				h.out.Reset()
				if err := h.up.Update(context.Background(), h.candidate("v4", v4), false); err != nil {
					t.Fatalf("the update after it: %v\n%s", err, h.out)
				}
				h.expect(v4, want)
				h.noStaging()
			})
		})
	}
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
		"an installed binary others can change": {candidate: fakeBinary("v2", "linux/amd64", "works"), want: "only root can change",
			setup: func(h *updateHost) { _ = os.Chmod(filepath.Join(h.root, BinaryPath), 0o775) }},
		"a binary that doesn't run": {candidate: fakeBinary("v2", "linux/amd64", "noexec"), want: "doesn't run here"},
		"not a thinkpol binary":     {candidate: fakeBinary("v2", "linux/amd64", "other-cli"), want: "isn't thinkpol's"},
		"another platform":          {candidate: fakeBinary("v2", "linux/arm64", "works"), want: "built for linux/arm64, the service runs linux/amd64"},
		"the installed binary":      {candidate: v1, want: "is the installed binary"},
		"rollback with no previous": {rollback: true, want: "no previous binary"},
		"rollback to a previous that doesn't run": {rollback: true, want: "doesn't run here",
			setup: func(h *updateHost) { h.write(PreviousPath, fakeBinary("v0", "linux/amd64", "noexec")) }},
		"rollback to the installed binary": {rollback: true, want: "is the installed binary",
			setup: func(h *updateHost) { h.write(PreviousPath, v1) }},
		"rollback to a previous others can change": {rollback: true, want: "only root can change",
			setup: func(h *updateHost) {
				h.write(PreviousPath, fakeBinary("v0", "linux/amd64", "works"))
				_ = os.Chmod(filepath.Join(h.root, PreviousPath), 0o777)
			}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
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
		})
	}
}

// The binary to install is read only if it is a regular file: a FIFO
// would hang the update, a device feed it forever, a symlink stand for
// what root may read and others not.
func TestUpdateStagesOnlyARegularFile(t *testing.T) {
	h := newUpdateHost(t, Systemd{}, fakeBinary("v1", "linux/amd64", "works"))
	dir := filepath.Join(h.root, "home", "alice")
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(h.candidate("v2", fakeBinary("v2", "linux/amd64", "works")), link); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{fifo, link, "/dev/zero"} {
		done := make(chan error, 1)
		go func() { done <- h.up.Update(context.Background(), p, false) }()
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "copying the new binary") {
				t.Fatalf("%s: got %v", p, err)
			}
		case <-time.After(5 * time.Second): // real: what hangs in a syscall stops a bubble's clock
			t.Fatalf("%s: the update hangs", p)
		}
	}
	if h.installs != 0 {
		t.Fatalf("%d installs", h.installs)
	}
	h.noStaging()
}

// A binary the installed one doesn't say the platform of is checked
// against this host's.
func TestTheHostsPlatformDecidesWhenTheInstalledBinaryDoesntSay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newUpdateHost(t, Systemd{}, fakeBinary("v1", "linux/amd64", "noexec"))
		h.up.Platform = "darwin/arm64"
		err := h.up.Update(context.Background(), h.candidate("v2", fakeBinary("v2", "linux/amd64", "works")), false)
		if err == nil || !strings.Contains(err.Error(), "the service runs darwin/arm64") {
			t.Fatalf("got %v", err)
		}
	})
}

// The binaries an update runs are in a process group of their own: a
// Ctrl-C at the terminal reaches the update alone.
func TestRunBinaryRunsInItsOwnProcessGroup(t *testing.T) {
	if _, err := os.Stat("/bin/ps"); err != nil {
		t.Skip("no /bin/ps")
	}
	out, err := runBinary(context.Background(), nil, "/bin/sh", "-c", "/bin/ps -o pgid= -p $$")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(out); got == strconv.Itoa(syscall.Getpgrp()) {
		t.Fatalf("the child's process group %s is the test's", got)
	}
}

// An update that held is cleared by the next run, not taken for one that
// never saw its agent back, wherever it was stopped after it held: with
// the aside copy still there or not, with an older previous or none.
func TestARunStoppedAfterItHeldIsClearedNotTakenForInterrupted(t *testing.T) {
	v0, v1 := fakeBinary("v0", "linux/amd64", "works"), fakeBinary("v1", "linux/amd64", "works")
	v2, v3 := fakeBinary("v2", "linux/amd64", "works"), fakeBinary("v3", "linux/amd64", "works")
	for _, previous := range [][]byte{nil, v0} {
		for _, step := range []string{"held", "dropped"} {
			t.Run(fmt.Sprintf("previous %q/%s", previous, step), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					h := newUpdateHost(t, Systemd{}, v1)
					if previous != nil {
						h.write(PreviousPath, previous)
					}
					h.crashAt(step)
					h.crashed(func() error { return h.up.Update(context.Background(), h.candidate("v2", v2), false) })
					h.out.Reset()
					if err := h.up.Update(context.Background(), h.candidate("v3", v3), false); err != nil {
						t.Fatalf("the next update: %v\n%s", err, h.out)
					}
					if strings.Contains(h.out.String(), "interrupted") {
						t.Fatalf("took the run that held for an interrupted one:\n%s", h.out)
					}
					h.expect(v3, v2)
					h.noStaging()
				})
			})
		}
	}
}

// An update that held but couldn't remove the aside copy holds (exit 0),
// saying what stays; the next run removes it.
func TestAnUpdateThatHeldButCantCleanUpHolds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v0, v1 := fakeBinary("v0", "linux/amd64", "works"), fakeBinary("v1", "linux/amd64", "works")
		v2, v3 := fakeBinary("v2", "linux/amd64", "works"), fakeBinary("v3", "linux/amd64", "works")
		h := newUpdateHost(t, Systemd{}, v1)
		h.write(PreviousPath, v0)
		aside := filepath.Join(h.root, asidePath)
		h.up.step = func(name string) {
			if name == "held" {
				// A directory that isn't empty: removing it fails.
				if err := errors.Join(os.Remove(aside), os.MkdirAll(filepath.Join(aside, "x"), 0o700)); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := h.up.Update(context.Background(), h.candidate("v2", v2), false); err != nil {
			t.Fatalf("an update that held: %v\n%s", err, h.out)
		}
		h.up.step = nil
		if out := h.out.String(); !strings.Contains(out, "warning") || !strings.Contains(out, asidePath) || !strings.Contains(out, "update done") {
			t.Fatalf("said:\n%s", out)
		}
		h.expect(v2, v1)
		if j, _, _ := h.file(journalPath); string(j) != "update previous held\n" {
			t.Fatalf("%s records %q", journalPath, j)
		}
		if err := os.RemoveAll(aside); err != nil {
			t.Fatal(err)
		}
		h.out.Reset()
		if err := h.up.Update(context.Background(), h.candidate("v3", v3), false); err != nil {
			t.Fatalf("the next update: %v\n%s", err, h.out)
		}
		h.expect(v3, v2)
		h.noStaging()
	})
}

// A rollback after a run interrupted with its binary installed drops that
// run's aside copy and record first, even when it then refuses.
func TestARollbackSettlesAnInterruptedRunBeforeItRefuses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v0, v1 := fakeBinary("v0", "linux/amd64", "works"), fakeBinary("v1", "linux/amd64", "works")
		h := newUpdateHost(t, Systemd{}, v1)
		h.write(PreviousPath, v0)
		h.crashAt("installed")
		v2 := fakeBinary("v2", "linux/amd64", "works")
		h.crashed(func() error { return h.up.Update(context.Background(), h.candidate("v2", v2), false) })
		if err := os.Chmod(filepath.Join(h.root, PreviousPath), 0o777); err != nil {
			t.Fatal(err)
		}
		if err := h.up.Rollback(context.Background()); err == nil || !strings.Contains(err.Error(), "only root can change") {
			t.Fatalf("got %v, want the refusal\n%s", err, h.out)
		}
		h.expect(v2, v1)
		h.noStaging()
	})
}

// A lock file that is a symlink is refused as one others could change.
func TestASymlinkedLockIsRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v1 := fakeBinary("v1", "linux/amd64", "works")
		h := newUpdateHost(t, Systemd{}, v1)
		target := filepath.Join(h.root, "elsewhere")
		if err := errors.Join(os.WriteFile(target, nil, 0o600), os.Symlink(target, filepath.Join(h.root, journalPath))); err != nil {
			t.Fatal(err)
		}
		err := h.up.Update(context.Background(), h.candidate("v2", fakeBinary("v2", "linux/amd64", "works")), false)
		if err == nil || !strings.Contains(err.Error(), journalPath+" isn't a file only root can read and change: move it away") {
			t.Fatalf("got %v", err)
		}
		h.expect(v1, nil)
	})
}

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

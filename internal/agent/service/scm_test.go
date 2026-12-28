//go:build linux || darwin

package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// windowsHost is what a fakeHost has when its manager is Windows'.
type windowsHost struct {
	service *SCMService
	// rights is the service's SDDL, "" for Windows' default.
	rights string
	// images are the files of the programs that run: the agent's and, when a
	// test sets it, the command's own.
	agentImage, commandImage os.FileInfo
	// onStep, when set, is called before each change of the disk or the service.
	onStep func()
	// states are answered, one a query, before the service's own.
	states []uint32
}

func (h *fakeHost) system(sys System) System {
	if _, ok := sys.(SCM); ok {
		return SCM{Query: h.query, WaitExit: func(uint32, time.Duration) { h.agentImage = nil }, Poll: time.Millisecond,
			GroupSID: func(name string) (string, error) {
				if !h.hasGroup(name) {
					return "", errors.New("no such group")
				}
				return testSID, nil
			},
			Members: func(group string) ([]string, error) {
				var sids []string
				for _, name := range h.groups[group] {
					sids = append(sids, "S-1-5-21-"+name)
				}
				return sids, nil
			},
			Account: func(sid string) (string, error) { return strings.TrimPrefix(sid, "S-1-5-21-"), nil }}
	}
	return sys
}

const testSID = "S-1-5-21-1-2-3-1001"

func (h *fakeHost) query() (SCMService, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.service == nil {
		return SCMService{}, fs.ErrNotExist
	}
	s := *h.service
	if len(h.states) > 0 {
		s.State, h.states = h.states[0], h.states[1:]
	}
	return s, nil
}

func (h *fakeHost) step() {
	if h.onStep != nil {
		h.onStep()
	}
}

func (h *fakeHost) runs(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && (h.agentImage != nil && os.SameFile(fi, h.agentImage) || h.commandImage != nil && os.SameFile(fi, h.commandImage))
}

// rename and remove refuse what Windows does.
func (h *fakeHost) rename(from, to string) error {
	h.step()
	if h.runs(to) {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: fs.ErrPermission}
	}
	return os.Rename(from, to)
}

func (h *fakeHost) remove(path string) error {
	h.step()
	if h.runs(path) {
		return &os.PathError{Op: "remove", Path: path, Err: fs.ErrPermission}
	}
	return os.Remove(path)
}

// toolExit is a tool's exit code: a shell can't exit with Windows' (over 255).
type toolExit int

func (e toolExit) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
func (e toolExit) ExitCode() int { return int(e) }

func (h *fakeHost) sc(args []string) (string, error) {
	h.step()
	s := h.service
	if (s == nil) != (args[0] == "create") {
		return "", fmt.Errorf("sc.exe %v: %w", args, toolExit(1060))
	}
	switch args[0] {
	case "create", "config":
		if s == nil {
			s = &SCMService{State: scmStopped}
			h.service = s
		}
		for i := 2; i+1 < len(args); i += 2 {
			switch v := args[i+1]; args[i] {
			case "binPath=":
				s.Command = v
			case "obj=":
				s.Account = v
			case "type=":
				s.Type = map[string]uint32{"own": 0x10}[v]
			case "start=":
				s.Start = map[string]uint32{"auto": 2, "demand": 3, "disabled": 4}[v]
			case "depend=":
				s.DependsOn = strings.Split(v, "/")
			}
		}
	case "sdset":
		h.rights = args[2]
	case "failure":
		var ms int
		if _, err := fmt.Sscanf(strings.Join(args[2:], " "), "reset= %d actions= restart/%d", &s.ResetSeconds, &ms); err != nil {
			return "", err
		}
		s.Recovery = []SCMAction{{1, time.Duration(ms) * time.Millisecond}}
	case "start":
		return "", h.startService()
	case "control":
		if s.State != scmRunning {
			return "", toolExit(1062)
		}
		s.State = scmStopped // its process still ends
	case "delete":
		h.service = nil
	default:
		return "", fmt.Errorf("sc.exe %v: refused", args)
	}
	return "", nil
}

// startService is what a boot does too.
func (h *fakeHost) startService() error {
	fi, err := os.Lstat(filepath.Join(h.root, BinaryPath))
	switch {
	case h.service.State == scmRunning:
		return toolExit(1056)
	case h.service.Start == 4:
		return toolExit(1058)
	case err != nil:
		return toolExit(2)
	}
	h.service.State, h.service.Process, h.agentImage = scmRunning, 7, fi
	return nil
}

// net answers as net.exe: 2, whatever went wrong.
func (h *fakeHost) net(args []string) (string, error) {
	group := args[1]
	members, exists := h.groups[group]
	switch add := args[len(args)-1] == "/add"; {
	case add && len(args) == 3 && !exists:
		h.groups[group] = nil
	case add && len(args) == 4 && exists && !slices.Contains(members, args[2]):
		h.groups[group] = append(members, args[2])
	case !add && exists:
		return "Aliasname " + group + "\r\n\r\nMitglieder\r\n\r\n-----\r\n" + strings.Join(members, "\r\n") + "\r\nDer Befehl wurde ausgeführt.\r\n", nil
	default:
		return "", toolExit(2)
	}
	return "", nil
}

func TestInstallUnderWindows(t *testing.T) {
	h := newFakeHost(t)
	in, _ := h.installer(SCM{})
	ctx := context.Background()
	for range 2 { // the second replaces the program that runs
		if err := in.Install(ctx, Options{User: "alice"}); err != nil {
			t.Fatal(err)
		}
		if err := in.installed(testGID); err != nil {
			t.Fatal(err)
		}
		if h.service.State != scmRunning || h.service.Start != 2 || !slices.Equal(h.groups[Group], []string{"alice"}) {
			t.Fatalf("the service %+v, the groups %v", h.service, h.groups)
		}
		if left := in.binaryFiles(".thinkpol.*"); len(left) > 0 {
			t.Fatalf("left: %v", left)
		}
	}
	h.service.Command += " -log-level debug"
	if err := in.installed(testGID); !errors.Is(err, ErrDefinitionChanged) {
		t.Fatalf("a service changed by hand: %v", err)
	}
	if err := in.Install(ctx, Options{}); err != nil {
		t.Fatal(err)
	}
	if err := in.installed(testGID); err != nil {
		t.Fatalf("after an install over it: %v", err)
	}
}

// The service goes on, and its rights name each member there is.
func TestAllowingOneMoreUser(t *testing.T) {
	h := newFakeHost(t)
	in, _ := h.installer(SCM{})
	ctx := context.Background()
	scm := h.system(SCM{}).(SCM)
	if err := scm.Allow(ctx, in.Run, "S-1-5-21-bob"); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("without the service: %v", err)
	}
	if err := in.Install(ctx, Options{User: "alice"}); err != nil {
		t.Fatal(err)
	}
	agent := h.agentImage
	if err := scm.Allow(ctx, in.Run, "S-1-5-21-bob"); err != nil {
		t.Fatal(err)
	}
	if h.agentImage != agent || h.service.State != scmRunning {
		t.Fatal("the service was restarted")
	}
	may := func(sid string) bool { return strings.Contains(h.rights, "(A;;CCLCSWRPLORC;;;"+sid+")") }
	if !may(testSID) || !may("S-1-5-21-alice") || !may("S-1-5-21-bob") {
		t.Fatalf("the rights are %s", h.rights)
	}
	h.groups[Group] = []string{"bob"} // by hand
	if err := scm.refreshRights(ctx, in.Run); err != nil {
		t.Fatal(err)
	}
	if may("S-1-5-21-alice") || !may("S-1-5-21-bob") {
		t.Fatalf("with alice taken out the rights are %s", h.rights)
	}
}

// Diag has the state and the definition as Windows holds them, a hand's change too.
func TestDiagHasTheServiceAsWindowsHoldsIt(t *testing.T) {
	h := newFakeHost(t)
	in, _ := h.installer(SCM{})
	service := func() string { return strings.Join(SCM{Query: h.query}.inspect(), "\n") }
	if got := service(); !strings.Contains(got, "no service") {
		t.Fatalf("without the service: %s", got)
	}
	if err := in.Install(context.Background(), Options{}); err != nil {
		t.Fatal(err)
	}
	running := service()
	h.service.State, h.service.Start = scmStopped, 4
	if got := service(); !strings.Contains(running, " running") || !strings.Contains(got, " stopped") || !strings.Contains(got, "start 4") {
		t.Fatalf("running: %s\ndisabled: %s", running, got)
	}
}

// Windows lets every user send a service controls of its own, unless told not to.
func TestOnlyAdministratorsStopTheAgentForGood(t *testing.T) {
	h := newFakeHost(t)
	in, _ := h.installer(SCM{})
	if err := in.Install(context.Background(), Options{}); err != nil {
		t.Fatal(err)
	}
	const start, stop, own, setRights, setOwner, change, remove = "RP", "WP", "CR", "WD", "WO", "DC", "SD"
	entries := regexp.MustCompile(`\(A;;([A-Z]+);;;([^)]+)\)`).FindAllStringSubmatch(h.rights, -1)
	if len(entries) == 0 {
		t.Fatalf("the service has the default rights: %q", h.rights)
	}
	groupStarts := false
	for _, e := range entries {
		for right := range slices.Chunk([]byte(e[1]), 2) {
			if e[2] != "SY" && e[2] != "BA" && slices.Contains([]string{start, stop, own, setRights, setOwner, change, remove}, string(right)) {
				if e[2] == testSID && string(right) == start {
					groupStarts = true
					continue
				}
				t.Errorf("%s has %s", e[2], right)
			}
		}
	}
	if !groupStarts {
		t.Errorf("the group can't start the service: %s", h.rights)
	}
}

// Unquoted, C:\Program Files\... would run C:\Program.exe as SYSTEM.
func TestTheServicesProgramIsQuoted(t *testing.T) {
	if got := scmService(Definition{Binary: `C:\Program Files\thinkpol\thinkpol.exe`}).Command; got != `"C:\Program Files\thinkpol\thinkpol.exe" up -service` {
		t.Fatalf("got %s", got)
	}
}

func TestAnUninstallByTheInstalledProgram(t *testing.T) {
	h := newFakeHost(t)
	in, _ := h.installer(SCM{})
	if err := in.Install(context.Background(), Options{}); err != nil {
		t.Fatal(err)
	}
	h.commandImage = h.agentImage
	if err := in.Uninstall(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if left := in.binaryFiles("*thinkpol*"); len(left) > 0 || h.service != nil {
		t.Fatalf("left: %v, the service %+v", left, h.service)
	}
}

func TestAStopWaitsForAnAgentThatStartsOrStops(t *testing.T) {
	h := newFakeHost(t)
	in, _ := h.installer(SCM{})
	if err := in.Install(context.Background(), Options{}); err != nil {
		t.Fatal(err)
	}
	h.states = []uint32{2, 2, scmRunning, 3, 3, scmRunning} // starting, running, stopping, stopped just after
	if err := in.System.Stop(context.Background(), h.run); err != nil {
		t.Fatal(err)
	}
	if h.service.State != scmStopped || len(h.states) != 0 {
		t.Fatalf("returned with the service in state %d, %v not seen", h.service.State, h.states)
	}
}

func TestABinaryThatCantBeReplacedStaysWhereItWas(t *testing.T) {
	h := newFakeHost(t)
	in, _ := h.installer(SCM{})
	if err := in.Install(context.Background(), Options{}); err != nil {
		t.Fatal(err)
	}
	refused := errors.New("refused")
	in.rename = func(from, to string) error {
		if ok, _ := filepath.Match(displacedPattern, filepath.Base(from)); !ok && filepath.Base(to) == filepath.Base(BinaryPath) {
			return refused
		}
		return os.Rename(from, to)
	}
	in.Executable = filepath.Join(t.TempDir(), "next")
	if err := os.WriteFile(in.Executable, []byte("a new one"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := in.installBinary(); !errors.Is(err, refused) {
		t.Fatalf("got %v", err)
	}
	if left := in.binaryFiles("*thinkpol*"); len(left) != 1 || left[0] != in.path(BinaryPath) {
		t.Fatalf("on disk: %v", left)
	}
}

// Windows may restart a crashed agent while install works.
func TestAStartWindowsWasFasterWithIsNoError(t *testing.T) {
	h := newFakeHost(t)
	in, _ := h.installer(SCM{})
	if err := in.Install(context.Background(), Options{}); err != nil {
		t.Fatal(err)
	}
	if err := in.System.Start(context.Background(), h.run); err != nil {
		t.Fatal(err)
	}
	h.service.State, h.service.Start = scmStopped, 4
	if err := in.System.Start(context.Background(), h.run); err == nil {
		t.Fatal("a disabled service started")
	}
}

func TestWhatWindowsIsToRestart(t *testing.T) {
	for name, tc := range map[string]struct {
		controls []uint32
		hangs    bool
		code     int
		again    bool
	}{
		"the agent ends":              {code: 78, again: true},
		"a member quits":              {code: 0},
		"a stop by anyone":            {controls: []uint32{controlStop}, code: ExitStopped, again: true},
		"install's stop":              {controls: []uint32{controlStopForGood}, code: ExitStopped},
		"a shutdown":                  {controls: []uint32{controlShutdown}, code: ExitStopped},
		"a shutdown during a stop":    {controls: []uint32{controlStop, controlShutdown}, hangs: true, code: 1},
		"a stop during a shutdown":    {controls: []uint32{controlShutdown, controlStop}, hangs: true, code: 1},
		"install's stop, never done":  {controls: []uint32{controlStopForGood}, hangs: true, code: 1},
		"anyone's stop, never done":   {controls: []uint32{controlStop}, hangs: true, code: 1, again: true},
		"a control that asks nothing": {controls: []uint32{4, controlStopForGood}, code: ExitStopped},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				controls := make(chan uint32)
				go func() {
					for _, c := range tc.controls {
						controls <- c
					}
				}()
				release := make(chan struct{})
				stops := 0
				code, again := supervise(controls, func() { stops++ }, time.Minute, func(ctx context.Context) int {
					if len(tc.controls) == 0 {
						return tc.code
					}
					<-ctx.Done()
					if tc.hangs {
						<-release
					}
					return ExitStopped
				})
				close(release)
				if code != tc.code || again != tc.again || stops != min(len(tc.controls), 1) {
					t.Fatalf("code %d, again %v, told of %d stops", code, again, stops)
				}
			})
		})
	}
}

// TestAnUpdateKilledAnywhereOnWindows kills an update or a rollback before each of
// its changes, the update and the install it runs together: what is left is a service
// that starts, or one the previous binary's install puts right; and later updates
// work.
func TestAnUpdateKilledAnywhereOnWindows(t *testing.T) {
	v0, v1 := fakeBinary("v0", "windows/amd64", "works"), fakeBinary("v1", "windows/amd64", "works")
	v2, v3 := fakeBinary("v2", "windows/amd64", "works"), fakeBinary("v3", "windows/amd64", "works")
	broken := fakeBinary("v2", "windows/amd64", "wont-start")
	var missing atomic.Int32 // kills between the two renames
	t.Cleanup(func() {
		if missing.Load() == 0 {
			t.Error("no kill fell between the two renames")
		}
	})
	for name, tc := range map[string]struct {
		next              []byte // nil: a rollback, to v0
		byInstalled, boot bool   // the command is the installed binary; the machine restarts after the kill
	}{
		"update":                       {next: v2},
		"update, restart":              {next: v2, boot: true},
		"update by the installed":      {next: v2, byInstalled: true},
		"bad update":                   {next: broken},
		"bad update, by the installed": {next: broken, byInstalled: true, boot: true},
		"rollback":                     {byInstalled: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel() // it waits for the disk
			synctest.Test(t, func(t *testing.T) {
				for kill, done := 1, false; !done; kill++ {
					h := newUpdateHost(t, SCM{}, v1)
					h.up.Wait = 60 * time.Millisecond
					h.up.Settle = 0
					h.write(PreviousPath, v0)
					if tc.byInstalled {
						h.commandImage = h.agentImage
					}
					steps := 0
					h.onStep = func() {
						if steps++; steps == kill {
							panic(crash{})
						}
					}
					h.up.step = func(string) { h.onStep() }
					done = func() (done bool) {
						defer func() {
							if r := recover(); r != nil && r != (crash{}) {
								panic(r)
							}
						}()
						var err error
						if tc.next == nil {
							err = h.up.Rollback(context.Background())
						} else {
							err = h.up.Update(context.Background(), h.candidate("next", tc.next), false)
						}
						if (err != nil) != bytes.Equal(tc.next, broken) || errors.Is(err, ErrNotBack) {
							t.Fatalf("not killed: %v\n%s", err, h.out)
						}
						return true
					}()
					h.onStep, h.up.step, h.commandImage = nil, nil, nil
					if tc.boot {
						h.agentImage, h.service.State = nil, scmStopped
					}
					at := fmt.Sprintf("killed at change %d", kill)

					bin, previous := h.installed()
					next := tc.next
					if next == nil {
						next = v0
					}
					if bin != nil && !bytes.Equal(bin, v1) && !bytes.Equal(bin, next) {
						t.Fatalf("%s: installed %q", at, bin)
					}
					if !bytes.Equal(bin, v1) && !bytes.Equal(previous, v1) {
						t.Fatalf("%s: installed %q, previous %q: the replaced binary is lost", at, bin, previous)
					}
					if err := h.startService(); bin != nil && err != nil && err != toolExit(1056) {
						t.Fatalf("%s: the service doesn't start: %v", at, err)
					}
					if bin == nil {
						missing.Add(1)
						if err := h.up.Update(context.Background(), h.candidate("v3", v3), false); !errors.Is(err, ErrNotInstalled) || !strings.Contains(err.Error(), PreviousPath) {
							t.Fatalf("%s: an update without a binary: %v", at, err)
						}
						if out, err := h.binary(context.Background(), filepath.Join(h.root, PreviousPath), "service", "install", "-user="); err != nil {
							t.Fatalf("%s: the previous binary's install: %v\n%s", at, err, out)
						}
						if !h.running() {
							t.Fatalf("%s: not running after an install", at)
						}
					}
					err := h.up.Update(context.Background(), h.candidate("v3", v3), false)
					if err != nil && strings.Contains(err.Error(), "interrupted") {
						if err = h.up.Rollback(context.Background()); err == nil {
							err = h.up.Update(context.Background(), h.candidate("v3", v3), false)
						}
					}
					if err != nil {
						t.Fatalf("%s: the next update: %v\n%s", at, err, h.out)
					}
					if bin, _ := h.installed(); !bytes.Equal(bin, v3) || !h.running() {
						t.Fatalf("%s: after the next update %q, running %v", at, bin, h.running())
					}
					h.noStaging()
				}
			})
		})
	}
}

// Only the install dies: the update itself puts the replaced binary back.
func TestAnInstallKilledAnywhereOnWindowsIsUndone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		v1, v2 := fakeBinary("v1", "windows/amd64", "works"), fakeBinary("v2", "windows/amd64", "works")
		for kill, done := 1, false; !done; kill++ {
			h := newUpdateHost(t, SCM{}, v1)
			h.up.Wait = 60 * time.Millisecond
			h.up.Settle = 0
			h.commandImage = h.agentImage
			run := h.up.RunBinary
			installs := 0
			h.up.RunBinary = func(ctx context.Context, lock *os.File, path string, args ...string) (out string, err error) {
				if args[0] == "service" {
					if installs++; installs == 1 {
						steps := 0
						h.onStep = func() {
							if steps++; steps == kill {
								panic(crash{})
							}
						}
						defer func() {
							h.onStep = nil
							if r := recover(); r != nil {
								err = errors.New("killed")
							}
						}()
					}
				}
				return run(ctx, lock, path, args...)
			}
			err := h.up.Update(context.Background(), h.candidate("v2", v2), false)
			done = err == nil
			if errors.Is(err, ErrNotBack) || !h.running() {
				t.Fatalf("killed at change %d: %v, running %v\n%s", kill, err, h.running(), h.out)
			}
			if !done {
				h.expect(v1, nil)
			}
		}
	})
}

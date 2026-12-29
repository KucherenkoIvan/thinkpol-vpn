//go:build unix

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/localapi"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/agenttest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir/trusteddirtest"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// failingMembership is an OS whose group lookups fail with err.
type failingMembership struct{ err error }

func (m failingMembership) IsMember(context.Context, string, string) (bool, error) {
	return false, m.err
}

// exitRow is one command line and the code it exits with; stdout and
// stderr, when set, are patterns its output must match. A failure with
// no stdout pattern prints nothing to stdout. outcome marks a change
// that fails after reaching the node, which prints the status.
type exitRow struct {
	name           string
	args           []string
	code           int
	stdout, stderr string
	outcome        bool
}

// partial is a change the node took and failed at, or did in part: the
// node's error, the API's code for it, and the status the node is left
// with, which the command prints (stdout, the pattern; "" for the
// connected status).
type partial struct {
	err    error
	code   string
	st     *domain.KillSwitchStatus
	stdout string
}

// apiCommandLine is a local API command: its path, then its values, and,
// for a change, how the node fails it. A root-only call is refused by
// who the caller is alone: no group is asked.
type apiCommandLine struct {
	path, values []string
	partials     []partial
	rootOnly     bool
	// readsTheHostWhenDown: with the service down, root's reads the host
	// itself (diag, TP-133), and anyone else's is refused for it.
	readsTheHostWhenDown bool
	// inNoSpace is where it is asked.
	inNoSpace bool
}

// Every command exits by sysexits (docs/design/api-overview.md,
// "Verdicts"), in each case that applies to it: success 0, bad arguments
// 64, a missing input 66, the service down 69, busy 75, permission denied
// 77, a bad configuration 78, and 1, printing the status, when the state
// wasn't reached or was in part (a kill switch toggle kept while the
// kill switch isn't enforced among them). Every visible command has rows
// here, and every command that changes the node has a row where the
// change fails at the node and the status is printed.
func TestEveryCommandExitsBySysexits(t *testing.T) {
	keepUpGlobals(t)
	root := os.Geteuid() == 0
	me, other := strconv.Itoa(os.Geteuid()), strconv.Itoa(os.Geteuid()+1)
	// changed counts the changes asked of any machine since the last call: a row that has some
	// ran a command that changes the machine.
	var machines []*agenttest.Machine
	counted := 0
	changed := func() bool {
		before := counted
		counted = 0
		for _, m := range machines {
			m.Lock()
			counted += m.Changes
			m.Unlock()
		}
		return counted != before
	}
	device := connectedDevice()
	device.Exits = []string{"nl", "de"}
	home, twin := domain.Space{ID: netmap.SpaceID{1}, Name: "home"}, domain.Space{ID: netmap.SpaceID{2}, Name: "twin"}
	device.Spaces = domain.Spaces{home, twin, {ID: netmap.SpaceID{3}, Name: "twin"}}
	socket := func(st agent.Status, err error) string {
		m := agenttest.New(t, st)
		m.Fail = err
		machines = append(machines, m)
		if err == nil && st.NoSpace {
			m.Server <- join.Approved
		}
		return serveAPI(t, m, localapi.Policy{Service: me})
	}
	ok := socket(device, nil)
	denied := serveAPI(t, agenttest.New(t, device), localapi.Policy{Service: other})
	// A group none of this process's groups is: the OS is asked, and
	// doesn't answer in time, or fails.
	group := func(m localapi.Membership) string {
		return serveAPI(t, agenttest.New(t, device), localapi.Policy{Service: other, Group: "4242", Membership: m})
	}
	membershipTimedOut := group(failingMembership{fmt.Errorf("no answer within 3s: %w", context.DeadlineExceeded)})
	membershipFailed := group(failingMembership{errors.New("dsmemberutil: exit status 1")})
	const down = "/nonexistent/thinkpol-api/api.sock"
	const status = `connection: +running`
	applyFailed := &domain.KillSwitchStatus{On: true, Active: true, Error: domain.KillSwitchApplyFailed}
	removeFailed := &domain.KillSwitchStatus{Error: domain.KillSwitchRemoveFailed}
	notEnforced := func(reason domain.KillSwitchError, st *domain.KillSwitchStatus) partial {
		return partial{&domain.KillSwitchNotEnforcedError{Reason: reason}, "kill_switch_not_enforced", st, `kill switch: .*\(not enforced: ` + string(reason)}
	}
	serverMode := partial{err: domain.ErrClosedOff, code: "closed_off"}

	var rows []exitRow
	for _, c := range []apiCommandLine{
		{path: []string{"status"}},
		{path: []string{"spaces"}},
		{path: []string{"logs"}, rootOnly: true},
		{path: []string{"diag"}, readsTheHostWhenDown: true},
		{path: []string{"kill-switch"}},
		{path: []string{"local-network"}},
		{path: []string{"connect-on-boot"}},
		{path: []string{"connect"}, partials: []partial{{err: &domain.DNSUnprotectedError{}, code: "dns_not_protected"}}},
		{path: []string{"disconnect"}, partials: []partial{serverMode}},
		{path: []string{"mode"}},
		{path: []string{"mode"}, values: []string{"tunnel"}, partials: []partial{serverMode, {err: domain.ErrNoExit, code: "no_exit"}}},
		{path: []string{"address"}},
		{path: []string{"address"}, values: []string{"192.0.2.0/24", "block"}, partials: []partial{serverMode,
			{err: fmt.Errorf("%w: laying out failed", domain.ErrSplitTunnelNotEnforced), code: "split_tunnel_not_enforced"}}},
		{path: []string{"quit"}, partials: []partial{serverMode, notEnforced(domain.KillSwitchRemoveFailed, removeFailed),
			{err: &domain.HostNotRestoredError{Left: []string{"dns"}}, code: "host_not_restored"}}},
		{path: []string{"leave"}, values: []string{"-yes"}, partials: []partial{serverMode, notEnforced(domain.KillSwitchRemoveFailed, removeFailed),
			{err: domain.ErrFilesElsewhere, code: "files_elsewhere"}}},
		{path: []string{"leave"}, values: []string{"-yes", "home"}},
		{path: []string{"space"}, values: []string{home.ID.String()}, partials: []partial{serverMode}},
		{path: []string{"join"}},
		{path: []string{"join"}, values: []string{agenttest.Link(t)}, inNoSpace: true, partials: []partial{serverMode, {err: domain.ErrAlreadyInSpace, code: "already_in_space"}, {err: domain.ErrConfigDiffers, code: "config_differs"}}},
		{path: []string{"kill-switch"}, values: []string{"on"}, partials: []partial{serverMode, notEnforced(domain.KillSwitchApplyFailed, applyFailed)}},
		{path: []string{"kill-switch"}, values: []string{"off"}, partials: []partial{notEnforced(domain.KillSwitchRemoveFailed, removeFailed)}},
		{path: []string{"local-network"}, values: []string{"off"}, partials: []partial{serverMode, notEnforced(domain.KillSwitchApplyFailed, applyFailed)}},
		{path: []string{"connect-on-boot"}, values: []string{"on"}, partials: []partial{serverMode}},
		{path: []string{"exit"}},
		{path: []string{"exit"}, values: []string{"de"}, partials: []partial{{err: fmt.Errorf("%w: laying out failed", domain.ErrSplitTunnelNotEnforced), code: "split_tunnel_not_enforced"}}},
		{path: []string{"transport"}},
		{path: []string{"split-tunnel"}, values: []string{"off"}, partials: []partial{
			{err: domain.ErrSplitTunnelUnavailable, code: "split_tunnel_unavailable"},
			{err: fmt.Errorf("%w: laying out failed", domain.ErrSplitTunnelNotEnforced), code: "split_tunnel_not_enforced"},
			{err: fmt.Errorf("%w: laying out failed", domain.ErrSplitTunnelIncomplete), code: "split_tunnel_incomplete"},
		}},
	} {
		line := func(flags ...string) []string { return slices.Concat(c.path, flags, c.values) }
		name := strings.Join(line(), " ")
		at := device
		at.NoSpace = c.inNoSpace
		serviceDown := exitRow{name: name + ": service down", args: line("-socket", down), code: exitUnavailable, stderr: `at .*api\.sock\).*\[service_down\]`}
		switch {
		case c.readsTheHostWhenDown && root:
			serviceDown = exitRow{name: name + ": service down, root reads the host", args: line("-socket", down), code: exitOK, stdout: `"agent": "not_running"`}
		case c.readsTheHostWhenDown:
			serviceDown = exitRow{name: name + ": service down, not root", args: line("-socket", down), code: exitNoPerm, stderr: "as root"}
		}
		rows = append(rows,
			exitRow{name: name + ": success", args: line("-socket", socket(at, nil)), code: exitOK},
			exitRow{name: name + ": bad arguments", args: line("-socket", ok, "-bogus"), code: exitUsage, stderr: "flag provided but not defined"},
			serviceDown,
		)
		// Root may always call: no group is asked, nothing refused.
		if !root {
			refused := "permission_denied"
			if c.rootOnly {
				refused = "root_only"
			} else {
				rows = append(rows,
					exitRow{name: name + ": membership unknown, try again", args: line("-socket", membershipTimedOut), code: exitTempFail, stderr: `\[membership_unknown\]`},
					exitRow{name: name + ": membership check failed", args: line("-socket", membershipFailed), code: exitFailure, stderr: `\[membership_check_failed\]`},
				)
			}
			rows = append(rows, exitRow{name: name + ": permission denied", args: line("-socket", denied), code: exitNoPerm, stderr: `\[` + refused + `\]`})
		}
		if len(c.partials) > 0 {
			rows = append(rows, exitRow{name: name + ": node not running", args: line("-socket", socket(at, domain.ErrNotRunning)), code: exitUnavailable, stderr: `\[not_running\]`})
		}
		for _, p := range c.partials {
			out := status
			if p.stdout != "" {
				out = p.stdout
			}
			if p.st != nil {
				at.KillSwitch = *p.st
			}
			rows = append(rows, exitRow{name: name + ": not reached, or in part: " + p.code, args: line("-socket", socket(at, p.err)), code: exitFailure, stdout: out, stderr: `\[` + p.code + `\]`, outcome: true})
		}
	}
	rows = append(rows, exitRow{name: "split-tunnel: no such value", args: []string{"split-tunnel", "-socket", socket(device, domain.ErrUnknownSplitTunnel), "sometimes"}, code: exitUsage, stderr: `\[unknown_split_tunnel\]`})

	rows = append(rows,
		exitRow{name: "space: no such space", args: []string{"space", "-socket", ok, "office"}, code: exitUsage, stderr: `\[unknown_space\]`},
		exitRow{name: "space: two with that name", args: []string{"space", "-socket", ok, "twin"}, code: exitUsage, stderr: "by its id"},
		exitRow{name: "leave: no such space", args: []string{"leave", "-socket", ok, "-yes", "office"}, code: exitUsage, stderr: `\[unknown_space\]`},
		exitRow{name: "mode: no such mode", args: []string{"mode", "-socket", ok, "vpn"}, code: exitUsage},
		exitRow{name: "address: no such way", args: []string{"address", "-socket", ok, "192.0.2.0/24", "sideways"}, code: exitUsage},
		exitRow{name: "address: a bad prefix", args: []string{"address", "-socket", ok, "192.0.2.300", "block"}, code: exitUsage})

	state, _ := m0Node(t, "device-a")
	dir := trusteddirtest.TempDir(t)
	missing := filepath.Join(dir, "missing")
	noMap, _ := m0Node(t, "device-a")
	if err := os.Remove(mapPath(noMap)); err != nil {
		t.Fatal(err)
	}
	line := func(command string, args ...string) []string { return append(strings.Fields(command), args...) }
	newConfig, noNode := configPath(trusteddirtest.TempDir(t)), filepath.Join(dir, "nonode")
	noNodeUp := line("up", "-config", configPath(state), "-data", noNode, "-no-config")
	rows = append(rows,
		exitRow{name: "no command", args: nil, code: exitUsage},
		exitRow{name: "unknown command", args: []string{"nope"}, code: exitUsage},
		exitRow{name: "help", args: []string{"help"}, code: exitOK},
		exitRow{name: "version: success", args: []string{"version"}, code: exitOK},
		exitRow{name: "version: bad arguments", args: []string{"version", "now"}, code: exitUsage},
		exitRow{name: "up: help", args: []string{"up", "-h"}, code: exitOK},
		exitRow{name: "up: bad arguments", args: line("up", at(state, "now")...), code: exitUsage},
		exitRow{name: "up: bad configuration", args: line("up", at(state, "-no-config", "-mode", "auto")...), code: exitConfig},
		exitRow{name: "up: no config.json", args: line("up", at(state)...), code: exitConfig, stderr: "thinkpol config init"},
		exitRow{name: "up: missing map", args: line("up", at(noMap, "-no-config")...), code: exitNoInput},
		exitRow{name: "up: missing data directory", args: noNodeUp, code: exitNoInput},
		exitRow{name: "config init: success", args: line("config init", "-config", newConfig, "-mode", "tunnel"), code: exitOK},
		exitRow{name: "config init: bad arguments", args: []string{"config", "init", "-mode", "tunnel", "now"}, code: exitUsage},
		exitRow{name: "config init: bad configuration", args: line("config init", "-config", configPath(state)), code: exitConfig},
		exitRow{name: "config check: success", args: line("config check", at(state, "-no-config")...), code: exitOK},
		exitRow{name: "config check: bad arguments", args: line("config check", at(state, "now")...), code: exitUsage},
		exitRow{name: "config check: bad configuration", args: line("config check", at(state)...), code: exitConfig},
		exitRow{name: "config allow: bad arguments", args: line("config allow", "ingress", "relay"), code: exitUsage},
		exitRow{name: "node keys: bad arguments", args: line("node keys", "now"), code: exitUsage},
		exitRow{name: "camouflage check: bad arguments", args: line("camouflage check"), code: exitUsage},
		exitRow{name: "camouflage check: no site", args: line("camouflage check", "192.0.2.1"), code: exitFailure, stderr: "site"},
		exitRow{name: "plugin add: bad arguments", args: []string{"plugin", "add"}, code: exitUsage},
		exitRow{name: "plugin add: missing options", args: []string{"plugin", "add", "-options", "/nonexistent", "/bin/sh"}, code: exitNoInput},
		exitRow{name: "plugin list: bad arguments", args: []string{"plugin", "list", "now"}, code: exitUsage},
		exitRow{name: "plugin remove: bad arguments", args: []string{"plugin", "remove"}, code: exitUsage},
		exitRow{name: "start: bad arguments", args: []string{"start", "now"}, code: exitUsage},
		exitRow{name: "rollback: bad arguments", args: []string{"rollback", "now"}, code: exitUsage},
		exitRow{name: "service install: bad arguments", args: []string{"service", "install", "now"}, code: exitUsage},
		exitRow{name: "service install: a removed flag", args: []string{"service", "install", "-connect-on-boot", "on"}, code: exitUsage, stderr: `thinkpol connect-on-boot \[on\|off\]`},
		exitRow{name: "service uninstall: bad arguments", args: []string{"service", "uninstall", "now"}, code: exitUsage},
		exitRow{name: "service update: no binary", args: []string{"service", "update"}, code: exitUsage},
		exitRow{name: "service update: a binary and -rollback", args: []string{"service", "update", "-rollback", "now"}, code: exitUsage},
		exitRow{name: "service update: no wait", args: []string{"service", "update", "-wait", "0s", "now"}, code: exitUsage},
		exitRow{name: "service connect-on-boot: removed", args: []string{"service", "connect-on-boot", "on"}, code: exitUsage, stderr: `thinkpol connect-on-boot \[on\|off\]`},
		exitRow{name: "keygen: success", args: []string{"keygen", "-out", filepath.Join(dir, "keys"), "device-c"}, code: exitOK},
		exitRow{name: "keygen: bad arguments", args: []string{"keygen"}, code: exitUsage},
	)
	// Root reads whatever it is refused by its mode.
	if !root {
		for _, name := range []string{"space", "cache"} {
			unreadable, _ := m0Node(t, "device-a")
			dir := map[string]string{"space": filepath.Dir(mapPath(unreadable)), "cache": filepath.Join(unreadable, "cache")}[name]
			if err := errors.Join(os.MkdirAll(dir, 0o700), os.Chmod(dir, 0)); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			rows = append(rows, exitRow{name: "up: unreadable " + name, args: line("up", at(unreadable, "-no-config")...), code: exitNoPerm, stderr: "permission denied"})
		}
		taken := trusteddirtest.TempDir(t)
		if err := os.Chmod(taken, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(taken, 0o700) })
		rows = append(rows, exitRow{name: "config init: a directory it can't write", args: line("config init", "-config", filepath.Join(taken, "config.json"), "-mode", "tunnel"), code: exitNoPerm, stderr: "permission denied"})
	}
	switch remove := []string{"plugin", "remove", "-socket", down, "pigeon"}; {
	case runtime.GOOS != "linux":
		rows = append(rows,
			exitRow{name: "plugin add: not Linux", args: []string{"plugin", "add", "/bin/sh"}, code: exitFailure, stderr: "needs Linux"},
			exitRow{name: "plugin list: not Linux", args: []string{"plugin", "list", "-socket", down}, code: exitFailure, stderr: "needs Linux"},
			exitRow{name: "plugin remove: not Linux", args: remove, code: exitFailure, stderr: "needs Linux"})
	case !root:
		rows = append(rows,
			exitRow{name: "plugin add: permission denied", args: []string{"plugin", "add", "/bin/sh"}, code: exitNoPerm, stderr: "as root"},
			exitRow{name: "plugin remove: permission denied", args: remove, code: exitNoPerm, stderr: "as root"})
	}
	// Root (a lab node) would act on the host; an OS without a service
	// manager refuses as unsupported first.
	if !root && (runtime.GOOS == "linux" || runtime.GOOS == "darwin") {
		rows = append(rows,
			exitRow{name: "rollback: permission denied", args: []string{"rollback"}, code: exitNoPerm, stderr: "as root"},
			exitRow{name: "service install: permission denied", args: []string{"service", "install"}, code: exitNoPerm, stderr: "as root"},
			exitRow{name: "service uninstall: permission denied", args: []string{"service", "uninstall"}, code: exitNoPerm, stderr: "as root"},
			exitRow{name: "service update: permission denied", args: []string{"service", "update", missing}, code: exitNoPerm, stderr: "as root"},
		)
	}
	// Root (a lab node, no service installed): a binary that isn't there
	// is refused before anything is read or changed.
	if root && runtime.GOOS == "linux" {
		rows = append(rows, exitRow{name: "service update: missing binary", args: []string{"service", "update", missing}, code: exitNoInput})
	}

	tested, changes, outcomes := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, r := range rows {
		c, _, ok := matchCommand(r.args)
		t.Run(r.name, func(t *testing.T) {
			code, stdout, stderr := runCLI(t, r.args...)
			var broke []string
			if code != r.code {
				broke = append(broke, fmt.Sprintf("exit %d, want %d", code, r.code))
			}
			// A failure prints to stdout only what its row expects: the
			// status after a change that failed at the node.
			if r.code != exitOK && r.stdout == "" && stdout != "" {
				broke = append(broke, "a failure printed to stdout")
			}
			if !regexp.MustCompile(r.stdout).MatchString(stdout) {
				broke = append(broke, fmt.Sprintf("stdout doesn't match %q", r.stdout))
			}
			if !regexp.MustCompile(r.stderr).MatchString(stderr) {
				broke = append(broke, fmt.Sprintf("stderr doesn't match %q", r.stderr))
			}
			if len(broke) > 0 {
				t.Errorf("%q: %s\nstdout:\n%s\nstderr:\n%s", r.args, strings.Join(broke, "; "), stdout, stderr)
			}
		})
		if ok {
			tested[c.path] = true
			changes[c.path] = changed() || changes[c.path]
			outcomes[c.path] = outcomes[c.path] || r.outcome
		}
	}
	for path, c := range commands {
		if !c.hidden && !testOnly[path] && !tested[path] {
			t.Errorf("thinkpol %s has no rows", path)
		}
	}
	// A command that changes the node prints how the change ended, the
	// status on a 1 too (printOutcome): one that returned its error
	// directly would pass every row but these.
	for path := range changes {
		if changes[path] && !outcomes[path] {
			t.Errorf("thinkpol %s changes the node, but has no row where the change fails at the node", path)
		}
	}
}

// brokenWriter fails every write.
type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("stdout is gone") }

// A change that ends in 1 returns the status's printing error with its
// own: neither hides the other.
func TestAFailedChangeKeepsTheStatusWriteError(t *testing.T) {
	m := agenttest.New(t, connectedDevice())
	m.Fail = &domain.DNSUnprotectedError{}
	socket := serveStatus(t, m)
	err := runConnect(context.Background(), env{stdin: strings.NewReader(""), stdout: brokenWriter{}, stderr: io.Discard}, []string{"-socket", socket})
	if localapi.RefusalIn(err).Code != "dns_not_protected" || !strings.Contains(err.Error(), "stdout is gone") {
		t.Fatalf("got %v; want dns_not_protected and the write's error", err)
	}
	if code := exitCode(err); code != exitFailure {
		t.Errorf("exit %d, want %d", code, exitFailure)
	}
}

// diag without an agent answering exits by what it got (TP-133), run as
// the command runs: the host's snapshot with no agent running is all
// there is to take, 0; with one that holds the socket and doesn't answer,
// the snapshot is still written, but short of the agent's, 69
// (EX_UNAVAILABLE, the service unavailable); with an agent answering once
// the host was read, the snapshot is written and is no dead run's, 69; a
// caller who may not read the host, 77 either way and no snapshot
// (EX_NOPERM: root gets the snapshot, which is the way out). A snapshot
// that can't be written is 1, whatever the agent did: it didn't get out.
func TestDiagWithoutAnAgentExitsBySysexits(t *testing.T) {
	keepUpGlobals(t)
	wait, reader := diagWait, diagReadHost
	t.Cleanup(func() { diagWait, diagReadHost = wait, reader })
	diagWait = 200 * time.Millisecond
	hostRead := func(_ context.Context, p agent.AgentPresence) (agent.Diagnostics, error) {
		return agent.Diagnostics{Agent: p, StatusUnreadable: "test"}, nil
	}
	refused := func(context.Context, agent.AgentPresence) (agent.Diagnostics, error) {
		return agent.Diagnostics{}, agent.ErrDiagNeedsRoot
	}
	// Not t.TempDir: a unix socket's path is short (104 bytes on macOS).
	dir, err := os.MkdirTemp("", "tpdg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	hangs, down, later := filepath.Join(dir, "api.sock"), filepath.Join(dir, "none.sock"), filepath.Join(dir, "later.sock")
	l, err := net.Listen("unix", hangs)
	if err != nil {
		t.Fatal(err)
	}
	accepted := make(chan struct{})
	t.Cleanup(func() { _ = l.Close(); <-accepted })
	go func() {
		defer close(accepted)
		var held []net.Conn
		defer func() {
			for _, c := range held {
				_ = c.Close()
			}
		}()
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			held = append(held, c)
		}
	}()
	// An agent comes up at later while the host is read.
	agentUp := serveAPI(t, agenttest.New(t, connectedDevice()), localapi.Policy{Service: strconv.Itoa(os.Geteuid())})
	restarts := func(ctx context.Context, p agent.AgentPresence) (agent.Diagnostics, error) {
		if err := os.Rename(agentUp, later); err != nil {
			return agent.Diagnostics{}, err
		}
		return hostRead(ctx, p)
	}
	notAFile := filepath.Join(dir, "a-directory")
	if err := os.Mkdir(notAFile, 0o700); err != nil {
		t.Fatal(err)
	}
	for i, row := range []struct {
		name   string
		socket string
		read   localapi.HostReader
		out    string // -o's file; "" a new one
		code   int
		agent  string // "": no snapshot
		stderr string
	}{
		{"not running", down, hostRead, "", exitOK, "not_running", `^$`},
		{"not answering", hangs, hostRead, "", exitUnavailable, "not_answering", `waiting up to 0 s for it(.|\n)*\(.+ within .+\).*\[service_not_answering\]`},
		{"restarted during the read", later, restarts, "", exitUnavailable, "restarted_during_read", `at .*later\.sock now, .* as not_running\).*\[service_restarted_during_read\]`},
		{"not running, not root", down, refused, "", exitNoPerm, "", "as root"},
		{"not answering, not root", hangs, refused, "", exitNoPerm, "", "as root"},
		{"not running, the snapshot not written", down, hostRead, notAFile, exitFailure, "", "not a regular file"},
		{"not answering, the snapshot not written", hangs, hostRead, notAFile, exitFailure, "", "not a regular file.*the thinkpol service is not answering"},
	} {
		t.Run(row.name, func(t *testing.T) {
			diagReadHost = row.read
			out := row.out
			if out == "" {
				out = filepath.Join(dir, fmt.Sprintf("diag-%d.json", i))
			}
			code, stdout, stderr := runCLI(t, "diag", "-socket", row.socket, "-o", out)
			if code != row.code || stdout != "" || !regexp.MustCompile(row.stderr).MatchString(stderr) {
				t.Fatalf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", code, row.code, stdout, stderr)
			}
			snapshot, err := os.ReadFile(out)
			switch {
			case row.agent == "" && row.out == "" && !errors.Is(err, os.ErrNotExist):
				t.Errorf("a snapshot was written: %q, %v", snapshot, err)
			case row.agent != "" && (err != nil || !strings.Contains(string(snapshot), `"agent": "`+row.agent+`"`)):
				t.Errorf("snapshot %q, %v; want agent %q", snapshot, err, row.agent)
			}
		})
	}
}

// connect names why DNS isn't protected after the refusal's text, keeps
// its code and exits 1, and prints the status with the causes beside the
// problem.
func TestConnectNamesWhyDNSIsNotProtected(t *testing.T) {
	st := connectedDevice()
	st.Names.Unprotected = true
	st.Names.Causes = []string{"pointing the system's DNS at the node failed"}
	m := agenttest.New(t, st)
	m.Fail = &domain.DNSUnprotectedError{Causes: dns.Causes(dns.PointingFailed(errors.New("detail for the log only")))}
	socket := serveStatus(t, m)
	code, stdout, stderr := runCLI(t, "connect", "-socket", socket)
	if code != exitFailure {
		t.Errorf("exit %d, want %d", code, exitFailure)
	}
	if want := "the tunnel stays up (pointing the system's DNS at the node failed) [dns_not_protected]\n"; !strings.HasSuffix(stderr, want) || strings.Contains(stderr, "detail for the log only") {
		t.Errorf("stderr %q, want it to end %q", stderr, want)
	}
	if want := "dns_not_protected (pointing the system's DNS at the node failed)"; !strings.Contains(stdout, want) {
		t.Errorf("no %q in the status:\n%s", want, stdout)
	}
}

// Only a quit of the service has its next start go by connect-on-boot.
func TestAQuitForgetsTheBootsConnectChoice(t *testing.T) {
	service := agent.Config{Service: true}
	for _, c := range []struct {
		name string
		cfg  agent.Config
		err  error
		kept bool
	}{
		{"a quit", service, wrap(agent.ErrQuit), false},
		{"a quit, run by hand", agent.Config{}, agent.ErrQuit, true},
		{"a stop", service, nil, true},
		{"a failure", service, errors.New("a failure"), true},
	} {
		record := folder.ConnectRecord{Dir: filepath.Join(trusteddirtest.TempDir(t), "thinkpol"), Boot: func() (string, error) { return "boot-1", nil }}
		if err := record.Save(false); err != nil {
			t.Fatal(err)
		}
		_ = upEnded(c.cfg, record, c.err)
		if _, kept, err := record.Load(); err != nil || kept != c.kept {
			t.Errorf("%s: kept %v (%v), want %v", c.name, kept, err, c.kept)
		}
	}
}

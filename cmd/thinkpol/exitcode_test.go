package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/KucherenkoIvan/go-kernel/ddd"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/folder"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/localapi"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/service"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/trusteddir/trusteddirtest"
)

// wrap is err as a command returns it, with context.
func wrap(err error) error { return fmt.Errorf("context: %w", err) }

// What a command fails with maps to one code, however it is wrapped:
// typed errors first, then the local API's refusals by code, and 1 for
// anything unnamed, an errno alone included.
func TestExitCodeMapsEachFailure(t *testing.T) {
	for _, c := range []struct {
		err  error
		code int
	}{
		{nil, exitOK},
		{errors.New("anything else"), exitFailure},
		{wrap(errUsage), exitUsage},
		{argsError{errors.New("a removed form")}, exitUsage},
		{wrap(&localapi.Refusal{Code: "unknown_split_tunnel"}), exitUsage},
		{wrap(inputError{wrap(fs.ErrNotExist)}), exitNoInput},
		{wrap(inputError{wrap(fs.ErrPermission)}), exitNoPerm},
		{inputError{errors.New("not a regular file")}, exitFailure},
		// An errno the command didn't name as its input: an output, or
		// something deep in it.
		{wrap(fs.ErrNotExist), exitFailure},
		{wrap(fs.ErrPermission), exitFailure},
		{wrap(&localapi.Refusal{Code: localapi.ServiceDown}), exitUnavailable},
		{wrap(&localapi.Refusal{Code: "not_running"}), exitUnavailable},
		{wrap(agent.ErrAnotherAgent), exitTempFail},
		{errors.Join(wrap(agent.ErrAnotherAgent), errors.New("printing failed")), exitTempFail},
		{wrap(&localapi.Refusal{Code: localapi.MembershipUnknown}), exitTempFail},
		{wrap(&localapi.Refusal{Code: localapi.MembershipCheckFailed}), exitFailure},
		{wrap(&localapi.Refusal{Code: localapi.PermissionDenied}), exitNoPerm},
		{wrap(&localapi.Refusal{Code: localapi.RootOnly}), exitNoPerm},
		{wrap(agent.ErrRollbackNeedsRoot), exitNoPerm},
		{wrap(service.ErrNeedsRoot), exitNoPerm},
		{&agent.ConfigError{Err: wrap(fs.ErrNotExist)}, exitConfig},
		{inputError{&agent.ConfigError{Err: wrap(fs.ErrPermission)}}, exitConfig},
		{wrap(&localapi.Refusal{Code: "dns_not_protected"}), exitFailure},
		{wrap(&localapi.Refusal{Code: "closed_off"}), exitFailure},
		{wrap(&localapi.Refusal{Code: "split_tunnel_unavailable"}), exitFailure},
		{wrap(&localapi.Refusal{Code: "start_failed"}), exitFailure},
		{wrap(&localapi.Refusal{Code: "kill_switch_not_enforced"}), exitFailure},
		{wrap(service.ErrUpdateRunning), exitTempFail},
		{wrap(trusteddir.ErrLocked), exitTempFail},
		{wrap(service.ErrNotBack), exitUnavailable},
		// A failed update that rolled back, the node as it was: 1.
		{errors.New("update to v2 failed: ...; rolled back"), exitFailure},
	} {
		if got := exitCode(c.err); got != c.code {
			t.Errorf("%v: exit %d, want %d", c.err, got, c.code)
		}
	}
}

// The service manager restarts an agent by its exit status: after everything but a
// member's quit, which alone has the next start go by connect-on-boot. What ends without an error prints nothing into the crash trace.
func TestOnlyAQuitEndsTheServiceForGood(t *testing.T) {
	service := agent.Config{Service: true}
	failed := errors.New("a failure")
	for _, c := range []struct {
		name string
		cfg  agent.Config
		err  error
		code int
	}{
		{"a quit", service, wrap(agent.ErrQuit), 0},
		{"a quit, run by hand", agent.Config{}, agent.ErrQuit, 0},
		{"a stop", service, nil, 143},
		{"a stop by a signal", service, context.Canceled, 143},
		{"a stop, run by hand", agent.Config{}, nil, 0},
		{"a failure", service, failed, exitFailure},
	} {
		record := folder.ConnectRecord{Dir: filepath.Join(trusteddirtest.TempDir(t), "thinkpol"), Boot: func() (string, error) { return "boot-1", nil }}
		if err := record.Save(false); err != nil {
			t.Fatal(err)
		}
		if got := exitCode(upEnded(c.cfg, record, c.err)); got != c.code {
			t.Errorf("%s: exit %d, want %d", c.name, got, c.code)
		}
		if _, kept, err := record.Load(); err != nil || kept != (c.name != "a quit") {
			t.Errorf("%s: this boot's connect choice kept %v (%v)", c.name, kept, err)
		}
	}
	register(command{path: "stopped-for-test", hidden: true, run: func(context.Context, env, []string) error { return upEnded(service, folder.ConnectRecord{}, nil) }})
	t.Cleanup(func() { delete(commands, "stopped-for-test") })
	if code, stdout, stderr := runCLI(t, "stopped-for-test"); code != 143 || stdout+stderr != "" {
		t.Errorf("a clean stop: exit %d, said %q", code, stdout+stderr)
	}
}

// The old sentinels are the one needs-root type, so callers that match
// either keep working.
func TestTheNeedsRootErrorsAreOneType(t *testing.T) {
	for _, err := range []error{agent.ErrRollbackNeedsRoot, service.ErrNeedsRoot} {
		var nr *agent.NeedsRootError
		if !errors.As(wrap(err), &nr) || !errors.Is(wrap(err), err) {
			t.Errorf("%v: not an *agent.NeedsRootError, or not itself", err)
		}
	}
	if errors.Is(agent.ErrRollbackNeedsRoot, service.ErrNeedsRoot) {
		t.Error("rollback's refusal is the service's")
	}
}

// Every refusal a member can meet has its exit code and its sentence, with every detail that
// it carries.
func TestEveryRefusalIsSaid(t *testing.T) {
	declared := map[string]bool{}
	for _, file := range []string{"domain/errors.go", "adapters/localapi/errors.go"} {
		src, err := os.ReadFile(filepath.Join("../../internal/agent", file))
		if err != nil {
			t.Fatal(err)
		}
		for _, code := range regexp.MustCompile(`"([a-z]+(_[a-z]+)+)"`).FindAllStringSubmatch(string(src), -1) {
			declared[code[1]] = true
		}
	}
	for _, notTheAPIs := range []string{"connection_invalid_move", "other_nodes_section", "no_plugin", "bad_transport_name", "built_in_transport"} {
		delete(declared, notTheAPIs)
	}
	if len(declared) != len(refusals) {
		t.Errorf("%d codes declared, %d said", len(declared), len(refusals))
	}
	for code := range declared {
		if text := said(&localapi.Refusal{Code: code}).Error(); refusals[code].exit == exitOK || text == "" || strings.Contains(text, code) {
			t.Errorf("%s: exit %d, %q", code, refusals[code].exit, text)
		}
	}
	for detail, err := range map[string]error{
		"tun":          &domain.StartFailedError{Step: "tun"},
		`set on "eth"`: &domain.DNSUnprotectedError{Causes: []string{`set on "eth"`}},
		"apply_failed": &domain.KillSwitchNotEnforcedError{Reason: domain.KillSwitchApplyFailed},
		"routes, dns":  &domain.HostNotRestoredError{Left: []string{"routes", "dns"}},
	} {
		text := said(wrap(&localapi.Refusal{Code: err.Error(), Details: ddd.DomainErrorDetails(err)})).Error()
		if !strings.HasPrefix(text, "context: ") || !strings.Contains(text, detail) {
			t.Errorf("%s: no %q in %q", err, detail, text)
		}
	}
	if text := said(wrap(&localapi.Refusal{Code: "made_up"})).Error(); text != "context: refused: made_up" {
		t.Errorf("a code from a newer service: %q", text)
	}
}

// inputAt names an input by where the path error is: the input itself,
// a directory on the way to it, or a file directly in a named
// directory; nothing else, an output beside them included.
func TestInputAtNamesOnlyTheInputs(t *testing.T) {
	dir := t.TempDir()
	spec, keys := filepath.Join(dir, "in", "spec.yaml"), filepath.Join(dir, "keys")
	for _, c := range []struct {
		path string
		want bool
	}{
		{spec, true},
		{filepath.Join(dir, "in"), true},
		{keys, true},
		{filepath.Join(keys, "space.pub"), true},
		{filepath.Join(keys, "sub", "space.pub"), false},
		{filepath.Join(dir, "out", "map.bin"), false},
		{filepath.Join(dir, "in", "spec.yaml.new"), false},
	} {
		err := inputAt(&fs.PathError{Op: "open", Path: c.path, Err: fs.ErrNotExist}, []string{spec}, []string{keys})
		if got := errors.As(err, new(inputError)); got != c.want {
			t.Errorf("%s: an input %v, want %v", c.path, got, c.want)
		}
	}
	if err := inputAt(errors.New("no path"), []string{spec}, nil); errors.As(err, new(inputError)) {
		t.Error("an error without a path is an input")
	}
}

// A refusal names its code on stderr; one without a code adds nothing.
func TestCodeSuffix(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{wrap(&localapi.Refusal{Code: "dns_not_protected"}), " [dns_not_protected]"},
		{wrap(&localapi.Refusal{}), ""},
		{errors.New("no refusal"), ""},
	} {
		if got := codeSuffix(c.err); got != c.want {
			t.Errorf("%v: %q, want %q", c.err, got, c.want)
		}
	}
}

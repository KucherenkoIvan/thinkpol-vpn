//go:build unix

package localapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/KucherenkoIvan/go-kernel/grpckit"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/logring"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/router"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/netmap"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

// fakeNode is a node whose state the test sets.
type fakeNode struct {
	mu         sync.Mutex
	st         agent.Status
	connectErr error
	// spacePresetErr is what SetRulePreset("space") returns.
	spacePresetErr error
	// diag is what Diagnose reports besides the status; host records
	// what it was last asked for.
	diag agent.Diagnostics
	host *bool
	// toggleErr is what a kill switch toggle returns once stored.
	toggleErr error
}

// askedHost is what the last Diagnose was asked for: nil before any.
func (n *fakeNode) askedHost() *bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.host
}

func (n *fakeNode) Diagnose(_ context.Context, host bool) agent.Diagnostics {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.host = &host
	d := n.diag
	d.Status, d.HostParts = n.st, host
	return d
}

func (n *fakeNode) SetRulePreset(_ context.Context, preset string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if preset == "all-but-domestic" {
		return agent.ErrPresetUnavailable
	}
	if preset == "space" {
		return n.spacePresetErr
	}
	if preset != "everything" {
		return agent.ErrUnknownPreset
	}
	n.st.RulePreset = preset
	return nil
}

func (n *fakeNode) SetConnectOnBoot(on bool) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.st.Mode == agent.ModeServer {
		return agent.ErrServerMode
	}
	n.st.ConnectOnBoot = on
	return nil
}

func (n *fakeNode) SetKillSwitch(_ context.Context, on bool) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.st.Mode == agent.ModeServer {
		return agent.ErrServerMode
	}
	if on && n.st.RouteScope == routetable.RouteScopeOverlay {
		return agent.ErrKillSwitchOverlayRoutes
	}
	n.st.KillSwitch.On, n.st.KillSwitch.Active, n.st.KillSwitch.Enforced = on, on, n.toggleErr == nil
	return n.toggleErr
}

func (n *fakeNode) SetAllowLAN(_ context.Context, on bool) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.st.Mode == agent.ModeServer {
		return agent.ErrServerMode
	}
	n.st.KillSwitch.AllowLAN = on
	return n.toggleErr
}

func (n *fakeNode) Status() agent.Status {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.st
}

func (n *fakeNode) Connect(context.Context) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.connectErr != nil {
		return n.connectErr
	}
	n.st.Connection = agent.Connected
	n.st.DataPlane = &dataplane.Status{MTU: 1328, IPv6: true, Egresses: []router.EgressStatus{{Name: "overlay", MTU: 1328}}}
	return nil
}

func (n *fakeNode) Disconnect(context.Context) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.st.Connection, n.st.DataPlane = agent.Disconnected, nil
	return nil
}

// shortTempDir is a temporary directory short enough for a socket path
// (macOS allows about 104 bytes).
func shortTempDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "tpapi")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

type served struct {
	socket string
	node   *fakeNode
	logs   *logring.Ring
	stop   context.CancelFunc
	done   chan error
}

func serve(t *testing.T, p Policy) *served {
	t.Helper()
	return serveGated(t, p, p)
}

// serveGated is serve with the socket's directory made for gate: for a
// call policy whose group the test can't give a directory to.
func serveGated(t *testing.T, p, gate Policy) *served {
	t.Helper()
	s := &served{
		socket: filepath.Join(shortTempDir(t), "api", "api.sock"),
		node:   &fakeNode{st: agent.Status{Mode: agent.ModeDevice, Space: netmap.SpaceID{0xab, 1}, MapVersion: 7}},
		logs:   logring.New(1 << 16),
		done:   make(chan error, 1),
	}
	l, err := Listen(s.socket, gate)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.stop = cancel
	srv := NewGRPCServer(ctx, Options{Node: s.node, Logs: s.logs, Log: slog.New(slog.DiscardHandler), Version: testVersion}, p)
	go func() { s.done <- grpckit.Serve(ctx, srv, l) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-s.done:
		case <-time.After(15 * time.Second):
			t.Error("the server didn't stop")
		}
	})
	return s
}

func dial(t *testing.T, socket string) *Client {
	t.Helper()
	c, err := Dial(socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func me() Policy { return Policy{ServiceUID: uint32(os.Geteuid())} }

func TestTheCLIControlsTheNode(t *testing.T) {
	s := serve(t, me())
	c := dial(t, s.socket)
	ctx := context.Background()

	st, err := c.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.GetConnection() != localapiv1.Connection_CONNECTION_DISCONNECTED || st.GetMapVersion() != 7 ||
		st.GetSpaceId() != (netmap.SpaceID{0xab, 1}).String() || st.GetHealth().GetLevel() != localapiv1.HealthLevel_HEALTH_LEVEL_DOWN {
		t.Fatalf("status %v", st)
	}
	// The agent's version: the installed binary's, after an update.
	if st.GetAgentVersion() != testVersion {
		t.Fatalf("agent version %q, want %q", st.GetAgentVersion(), testVersion)
	}
	if st, err = c.Connect(ctx); err != nil || st.GetConnection() != localapiv1.Connection_CONNECTION_CONNECTED || st.GetDataPlane().GetMtu() != 1328 ||
		st.GetAgentVersion() != testVersion {
		t.Fatalf("connect: %v, %v", st, err)
	}
	var out bytes.Buffer
	if err := WriteStatus(&out, st, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`state: +connected`, `health: +ok`, "map version 7", "mtu 1328, ipv6 on", `overlay \(mtu 1328\)`, `version: +` + regexp.QuoteMeta(testVersion)} {
		if !regexp.MustCompile(want).MatchString(out.String()) {
			t.Errorf("no %q in\n%s", want, out.String())
		}
	}
	if st, err = c.Disconnect(ctx); err != nil || st.GetConnection() != localapiv1.Connection_CONNECTION_DISCONNECTED {
		t.Fatalf("disconnect: %v, %v", st, err)
	}

	spaces, err := c.Spaces(ctx)
	if err != nil || len(spaces) != 1 || !spaces[0].GetActive() || spaces[0].GetId() != st.GetSpaceId() {
		t.Fatalf("spaces %v, %v", spaces, err)
	}
	if st, err := c.SetRulePreset(ctx, "everything"); err != nil || st.GetRulePreset() != "everything" {
		t.Fatalf("preset: %v, %v", st, err)
	}
	if _, err := c.SetRulePreset(ctx, "all-but-domestic"); !errors.Is(err, ErrPresetUnavailable) {
		t.Fatalf("got %v, want ErrPresetUnavailable", err)
	}
	for _, tc := range []struct{ node, want error }{
		{agent.ErrPresetNotEnforced, ErrPresetNotEnforced},
		{agent.ErrPresetIncomplete, ErrPresetIncomplete},
	} {
		s.node.mu.Lock()
		s.node.spacePresetErr = fmt.Errorf("%w: laying out failed", tc.node)
		s.node.mu.Unlock()
		if _, err := c.SetRulePreset(ctx, "space"); !errors.Is(err, tc.want) {
			t.Fatalf("got %v, want %v", err, tc.want)
		}
	}
	if _, err := c.SetRulePreset(ctx, "nope"); !errors.Is(err, ErrUnknownPreset) {
		t.Fatalf("got %v, want ErrUnknownPreset", err)
	}
	for _, on := range []bool{true, false} {
		st, err := c.SetConnectOnBoot(ctx, on)
		if err != nil || st.GetConnectOnBoot() != on {
			t.Fatalf("connect-on-boot %v: %v, %v", on, st, err)
		}
		if got, err := c.ConnectOnBoot(ctx); err != nil || got != on {
			t.Fatalf("connect-on-boot shown: %v, %v; want %v", got, err, on)
		}
		out.Reset()
		if err := WriteStatus(&out, st, time.Now()); err != nil {
			t.Fatal(err)
		}
		if want := "connect-on-boot: +" + map[bool]string{true: "on", false: "off"}[on] + "\n"; !regexp.MustCompile(want).MatchString(out.String()) {
			t.Errorf("no %q in\n%s", want, out.String())
		}
	}
	// The kill switch's toggles: set through the API, shown in the status.
	if st, err := c.SetKillSwitch(ctx, true); err != nil || !st.GetKillSwitch().GetOn() {
		t.Fatalf("kill switch on: %v, %v", st, err)
	}
	st, err = c.SetAllowLAN(ctx, true)
	if err != nil || !st.GetKillSwitch().GetAllowLan() || !st.GetKillSwitch().GetOn() {
		t.Fatalf("allow-LAN on: %v, %v", st, err)
	}
	if k, err := c.KillSwitch(ctx); err != nil || !k.GetOn() || !k.GetAllowLan() || !k.GetEnforced() {
		t.Fatalf("kill switch shown: %v, %v", k, err)
	}
	out.Reset()
	if err := WriteStatus(&out, st, time.Now()); err != nil {
		t.Fatal(err)
	}
	if want := "kill switch: +on, allow-LAN on \\(in place\\)\n"; !regexp.MustCompile(want).MatchString(out.String()) {
		t.Errorf("no %q in\n%s", want, out.String())
	}
	s.node.mu.Lock()
	s.node.st.Mode = agent.ModeServer
	s.node.mu.Unlock()
	if _, err := c.SetKillSwitch(ctx, true); !errors.Is(err, ErrServerMode) {
		t.Fatalf("kill switch on a server: %v, want ErrServerMode", err)
	}
	if _, err := c.SetAllowLAN(ctx, true); !errors.Is(err, ErrServerMode) {
		t.Fatalf("allow-LAN on a server: %v, want ErrServerMode", err)
	}
	if _, err := c.KillSwitch(ctx); !errors.Is(err, ErrServerMode) {
		t.Fatalf("kill switch shown on a server: %v, want ErrServerMode", err)
	}
	if st, err := c.Status(ctx); err != nil || st.GetKillSwitch() != nil {
		t.Fatalf("a server's status has a kill switch: %v, %v", st.GetKillSwitch(), err)
	}
	if _, err := c.SetConnectOnBoot(ctx, true); !errors.Is(err, ErrServerMode) {
		t.Fatalf("connect-on-boot on a server: %v, want ErrServerMode", err)
	}
	if on, err := c.ConnectOnBoot(ctx); !errors.Is(err, ErrServerMode) || err.Error() != refusalMsg(ErrServerMode, "") {
		t.Fatalf("connect-on-boot shown on a server: %v, %v; want ErrServerMode", on, err)
	}
	s.node.mu.Lock()
	s.node.st.Mode = agent.ModeDevice
	s.node.mu.Unlock()

	s.node.mu.Lock()
	s.node.connectErr = &agent.StartError{Step: agent.StepTUN, Err: errors.New("detail 192.0.2.1 for the log only")}
	s.node.mu.Unlock()
	// The raw RPC's code: a failed start is a domain error not in the
	// table, so the interceptor's default goes out.
	if _, raw := c.api.Connect(ctx, &localapiv1.ConnectRequest{}); status.Code(raw) != codes.FailedPrecondition {
		t.Fatalf("raw connect: %v, want %s", raw, codes.FailedPrecondition)
	}
	_, err = c.Connect(ctx)
	if err == nil || !strings.Contains(err.Error(), `step "tun"`) || strings.Contains(err.Error(), "192.0.2.1") {
		t.Fatalf("got %v, want the step and no detail", err)
	}
	if !errors.Is(err, ErrStartFailed) {
		t.Fatalf("got %v, want ErrStartFailed", err)
	}
	s.node.mu.Lock()
	s.node.connectErr = agent.ErrServerMode
	s.node.mu.Unlock()
	if _, err := c.Connect(ctx); !errors.Is(err, ErrServerMode) {
		t.Fatalf("got %v, want ErrServerMode", err)
	}
	// Connected with DNS not protected: the causes after the message, the
	// failure's own detail nowhere.
	s.node.mu.Lock()
	s.node.connectErr = fmt.Errorf("%w: %w", agent.ErrDNSUnprotected, dns.PointingFailed(errors.New("detail 192.0.2.1 for the log only")))
	s.node.mu.Unlock()
	_, err = c.Connect(ctx)
	if want := refusalMsg(ErrDNSUnprotected, "") + " (pointing the system's DNS at the node failed)"; !errors.Is(err, ErrDNSUnprotected) || err.Error() != want {
		t.Fatalf("got %v, want ErrDNSUnprotected saying %q", err, want)
	}

	// A toggle kept while the kill switch isn't enforced is refused with
	// the reason, for every client to see.
	s.node.mu.Lock()
	s.node.toggleErr = &agent.KillSwitchNotEnforcedError{Reason: agent.KillSwitchApplyFailed}
	s.node.mu.Unlock()
	for name, set := range map[string]func(context.Context, bool) (*localapiv1.Status, error){"kill switch": c.SetKillSwitch, "allow-LAN": c.SetAllowLAN} {
		if _, err := set(ctx, true); !errors.Is(err, ErrKillSwitchNotEnforced) || !strings.Contains(err.Error(), "apply_failed") {
			t.Errorf("%s on, not enforced: %v, want ErrKillSwitchNotEnforced with its reason", name, err)
		}
	}
	// Turning it on with overlay-only routes is refused by its own code.
	s.node.mu.Lock()
	s.node.toggleErr, s.node.st.RouteScope = nil, routetable.RouteScopeOverlay
	s.node.mu.Unlock()
	if _, err := c.SetKillSwitch(ctx, true); !errors.Is(err, ErrKillSwitchOverlayRoutes) || !strings.Contains(err.Error(), "overlay alone") {
		t.Errorf("kill switch on, overlay routes: %v, want ErrKillSwitchOverlayRoutes", err)
	}
}

func TestStreamsFollowAndEndOnShutdown(t *testing.T) {
	s := serve(t, me())
	c := dial(t, s.socket)
	for i := range 150 {
		_, _ = s.logs.Write([]byte("line " + string(rune('a'+i%26)) + "\n"))
	}
	var got []string
	if err := c.TailLogs(context.Background(), 10, false, func(lines []string, _ uint64) error {
		got = append(got, lines...)
		return nil
	}); err != nil || len(got) != 10 || got[9] != "line t" {
		t.Fatalf("last 10: %q, %v", got, err)
	}

	follow := make(chan []string, 16)
	followed := make(chan error, 1)
	go func() {
		followed <- c.TailLogs(context.Background(), 1, true, func(lines []string, _ uint64) error {
			follow <- lines
			return nil
		})
	}()
	if l := <-follow; !slices.Equal(l, []string{"line t"}) {
		t.Fatalf("first %q", l)
	}
	_, _ = s.logs.Write([]byte("fresh \x1b[31mred\n"))
	select {
	case l := <-follow:
		if !slices.Equal(l, []string{`fresh \x1b[31mred`}) {
			t.Fatalf("followed %q", l)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no new line")
	}

	statuses := make(chan *localapiv1.Status, 16)
	watched := make(chan error, 1)
	go func() {
		watched <- c.WatchStatus(context.Background(), time.Millisecond, func(st *localapiv1.Status) error {
			statuses <- st
			return nil
		})
	}()
	for range 2 {
		select {
		case <-statuses:
		case <-time.After(5 * time.Second):
			t.Fatal("no status")
		}
	}

	// A stop ends both streams cleanly, without waiting out a grace period.
	start := time.Now()
	s.stop()
	for _, ch := range []chan error{followed, watched} {
		select {
		case err := <-ch:
			if err != nil {
				t.Fatalf("stream ended with %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a stream outlived the service")
		}
	}
	if err := <-s.done; err != nil {
		t.Fatal(err)
	}
	s.done <- nil
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("stopping took %v", d)
	}
	if _, err := os.Lstat(s.socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket left behind: %v", err)
	}
	// The lock stays, released: the next service takes it.
	l, err := Listen(s.socket, me())
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Close()
}

func TestEverythingTheServiceSaysIsSanitized(t *testing.T) {
	s := serve(t, me())
	c := dial(t, s.socket)
	s.node.st.Workers = []agent.WorkerStatus{{Space: netmap.SpaceID{1}, Ready: true, Starts: 1}}
	s.node.st.PublicListeners = []agent.PublicListenerStatus{{Transport: "udp\x1b]0;pwned\x07\u202e"}}
	st, err := c.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := st.GetPublicListeners()[0].GetTransport(); got != `udp\x1b]0;pwned\x07\u202e` {
		t.Fatalf("transport %q", got)
	}
}

func TestPolicy(t *testing.T) {
	p := Policy{ServiceUID: 990, Group: 50, HasGroup: true}
	for _, tc := range []struct {
		c    Caller
		want Access
	}{
		{Caller{UID: 0}, AccessAdmin},
		{Caller{UID: 990, GIDs: []uint32{990}}, AccessAdmin},
		{Caller{UID: 1000, GIDs: []uint32{1000, 50}}, AccessControl},
		{Caller{UID: 1000, GIDs: []uint32{50}}, AccessControl},
		{Caller{UID: 1001, GIDs: []uint32{1001, 51}}, AccessNone},
	} {
		if got, _ := p.access(context.Background(), tc.c); got != tc.want {
			t.Errorf("%+v: got %d, want %d", tc.c, got, tc.want)
		}
	}
	if got, _ := (Policy{ServiceUID: 990}).access(context.Background(), Caller{UID: 1000, GIDs: []uint32{50}}); got != AccessNone {
		t.Errorf("no group: got %d", got)
	}

	if testing.Short() {
		t.Skip("NewPolicy asks the real Directory Services (dscl) on macOS")
	}
	for group, want := range map[string]Policy{
		"":                           {ServiceUID: uint32(os.Geteuid())},
		"no-such-group-for-thinkpol": {ServiceUID: uint32(os.Geteuid())},
		"4242":                       {ServiceUID: uint32(os.Geteuid()), Group: 4242, HasGroup: true},
	} {
		got, err := NewPolicy(group)
		// Membership is the OS's: Directory Services on macOS, none elsewhere.
		if wantMembership := want.HasGroup && runtime.GOOS == "darwin"; (got.Membership != nil) != wantMembership {
			t.Errorf("NewPolicy(%q): membership %v, want one: %v", group, got.Membership, wantMembership)
		}
		got.Membership = nil
		if err != nil || got != want {
			t.Errorf("NewPolicy(%q) = %+v, %v; want %+v", group, got, err, want)
		}
	}
}

// Over a real socket, by this process's real credentials: a stranger gets
// nothing, a member of the group controls but doesn't read the log.
func TestCallersAreCheckedByTheirCredentials(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may do everything")
	}
	ctx := context.Background()
	stranger := serve(t, Policy{ServiceUID: uint32(os.Geteuid()) + 1})
	c := dial(t, stranger.socket)
	if _, err := c.Status(ctx); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("stranger's status: %v", err)
	}
	err := c.TailLogs(ctx, 1, false, func([]string, uint64) error { return nil })
	if !errors.Is(err, ErrRootOnly) {
		t.Fatalf("stranger's logs: %v", err)
	}

	if _, err := c.Diagnose(ctx); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("stranger's diagnostics: %v", err)
	}
	if _, err := c.SetConnectOnBoot(ctx, true); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("stranger's connect-on-boot: %v", err)
	}

	member := serve(t, Policy{ServiceUID: uint32(os.Geteuid()) + 1, Group: uint32(os.Getegid()), HasGroup: true})
	c = dial(t, member.socket)
	if _, err := c.Connect(ctx); err != nil {
		t.Fatalf("member's connect: %v", err)
	}
	// The member's own toggle, no root needed.
	if st, err := c.SetConnectOnBoot(ctx, true); err != nil || !st.GetConnectOnBoot() {
		t.Fatalf("member's connect-on-boot: %v, %v", st, err)
	}
	if d, err := c.Diagnose(ctx); err != nil || d.GetSchemaVersion() != SchemaVersion {
		t.Fatalf("member's diagnostics: %v, %v", d, err)
	}
	// Without the parts that name public addresses: those are root's.
	if h := member.node.askedHost(); h == nil || *h {
		t.Fatal("a member was given the host parts")
	}
	err = c.TailLogs(ctx, 1, false, func([]string, uint64) error { return nil })
	if !errors.Is(err, ErrRootOnly) || !IsPermission(err) {
		t.Fatalf("member's logs: %v", err)
	}
}

// A caller the OS didn't place in time goes out as Unavailable, which a
// client may try again, and the client finds ErrMembershipUnknown in it;
// one the OS failed to place otherwise goes out as Internal, and the
// client finds ErrMembershipCheckFailed.
func TestAnUnknownMembershipIsUnavailable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may do everything")
	}
	for _, tc := range []struct {
		name string
		err  error
		code codes.Code
		want Error
	}{
		{"timed out", fmt.Errorf("no answer within 3s: %w", context.DeadlineExceeded), codes.Unavailable, ErrMembershipUnknown},
		{"failed", errors.New("opendirectoryd is down"), codes.Internal, ErrMembershipCheckFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := serveGated(t, Policy{ServiceUID: uint32(os.Geteuid()) + 1, Group: 4242424, HasGroup: true, Membership: &fakeMembership{err: tc.err}}, me())
			c := dial(t, s.socket)
			ctx := context.Background()
			if _, raw := c.api.GetStatus(ctx, &localapiv1.GetStatusRequest{}); status.Code(raw) != tc.code {
				t.Fatalf("raw status: %v, want %s", raw, tc.code)
			}
			if _, err := c.Status(ctx); !errors.Is(err, tc.want) || IsPermission(err) {
				t.Fatalf("status: %v, want %s", err, tc.want.code)
			}
		})
	}
}

func TestListenOwnsItsDirectory(t *testing.T) {
	gid := os.Getegid()
	for _, tc := range []struct {
		p              Policy
		dirMode, sMode os.FileMode
	}{
		{me(), 0o700, 0o600},
		{Policy{ServiceUID: uint32(os.Geteuid()), Group: uint32(gid), HasGroup: true}, 0o750, 0o660},
	} {
		path := filepath.Join(shortTempDir(t), "api", "api.sock")
		l, err := Listen(path, tc.p)
		if err != nil {
			t.Fatal(err)
		}
		for p, want := range map[string]os.FileMode{filepath.Dir(path): tc.dirMode, path: tc.sMode} {
			fi, err := os.Lstat(p)
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm() != want || int(fi.Sys().(*syscall.Stat_t).Gid) != gid {
				t.Errorf("%s: mode %v gid %d, want %v gid %d", p, fi.Mode().Perm(), fi.Sys().(*syscall.Stat_t).Gid, want, gid)
			}
		}
		_ = l.Close()
	}

	// A crashed service's socket is replaced.
	path := filepath.Join(shortTempDir(t), "api", "api.sock")
	l, err := Listen(path, me())
	if err != nil {
		t.Fatal(err)
	}
	l.(interface{ SetUnlinkOnClose(bool) }).SetUnlinkOnClose(false)
	_ = l.Close()
	if l, err = Listen(path, me()); err != nil {
		t.Fatalf("over a stale socket: %v", err)
	}
	_ = l.Close()

	// A directory of its own user left with another mode and group is
	// fixed; a symlink isn't followed.
	dir := filepath.Join(shortTempDir(t), "api")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o2775); err != nil {
		t.Fatal(err)
	}
	if l, err = Listen(filepath.Join(dir, "api.sock"), me()); err != nil {
		t.Fatalf("over a leftover directory: %v", err)
	}
	_ = l.Close()
	if fi, _ := os.Lstat(dir); fi.Mode().Perm() != 0o700 || fi.Mode()&os.ModeSetgid != 0 {
		t.Fatalf("left it %v", fi.Mode())
	}
	link := filepath.Join(shortTempDir(t), "api")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(filepath.Join(link, "api.sock"), me()); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("through a symlink: %v", err)
	}
	// Nor is a directory in a parent others can write to.
	open := shortTempDir(t)
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(filepath.Join(open, "api", "api.sock"), me()); err == nil || !strings.Contains(err.Error(), "no one else can write") {
		t.Fatalf("in a world-writable parent: %v", err)
	}
	// Two services: the second is refused, its socket left alone.
	path = filepath.Join(shortTempDir(t), "api", "api.sock")
	first, err := Listen(path, me())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	if _, err := Listen(path, me()); err == nil || !strings.Contains(err.Error(), "another service") {
		t.Fatalf("second service: %v", err)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("the first service's socket: %v", err)
	}

	// So is a file that isn't a socket.
	dir = filepath.Join(shortTempDir(t), "api")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "api.sock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(filepath.Join(dir, "api.sock"), me()); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Fatalf("over a file: %v", err)
	}
}

func TestDialExplainsWhyNot(t *testing.T) {
	if _, err := Dial(filepath.Join(shortTempDir(t), "none.sock")); !errors.Is(err, ErrServiceDown) || errors.Is(err, ErrNotRunning) {
		t.Fatalf("no service: %v", err)
	}
	if os.Geteuid() == 0 {
		return
	}
	s := serve(t, me())
	dir := filepath.Dir(s.socket)
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(dir, 0o700) }()
	if _, err := Dial(s.socket); !errors.Is(err, ErrPermissionDenied) || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("no access: %v", err)
	}
}

// The API failing never stops the node: the adapter logs, retries, and
// returns only when the node stops.
func TestAnAPIFailureLeavesTheNodeRunning(t *testing.T) {
	open := shortTempDir(t)
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	var mu sync.Mutex
	a := Adapter(Options{
		Socket: filepath.Join(open, "api", "api.sock"), Node: &fakeNode{}, Logs: logring.New(1 << 10),
		Log:        slog.New(slog.NewTextHandler(&lockedWriter{w: &log, mu: &mu}, nil)),
		RetryAfter: 20 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := strings.Count(log.String(), "the local API is down")
		mu.Unlock()
		if n >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no retries logged:\n%s", log.String())
		}
		select {
		case err := <-done:
			t.Fatalf("the adapter returned %v while the node runs", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	// Fixed meanwhile: it serves.
	if err := os.Chmod(open, 0o700); err != nil {
		t.Fatal(err)
	}
	var c *Client
	for c == nil {
		var err error
		if c, err = Dial(filepath.Join(open, "api", "api.sock")); err != nil {
			if time.Now().After(deadline.Add(5 * time.Second)) {
				t.Fatalf("never served: %v", err)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	if _, err := c.Status(context.Background()); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("stopped with %v", err)
	}
}

type lockedWriter struct {
	w  *bytes.Buffer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(b)
}

// Many watchers share one status per tick.
func TestWatchersShareTheStatus(t *testing.T) {
	s := serve(t, me())
	counting := &countingNode{fakeNode: s.node}
	srv := &server{node: counting}
	start := time.Now()
	for range 100 {
		srv.sharedStatus()
	}
	// One read per minWatchInterval: one, unless a busy machine stalled
	// the loop for longer than that.
	if n, most := counting.calls.Load(), 1+int32(time.Since(start)/minWatchInterval); n > most || n < 1 {
		t.Fatalf("%d status reads for 100 watchers in one tick", n)
	}
}

type countingNode struct {
	*fakeNode
	calls atomic.Int32
}

func (n *countingNode) Status() agent.Status {
	n.calls.Add(1)
	return n.fakeNode.Status()
}

func TestListenHoldsAtMostMaxConns(t *testing.T) {
	path := filepath.Join(shortTempDir(t), "api", "api.sock")
	l, err := Listen(path, me())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	accepted := make(chan net.Conn, MaxConns+1)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			accepted <- c
		}
	}()
	for range MaxConns + 1 {
		c, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
	}
	var held []net.Conn
	for range MaxConns {
		select {
		case c := <-accepted:
			held = append(held, c)
		case <-time.After(5 * time.Second):
			t.Fatalf("accepted %d", len(held))
		}
	}
	select {
	case <-accepted:
		t.Fatal("accepted past the limit")
	case <-time.After(200 * time.Millisecond):
	}
	_ = held[0].Close()
	select {
	case c := <-accepted:
		_ = c.Close()
	case <-time.After(5 * time.Second):
		t.Fatal("a closed connection didn't free its slot")
	}
	for _, c := range held[1:] {
		_ = c.Close()
	}
}

// panickyNode panics in Status while panics is set.
type panickyNode struct {
	*fakeNode
	panics atomic.Bool
}

func (n *panickyNode) Status() agent.Status {
	if n.panics.Load() {
		panic("status")
	}
	return n.fakeNode.Status()
}

// A handler that panics fails its own call, not the service: grpckit's
// standard chain, outermost on NewGRPCServer's server, recovers unary and
// streaming handlers alike.
func TestAPanickingHandlerFailsOnlyItsCall(t *testing.T) {
	socket := filepath.Join(shortTempDir(t), "api", "api.sock")
	l, err := Listen(socket, me())
	if err != nil {
		t.Fatal(err)
	}
	node := &panickyNode{fakeNode: &fakeNode{}}
	ctx, cancel := context.WithCancel(context.Background())
	srv := NewGRPCServer(ctx, Options{Node: node, Logs: logring.New(1 << 10), Log: slog.New(slog.DiscardHandler)}, me())
	done := make(chan error, 1)
	go func() { done <- grpckit.Serve(ctx, srv, l) }()
	t.Cleanup(func() { cancel(); <-done })
	c := dial(t, socket)

	node.panics.Store(true)
	if _, err := c.Status(context.Background()); err == nil || !strings.Contains(err.Error(), "Internal") {
		t.Errorf("unary: %v, want Internal", err)
	}
	if err := c.WatchStatus(context.Background(), time.Second, func(*localapiv1.Status) error { return nil }); err == nil || !strings.Contains(err.Error(), "Internal") {
		t.Errorf("stream: %v, want Internal", err)
	}
	node.panics.Store(false)
	if _, err := c.Status(context.Background()); err != nil {
		t.Errorf("after the panics: %v", err)
	}
}

// Any line count a caller asks for is a count, never a panic: the most
// a uint32 holds (what the client sends for math.MaxInt on 64 bits) sends
// the whole ring.
func TestTailLogsTakesAnyLineCount(t *testing.T) {
	s := serve(t, me())
	c := dial(t, s.socket)
	for range 5 {
		_, _ = s.logs.Write([]byte("line\n"))
	}
	for _, n := range []int{math.MaxInt32, math.MaxInt} {
		var got []string
		if err := c.TailLogs(context.Background(), n, false, func(lines []string, _ uint64) error {
			got = append(got, lines...)
			return nil
		}); err != nil || len(got) != 5 {
			t.Errorf("%d lines: %d, %v", n, len(got), err)
		}
	}
}

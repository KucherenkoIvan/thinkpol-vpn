//go:build unix

package localapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/KucherenkoIvan/go-kernel/grpckit"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/logring"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/router"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

// fakeNode is a node whose state the test sets.
type fakeNode struct {
	mu         sync.Mutex
	st         agent.Status
	connectErr error
	quitErr    error
	ended      func()
	// spacePresetErr is what SetSplitTunnel("space") returns.
	spacePresetErr error
	// diag is what Diagnose reports besides the status; host records
	// what it was last asked for.
	diag agent.Diagnostics
	host *bool
	// toggleErr is what a kill switch toggle returns once stored.
	toggleErr error
	// joinErr is what Join and StopJoin return, progress what JoinProgress does.
	joinErr      error
	asked        agent.JoinRequest
	progress     agent.JoinProgress
	joinsChanged chan struct{}
	// handedIn is the last map; handInErr refuses it.
	handedIn  []byte
	trustFile []byte // came with the first map
	handInErr error
	news      chan blobs.ServerNews
}

func (n *fakeNode) Join(r agent.JoinRequest) (agent.JoinProgress, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.asked = r
	return n.progress, n.joinErr
}

func (n *fakeNode) JoinProgress() (agent.JoinProgress, <-chan struct{}, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.progress.State == 0 {
		return n.progress, nil, domain.ErrNotJoining
	}
	return n.progress, n.joinsChanged, nil
}

func (n *fakeNode) StopJoin() error { return n.joinErr }

func (n *fakeNode) MakeKeys() ([]byte, error) { return []byte("its public file"), n.joinErr }

func (n *fakeNode) HandInFirstMap(trustFile, envelope []byte) (uint64, error) {
	if n.joinErr != nil {
		return 0, n.joinErr
	}
	n.mu.Lock()
	n.trustFile = trustFile
	n.mu.Unlock()
	return n.HandInMap(envelope)
}

// joins moves the joining on.
func (n *fakeNode) joins(p agent.JoinProgress) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.joinsChanged != nil {
		close(n.joinsChanged)
	}
	n.progress, n.joinsChanged = p, make(chan struct{})
}

func (n *fakeNode) HandInMap(envelope []byte) (uint64, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.handInErr != nil {
		return 0, n.handInErr
	}
	n.handedIn = envelope
	return 8, nil
}

// WatchServers knows node 1 alone.
func (n *fakeNode) WatchServers(ctx context.Context, servers []netmap.NodeID, got func(netmap.NodeID, blobs.ServerNews) error) error {
	if len(servers) != 1 || servers[0] != (netmap.NodeID{1}) {
		return agent.ErrUnknownNode
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case news := <-n.news:
			if err := got(servers[0], news); err != nil {
				return err
			}
		}
	}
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

func (n *fakeNode) SetSplitTunnel(_ context.Context, preset string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if preset == "domestic-direct" {
		return rules.ErrSplitTunnelUnavailable
	}
	if preset == "space" {
		return n.spacePresetErr
	}
	if preset != "off" {
		return domain.ErrUnknownSplitTunnel
	}
	n.st.SplitTunnel = preset
	return nil
}

func (n *fakeNode) SetExit(_ context.Context, exit string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch {
	case n.st.ClosedOff():
		return domain.ErrClosedOff
	case exit != "" && !slices.Contains(n.st.Exits, exit):
		return agent.ErrUnknownExit
	}
	n.st.Exit = cmp.Or(exit, n.st.Exits[0])
	return nil
}

// SetTransports knows relay 1, with a regular transport and a fallback.
func (n *fakeNode) SetTransports(_ context.Context, relay netmap.NodeID, choice agent.TransportChoice) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch {
	case relay != netmap.NodeID{1}:
		return agent.ErrUnknownNode
	case slices.Contains(choice.Order, "udp"):
		return agent.ErrFallbackOnly
	case !choice.Off && !slices.Equal(choice.Order, []string{"reality"}):
		return agent.ErrUnknownTransport
	}
	n.st.EntryNodes = []agent.EntryNodeStatus{{ID: relay, Name: "entry", Choice: choice,
		Transports: []agent.EntryNodeTransport{{Name: "reality"}, {Name: "udp", FallbackOnly: true}}}}
	return nil
}

func (n *fakeNode) SetConnectOnBoot(on bool) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.st.ClosedOff() {
		return domain.ErrClosedOff
	}
	n.st.ConnectOnBoot = on
	return nil
}

func (n *fakeNode) SetKillSwitch(_ context.Context, on bool) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.st.ClosedOff() {
		return domain.ErrClosedOff
	}
	n.st.KillSwitch.On, n.st.KillSwitch.Active, n.st.KillSwitch.Enforced = on, on, n.toggleErr == nil
	return n.toggleErr
}

func (n *fakeNode) SetMode(_ context.Context, mode domain.Mode) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.st.ClosedOff() {
		return domain.ErrClosedOff
	}
	n.st.Mode = routetable.Mode(mode)
	return n.toggleErr
}

func (n *fakeNode) SetAddressRules(_ context.Context, own []netmap.Rule) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.st.ClosedOff() {
		return domain.ErrClosedOff
	}
	n.st.AddressRules = own
	return n.toggleErr
}

func (n *fakeNode) SetAllowLocalNetwork(_ context.Context, on bool) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.st.ClosedOff() {
		return domain.ErrClosedOff
	}
	n.st.KillSwitch.AllowLocalNetwork = on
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
	n.st.Connection = agent.ConnectionRunning
	n.st.DataPlane = &dataplane.Status{MTU: 1328, IPv6: true, Egresses: []router.EgressStatus{{Name: "overlay", MTU: 1328}}}
	return nil
}

func (n *fakeNode) Disconnect(context.Context) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.st.Connection, n.st.DataPlane = agent.ConnectionStopped, nil
	return nil
}

// Quit ends the API's server, as the node's adapter does by returning.
func (n *fakeNode) Quit(context.Context) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.quitErr == nil {
		n.ended()
	}
	return n.quitErr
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
		node:   &fakeNode{st: agent.Status{Space: netmap.SpaceID{0xab, 1}, MapVersion: 7}},
		logs:   logring.New(1 << 16),
		done:   make(chan error, 1),
	}
	l, err := Listen(s.socket, gate)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.stop = cancel
	s.node.ended = cancel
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

func me() Policy { return Policy{Service: strconv.Itoa(os.Geteuid())} }

// A quit is answered though it ends the server that answers.
func TestAQuitIsAnswered(t *testing.T) {
	s := serve(t, me())
	c := dial(t, s.socket)
	ctx := context.Background()
	for _, tc := range []struct {
		node error
		want Error
		said string
	}{
		{domain.ErrClosedOff, ErrClosedOff, ""},
		{&agent.KillSwitchNotEnforcedError{Reason: agent.KillSwitchRemoveFailed}, ErrKillSwitchNotEnforced, string(agent.KillSwitchRemoveFailed)},
		{&agent.HostNotRestoredError{Left: []string{"routes", "dns"}}, ErrHostNotRestored, "routes, dns"},
	} {
		s.node.mu.Lock()
		s.node.quitErr = tc.node
		s.node.mu.Unlock()
		if err := c.Quit(ctx); !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.said) {
			t.Errorf("got %v, want %v", err, tc.want)
		}
	}
	s.node.mu.Lock()
	s.node.quitErr = nil
	s.node.mu.Unlock()
	if err := c.Quit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-s.done; err != nil {
		t.Errorf("the server ended with %v", err)
	}
	s.done <- nil // for the cleanup
	if err := c.Quit(ctx); !errors.Is(err, ErrServiceDown) {
		t.Errorf("once down: %v", err)
	}
}

func TestTheCLIControlsTheNode(t *testing.T) {
	s := serve(t, me())
	c := dial(t, s.socket)
	ctx := context.Background()

	st, err := c.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.GetConnection() != localapiv1.ConnectionState_CONNECTION_STATE_STOPPED || st.GetMapVersion() != 7 ||
		st.GetSpaceId() != (netmap.SpaceID{0xab, 1}).String() || st.GetHealth().GetLevel() != localapiv1.HealthLevel_HEALTH_LEVEL_DOWN {
		t.Fatalf("status %v", st)
	}
	// The agent's version: the installed binary's, after an update.
	if st.GetAgentVersion() != testVersion {
		t.Fatalf("agent version %q, want %q", st.GetAgentVersion(), testVersion)
	}
	if st, err = c.Connect(ctx); err != nil || st.GetConnection() != localapiv1.ConnectionState_CONNECTION_STATE_RUNNING || st.GetDataPlane().GetMtu() != 1328 ||
		st.GetAgentVersion() != testVersion {
		t.Fatalf("connect: %v, %v", st, err)
	}
	if st, err = c.Disconnect(ctx); err != nil || st.GetConnection() != localapiv1.ConnectionState_CONNECTION_STATE_STOPPED {
		t.Fatalf("disconnect: %v, %v", st, err)
	}

	spaces, err := c.Spaces(ctx)
	if err != nil || len(spaces) != 1 || !spaces[0].GetActive() || spaces[0].GetId() != st.GetSpaceId() {
		t.Fatalf("spaces %v, %v", spaces, err)
	}
	if st, err := c.SetSplitTunnel(ctx, "off"); err != nil || st.GetSplitTunnel() != "off" {
		t.Fatalf("preset: %v, %v", st, err)
	}
	if _, err := c.SetSplitTunnel(ctx, "domestic-direct"); !errors.Is(err, ErrSplitTunnelUnavailable) {
		t.Fatalf("got %v, want ErrSplitTunnelUnavailable", err)
	}
	for _, tc := range []struct{ node, want error }{
		{agent.ErrSplitTunnelNotEnforced, ErrSplitTunnelNotEnforced},
		{agent.ErrSplitTunnelIncomplete, ErrSplitTunnelIncomplete},
	} {
		s.node.mu.Lock()
		s.node.spacePresetErr = fmt.Errorf("%w: laying out failed", tc.node)
		s.node.mu.Unlock()
		if _, err := c.SetSplitTunnel(ctx, "space"); !errors.Is(err, tc.want) {
			t.Fatalf("got %v, want %v", err, tc.want)
		}
	}
	if _, err := c.SetSplitTunnel(ctx, "nope"); !errors.Is(err, ErrUnknownSplitTunnel) {
		t.Fatalf("got %v, want ErrUnknownSplitTunnel", err)
	}
	for _, mode := range []localapiv1.Mode{localapiv1.Mode_MODE_LAN, localapiv1.Mode_MODE_TUNNEL} {
		if st, err := c.SetMode(ctx, mode); err != nil || st.GetMode() != mode {
			t.Fatalf("mode %s: %v, %v", mode, st, err)
		}
		if got, err := c.Mode(ctx); err != nil || got != mode {
			t.Fatalf("the mode is %s (%v), want %s", got, err, mode)
		}
	}
	if _, err := c.SetMode(ctx, 99); !errors.Is(err, ErrUnknownMode) {
		t.Fatalf("got %v, want ErrUnknownMode", err)
	}
	own := []*localapiv1.AddressRule{
		{Prefix: "192.0.2.7", Action: localapiv1.AddressAction_ADDRESS_ACTION_TUNNEL},
		{Prefix: "192.0.2.9/24", Action: localapiv1.AddressAction_ADDRESS_ACTION_DIRECT},
		{Prefix: "2001:db8::/32", Action: localapiv1.AddressAction_ADDRESS_ACTION_BLOCK},
	}
	if _, err := c.SetAddressRules(ctx, own); err != nil {
		t.Fatal(err)
	}
	if got, err := c.AddressRules(ctx); err != nil || !slices.Equal(ruleTexts(got), []string{"192.0.2.7/32 TUNNEL", "192.0.2.0/24 DIRECT", "2001:db8::/32 BLOCK"}) {
		t.Fatalf("address rules %v, %v", got, err)
	}
	for name, bad := range map[string][]*localapiv1.AddressRule{
		"no prefix":    {{Action: localapiv1.AddressAction_ADDRESS_ACTION_BLOCK}},
		"not a prefix": {own[0], {Prefix: "example.net", Action: localapiv1.AddressAction_ADDRESS_ACTION_BLOCK}},
		"no action":    {{Prefix: "192.0.2.0/24"}},
		"a newer one":  {{Prefix: "192.0.2.0/24", Action: 99}},
		"a zone":       {{Prefix: "fe80::1%en0", Action: localapiv1.AddressAction_ADDRESS_ACTION_BLOCK}},
		"IPv4 in IPv6": {{Prefix: "::ffff:192.0.2.0/120", Action: localapiv1.AddressAction_ADDRESS_ACTION_BLOCK}},
		"far too many": slices.Repeat(own[:1], rules.MaxLocalRules+1),
	} {
		if _, err := c.SetAddressRules(ctx, bad); !errors.Is(err, ErrBadAddressRule) {
			t.Errorf("%s: %v, want ErrBadAddressRule", name, err)
		}
	}
	if got, err := c.AddressRules(ctx); err != nil || len(got) != len(own) {
		t.Errorf("after the refusals: %v, %v", got, err)
	}
	s.node.mu.Lock()
	s.node.st.Exits, s.node.st.Exit = []string{"nl", "de"}, "nl"
	s.node.mu.Unlock()
	if st, err := c.SetExit(ctx, "de"); err != nil || st.GetExit() != "de" || len(st.GetExits()) != 2 || st.GetExits()[1].GetName() != "de" {
		t.Fatalf("exit: %v, %v", st, err)
	}
	if _, err := c.SetExit(ctx, "us"); !errors.Is(err, ErrUnknownExit) {
		t.Fatalf("got %v, want ErrUnknownExit", err)
	}
	relay := netmap.NodeID{1}.String()
	for _, choice := range []*localapiv1.TransportChoice{{Order: []string{"reality"}}, {Off: true}} {
		st, err = c.SetTransports(ctx, relay, choice)
		wantRelay := &localapiv1.EntryNode{NodeId: relay, Name: "entry", Choice: choice,
			Transports: []*localapiv1.EntryNodeTransport{{Transport: "reality"}, {Transport: "udp", FallbackOnly: true}}}
		if err != nil || len(st.GetEntryNodes()) != 1 || !proto.Equal(st.GetEntryNodes()[0], wantRelay) {
			t.Fatalf("relays %v, %v; want %v", st.GetEntryNodes(), err, wantRelay)
		}
	}
	for _, tc := range []struct {
		node, transport string
		want            error
	}{{"nonsense", "reality", ErrUnknownNode}, {relay, "tcp", ErrUnknownTransport}, {relay, "udp", ErrFallbackOnly}} {
		if _, err := c.SetTransports(ctx, tc.node, &localapiv1.TransportChoice{Order: []string{tc.transport}}); !errors.Is(err, tc.want) {
			t.Fatalf("%s over %s: %v, want %v", tc.node, tc.transport, err, tc.want)
		}
	}
	for _, on := range []bool{true, false} {
		st, err := c.SetConnectOnBoot(ctx, on)
		if err != nil || st.GetConnectOnBoot() != on {
			t.Fatalf("connect-on-boot %v: %v, %v", on, st, err)
		}
		if got, err := c.ConnectOnBoot(ctx); err != nil || got != on {
			t.Fatalf("connect-on-boot shown: %v, %v; want %v", got, err, on)
		}
	}
	// The kill switch's toggles: set through the API, shown in the status.
	if st, err := c.SetKillSwitch(ctx, true); err != nil || !st.GetKillSwitch().GetOn() {
		t.Fatalf("kill switch on: %v, %v", st, err)
	}
	st, err = c.SetAllowLocalNetwork(ctx, true)
	if err != nil || !st.GetKillSwitch().GetAllowLocalNetwork() || !st.GetKillSwitch().GetOn() {
		t.Fatalf("local network on: %v, %v", st, err)
	}
	if k, err := c.KillSwitch(ctx); err != nil || !k.GetOn() || !k.GetAllowLocalNetwork() || !k.GetEnforced() {
		t.Fatalf("kill switch shown: %v, %v", k, err)
	}
	s.node.mu.Lock()
	s.node.st.Isolation = supervisor.IsolationContainer
	s.node.mu.Unlock()
	if _, err := c.SetKillSwitch(ctx, true); !errors.Is(err, ErrClosedOff) {
		t.Fatalf("kill switch on a server: %v, want ErrClosedOff", err)
	}
	if _, err := c.SetAllowLocalNetwork(ctx, true); !errors.Is(err, ErrClosedOff) {
		t.Fatalf("local network on a server: %v, want ErrClosedOff", err)
	}
	if _, err := c.KillSwitch(ctx); !errors.Is(err, ErrClosedOff) {
		t.Fatalf("kill switch shown on a server: %v, want ErrClosedOff", err)
	}
	if st, err := c.Status(ctx); err != nil || st.GetKillSwitch() != nil {
		t.Fatalf("a server's status has a kill switch: %v, %v", st.GetKillSwitch(), err)
	}
	if _, err := c.SetConnectOnBoot(ctx, true); !errors.Is(err, ErrClosedOff) {
		t.Fatalf("connect-on-boot on a server: %v, want ErrClosedOff", err)
	}
	if on, err := c.ConnectOnBoot(ctx); !errors.Is(err, ErrClosedOff) || err.Error() != refusalMsg(ErrClosedOff, "") {
		t.Fatalf("connect-on-boot shown on a server: %v, %v; want ErrClosedOff", on, err)
	}
	s.node.mu.Lock()
	s.node.st.Isolation = ""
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
	s.node.connectErr = domain.ErrClosedOff
	s.node.mu.Unlock()
	if _, err := c.Connect(ctx); !errors.Is(err, ErrClosedOff) {
		t.Fatalf("got %v, want ErrClosedOff", err)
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
	for name, set := range map[string]func(context.Context, bool) (*localapiv1.Status, error){"kill switch": c.SetKillSwitch, "local-network": c.SetAllowLocalNetwork} {
		if _, err := set(ctx, true); !errors.Is(err, ErrKillSwitchNotEnforced) || !strings.Contains(err.Error(), "apply_failed") {
			t.Errorf("%s on, not enforced: %v, want ErrKillSwitchNotEnforced with its reason", name, err)
		}
	}
}

func ruleTexts(own []*localapiv1.AddressRule) (out []string) {
	for _, r := range own {
		out = append(out, r.GetPrefix()+" "+strings.TrimPrefix(r.GetAction().String(), "ADDRESS_ACTION_"))
	}
	return out
}

// A rule set decides at once: it goes before those that hold it, and after those
// it holds.
func TestAChangedAddressRuleDecides(t *testing.T) {
	const direct, tunnel, block, remove = localapiv1.AddressAction_ADDRESS_ACTION_DIRECT, localapiv1.AddressAction_ADDRESS_ACTION_TUNNEL,
		localapiv1.AddressAction_ADDRESS_ACTION_BLOCK, localapiv1.AddressAction_ADDRESS_ACTION_UNSPECIFIED
	var own []*localapiv1.AddressRule
	for _, step := range []struct {
		prefix string
		a      localapiv1.AddressAction
		want   []string
	}{
		{"192.0.2.0/24", direct, []string{"192.0.2.0/24 DIRECT"}},
		{"192.0.2.7", block, []string{"192.0.2.7/32 BLOCK", "192.0.2.0/24 DIRECT"}},
		{"0.0.0.0/0", tunnel, []string{"192.0.2.7/32 BLOCK", "192.0.2.0/24 DIRECT", "0.0.0.0/0 TUNNEL"}},
		{"192.0.2.99/24", tunnel, []string{"192.0.2.7/32 BLOCK", "192.0.2.0/24 TUNNEL", "0.0.0.0/0 TUNNEL"}},
		{"2001:db8::/32", block, []string{"192.0.2.7/32 BLOCK", "192.0.2.0/24 TUNNEL", "0.0.0.0/0 TUNNEL", "2001:db8::/32 BLOCK"}},
		{"192.0.2.7/32", remove, []string{"192.0.2.0/24 TUNNEL", "0.0.0.0/0 TUNNEL", "2001:db8::/32 BLOCK"}},
		{"198.51.100.1", remove, []string{"192.0.2.0/24 TUNNEL", "0.0.0.0/0 TUNNEL", "2001:db8::/32 BLOCK"}},
	} {
		var err error
		if own, err = ChangeAddressRule(own, step.prefix, step.a); err != nil || !slices.Equal(ruleTexts(own), step.want) {
			t.Fatalf("%s %s: %v, %v; want %v", step.prefix, step.a, ruleTexts(own), err, step.want)
		}
	}
	if _, err := ChangeAddressRule(own, "192.0.2.300", block); !errors.Is(err, ErrBadAddressRule) {
		t.Errorf("got %v, want ErrBadAddressRule", err)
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

func TestNewPolicyFindsTheGroup(t *testing.T) {
	if testing.Short() {
		t.Skip("NewPolicy asks the real Directory Services (dscl) on macOS")
	}
	for group, want := range map[string]Policy{
		"":                           {Service: strconv.Itoa(os.Geteuid())},
		"no-such-group-for-thinkpol": {Service: strconv.Itoa(os.Geteuid())},
		"4242":                       {Service: strconv.Itoa(os.Geteuid()), Group: "4242"},
	} {
		got, err := NewPolicy(group)
		// Membership is the OS's: Directory Services on macOS, none elsewhere.
		if wantMembership := want.Group != "" && runtime.GOOS == "darwin"; (got.Membership != nil) != wantMembership {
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
	stranger := serve(t, Policy{Service: strconv.Itoa(os.Geteuid() + 1)})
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

	member := serve(t, Policy{Service: strconv.Itoa(os.Geteuid() + 1), Group: strconv.Itoa(os.Getegid())})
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
			s := serveGated(t, Policy{Service: strconv.Itoa(os.Geteuid() + 1), Group: "4242424", Membership: &fakeMembership{err: tc.err}}, me())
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
		{Policy{Service: strconv.Itoa(os.Geteuid()), Group: strconv.Itoa(gid)}, 0o750, 0o660},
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
	l.(*limitListener).Listener.(*net.UnixListener).SetUnlinkOnClose(false)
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
	// It answered Dial and stopped since: the same, not gRPC's own words.
	gone := serve(t, me())
	c := dial(t, gone.socket)
	gone.stop()
	if err := <-gone.done; err != nil {
		t.Fatal(err)
	}
	gone.done <- nil // for the cleanup
	if _, err := c.Status(context.Background()); !errors.Is(err, ErrServiceDown) {
		t.Fatalf("a service that stopped: %v, want ErrServiceDown", err)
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
	log := make(lines, 100)
	a := Adapter(Options{
		Socket: filepath.Join(open, "api", "api.sock"), Node: &fakeNode{}, Logs: logring.New(1 << 10),
		Log:        slog.New(slog.NewTextHandler(log, nil)),
		RetryAfter: 20 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	log.await(t, "the local API is down")
	log.await(t, "the local API is down")
	select {
	case err := <-done:
		t.Fatalf("the adapter returned %v while the node runs", err)
	default:
	}
	// Fixed meanwhile: it serves.
	if err := os.Chmod(open, 0o700); err != nil {
		t.Fatal(err)
	}
	log.await(t, "local API listening")
	c, err := Dial(filepath.Join(open, "api", "api.sock"))
	if err != nil {
		t.Fatal(err)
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

// lines are what a log is written, as they come.
type lines chan string

func (l lines) Write(b []byte) (int, error) { l <- string(b); return len(b), nil }

func (l lines) await(t *testing.T, what string) {
	t.Helper()
	for timeout := time.After(10 * time.Second); ; {
		select {
		case line := <-l:
			if strings.Contains(line, what) {
				return
			}
		case <-timeout:
			t.Fatalf("%q never logged", what)
		}
	}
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
	l, err := Listen(filepath.Join(shortTempDir(t), "api", "api.sock"), me())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	real, ok := l.(*limitListener)
	if !ok {
		t.Fatalf("Listen's %T holds any number", l)
	}
	synctest.Test(t, func(t *testing.T) {
		l := newLimitListener(crowded{real.Listener}, func() {})
		accepted := make(chan net.Conn, 2*MaxConns)
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				accepted <- c
			}
		}()
		synctest.Wait()
		if n := len(accepted); n != MaxConns {
			t.Fatalf("accepted %d, want %d", n, MaxConns)
		}
		_ = (<-accepted).Close()
		synctest.Wait()
		if n := len(accepted); n != MaxConns {
			t.Fatalf("%d open once one closed, want %d", n, MaxConns)
		}
		_ = l.Close()
	})
}

// crowded always has another client waiting.
type crowded struct{ net.Listener }

func (crowded) Accept() (net.Conn, error) { c, _ := net.Pipe(); return c, nil }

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

// A member of the group asks to join, follows it to its end and gives it up; and
// a service that stops as the machine has joined still tells it.
func TestAMemberJoinsAndWatches(t *testing.T) {
	uid := strconv.Itoa(os.Geteuid())
	s := serveGated(t, Policy{Service: "4294967000", Group: "4242", Membership: &fakeMembership{members: map[string]bool{uid: true}}}, me())
	c := dial(t, s.socket)
	watch := func() (<-chan *localapiv1.JoinProgress, <-chan error) {
		seen, done := make(chan *localapiv1.JoinProgress, 8), make(chan error, 1)
		go func() {
			done <- c.WatchJoin(context.Background(), func(p *localapiv1.JoinProgress) error { seen <- p; return nil })
		}()
		return seen, done
	}
	if _, done := watch(); !errors.Is(<-done, ErrNotJoining) {
		t.Error("watched a machine that isn't joining")
	}

	until := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	s.node.joins(agent.JoinProgress{State: agent.JoinWaiting, JoinCode: "417 702", Until: until})
	p, err := c.Join(context.Background(), &localapiv1.JoinRequest{Link: "a link", Name: "laptop", Lan: true})
	if err != nil || p.GetState() != localapiv1.JoinState_JOIN_STATE_WAITING || p.GetJoinCode() != "417 702" || !p.GetUntil().AsTime().Equal(until) {
		t.Fatalf("joining: %v, %v", p, err)
	}
	if want := (agent.JoinRequest{Link: "a link", Name: "laptop", LAN: true}); s.node.asked != want {
		t.Errorf("the node was asked %+v, want %+v", s.node.asked, want)
	}

	seen, done := watch()
	next := func(want localapiv1.JoinState) {
		t.Helper()
		select {
		case p := <-seen:
			if p.GetState() != want {
				t.Fatalf("saw %v, want %v", p.GetState(), want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("never saw %v", want)
		}
	}
	next(localapiv1.JoinState_JOIN_STATE_WAITING)
	s.node.joins(agent.JoinProgress{State: agent.JoinApproved})
	next(localapiv1.JoinState_JOIN_STATE_APPROVED)
	s.node.joins(agent.JoinProgress{State: agent.JoinDeclined})
	next(localapiv1.JoinState_JOIN_STATE_DECLINED)
	if err := <-done; err != nil {
		t.Errorf("the watch ended with %v", err)
	}

	for err, want := range map[error]Error{
		agent.ErrAlreadyInSpace: ErrAlreadyInSpace, domain.ErrClosedOff: ErrClosedOff, agent.ErrBadJoinName: ErrBadName,
		agent.ErrConfigDiffers: ErrConfigDiffers, join.ErrLink: ErrBadLink, join.ErrNothingAsked: ErrNothingAsked,
	} {
		s.node.joinErr = err
		if _, got := c.Join(context.Background(), &localapiv1.JoinRequest{}); !errors.Is(got, want) {
			t.Errorf("the node's %v came as %v, want %v", err, got, want)
		}
	}
	s.node.joinErr = nil
	if err := c.StopJoin(context.Background()); err != nil {
		t.Error(err)
	}

	// The state changes without a word to the watcher, as when it changes while
	// the service stops.
	s.node.joins(agent.JoinProgress{State: agent.JoinApproved})
	seen, done = watch()
	next(localapiv1.JoinState_JOIN_STATE_APPROVED)
	s.node.mu.Lock()
	s.node.progress.State = agent.JoinJoined
	s.node.mu.Unlock()
	s.stop()
	next(localapiv1.JoinState_JOIN_STATE_JOINED)
	if err := <-done; err != nil {
		t.Errorf("the watch ended with %v", err)
	}
}

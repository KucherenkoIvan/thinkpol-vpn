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
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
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
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/agenttest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/application/ports"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/logring"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/rules"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/transport/program"
	"github.com/KucherenkoIvan/thinkpol-vpn/join"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
	localapiv1 "github.com/KucherenkoIvan/thinkpol-vpn/proto/gen/thinkpol/localapi/v1"
)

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
	node   *agenttest.Machine
	logs   *logring.Ring
	stop   context.CancelFunc
	done   chan error
}

func serve(t *testing.T, p Policy) *served {
	t.Helper()
	return serveMachine(t, p, p, agent.Status{Space: netmap.SpaceID{0xab, 1}, MapVersion: 7})
}

// serveMachine has the socket's directory made for gate: for a call policy whose group the
// test can't give a directory to.
func serveMachine(t *testing.T, p, gate Policy, st agent.Status, more ...func(*Options)) *served {
	t.Helper()
	s := &served{
		socket: filepath.Join(shortTempDir(t), "api", "api.sock"),
		node:   agenttest.New(t, st),
		logs:   logring.New(1 << 16),
		done:   make(chan error, 1),
	}
	l, err := Listen(s.socket, gate)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.stop = cancel
	s.node.WhenEnded = cancel
	o := Options{Device: s.node.Device, Join: s.node.Join, Spaces: s.node.Spaces, Status: s.node.Status, Diagnose: s.node.Diagnose,
		Quit: s.node.Device.Quit, SetKillSwitch: s.node.Device.SetKillSwitch, Logs: s.logs, Log: slog.New(slog.DiscardHandler), Version: testVersion}
	if st.NoSpace {
		o.Quit, o.SetKillSwitch = s.node.Join.Quit, s.node.Join.SetKillSwitch
	}
	for _, f := range more {
		f(&o)
	}
	srv := NewGRPCServer(ctx, o, p)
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

// A quit, or leaving the space, is answered though it ends the server that answers.
func TestAQuitIsAnswered(t *testing.T) {
	for name, quit := range map[string]func(*Client, context.Context) error{"quit": (*Client).Quit, "leave": func(c *Client, ctx context.Context) error { return c.Leave(ctx, "") }} {
		t.Run(name, func(t *testing.T) { isAnswered(t, quit) })
	}
}

func isAnswered(t *testing.T, quit func(*Client, context.Context) error) {
	s := serve(t, me())
	c := dial(t, s.socket)
	ctx := context.Background()
	s.node.Lock()
	s.node.Fail = &domain.HostNotRestoredError{Left: []string{"routes", "dns"}}
	s.node.Unlock()
	if r := RefusalIn(quit(c, ctx)); r.Code != "host_not_restored" || r.Details["left"] != "routes, dns" {
		t.Errorf("got %v, %v", r, r.Details)
	}
	s.node.Lock()
	s.node.Fail = nil
	s.node.Unlock()
	if err := quit(c, ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-s.done; err != nil {
		t.Errorf("the server ended with %v", err)
	}
	s.done <- nil // for the cleanup
	if err := quit(c, ctx); RefusalIn(err).Code != ServiceDown {
		t.Errorf("once down: %v", err)
	}
}

func TestTheCLIControlsTheNode(t *testing.T) {
	relayID := netmap.NodeID{1}
	s := serveMachine(t, me(), me(), agent.Status{Space: netmap.SpaceID{0xab, 1}, MapVersion: 7, Exits: []string{"exit2", "exit1"}, Exit: "exit2",
		EntryNodes: []agent.EntryNodeStatus{{ID: relayID, Name: "entry", Transports: []agent.EntryNodeTransport{{Name: "reality"}, {Name: "udp", FallbackOnly: true}}}, {ID: netmap.NodeID{2}, Transports: []agent.EntryNodeTransport{{Name: "reality"}}}}})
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

	if st, err := c.SetSplitTunnel(ctx, "off"); err != nil || st.GetSplitTunnel() != "off" {
		t.Fatalf("preset: %v, %v", st, err)
	}
	s.node.Lock()
	s.node.Fail = fmt.Errorf("%w: laying out failed", domain.ErrSplitTunnelIncomplete)
	s.node.Unlock()
	if _, err := c.SetSplitTunnel(ctx, "space"); RefusalIn(err).Code != "split_tunnel_incomplete" {
		t.Fatalf("got %v, want split_tunnel_incomplete", err)
	}
	s.node.Lock()
	s.node.Fail = nil
	s.node.Unlock()
	if _, err := c.SetSplitTunnel(ctx, "nope"); RefusalIn(err).Code != "unknown_split_tunnel" {
		t.Fatalf("got %v, want unknown_split_tunnel", err)
	}
	for _, mode := range []localapiv1.Mode{localapiv1.Mode_MODE_LAN, localapiv1.Mode_MODE_TUNNEL} {
		if st, err := c.SetMode(ctx, mode); err != nil || st.GetMode() != mode {
			t.Fatalf("mode %s: %v, %v", mode, st, err)
		}
		if st, err := c.DeviceStatus(ctx); err != nil || st.GetMode() != mode {
			t.Fatalf("the mode is %s (%v), want %s", st.GetMode(), err, mode)
		}
	}
	if _, err := c.SetMode(ctx, 99); RefusalIn(err).Code != "unknown_mode" {
		t.Fatalf("got %v, want unknown_mode", err)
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
		"both":         {{Prefix: "192.0.2.0/24", Name: "example.net", Action: localapiv1.AddressAction_ADDRESS_ACTION_BLOCK}},
		"no site":      {{Name: "exa mple.net", Action: localapiv1.AddressAction_ADDRESS_ACTION_BLOCK}},
		"every .net":   {{Name: "net", Action: localapiv1.AddressAction_ADDRESS_ACTION_BLOCK}},
		"no action":    {{Prefix: "192.0.2.0/24"}},
		"a newer one":  {{Prefix: "192.0.2.0/24", Action: 99}},
		"a zone":       {{Prefix: "fe80::1%en0", Action: localapiv1.AddressAction_ADDRESS_ACTION_BLOCK}},
		"IPv4 in IPv6": {{Prefix: "::ffff:192.0.2.0/120", Action: localapiv1.AddressAction_ADDRESS_ACTION_BLOCK}},
		"far too many": slices.Repeat(own[:1], rules.MaxLocalRules+1),
	} {
		if _, err := c.SetAddressRules(ctx, bad); RefusalIn(err).Code != BadAddressRule {
			t.Errorf("%s: %v, want bad_address_rule", name, err)
		}
	}
	if got, err := c.AddressRules(ctx); err != nil || len(got) != len(own) {
		t.Errorf("after the refusals: %v, %v", got, err)
	}
	if st, err := c.SetExit(ctx, "exit1"); err != nil || st.GetExit() != "exit1" || len(st.GetExits()) != 2 || st.GetExits()[1].GetName() != "exit1" {
		t.Fatalf("exit: %v, %v", st, err)
	}
	if _, err := c.SetExit(ctx, "exit3"); RefusalIn(err).Code != "unknown_exit" {
		t.Fatalf("got %v, want unknown_exit", err)
	}
	relay := relayID.String()
	for _, choice := range []*localapiv1.TransportChoice{{Order: []string{"reality"}}, {Off: true}} {
		st, err = c.SetTransports(ctx, relay, choice)
		wantRelay := &localapiv1.EntryNode{NodeId: relay, Name: "entry", Choice: choice,
			Transports: []*localapiv1.EntryNodeTransport{{Transport: "reality"}, {Transport: "udp", FallbackOnly: true}}}
		if err != nil || len(st.GetEntryNodes()) != 2 || !proto.Equal(st.GetEntryNodes()[0], wantRelay) {
			t.Fatalf("relays %v, %v; want %v", st.GetEntryNodes(), err, wantRelay)
		}
	}
	for _, tc := range []struct {
		node, transport, want string
	}{{"nonsense", "reality", "unknown_node"}, {relay, "tcp", "unknown_transport"}, {relay, "udp", "fallback_only"}} {
		if _, err := c.SetTransports(ctx, tc.node, &localapiv1.TransportChoice{Order: []string{tc.transport}}); RefusalIn(err).Code != tc.want {
			t.Fatalf("%s over %s: %v, want %v", tc.node, tc.transport, err, tc.want)
		}
	}
	for _, on := range []bool{true, false} {
		st, err := c.SetConnectOnBoot(ctx, on)
		if err != nil || st.GetConnectOnBoot() != on {
			t.Fatalf("connect-on-boot %v: %v, %v", on, st, err)
		}
		if st, err := c.DeviceStatus(ctx); err != nil || st.GetConnectOnBoot() != on {
			t.Fatalf("connect-on-boot shown: %v, %v; want %v", st, err, on)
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
	st, err = c.DeviceStatus(ctx)
	if k := st.GetKillSwitch(); err != nil || !k.GetOn() || !k.GetAllowLocalNetwork() || !k.GetEnforced() {
		t.Fatalf("kill switch shown: %v, %v", k, err)
	}
	s.node.Lock()
	s.node.Fail = &domain.StartFailedError{Step: "tun"}
	s.node.Unlock()
	if _, raw := c.api.Connect(ctx, &localapiv1.ConnectRequest{}); status.Code(raw) != codes.FailedPrecondition {
		t.Fatalf("raw connect: %v, want %s", raw, codes.FailedPrecondition)
	}
	_, err = c.Connect(ctx)
	if r := RefusalIn(err); r.Code != "start_failed" || r.Details["step"] != "tun" {
		t.Fatalf("got %v, %v; want start_failed at tun", err, r.Details)
	}
	// A service name, in a cause, may hold anything.
	s.node.Lock()
	s.node.Fail = &domain.DNSUnprotectedError{Causes: []string{`DNS set by hand on "Wi-Fi"`, "DNS set by hand on \"Evil\x1b[2J\xff\""}}
	s.node.Unlock()
	_, err = c.Connect(ctx)
	if r := RefusalIn(err); r.Code != "dns_not_protected" || r.Details["causes"] != `DNS set by hand on "Wi-Fi"; DNS set by hand on "Evil\x1b[2J`+"\uFFFD\"" {
		t.Fatalf("got %v, %q", err, r.Details)
	}

	// A toggle kept while the kill switch isn't enforced is refused with
	// the reason, for every client to see.
	s.node.Lock()
	s.node.Fail = &domain.KillSwitchNotEnforcedError{Reason: domain.KillSwitchApplyFailed}
	s.node.Unlock()
	for name, set := range map[string]func(context.Context, bool) (*localapiv1.Status, error){"kill switch": c.SetKillSwitch, "local-network": c.SetAllowLocalNetwork} {
		if _, err := set(ctx, true); RefusalIn(err).Code != "kill_switch_not_enforced" || RefusalIn(err).Details["reason"] != "apply_failed" {
			t.Errorf("%s on, not enforced: %v, want kill_switch_not_enforced with its reason", name, err)
		}
	}
}

// What a member asks of a device is refused elsewhere, whatever it is; the status isn't.
func TestWhatIsNoDevicesIsRefused(t *testing.T) {
	ctx := context.Background()
	for want, st := range map[string]agent.Status{"closed_off": {Isolation: supervisor.IsolationContainer}, "no_space": {NoSpace: true}} {
		t.Run(want, func(t *testing.T) {
			c := dial(t, serveMachine(t, me(), me(), st).socket)
			for name, ask := range map[string]func() (*localapiv1.Status, error){
				"connect":         func() (*localapiv1.Status, error) { return c.Connect(ctx) },
				"disconnect":      func() (*localapiv1.Status, error) { return c.Disconnect(ctx) },
				"split tunnel":    func() (*localapiv1.Status, error) { return c.SetSplitTunnel(ctx, "off") },
				"exit":            func() (*localapiv1.Status, error) { return c.SetExit(ctx, "") },
				"transports":      func() (*localapiv1.Status, error) { return c.SetTransports(ctx, "", nil) },
				"connect on boot": func() (*localapiv1.Status, error) { return c.SetConnectOnBoot(ctx, true) },
				"local network":   func() (*localapiv1.Status, error) { return c.SetAllowLocalNetwork(ctx, true) },
				"mode":            func() (*localapiv1.Status, error) { return c.SetMode(ctx, localapiv1.Mode_MODE_LAN) },
				"address rules":   func() (*localapiv1.Status, error) { return c.SetAddressRules(ctx, nil) },
				"leave":           func() (*localapiv1.Status, error) { return nil, c.Leave(ctx, "") },
			} {
				if _, err := ask(); RefusalIn(err).Code != want {
					t.Errorf("%s: %v, want %s", name, err, want)
				}
			}
			// With no links there is nothing to refresh, and nothing wrong.
			wantRefresh := map[string]string{"closed_off": want}[want]
			if _, err := c.Refresh(ctx); RefusalIn(err).Code != wantRefresh {
				t.Errorf("a refresh: %v, want %q", err, wantRefresh)
			}
			if errSwitch := c.ActivateSpace(ctx, ""); RefusalIn(errSwitch).Code != map[string]string{"closed_off": want, "no_space": "unknown_space"}[want] {
				t.Errorf("a switch: %v", errSwitch)
			}
			if st, err := c.Status(ctx); err != nil || want == "closed_off" && st.GetKillSwitch() != nil {
				t.Errorf("status: a kill switch %v, %v", st.GetKillSwitch(), err)
			}
			if st, err := c.DeviceStatus(ctx); want == "closed_off" && RefusalIn(err).Code != want {
				t.Errorf("a device's status: %v, %v", st, err)
			}
			// A machine in no space has a kill switch, for while it joins one.
			if st, err := c.SetKillSwitch(ctx, true); want == "closed_off" && RefusalIn(err).Code != want || want == "no_space" && (err != nil || !st.GetKillSwitch().GetOn()) {
				t.Errorf("the kill switch: %v, %v", st.GetKillSwitch(), err)
			}
		})
	}
}

// Whoever closed the window as the machine joined, and asks again, reads how it ended.
func TestANodeIsntJoining(t *testing.T) {
	ctx := context.Background()
	for want, st := range map[string]agent.Status{"closed_off": {Isolation: supervisor.IsolationContainer}, "already_in_space": {}} {
		c := dial(t, serveMachine(t, me(), me(), st).socket)
		_, errJoin := c.Join(ctx, &localapiv1.JoinRequest{Link: "a link"})
		if errStop := c.StopJoin(ctx); RefusalIn(errStop).Code != want || RefusalIn(errJoin).Code != map[string]string{"closed_off": want, "already_in_space": "bad_link"}[want] {
			t.Errorf("got %v and %v, want %s", errJoin, errStop, want)
		}
		var last localapiv1.JoinState
		err := c.WatchJoin(ctx, func(p *localapiv1.JoinProgress) error { last = p.GetState(); return nil })
		if joined := err == nil && last == localapiv1.JoinState_JOIN_STATE_JOINED; joined == (want == "closed_off") || err != nil && RefusalIn(err).Code != want {
			t.Errorf("%s: watched it %v, %v", want, last, err)
		}
	}
}

func ruleTexts(own []*localapiv1.AddressRule) (out []string) {
	for _, r := range own {
		out = append(out, cmp.Or(r.GetName(), r.GetPrefix())+" "+strings.TrimPrefix(r.GetAction().String(), "ADDRESS_ACTION_"))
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
		{"Bücher.Example.", block, []string{"192.0.2.0/24 TUNNEL", "0.0.0.0/0 TUNNEL", "2001:db8::/32 BLOCK", "bücher.example BLOCK"}},
		{"xn--bcher-kva.example", direct, []string{"192.0.2.0/24 TUNNEL", "0.0.0.0/0 TUNNEL", "2001:db8::/32 BLOCK", "bücher.example DIRECT"}},
		{"bücher.example", remove, []string{"192.0.2.0/24 TUNNEL", "0.0.0.0/0 TUNNEL", "2001:db8::/32 BLOCK"}},
	} {
		var err error
		if own, err = ChangeAddressRule(own, step.prefix, step.a); err != nil || !slices.Equal(ruleTexts(own), step.want) {
			t.Fatalf("%s %s: %v, %v; want %v", step.prefix, step.a, ruleTexts(own), err, step.want)
		}
	}
	if _, err := ChangeAddressRule(own, "192.0.2.300", block); RefusalIn(err).Code != BadAddressRule {
		t.Errorf("got %v, want bad_address_rule", err)
	}
}

// Sites are ahead of addresses, the narrower one first, and the rest is in the member's order.
func TestSitesGoAheadOfAddresses(t *testing.T) {
	var in []*localapiv1.AddressRule
	for _, what := range []string{"0.0.0.0/0", "example.net", "192.0.2.0/24", "a.b.example.net", "παράδειγμα.example", "b.example.net"} {
		r := &localapiv1.AddressRule{Name: what, Action: localapiv1.AddressAction_ADDRESS_ACTION_DIRECT}
		if _, err := parsePrefix(what); err == nil {
			r.Prefix, r.Name = what, ""
		}
		in = append(in, r)
	}
	out, err := addressRules(in)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range out {
		got = append(got, r.Match.String())
	}
	if want := []string{"domain-suffix:a.b.example.net", "domain-suffix:b.example.net", "domain-suffix:example.net", "domain-suffix:xn--hxajbheg2az3al.example", "cidr:0.0.0.0/0", "cidr:192.0.2.0/24"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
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
	s.node.Shown.Workers = []ports.WorkerStatus{{Space: netmap.SpaceID{1}, Ready: true, Starts: 1}}
	s.node.Shown.PublicListeners = []ports.PublicListenerStatus{{Transport: "udp\x1b]0;pwned\x07\u202e"}}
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
// nothing, a member of the group controls and reads the log without its details.
func TestCallersAreCheckedByTheirCredentials(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may do everything")
	}
	ctx := context.Background()
	stranger := serve(t, Policy{Service: strconv.Itoa(os.Geteuid() + 1)})
	c := dial(t, stranger.socket)
	if _, err := c.Status(ctx); RefusalIn(err).Code != PermissionDenied {
		t.Fatalf("stranger's status: %v", err)
	}
	err := c.TailLogs(ctx, 1, false, func([]string, uint64) error { return nil })
	if RefusalIn(err).Code != PermissionDenied {
		t.Fatalf("stranger's logs: %v", err)
	}

	if _, err := c.Diagnose(ctx); RefusalIn(err).Code != PermissionDenied {
		t.Fatalf("stranger's diagnostics: %v", err)
	}
	if _, err := c.SetConnectOnBoot(ctx, true); RefusalIn(err).Code != PermissionDenied {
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
	if h := member.node.HostParts; h == nil || *h {
		t.Fatal("a member was given the host parts")
	}
	log := slog.New(slog.NewTextHandler(member.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	log.Info("tunnel running", "err", errors.New(`Get "https://vpn.example.net/x": lookup vpn.example.net on 192.0.2.53:53: no such host`))
	log.Debug("the map says so")
	_, _ = (&program.Output{Log: log}).Write([]byte("my secret\n"))
	var got []string
	if err := c.TailLogs(ctx, 10, false, func(lines []string, _ uint64) error { got = append(got, lines...); return nil }); err != nil || len(got) != 1 || !strings.Contains(got[0], "tunnel running") {
		t.Fatalf("member's log: %q, %v", got, err)
	}
	if strings.Contains(got[0], "example.net") || strings.Contains(got[0], "192.0.2") {
		t.Errorf("the member's log says where: %s", got[0])
	}
	followed, enough := make(chan string, 1), errors.New("enough")
	go func() {
		_ = c.TailLogs(ctx, 1, true, func(lines []string, _ uint64) error {
			if !strings.Contains(lines[len(lines)-1], "fresh") {
				log.Debug("the map again")
				log.Info("fresh")
				return nil
			}
			followed <- strings.Join(lines, "\n")
			return enough
		})
	}()
	if l := <-followed; strings.Contains(l, "the map again") {
		t.Errorf("a member who follows the log reads %q", l)
	}
}

// A caller the OS didn't place in time goes out as Unavailable, which a
// client may try again, and the client finds membership_unknown in it;
// one the OS failed to place otherwise goes out as Internal, and the
// client finds membership_check_failed.
func TestAnUnknownMembershipIsUnavailable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may do everything")
	}
	for _, tc := range []struct {
		name string
		err  error
		code codes.Code
		want string
	}{
		{"timed out", fmt.Errorf("no answer within 3s: %w", context.DeadlineExceeded), codes.Unavailable, MembershipUnknown},
		{"failed", errors.New("opendirectoryd is down"), codes.Internal, MembershipCheckFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := serveMachine(t, Policy{Service: strconv.Itoa(os.Geteuid() + 1), Group: "4242424", Membership: &fakeMembership{err: tc.err}}, me(), agent.Status{})
			c := dial(t, s.socket)
			ctx := context.Background()
			if _, raw := c.api.GetStatus(ctx, &localapiv1.GetStatusRequest{}); status.Code(raw) != tc.code {
				t.Fatalf("raw status: %v, want %s", raw, tc.code)
			}
			if _, err := c.Status(ctx); RefusalIn(err).Code != tc.want {
				t.Fatalf("status: %v, want %s", err, tc.want)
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
	if _, err := Dial(filepath.Join(shortTempDir(t), "none.sock")); RefusalIn(err).Code != ServiceDown {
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
	if _, err := c.Status(context.Background()); RefusalIn(err).Code != ServiceDown {
		t.Fatalf("a service that stopped: %v, want service_down", err)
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
	if _, err := Dial(s.socket); RefusalIn(err).Code != PermissionDenied {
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
		Socket: filepath.Join(open, "api", "api.sock"), Status: func() agent.Status { return agent.Status{} }, Logs: logring.New(1 << 10),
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
	calls := 0
	srv := &server{o: Options{Status: func() agent.Status { calls++; return agent.Status{} }}}
	start := time.Now()
	for range 100 {
		srv.sharedStatus()
	}
	// One read per minWatchInterval: one, unless a busy machine stalled
	// the loop for longer than that.
	if n, most := calls, 1+int(time.Since(start)/minWatchInterval); n > most || n < 1 {
		t.Fatalf("%d status reads for 100 watchers in one tick", n)
	}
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

// A handler that panics fails its own call, not the service: grpckit's
// standard chain, outermost on NewGRPCServer's server, recovers unary and
// streaming handlers alike.
func TestAPanickingHandlerFailsOnlyItsCall(t *testing.T) {
	var panics atomic.Bool
	s := serveMachine(t, me(), me(), agent.Status{}, func(o *Options) {
		o.Status = func() agent.Status {
			if panics.Load() {
				panic("status")
			}
			return agent.Status{}
		}
	})
	c := dial(t, s.socket)

	panics.Store(true)
	if _, err := c.Status(context.Background()); err == nil || !strings.Contains(err.Error(), "Internal") {
		t.Errorf("unary: %v, want Internal", err)
	}
	if err := c.WatchStatus(context.Background(), time.Second, func(*localapiv1.Status) error { return nil }); err == nil || !strings.Contains(err.Error(), "Internal") {
		t.Errorf("stream: %v, want Internal", err)
	}
	panics.Store(false)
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
// a service that stops tells a watcher where it stands.
func TestAMemberJoinsAndWatches(t *testing.T) {
	uid, ctx := strconv.Itoa(os.Geteuid()), context.Background()
	s := serveMachine(t, Policy{Service: "4294967000", Group: "4242", Membership: &fakeMembership{members: map[string]bool{uid: true}}}, me(), agent.Status{NoSpace: true})
	c := dial(t, s.socket)
	watch := func() (<-chan *localapiv1.JoinProgress, <-chan error) {
		seen, done := make(chan *localapiv1.JoinProgress, 8), make(chan error, 1)
		go func() {
			done <- c.WatchJoin(ctx, func(p *localapiv1.JoinProgress) error { seen <- p; return nil })
		}()
		return seen, done
	}
	if _, done := watch(); RefusalIn(<-done).Code != "not_joining" {
		t.Error("watched a machine that isn't joining")
	}
	if _, err := c.Join(ctx, &localapiv1.JoinRequest{Link: "a link", Lan: true}); RefusalIn(err).Code != "bad_link" {
		t.Errorf("got %v, want bad_link", err)
	}

	link := agenttest.Link(t)
	want := domain.JoinRequest{Link: link, Name: "laptop", LAN: true, ConnectOnBoot: new(true), AllowLocalNetwork: new(false)}
	ask := func() {
		t.Helper()
		p, err := c.Join(ctx, &localapiv1.JoinRequest{Link: link, Name: "laptop", Lan: true, ConnectOnBoot: new(true), AllowLocalNetwork: new(false)})
		if err != nil || p.GetState() != localapiv1.JoinState_JOIN_STATE_CONNECTING || time.Until(p.GetUntil().AsTime()) < time.Minute {
			t.Fatalf("joining: %v, %v", p, err)
		}
		s.node.Lock()
		defer s.node.Unlock()
		if !reflect.DeepEqual(s.node.Joining.JoinRequest, want) {
			t.Errorf("the machine was asked %+v, want %+v", s.node.Joining.JoinRequest, want)
		}
	}
	ask()
	seen, done := watch()
	next := func(want localapiv1.JoinState, code string) {
		t.Helper()
		select {
		case p := <-seen:
			if p.GetState() != want || p.GetJoinCode() != code {
				t.Fatalf("saw %v, want %v with the code %q", p, want, code)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("never saw %v", want)
		}
	}
	next(localapiv1.JoinState_JOIN_STATE_CONNECTING, "")
	s.node.Server <- join.Kept
	next(localapiv1.JoinState_JOIN_STATE_WAITING, agenttest.JoinCode)
	s.node.Server <- join.Declined
	next(localapiv1.JoinState_JOIN_STATE_DECLINED, agenttest.JoinCode)
	if err := <-done; err != nil {
		t.Errorf("the watch ended with %v", err)
	}

	ask()
	seen, done = watch()
	next(localapiv1.JoinState_JOIN_STATE_CONNECTING, "")
	if err := c.StopJoin(ctx); err != nil {
		t.Error(err)
	}
	if err := <-done; RefusalIn(err).Code != "not_joining" {
		t.Errorf("given up: the watch ended with %v", err)
	}

	// The last state is sent once more: it may have changed as the service stopped, as it
	// does once the machine has joined.
	ask()
	seen, done = watch()
	next(localapiv1.JoinState_JOIN_STATE_CONNECTING, "")
	s.node.Lock()
	s.node.Fail = errors.New("the first map doesn't come")
	s.node.Unlock()
	s.node.Server <- join.Approved
	next(localapiv1.JoinState_JOIN_STATE_APPROVED, "")
	s.stop()
	next(localapiv1.JoinState_JOIN_STATE_APPROVED, "")
	if err := <-done; err != nil {
		t.Errorf("the watch ended with %v", err)
	}
}

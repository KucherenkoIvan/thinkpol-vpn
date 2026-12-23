//go:build linux && !android

package netcfg_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"github.com/vishvananda/netns"
	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
)

const policyTable = 4242

// policyConfig is route-table enforcement's shape: a table of its own with
// a default into ovl0, throw and unreachable routes, and the rules that
// lead to it.
func policyConfig() netcfg.Config {
	return netcfg.Config{
		Routes: []netcfg.Route{
			{Dst: pfx("0.0.0.0/0"), Interface: "ovl0", Table: policyTable},
			{Dst: pfx("::/0"), Interface: "ovl0", Table: policyTable},
			{Dst: pfx("::/0"), Type: netcfg.RouteUnreachable, Metric: 2048, Table: policyTable},
			{Dst: pfx("10.50.0.0/16"), Type: netcfg.RouteThrow, Table: policyTable},
			{Dst: pfx("fd50::/48"), Type: netcfg.RouteThrow, Table: policyTable},
			{Dst: pfx("10.51.0.0/16"), Interface: "ovl0"},
		},
		Rules: []netcfg.Rule{
			{Family: netcfg.IPv4, Priority: 5300, SuppressDefaultRoutes: true},
			{Family: netcfg.IPv6, Priority: 5300, SuppressDefaultRoutes: true},
			{Family: netcfg.IPv4, Priority: 5299, Dst: pfx("10.51.0.0/16")},
			{Family: netcfg.IPv4, Priority: 5298, Oif: "ovl0", SuppressDefaultRoutes: true},
			{Family: netcfg.IPv6, Priority: 5299, Dst: pfx("fd51::/48")},
			{Family: netcfg.IPv4, Priority: 5301, Table: policyTable, Mark: 0x4242, Invert: true},
			{Family: netcfg.IPv6, Priority: 5301, Table: policyTable, Mark: 0x4242, Invert: true},
		},
	}
}

var policyConfigRoutes = []string{
	"4242 default dev ovl0 metric 0",
	"4242 default dev ovl0 metric 1024",
	"unreachable 4242 default metric 2048",
	"throw 4242 10.50.0.0/16 metric 0",
	"throw 4242 fd50::/48 metric 1024",
	"254 10.51.0.0/16 dev ovl0 metric 0",
}

// ownRules lists the rules carrying an owner's protocol.
func ownRules(t *testing.T, h *netlink.Handle, o netcfg.Owner) []string {
	t.Helper()
	var out []string
	for _, fam := range []int{netlink.FAMILY_V4, netlink.FAMILY_V6} {
		rules, err := h.RuleList(fam)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rules {
			if r.Protocol == uint8(o.RouteProtocol()) {
				out = append(out, ruleLine(r))
			}
		}
	}
	slices.Sort(out)
	return out
}

func TestPolicyRoutingIsAppliedAndRemoved(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	n.ip(t, "link", "set", "ovl0", "up")
	before := n.snapshot(t)
	c := n.configuratorFor(t, netcfg.OwnerRouteTable)
	ctx := context.Background()
	if err := c.Apply(ctx, policyConfig()); err != nil {
		t.Fatal(err)
	}
	requireSame(t, "routes", policyConfigRoutes, ownerRoutes(t, n.h, netcfg.OwnerRouteTable))
	if got := ownRules(t, n.h, netcfg.OwnerRouteTable); len(got) != 7 {
		t.Fatalf("rules: %q, want 7", got)
	}
	applied := n.snapshot(t)
	// The rules do what they say: the table's default for unmarked
	// packets, the main table for marked ones and thrown destinations.
	n.ip(t, "route", "add", "default", "dev", "ovl0", "metric", "500") // a "physical" default in main
	for _, c := range []struct{ args, want string }{
		{"route get 192.0.2.1", "dev ovl0 table 4242"},
		{"route get 192.0.2.1 mark 0x4242", "dev ovl0"},
		{"route get 10.50.1.1", "dev ovl0"},
		{"-6 route get 2001:db8::1", "dev ovl0 table 4242"},
	} {
		out := n.ipOut(t, strings.Fields(c.args)...)
		if !strings.Contains(out, c.want) || (!strings.Contains(c.want, "table") && strings.Contains(out, "table 4242")) {
			t.Errorf("ip %s: %q, want %q", c.args, out, c.want)
		}
	}
	n.ip(t, "route", "del", "default", "dev", "ovl0", "metric", "500")

	if ch := n.changes(t, func() {
		if err := c.Apply(ctx, policyConfig()); err != nil {
			t.Error(err)
		}
	}); ch != 0 {
		t.Errorf("re-applying made %d changes", ch)
	}
	requireSame(t, "after re-applying", applied, n.snapshot(t))
	// Nothing is deleted and added back either (a rule the dump reads
	// differently from how it was added would be, every time).
	wctx, stop := context.WithCancel(ctx)
	events, err := c.Watch(wctx)
	if err != nil {
		t.Fatal(err)
	}
	n.ignores(t, c, events, "re-applying", func() {
		if err := c.Apply(ctx, policyConfig()); err != nil {
			t.Fatal(err)
		}
	})
	stop()

	// Outside changes are repaired; a rule dropped from the config goes.
	n.ip(t, "rule", "del", "priority", "5301")
	n.ip(t, "route", "del", "throw", "10.50.0.0/16", "table", "4242")
	if err := c.Apply(ctx, policyConfig()); err != nil {
		t.Fatal(err)
	}
	requireSame(t, "after repairing", applied, n.snapshot(t))
	less := policyConfig()
	less.Rules = less.Rules[:6]
	if err := c.Apply(ctx, less); err != nil {
		t.Fatal(err)
	}
	if got := ownRules(t, n.h, netcfg.OwnerRouteTable); len(got) != 6 {
		t.Errorf("rules after dropping one: %q", got)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	requireSame(t, "namespace after Close", before, n.snapshot(t))
}

// Every selector reads back as it was added: the packets it names take the rule,
// applying it again changes nothing, and Close removes it.
func TestApplyMatchesSourceProtocolPortAndUser(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	n.ip(t, "link", "set", "ovl0", "up")
	n.ip(t, "addr", "add", "192.0.2.1/24", "dev", "ovl0")
	n.ip(t, "addr", "add", "2001:db8::1/64", "dev", "ovl0", "nodad")
	n.ip(t, "route", "add", "default", "dev", "ovl0", "metric", "500")
	before := n.snapshot(t)
	c := n.configuratorFor(t, netcfg.OwnerSupervisor)
	ctx := context.Background()
	cfg := netcfg.Config{Routes: []netcfg.Route{
		{Dst: pfx("0.0.0.0/0"), Type: netcfg.RouteUnreachable, Table: policyTable},
		{Dst: pfx("::/0"), Type: netcfg.RouteUnreachable, Table: policyTable},
	}}
	for _, r := range []netcfg.Rule{
		{Family: netcfg.IPv4, Src: pfx("192.0.2.1/32")},
		{Family: netcfg.IPv6, Src: pfx("2001:db8::/64")},
		{Family: netcfg.IPv4, Dst: pfx("198.51.100.1/32"), Proto: 17, DstPort: 4500},
		{Family: netcfg.IPv4, Dst: pfx("198.51.100.1/32"), Proto: 6, SrcPort: 443},
		{Family: netcfg.IPv4, UID: 2_000_300_000},
		{Family: netcfg.IPv6, UID: 2_000_300_000},
	} {
		r.Priority, r.Table = 5310, policyTable
		cfg.Rules = append(cfg.Rules, r)
	}
	if err := c.Apply(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	applied := n.snapshot(t)
	for args, refused := range map[string]bool{
		"route get 198.51.100.1":                       false,
		"route get 198.51.100.1 from 192.0.2.1":        true,
		"route get 198.51.100.1 ipproto 17 dport 4500": true,
		"route get 198.51.100.1 ipproto 17 dport 4501": false,
		"route get 198.51.100.1 ipproto 6 dport 4500":  false,
		"route get 198.51.100.1 ipproto 6 sport 443":   true,
		"route get 198.51.100.1 uid 2000300000":        true,
		"route get 198.51.100.1 uid 2000300001":        false,
		"-6 route get 2001:db8::9 from 2001:db8::1":    true,
		"-6 route get 2001:db8::9 uid 2000300000":      true,
		"-6 route get 2001:db8::9":                     false,
	} {
		out, err := exec.Command("ip", append([]string{"-n", strings.TrimPrefix(n.path, "/run/netns/")}, strings.Fields(args)...)...).CombinedOutput()
		if (err != nil) != refused || refused && !strings.Contains(string(out), "No route to host") {
			t.Errorf("ip %s: %v %s, refused wanted: %v", args, err, out, refused)
		}
	}
	wctx, stop := context.WithCancel(ctx)
	defer stop()
	events, err := c.Watch(wctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Apply(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	select {
	case <-events:
		t.Error("re-applying deleted a route or rule of its own")
	case <-time.After(500 * time.Millisecond):
	}
	requireSame(t, "after re-applying", applied, n.snapshot(t))
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	requireSame(t, "namespace after Close", before, n.snapshot(t))
}

// An owner's rule someone turned into a blackhole (same priority,
// selector and protocol) is not the lookup rule the config wants: the
// next Apply puts the lookup back (a cancelled one, the blackhole), and
// Close leaves neither. Both families.
func TestApplyRepairsARuleWhoseActionChanged(t *testing.T) {
	for _, tc := range []struct {
		fam    netcfg.Family
		ipFlag string
		dst    string // policyConfig's rule at 5299
	}{
		{netcfg.IPv4, "-4", "10.51.0.0/16"},
		{netcfg.IPv6, "-6", "fd51::/48"},
	} {
		t.Run(tc.fam.String(), func(t *testing.T) {
			n := newTestNS(t)
			n.dummy(t, "ovl0")
			n.ip(t, "link", "set", "ovl0", "up")
			c := n.configuratorFor(t, netcfg.OwnerRouteTable)
			ctx := context.Background()
			if err := c.Apply(ctx, policyConfig()); err != nil {
				t.Fatal(err)
			}
			proto := strconv.Itoa(int(netcfg.OwnerRouteTable.RouteProtocol()))
			n.ip(t, tc.ipFlag, "rule", "del", "priority", "5299")
			n.ip(t, tc.ipFlag, "rule", "add", "priority", "5299", "to", tc.dst, "blackhole", "protocol", proto)
			actions := func() []string { return ruleActions(t, n, tc.fam, 5299) }
			if got := actions(); !slices.Equal(got, []string{"blackhole"}) {
				t.Fatalf("rule 5299 before the repair: %q, want the blackhole", got)
			}
			// A repair cancelled once the blackhole went puts it back as it was.
			gone := cancelWhen{ctx, func() bool { return len(actions()) == 0 }}
			if err := c.Apply(gone, policyConfig()); !errors.Is(err, context.Canceled) {
				t.Fatalf("the cancelled repair: %v, want context.Canceled", err)
			}
			if got := actions(); !slices.Equal(got, []string{"blackhole"}) {
				t.Fatalf("rule 5299 after the cancelled repair: %q, want the blackhole back", got)
			}
			if err := c.Apply(ctx, policyConfig()); err != nil {
				t.Fatal(err)
			}
			if got := actions(); !slices.Equal(got, []string{"lookup"}) {
				t.Errorf("rule 5299 after the repair: %q, want only the lookup", got)
			}
			if err := c.Close(); err != nil {
				t.Fatal(err)
			}
			if got := actions(); len(got) != 0 {
				t.Errorf("rule 5299 after Close: %q", got)
			}
		})
	}
}

// A blackhole twin added beside an owner's lookup rule (same priority,
// selector and protocol, so after it in the list) goes, and the lookup
// stays: the delete names the blackhole's action, where one without an
// action would remove the first match, the lookup.
func TestApplyRemovesABlackholeBesideTheLookup(t *testing.T) {
	for _, tc := range []struct {
		fam    netcfg.Family
		ipFlag string
		dst    string // policyConfig's rule at 5299
	}{
		{netcfg.IPv4, "-4", "10.51.0.0/16"},
		{netcfg.IPv6, "-6", "fd51::/48"},
	} {
		t.Run(tc.fam.String(), func(t *testing.T) {
			n := newTestNS(t)
			n.dummy(t, "ovl0")
			n.ip(t, "link", "set", "ovl0", "up")
			c := n.configuratorFor(t, netcfg.OwnerRouteTable)
			ctx := context.Background()
			if err := c.Apply(ctx, policyConfig()); err != nil {
				t.Fatal(err)
			}
			proto := strconv.Itoa(int(netcfg.OwnerRouteTable.RouteProtocol()))
			n.ip(t, tc.ipFlag, "rule", "add", "priority", "5299", "to", tc.dst, "blackhole", "protocol", proto)
			if got := ruleActions(t, n, tc.fam, 5299); !slices.Equal(got, []string{"lookup", "blackhole"}) {
				t.Fatalf("rule 5299 before Apply: %q, want the lookup, then the blackhole", got)
			}
			if err := c.Apply(ctx, policyConfig()); err != nil {
				t.Fatal(err)
			}
			if got := ruleActions(t, n, tc.fam, 5299); !slices.Equal(got, []string{"lookup"}) {
				t.Errorf("rule 5299 after Apply: %q, want only the lookup", got)
			}
		})
	}
}

// A blackhole someone adds beside an owner's rule, with the owner's
// protocol, is an event of its own: the Apply it brings removes it, with
// no other change to the namespace.
func TestWatchBringsTheApplyThatRemovesATwin(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	n.ip(t, "link", "set", "ovl0", "up")
	c := n.configuratorFor(t, netcfg.OwnerRouteTable)
	if err := c.Apply(context.Background(), policyConfig()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := c.Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rules := c.(netcfg.EventCounter).WatchEvents().Rules
	proto := strconv.Itoa(int(netcfg.OwnerRouteTable.RouteProtocol()))
	n.ip(t, "-4", "rule", "add", "priority", "5299", "to", "10.51.0.0/16", "blackhole", "protocol", proto)
	await(t, ch, "a signal for the blackhole with our protocol", func() bool { return c.(netcfg.EventCounter).WatchEvents().Rules > rules })
	if err := c.Apply(ctx, policyConfig()); err != nil {
		t.Fatal(err)
	}
	if got := ruleActions(t, n, netcfg.IPv4, 5299); !slices.Equal(got, []string{"lookup"}) {
		t.Errorf("rule 5299 after the Apply the signal brought: %q, want only the lookup", got)
	}
}

// cancelWhen is cancelled from the first Err that finds done true.
type cancelWhen struct {
	context.Context
	done func() bool
}

func (c cancelWhen) Err() error {
	if c.done() {
		return context.Canceled
	}
	return nil
}

// ruleActions are the actions of n's fam rules at prio, in list order, as
// iproute2 reads them (not netcfg's own reader, which is under test).
func ruleActions(t *testing.T, n *testNS, fam netcfg.Family, prio int) []string {
	t.Helper()
	flag := "-4"
	if fam == netcfg.IPv6 {
		flag = "-6"
	}
	// A rule's action is the key iproute2 prints it under: "action" (a
	// blackhole...), "goto" or "nop", none for a lookup.
	var rules []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(n.ipOut(t, "-j", flag, "rule", "show")), &rules); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rules {
		var p int
		if err := json.Unmarshal(r["priority"], &p); err != nil || p != prio {
			continue
		}
		action := "lookup"
		if v, ok := r["action"]; ok {
			if err := json.Unmarshal(v, &action); err != nil {
				t.Fatal(err)
			}
		}
		for _, k := range []string{"goto", "nop"} {
			if _, ok := r[k]; ok {
				action = k
			}
		}
		out = append(out, action)
	}
	return out
}

func TestCancelledPolicyApplyLeavesNothing(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	n.ip(t, "link", "set", "ovl0", "up")
	before := n.snapshot(t)
	c := n.configuratorFor(t, netcfg.OwnerRouteTable)
	left := &atomic.Int32{}
	left.Store(int32(len(policyConfig().Routes) + 5)) // every route and five rules
	err := c.Apply(cancelAfter{context.Background(), left}, policyConfig())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Apply: %v, want context.Canceled", err)
	}
	requireSame(t, "namespace after the cancelled Apply", before, n.snapshot(t))
}

func TestTakesOverRulesLeftByACrash(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	n.ip(t, "link", "set", "ovl0", "up")
	before := n.snapshot(t)
	n.crashAs(t, netcfg.OwnerRouteTable, "policy")
	leftovers := n.snapshot(t)
	// Another owner's leftovers are not this one's.
	c := n.configuratorFor(t, netcfg.OwnerOverlay)
	if err := c.Apply(context.Background(), netcfg.Config{}); err != nil {
		t.Fatal(err)
	}
	requireSame(t, "another owner's Apply", leftovers, n.snapshot(t))

	rt := n.configuratorFor(t, netcfg.OwnerRouteTable)
	cfg := policyConfig()
	cfg.Rules = cfg.Rules[1:] // one leftover rule is no longer wanted
	if err := rt.Apply(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if got := ownRules(t, n.h, netcfg.OwnerRouteTable); len(got) != 6 {
		t.Errorf("rules after the takeover: %q", got)
	}
	if err := rt.Close(); err != nil {
		t.Fatal(err)
	}
	requireSame(t, "namespace after Close", before, n.snapshot(t))
}

func TestWatchSeesGatewayChangesAndOwnRemovals(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	n.dummy(t, "eth0")
	n.ip(t, "link", "set", "ovl0", "up")
	n.ip(t, "link", "set", "eth0", "up")
	n.ip(t, "addr", "add", "192.0.2.2/24", "dev", "eth0")
	c := n.configuratorFor(t, netcfg.OwnerRouteTable)
	if err := c.Apply(context.Background(), policyConfig()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ch, err := c.Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ignores := func(what string, args ...string) {
		t.Helper()
		n.ignores(t, c, ch, what, func() { n.ip(t, args...) })
	}
	signals := func(what string, kind func(netcfg.WatchEvents) uint64, args ...string) {
		t.Helper()
		before := kind(c.(netcfg.EventCounter).WatchEvents())
		n.ip(t, args...)
		await(t, ch, "a signal: "+what, func() bool { return kind(c.(netcfg.EventCounter).WatchEvents()) > before })
	}
	links := func(e netcfg.WatchEvents) uint64 { return e.Links }
	routes := func(e netcfg.WatchEvents) uint64 { return e.Routes }
	ownRoutes := func(e netcfg.WatchEvents) uint64 { return e.OwnRoutes }
	rules := func(e netcfg.WatchEvents) uint64 { return e.Rules }
	ignores("unrelated route", "route", "add", "10.9.0.0/16", "dev", "eth0")
	signals("a default route comes", routes, "route", "add", "default", "via", "192.0.2.1")
	signals("the gateway changes", routes, "route", "replace", "default", "via", "192.0.2.3")
	signals("our route deleted", ownRoutes, "route", "del", "10.51.0.0/16")
	signals("our rule deleted", rules, "rule", "del", "priority", "5300")
	signals("a rule of ours added", rules, "rule", "add", "priority", "6001", "blackhole", "protocol",
		strconv.Itoa(int(netcfg.OwnerRouteTable.RouteProtocol())))
	ignores("a foreign rule added", "rule", "add", "priority", "6000", "table", "100")
	signals("the default route goes", routes, "route", "del", "default")
	signals("a link goes down", links, "link", "set", "eth0", "down")
	signals("a link comes up", links, "link", "set", "eth0", "up")
	signals("an address's on-link route comes", routes, "addr", "add", "192.0.3.2/24", "dev", "eth0")
	signals("a link comes", links, "link", "add", "dummy9", "type", "dummy")
	n.ignores(t, c, ch, "our rule's delete sent by a process", func() {
		n.sendRuleEvent(t, netcfg.OwnerRouteTable.RouteProtocol(), 5297)
	})
	cancel()
	select {
	case _, open := <-ch:
		for open {
			_, open = <-ch
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the channel is still open after ctx ended")
	}
}

// ignores says that c's Watch, whose channel is ch, passes over what act
// does. Events come in order, so one that counts, a route of c's owner
// deleted, says that all before it were seen.
func (n *testNS) ignores(t *testing.T, c netcfg.Configurator, ch <-chan struct{}, what string, act func()) {
	t.Helper()
	counted := c.(netcfg.EventCounter).WatchEvents
	proto := strconv.Itoa(int(netcfg.OwnerRouteTable.RouteProtocol()))
	allSeen := func() {
		t.Helper()
		before := counted().OwnRoutes
		for _, do := range []string{"add", "del"} {
			n.ip(t, "route", do, "blackhole", "198.51.100.254/32", "table", "4343", "proto", proto)
		}
		await(t, ch, "a signal for our route deleted", func() bool { return counted().OwnRoutes > before })
	}
	allSeen()
	want := counted()
	want.OwnRoutes++
	act()
	allSeen()
	if got := counted(); got != want {
		t.Errorf("%s: Watch counted %+v, want %+v", what, got, want)
	}
}

// sendRuleEvent sends, from a process's socket in the namespace, an
// RTM_DELRULE for an IPv4 rule at prio with proto to the IPv4 rule group,
// as the kernel's event of that delete would read. The kernel takes it as
// a request too, and refuses it if no such rule exists.
func (n *testNS) sendRuleEvent(t *testing.T, proto netlink.RouteProtocol, prio uint32) {
	t.Helper()
	s, err := nl.GetNetlinkSocketAt(n.ns, netns.None(), unix.NETLINK_ROUTE)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	req := nl.NewNetlinkRequest(unix.RTM_DELRULE, 0)
	hdr := make([]byte, 12) // struct fib_rule_hdr
	hdr[0], hdr[4], hdr[7] = unix.AF_INET, unix.RT_TABLE_MAIN, unix.FR_ACT_TO_TBL
	req.AddRawData(hdr)
	req.AddData(nl.NewRtAttr(unix.FRA_PRIORITY, nl.Uint32Attr(prio)))
	req.AddData(nl.NewRtAttr(unix.FRA_PROTOCOL, []byte{uint8(proto)}))
	to := &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: 1 << (unix.RTNLGRP_IPV4_RULE - 1)}
	if err := unix.Sendto(s.GetFd(), req.Serialize(), 0, to); err != nil {
		t.Fatal(err)
	}
}

// ipOut runs iproute2 in the namespace and returns its output.
func (n *testNS) ipOut(t *testing.T, args ...string) string {
	t.Helper()
	args = append([]string{"-n", strings.TrimPrefix(n.path, "/run/netns/")}, args...)
	out, err := exec.Command("ip", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("ip %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// Someone changing rules all the time makes no two rule dumps agree:
// Survey and Apply fail rather than act on a dump that may repeat or miss
// a rule, but Close still removes every rule and route of the owner and
// restores its link.
func TestCloseRemovesEverythingWhileRulesChurn(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	before := n.snapshot(t)
	c := n.configuratorFor(t, netcfg.OwnerRouteTable)
	cfg := policyConfig()
	cfg.Interfaces = []netcfg.Interface{{Name: "ovl0", Addrs: []netip.Prefix{pfx("100.64.0.7/10")}, MTU: 1380, Up: true}}
	ctx := context.Background()
	if err := c.Apply(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	applied := n.snapshot(t)

	stop := n.churnRules(t)
	// The churn must make the dumps disagree, or Close isn't tested. A
	// busy machine can pause the churner long enough for two dumps to
	// agree now and then: that's a dump as good as an idle one's.
	var surveyFailed, applyFailed bool
	for range 10 {
		if _, err := c.Survey(ctx); errors.Is(err, netcfg.ErrDumpsDisagree) {
			surveyFailed = true
		} else if err != nil {
			stop()
			t.Fatalf("Survey while rules churn: %v", err)
		}
		if err := c.Apply(ctx, cfg); errors.Is(err, netcfg.ErrDumpsDisagree) {
			applyFailed = true
		} else if err != nil {
			stop()
			t.Fatalf("Apply while rules churn: %v", err)
		}
		if surveyFailed && applyFailed {
			break
		}
	}
	if !surveyFailed || !applyFailed {
		stop()
		t.Fatalf("Survey and Apply while rules churn: ErrDumpsDisagree %v and %v in 10 tries, want both (the churn is too slow to test with)", surveyFailed, applyFailed)
	}
	err := c.Close()
	stop()
	if err != nil {
		t.Errorf("Close while rules churn: %v", err)
	}
	if got := ownRules(t, n.h, netcfg.OwnerRouteTable); len(got) != 0 {
		t.Errorf("rules left after Close: %q (applied: %q)", got, applied)
	}
	requireSame(t, "namespace after Close", before, n.snapshot(t))
}

// Close deletes rules from single dumps, never agreeing ones, which churn
// can deny it. The churn test catches agreeing dumps only when its churn
// keeps up.
func TestCloseTakesSingleRuleDumps(t *testing.T) {
	n := newTestNS(t)
	if c := n.configurator(t); !netcfg.ClosesWithSingleDumps(c) {
		t.Error("Close's rule dump is not dumpRulesOnce")
	}
}

// Close goes on past a failing rules step: the routes, the address and
// the interface it changed are put back, the rules (whose dumps all
// failed) stay, and the rules step's error is returned.
func TestCloseGoesOnWhenItsRulesFail(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	before := n.snapshot(t)
	c := n.configuratorFor(t, netcfg.OwnerRouteTable)
	cfg := policyConfig()
	cfg.Interfaces = []netcfg.Interface{{Name: "ovl0", Addrs: []netip.Prefix{pfx("100.64.0.7/10")}, MTU: 1380, Up: true}}
	if err := c.Apply(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	applied := ownRules(t, n.h, netcfg.OwnerRouteTable)
	failed := errors.New("a failed rule dump")
	netcfg.FailCloseRuleDumps(c, failed)
	if err := c.Close(); !errors.Is(err, failed) {
		t.Errorf("Close with failing rule dumps: %v, want the dumps' error", err)
	}
	if got := ownRules(t, n.h, netcfg.OwnerRouteTable); !slices.Equal(got, applied) {
		t.Errorf("rules after Close: %q, want them as applied: %q", got, applied)
	}
	notRules := func(lines []string) []string {
		return slices.DeleteFunc(lines, func(l string) bool { return strings.HasPrefix(l, "rule ") })
	}
	requireSame(t, "namespace after Close, rules aside", notRules(before), notRules(n.snapshot(t)))
}

// Close removes each kind on its own: a failure to list the owner's
// routes skips only the route deletes, and a failure to build its link
// ops (the address dump) only the addresses and interfaces. The rules go
// whatever fails, and every failure is returned.
func TestCloseGoesOnWhenListingRoutesOrLinksFails(t *testing.T) {
	routesFailed := errors.New("a failed route listing")
	linksFailed := errors.New("a failed link listing")
	for _, tc := range []struct {
		name                  string
		failRoutes, failLinks bool
	}{
		{name: "routes", failRoutes: true},
		{name: "links", failLinks: true},
		{name: "both", failRoutes: true, failLinks: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := newTestNS(t)
			n.dummy(t, "ovl0")
			linksOf := func(lines []string) []string {
				return slices.DeleteFunc(lines, func(l string) bool {
					return !strings.HasPrefix(l, "link ") && !strings.HasPrefix(l, "addr ")
				})
			}
			before := linksOf(n.snapshot(t))
			c := n.configuratorFor(t, netcfg.OwnerRouteTable)
			cfg := policyConfig()
			cfg.Interfaces = []netcfg.Interface{{Name: "ovl0", Addrs: []netip.Prefix{pfx("100.64.0.7/10")}, MTU: 1380, Up: true}}
			if err := c.Apply(context.Background(), cfg); err != nil {
				t.Fatal(err)
			}
			applied := linksOf(n.snapshot(t))
			if tc.failRoutes {
				netcfg.FailCloseRouteListing(c, routesFailed)
			}
			if tc.failLinks {
				netcfg.FailCloseLinkListing(c, linksFailed)
			}
			err := c.Close()
			if got, want := errors.Is(err, routesFailed), tc.failRoutes; got != want {
				t.Errorf("Close: %v; carries the route listing's error: %v, want %v", err, got, want)
			}
			if got, want := errors.Is(err, linksFailed), tc.failLinks; got != want {
				t.Errorf("Close: %v; carries the link listing's error: %v, want %v", err, got, want)
			}
			if got := ownRules(t, n.h, netcfg.OwnerRouteTable); len(got) != 0 {
				t.Errorf("rules left after Close: %q", got)
			}
			routes := ownerRoutes(t, n.h, netcfg.OwnerRouteTable)
			if tc.failRoutes {
				// Routes into ovl0 may go with its address; these don't.
				for _, r := range []string{"unreachable 4242 default metric 2048", "throw 4242 10.50.0.0/16 metric 0", "throw 4242 fd50::/48 metric 1024"} {
					if !slices.Contains(routes, r) {
						t.Errorf("routes after Close: %q, want %q kept for the owner's next", routes, r)
					}
				}
			} else if len(routes) != 0 {
				t.Errorf("routes left after Close: %q", routes)
			}
			want := before
			if tc.failLinks {
				want = applied
			}
			requireSame(t, "links and addresses after Close", want, linksOf(n.snapshot(t)))
		})
	}
}

// churnRules adds an IPv4 rule at a new priority and deletes the one
// added eight before, without pause, until stop, which deletes what is
// left: someone else's rules that never hold still. Each change is one
// netlink round trip, so dumps a millisecond apart see the same rules
// only if the churner is held up. It returns once the churn is going.
func (n *testNS) churnRules(t *testing.T) (stop func()) {
	t.Helper()
	h, err := netlink.NewHandleAt(n.ns)
	if err != nil {
		t.Fatal(err)
	}
	rule := func(prio int) *netlink.Rule {
		r := netlink.NewRule()
		r.Family, r.Priority, r.Table = netlink.FAMILY_V4, prio, 100
		return r
	}
	const first, window = 20000, 8
	var quit atomic.Bool
	started := make(chan struct{})
	done := make(chan error, 1)
	next := first
	go func() {
		for ; !quit.Load(); next++ {
			if err := h.RuleAdd(rule(next)); err != nil {
				done <- err
				return
			}
			if next-window >= first {
				if err := h.RuleDel(rule(next - window)); err != nil {
					done <- err
					return
				}
			}
			if next == first+2*window {
				close(started)
			}
		}
		done <- nil
	}()
	stop = func() {
		quit.Store(true)
		if err := <-done; err != nil {
			t.Errorf("churning rules: %v", err)
		}
		for p := max(first, next-window); p < next; p++ {
			if err := h.RuleDel(rule(p)); err != nil {
				t.Errorf("delete churned rule %d: %v", p, err)
			}
		}
		h.Close()
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		stop()
		t.Fatal("the rule churn didn't start")
	}
	return stop
}

func TestSurveyFindsOnLinkSubnetsAndForeignRules(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "eth0")
	n.ip(t, "link", "set", "eth0", "up")
	n.ip(t, "addr", "add", "192.0.2.2/24", "dev", "eth0")
	n.ip(t, "addr", "add", "2001:db8:1::2/64", "dev", "eth0", "nodad")
	n.ip(t, "route", "add", "198.51.100.0/24", "dev", "eth0") // a static route: not on-link by an address
	n.ip(t, "rule", "add", "priority", "5210", "table", "52")
	n.ip(t, "-6", "rule", "add", "priority", "5270", "table", "52")
	c := n.configuratorFor(t, netcfg.OwnerRouteTable)
	if err := c.Apply(context.Background(), netcfg.Config{Rules: []netcfg.Rule{{Family: netcfg.IPv4, Priority: 5300, Dst: pfx("192.0.2.0/24")}}}); err != nil {
		t.Fatal(err)
	}
	s, err := c.Survey(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []netip.Prefix{pfx("192.0.2.0/24"), pfx("2001:db8:1::/64"), pfx("fe80::/64")} {
		if !slices.Contains(s.OnLink, want) {
			t.Errorf("on-link %v, want %v among them", s.OnLink, want)
		}
	}
	if !slices.Contains(s.Links, netcfg.Link{Name: "eth0", Up: true}) || !slices.Contains(s.Links, netcfg.Link{Name: "lo"}) {
		t.Errorf("links %v, want eth0 up and lo down among them", s.Links)
	}
	if slices.Contains(s.OnLink, pfx("198.51.100.0/24")) {
		t.Errorf("a static route counted as on-link: %v", s.OnLink)
	}
	if !slices.Equal(s.ForeignRules, []int{5210, 5270}) {
		t.Errorf("foreign rules %v, want [5210 5270] (not our 5300, not the kernel's)", s.ForeignRules)
	}
}

//go:build linux && !android

package netcfg_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
)

// testNS is a fresh network namespace, deleted when the test ends, with a
// netlink handle into it for setting up and checking state independently of
// the configurator.
type testNS struct {
	path string
	ns   netns.NsHandle
	h    *netlink.Handle
}

func newTestNS(t *testing.T) *testNS {
	t.Helper()
	if os.Getenv("THINKPOL_LAB") == "" {
		t.Skip("needs the lab")
	}
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	name := "netcfg-" + hex.EncodeToString(b)
	if out, err := exec.Command("ip", "netns", "add", name).CombinedOutput(); err != nil {
		t.Fatalf("ip netns add: %v: %s", err, out)
	}
	t.Cleanup(func() {
		if out, err := exec.Command("ip", "netns", "del", name).CombinedOutput(); err != nil {
			t.Errorf("ip netns del: %v: %s", err, out)
		}
	})
	path := "/run/netns/" + name
	ns, err := netns.GetFromPath(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ns.Close() })
	h, err := netlink.NewHandleAt(ns)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	return &testNS{path: path, ns: ns, h: h}
}

func (n *testNS) dummy(t *testing.T, name string) netlink.Link {
	t.Helper()
	if err := n.h.LinkAdd(&netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Name: name, MTU: 1500}}); err != nil {
		t.Fatalf("add %s: %v", name, err)
	}
	l, err := n.h.LinkByName(name)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func (n *testNS) configurator(t *testing.T) netcfg.Configurator {
	t.Helper()
	return n.configuratorFor(t, netcfg.OwnerOverlay)
}

func (n *testNS) configuratorFor(t *testing.T, owner netcfg.Owner) netcfg.Configurator {
	t.Helper()
	c, err := netcfg.NewInNamespace(n.path, owner)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// ip runs iproute2 in the namespace, for state set up by "someone else".
func (n *testNS) ip(t *testing.T, args ...string) {
	t.Helper()
	args = append([]string{"-n", strings.TrimPrefix(n.path, "/run/netns/")}, args...)
	if out, err := exec.Command("ip", args...).CombinedOutput(); err != nil {
		t.Fatalf("ip %s: %v: %s", strings.Join(args, " "), err, out)
	}
}

// await checks cond after each signal, for at most 30 s.
func await(t *testing.T, signal <-chan struct{}, what string, cond func() bool) {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for !cond() {
		select {
		case <-signal:
		case <-deadline:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// changed signals, coalesced, each link, address and route event of the
// namespace from now on, the test's own namespace for netns.None().
func changed(t *testing.T, ns netns.NsHandle) <-chan struct{} {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ch, err := netcfg.WatchNetlink(ctx, ns, func(*syscall.NetlinkMessage) bool { return true },
		unix.RTNLGRP_LINK, unix.RTNLGRP_IPV6_IFADDR, unix.RTNLGRP_IPV6_ROUTE)
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

// awaitLinkDown waits until the given number of default routes through
// link carry RTNH_F_LINKDOWN. The kernel flags them from its linkwatch work, which
// runs after the carrier change, not when `ip link set ... down` returns;
// the link's own event follows the flags.
func (n *testNS) awaitLinkDown(t *testing.T, link string, routes int) {
	t.Helper()
	l, err := n.h.LinkByName(link)
	if err != nil {
		t.Fatal(err)
	}
	await(t, changed(t, n.ns), fmt.Sprintf("%d default routes through %s flagged linkdown", routes, link), func() bool {
		flagged := 0
		for _, fam := range []int{netlink.FAMILY_V4, netlink.FAMILY_V6} {
			rs, err := n.h.RouteListFiltered(fam, &netlink.Route{LinkIndex: l.Attrs().Index}, netlink.RT_FILTER_OIF)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rs {
				if r.Dst != nil {
					if ones, _ := r.Dst.Mask.Size(); ones != 0 {
						continue
					}
				}
				if r.Flags&unix.RTNH_F_LINKDOWN != 0 {
					flagged++
				}
			}
		}
		return flagged >= routes
	})
}

// settle waits until the kernel has finished what it does on its own
// after an IPv6 address or a link comes up. Duplicate address detection
// runs from a work queue, and only when it ends does an address lose its
// tentative flag and get its local route (table 255), so a snapshot taken
// earlier would race it.
func (n *testNS) settle(t *testing.T) {
	t.Helper()
	if unsettled(t, n.h) != "" {
		await(t, changed(t, n.ns), "the kernel to settle", func() bool { return unsettled(t, n.h) == "" })
	}
}

// unsettled names an IPv6 address the kernel isn't done with, or is "".
func unsettled(t *testing.T, h *netlink.Handle) string {
	t.Helper()
	links, err := h.LinkList()
	if err != nil {
		t.Fatal(err)
	}
	up := map[int]bool{}
	for _, l := range links {
		up[l.Attrs().Index] = l.Attrs().Flags&net.FlagUp != 0
	}
	addrs, err := h.AddrList(nil, netlink.FAMILY_V6)
	if err != nil {
		t.Fatal(err)
	}
	routes, err := h.RouteListFiltered(netlink.FAMILY_V6, &netlink.Route{Table: unix.RT_TABLE_LOCAL}, netlink.RT_FILTER_TABLE)
	if err != nil {
		t.Fatal(err)
	}
	local := map[string]bool{}
	for _, r := range routes {
		if r.Type == unix.RTN_LOCAL && r.Dst != nil {
			local[r.Dst.IP.String()] = true
		}
	}
	for _, a := range addrs {
		switch {
		case a.Flags&unix.IFA_F_TENTATIVE != 0:
			return a.IPNet.String() + " is tentative"
		case up[a.LinkIndex] && a.Flags&unix.IFA_F_DADFAILED == 0 && !local[a.IP.String()]:
			return a.IPNet.String() + " has no local route yet"
		}
	}
	return ""
}

// snapshot is everything netcfg could touch in a namespace: links, every
// address and every route in every table, as sorted lines, once the
// kernel has settled.
func (n *testNS) snapshot(t *testing.T) []string {
	t.Helper()
	h := n.h
	n.settle(t)
	var out []string
	links, err := h.LinkList()
	if err != nil {
		t.Fatal(err)
	}
	names := map[int]string{}
	for _, l := range links {
		a := l.Attrs()
		names[a.Index] = a.Name
		out = append(out, fmt.Sprintf("link %s mtu %d up=%v", a.Name, a.MTU, a.Flags&net.FlagUp != 0))
		addrs, err := h.AddrList(l, netlink.FAMILY_ALL)
		if err != nil {
			t.Fatal(err)
		}
		for _, ad := range addrs {
			out = append(out, fmt.Sprintf("addr %s %s", a.Name, ad.IPNet))
		}
	}
	routes, err := h.RouteListFiltered(netlink.FAMILY_ALL, &netlink.Route{Table: unix.RT_TABLE_UNSPEC}, netlink.RT_FILTER_TABLE)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range routes {
		out = append(out, "route "+routeLine(r, names))
	}
	for _, fam := range []int{netlink.FAMILY_V4, netlink.FAMILY_V6} {
		rules, err := h.RuleList(fam)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rules {
			out = append(out, "rule "+ruleLine(r))
		}
	}
	slices.Sort(out)
	return out
}

func ruleLine(r netlink.Rule) string {
	s := fmt.Sprintf("family %d prio %d table %d mark %#x invert %v suppress %d proto %d", r.Family, r.Priority, r.Table, r.Mark, r.Invert, r.SuppressPrefixlen, r.Protocol)
	if r.Mask != nil {
		s += fmt.Sprintf(" mask %#x", *r.Mask)
	}
	return s
}

func routeLine(r netlink.Route, names map[int]string) string {
	s := fmt.Sprintf("table %d %v", r.Table, r.Dst)
	if r.Gw != nil {
		s += " via " + r.Gw.String()
	}
	return s + fmt.Sprintf(" dev %s metric %d proto %d type %d", names[r.LinkIndex], r.Priority, r.Protocol, r.Type)
}

func isOwnerProtocol(p netlink.RouteProtocol) bool {
	return slices.ContainsFunc(netcfg.Owners, func(o netcfg.Owner) bool { return o.RouteProtocol() == p })
}

// ownRoutes lists the routes carrying any owner's protocol, in a compact
// form.
func ownRoutes(t *testing.T, h *netlink.Handle) []string {
	t.Helper()
	return routesWith(t, h, isOwnerProtocol)
}

// ownerRoutes lists one owner's routes.
func ownerRoutes(t *testing.T, h *netlink.Handle, o netcfg.Owner) []string {
	t.Helper()
	return routesWith(t, h, func(p netlink.RouteProtocol) bool { return p == o.RouteProtocol() })
}

func routesWith(t *testing.T, h *netlink.Handle, match func(netlink.RouteProtocol) bool) []string {
	t.Helper()
	routes, err := h.RouteListFiltered(netlink.FAMILY_ALL, &netlink.Route{Table: unix.RT_TABLE_UNSPEC}, netlink.RT_FILTER_TABLE)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range routes {
		if !match(r.Protocol) {
			continue
		}
		dev := ""
		if r.LinkIndex != 0 {
			l, err := h.LinkByIndex(r.LinkIndex)
			if err != nil {
				t.Fatal(err)
			}
			dev = l.Attrs().Name
		}
		s := fmt.Sprintf("%d %v", r.Table, r.Dst)
		if ones, _ := r.Dst.Mask.Size(); r.Dst == nil || ones == 0 {
			s = fmt.Sprintf("%d default", r.Table)
		}
		switch r.Type {
		case unix.RTN_THROW:
			s, dev = "throw "+s, ""
		case unix.RTN_UNREACHABLE:
			s, dev = "unreachable "+s, ""
		}
		if r.Gw != nil {
			s += " via " + r.Gw.String()
		}
		if dev != "" {
			s += " dev " + dev
		}
		out = append(out, s+fmt.Sprintf(" metric %d", r.Priority))
	}
	slices.Sort(out)
	return out
}

func withoutLinkLocal(lines []string) []string {
	return slices.DeleteFunc(slices.Clone(lines), func(s string) bool { return strings.Contains(s, " fe80:") })
}

func diff(want, got []string) string {
	var b strings.Builder
	for _, s := range want {
		if !slices.Contains(got, s) {
			b.WriteString("\n  missing: " + s)
		}
	}
	for _, s := range got {
		if !slices.Contains(want, s) {
			b.WriteString("\n  extra:   " + s)
		}
	}
	return b.String()
}

func requireSame(t *testing.T, what string, want, got []string) {
	t.Helper()
	if d := diff(want, got); d != "" {
		t.Fatalf("%s:%s", what, d)
	}
}

// changes counts address and route events (ours, or for non-link-local
// addresses) in the namespace while f runs, so a no-op can be told from a
// remove-and-re-add. Each subscription delivers its events in order, so
// after f it makes one address and one route change of its own, on a
// dummy link it then removes, and counts what comes before them: however
// late the events are read, none is missed or miscounted.
func (n *testNS) changes(t *testing.T, f func()) int {
	t.Helper()
	const sentinelLink = "tpsentinel"
	sentinelAddr := netip.MustParsePrefix("192.0.2.254/32")
	sentinelRoute := netip.MustParsePrefix("198.51.100.254/32")
	link := n.dummy(t, sentinelLink)
	defer func() {
		if err := n.h.LinkDel(link); err != nil {
			t.Error(err)
		}
	}()
	if err := n.h.LinkSetUp(link); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	defer close(done)
	routes := make(chan netlink.RouteUpdate, 1024)
	addrs := make(chan netlink.AddrUpdate, 1024)
	ns := n.ns
	if err := netlink.RouteSubscribeWithOptions(routes, done, netlink.RouteSubscribeOptions{Namespace: &ns}); err != nil {
		t.Fatal(err)
	}
	if err := netlink.AddrSubscribeWithOptions(addrs, done, netlink.AddrSubscribeOptions{Namespace: &ns}); err != nil {
		t.Fatal(err)
	}
	f()
	n.ip(t, "addr", "add", sentinelAddr.String(), "dev", sentinelLink)
	n.ip(t, "route", "add", sentinelRoute.String(), "dev", sentinelLink, "proto", "static")
	count := 0
	timeout := time.After(30 * time.Second)
	for addrSeen, routeSeen := false, false; !addrSeen || !routeSeen; {
		select {
		case u := <-routes:
			switch {
			case u.Dst != nil && u.Dst.String() == sentinelRoute.String():
				routeSeen = true
			case !routeSeen && isOwnerProtocol(u.Protocol):
				count++
			}
		case u := <-addrs:
			switch {
			case u.LinkAddress.String() == sentinelAddr.String():
				addrSeen = true
			case !addrSeen && !u.LinkAddress.IP.IsLinkLocalUnicast():
				count++
			}
		case <-timeout:
			t.Fatalf("the sentinel changes never came back (address %v, route %v)", addrSeen, routeSeen)
		}
	}
	return count
}

// fullConfig exercises everything the port has, dual-stack. Routes print
// with their table so a route outside the main one would show.
func fullConfig() netcfg.Config {
	return netcfg.Config{
		Interfaces: []netcfg.Interface{{
			Name:  "ovl0",
			Addrs: []netip.Prefix{pfx("100.64.0.7/10"), pfx("fd12:3456:789a::7/48")},
			MTU:   1380,
			Up:    true,
		}},
		Routes: []netcfg.Route{
			{Dst: pfx("10.78.0.0/16"), Interface: "ovl0"},
			{Dst: pfx("fd78::/48"), Interface: "ovl0"},
			{Dst: pfx("10.79.0.0/16"), Gateway: addr("100.64.0.1")},
			{Dst: pfx("fd79::/48"), Gateway: addr("fd12:3456:789a::1"), Interface: "ovl0"},
			{Dst: pfx("0.0.0.0/0"), Gateway: addr("100.64.0.1"), Interface: "ovl0"},
			{Dst: pfx("::/0"), Gateway: addr("fd12:3456:789a::1")},
			{Dst: pfx("10.80.0.0/16"), Gateway: addr("100.64.0.1"), Metric: 7},
			{Dst: pfx("fd80::/48"), Interface: "ovl0", Metric: 7},
		},
	}
}

var fullConfigRoutes = []string{
	"254 10.78.0.0/16 dev ovl0 metric 0",
	"254 fd78::/48 dev ovl0 metric 1024",
	"254 10.79.0.0/16 via 100.64.0.1 dev ovl0 metric 0",
	"254 fd79::/48 via fd12:3456:789a::1 dev ovl0 metric 1024",
	"254 default via 100.64.0.1 dev ovl0 metric 0",
	"254 default via fd12:3456:789a::1 dev ovl0 metric 1024",
	"254 10.80.0.0/16 via 100.64.0.1 dev ovl0 metric 7",
	"254 fd80::/48 dev ovl0 metric 7",
}

func TestApplyThenCloseRestoresEverything(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	before := n.snapshot(t)
	rootHandle, err := netlink.NewHandle()
	if err != nil {
		t.Fatal(err)
	}
	defer rootHandle.Close()
	root := &testNS{ns: netns.None(), h: rootHandle}
	rootBefore := root.snapshot(t)

	c := n.configurator(t)
	if err := c.Apply(context.Background(), fullConfig()); err != nil {
		t.Fatal(err)
	}

	l, err := n.h.LinkByName("ovl0")
	if err != nil {
		t.Fatal(err)
	}
	if l.Attrs().MTU != 1380 || l.Attrs().Flags&net.FlagUp == 0 {
		t.Errorf("ovl0: mtu %d, flags %v; want 1380 and up", l.Attrs().MTU, l.Attrs().Flags)
	}
	got := n.snapshot(t)
	for _, a := range []string{"addr ovl0 100.64.0.7/10", "addr ovl0 fd12:3456:789a::7/48"} {
		if !slices.Contains(got, a) {
			t.Errorf("missing %s in\n%s", a, strings.Join(got, "\n"))
		}
	}
	requireSame(t, "routes after Apply", fullConfigRoutes, ownRoutes(t, n.h))

	if ch := n.changes(t, func() {
		if err := c.Apply(context.Background(), fullConfig()); err != nil {
			t.Error(err)
		}
	}); ch != 0 {
		t.Errorf("re-applying the same config made %d changes, want none", ch)
	}
	requireSame(t, "namespace after re-Apply", got, n.snapshot(t))

	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	requireSame(t, "namespace after Close", before, n.snapshot(t))
	// The node's own link-local addresses come and go with DAD on their own.
	requireSame(t, "the test's own namespace", withoutLinkLocal(rootBefore), withoutLinkLocal(root.snapshot(t)))
	if err := c.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if err := c.Apply(context.Background(), netcfg.Config{Interfaces: []netcfg.Interface{{}}}); !errors.Is(err, netcfg.ErrClosed) {
		t.Errorf("Apply after Close: %v, want ErrClosed (before validation)", err)
	}
}

// badRoute fails in the kernel: no address of ovl0 reaches the gateway.
var badRoute = netcfg.Route{Dst: pfx("10.99.0.0/16"), Gateway: addr("192.0.2.1"), Interface: "ovl0"}

func TestFailedFirstApplyLeavesNothing(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	before := n.snapshot(t)

	c := n.configurator(t)
	cfg := fullConfig()
	cfg.Routes = append(cfg.Routes, badRoute)
	var err error
	if ch := n.changes(t, func() { err = c.Apply(context.Background(), cfg) }); ch == 0 {
		t.Error("Apply failed before changing anything; the test wants a failure halfway through")
	}
	if err == nil {
		t.Fatal("Apply with an unreachable gateway succeeded")
	}
	t.Logf("Apply: %v", err)
	requireSame(t, "namespace after the failed Apply", before, n.snapshot(t))

	// A missing interface fails too, after everything else was applied.
	cfg = fullConfig()
	cfg.Routes = append(cfg.Routes, netcfg.Route{Dst: pfx("10.98.0.0/16"), Interface: "nope0"})
	if err := c.Apply(context.Background(), cfg); err == nil {
		t.Fatal("Apply with a missing interface succeeded")
	}
	requireSame(t, "namespace after the second failed Apply", before, n.snapshot(t))

	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	requireSame(t, "namespace after Close", before, n.snapshot(t))
}

func TestFailedUpdateKeepsThePreviousConfig(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	before := n.snapshot(t)
	c := n.configurator(t)
	if err := c.Apply(context.Background(), fullConfig()); err != nil {
		t.Fatal(err)
	}
	applied := n.snapshot(t)

	update := updatedConfig()
	update.Routes = append(update.Routes, badRoute)
	if err := c.Apply(context.Background(), update); err == nil {
		t.Fatal("Apply with an unreachable gateway succeeded")
	}
	requireSame(t, "namespace after the failed update", applied, n.snapshot(t))

	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	requireSame(t, "namespace after Close", before, n.snapshot(t))
}

// updatedConfig differs from fullConfig in every way Apply has to converge:
// MTU, an address dropped and one added, routes dropped, added, and one with
// a new gateway under the same identity.
func updatedConfig() netcfg.Config {
	return netcfg.Config{
		Interfaces: []netcfg.Interface{{
			Name:  "ovl0",
			Addrs: []netip.Prefix{pfx("100.64.0.7/10"), pfx("fd12:3456:789a::8/48")},
			MTU:   1420,
			Up:    true,
		}},
		Routes: []netcfg.Route{
			{Dst: pfx("10.78.0.0/16"), Interface: "ovl0"},
			{Dst: pfx("10.79.0.0/16"), Gateway: addr("100.64.0.2")},
			{Dst: pfx("::/0"), Gateway: addr("fd12:3456:789a::1")},
			{Dst: pfx("10.81.0.0/16"), Interface: "ovl0", Metric: 5},
		},
	}
}

var updatedConfigRoutes = []string{
	"254 10.78.0.0/16 dev ovl0 metric 0",
	"254 10.79.0.0/16 via 100.64.0.2 dev ovl0 metric 0",
	"254 default via fd12:3456:789a::1 dev ovl0 metric 1024",
	"254 10.81.0.0/16 dev ovl0 metric 5",
}

func TestApplyConverges(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	before := n.snapshot(t)
	c := n.configurator(t)
	if err := c.Apply(context.Background(), fullConfig()); err != nil {
		t.Fatal(err)
	}
	if err := c.Apply(context.Background(), updatedConfig()); err != nil {
		t.Fatal(err)
	}
	requireSame(t, "routes after the update", updatedConfigRoutes, ownRoutes(t, n.h))
	got := n.snapshot(t)
	for _, want := range []string{"addr ovl0 100.64.0.7/10", "addr ovl0 fd12:3456:789a::8/48", "link ovl0 mtu 1420 up=true"} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %s", want)
		}
	}
	if slices.Contains(got, "addr ovl0 fd12:3456:789a::7/48") {
		t.Error("the dropped address is still there")
	}

	// Leaving the interface out of the config gives it back as it was.
	if err := c.Apply(context.Background(), netcfg.Config{}); err != nil {
		t.Fatal(err)
	}
	requireSame(t, "namespace after an empty config", before, n.snapshot(t))
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestForeignStateIsNeverTouched(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	// Someone else's: the link up, an address we also want, an address we
	// don't, a route next to ours, and a route we will collide with.
	n.ip(t, "link", "set", "ovl0", "up")
	n.ip(t, "addr", "add", "100.64.0.7/10", "dev", "ovl0")
	n.ip(t, "addr", "add", "fd12:3456:789a::99/48", "dev", "ovl0", "nodad")
	n.ip(t, "route", "add", "10.90.0.0/16", "dev", "ovl0", "metric", "10", "proto", "static")
	n.ip(t, "route", "add", "10.91.0.0/16", "dev", "ovl0", "proto", "static")
	n.ip(t, "-6", "route", "add", "fd91::/48", "dev", "ovl0", "proto", "static")
	before := n.snapshot(t)

	c := n.configurator(t)
	cfg := netcfg.Config{
		Interfaces: []netcfg.Interface{{Name: "ovl0", Addrs: []netip.Prefix{pfx("100.64.0.7/10"), pfx("fd12:3456:789a::7/48")}, Up: true}},
		Routes:     []netcfg.Route{{Dst: pfx("10.90.0.0/16"), Interface: "ovl0", Metric: 20}},
	}
	if err := c.Apply(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	applied := n.snapshot(t)

	for _, r := range []netcfg.Route{
		{Dst: pfx("10.91.0.0/16"), Gateway: addr("100.64.0.1")},
		{Dst: pfx("fd91::/48"), Interface: "ovl0"},
		{Dst: pfx("fd91::/48"), Gateway: addr("fd12:3456:789a::1")},
	} {
		bad := cfg
		bad.Routes = append(slices.Clone(cfg.Routes), r)
		if err := c.Apply(context.Background(), bad); !errors.Is(err, netcfg.ErrConflict) {
			t.Errorf("Apply over a foreign %v: %v, want ErrConflict", r, err)
		}
		requireSame(t, "namespace after the conflict", applied, n.snapshot(t))
	}
	// The kernel holds one prefix length per address: wanting another one
	// would mean changing someone else's address.
	for _, p := range []netip.Prefix{pfx("100.64.0.7/24"), pfx("fd12:3456:789a::99/64")} {
		bad := cfg
		bad.Interfaces = []netcfg.Interface{{Name: "ovl0", Addrs: []netip.Prefix{p}}}
		if err := c.Apply(context.Background(), bad); !errors.Is(err, netcfg.ErrConflict) {
			t.Errorf("Apply with %v over a foreign address: %v, want ErrConflict", p, err)
		}
		requireSame(t, "namespace after the conflict", applied, n.snapshot(t))
	}

	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	requireSame(t, "namespace after Close", before, n.snapshot(t))
}

// TestMain doubles as a process that applies a config and dies without
// Close, for the crash tests.
func TestMain(m *testing.M) {
	if path := os.Getenv("NETCFG_CRASH_NS"); path != "" {
		owner, _ := strconv.Atoi(os.Getenv("NETCFG_CRASH_OWNER"))
		c, err := netcfg.NewInNamespace(path, netcfg.Owner(owner))
		if err == nil {
			err = c.Apply(context.Background(), crashConfigs[os.Getenv("NETCFG_CRASH_CONFIG")]())
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

var crashConfigs = map[string]func() netcfg.Config{
	"full":   fullConfig,
	"many":   func() netcfg.Config { return manyRoutes(manyRoutesCount) },
	"table":  tableConfig,
	"policy": policyConfig,
}

// tableConfig is a route-table owner's: routes only, on the overlay's
// interface.
func tableConfig() netcfg.Config {
	return netcfg.Config{Routes: []netcfg.Route{
		{Dst: pfx("10.60.0.0/16"), Interface: "ovl0"},
		{Dst: pfx("fd60::/48"), Interface: "ovl0"},
	}}
}

var tableConfigRoutes = []string{
	"254 10.60.0.0/16 dev ovl0 metric 0",
	"254 fd60::/48 dev ovl0 metric 1024",
}

// crash applies a config as the overlay owner from another process that
// exits without Close.
func (n *testNS) crash(t *testing.T, config string) {
	t.Helper()
	n.crashAs(t, netcfg.OwnerOverlay, config)
}

func (n *testNS) crashAs(t *testing.T, owner netcfg.Owner, config string) {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "NETCFG_CRASH_NS="+n.path, "NETCFG_CRASH_CONFIG="+config, "NETCFG_CRASH_OWNER="+strconv.Itoa(int(owner)))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("crashing process: %v: %s", err, out)
	}
}

const manyRoutesCount = 4000

// manyRoutes is a route-table-sized config: half IPv4 on-link /32s, half
// IPv6 /128s via a gateway.
func manyRoutes(count int) netcfg.Config {
	cfg := netcfg.Config{Interfaces: []netcfg.Interface{{
		Name:  "ovl0",
		Addrs: []netip.Prefix{pfx("100.64.0.7/10"), pfx("fd12:3456:789a::7/48")},
		Up:    true,
	}}}
	for i := range count / 2 {
		v4 := netip.AddrFrom4([4]byte{10, 200, byte(i >> 8), byte(i)})
		v6 := netip.AddrFrom16([16]byte{0xfd, 0x99, 14: byte(i >> 8), 15: byte(i)})
		cfg.Routes = append(cfg.Routes,
			netcfg.Route{Dst: netip.PrefixFrom(v4, 32), Interface: "ovl0"},
			netcfg.Route{Dst: netip.PrefixFrom(v6, 128), Gateway: addr("fd12:3456:789a::1")},
		)
	}
	return cfg
}

func TestTakesOverRoutesLeftByACrash(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	n.crash(t, "full")
	leftovers := n.snapshot(t)
	requireSame(t, "routes left by the crash", fullConfigRoutes, ownRoutes(t, n.h))

	// The new run's config differs: an IPv6 route moves to another gateway
	// and 10.78.0.0/16 is no longer wanted. Its first try fails: undoing it
	// puts the leftovers back as they were.
	cfg := fullConfig()
	cfg.Routes = slices.DeleteFunc(cfg.Routes, func(r netcfg.Route) bool { return r.Dst == pfx("10.78.0.0/16") })
	for i, r := range cfg.Routes {
		if r.Dst == pfx("fd79::/48") {
			cfg.Routes[i].Gateway = addr("fd12:3456:789a::2")
		}
	}
	c := n.configurator(t)
	bad := cfg
	bad.Routes = append(slices.Clone(cfg.Routes), badRoute)
	if err := c.Apply(context.Background(), bad); err == nil {
		t.Fatal("Apply with an unreachable gateway succeeded")
	}
	requireSame(t, "namespace after the failed takeover", leftovers, n.snapshot(t))

	if err := c.Apply(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	want := slices.Clone(fullConfigRoutes)
	want[slices.Index(want, "254 fd79::/48 via fd12:3456:789a::1 dev ovl0 metric 1024")] = "254 fd79::/48 via fd12:3456:789a::2 dev ovl0 metric 1024"
	want = slices.DeleteFunc(want, func(s string) bool { return s == "254 10.78.0.0/16 dev ovl0 metric 0" })
	requireSame(t, "routes after the takeover (the unwanted leftover removed)", want, ownRoutes(t, n.h))
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	requireSame(t, "routes after Close", nil, ownRoutes(t, n.h))
	// The addresses can't be told from someone else's: used, not owned,
	// so they stay (a TUN takes its addresses along when it goes).
	if got := n.snapshot(t); !slices.Contains(got, "addr ovl0 100.64.0.7/10") {
		t.Error("Close removed an address it didn't add")
	}
}

func TestReApplyAfterACrashIsLinear(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	start := time.Now()
	n.crash(t, "many")
	t.Logf("first Apply of %d routes (in a child process): %v", manyRoutesCount, time.Since(start))

	c := n.configurator(t)
	var err error
	var took time.Duration
	if ch := n.changes(t, func() {
		start := time.Now()
		err = c.Apply(context.Background(), manyRoutes(manyRoutesCount))
		took = time.Since(start)
	}); ch != 0 {
		t.Errorf("taking over %d identical routes made %d changes, want none", manyRoutesCount, ch)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("takeover Apply: %v", took)
	// One dump, then map lookups: well under a second. A dump per route
	// (quadratic) takes minutes at this size.
	if took > 20*time.Second {
		t.Errorf("takeover Apply of %d routes took %v", manyRoutesCount, took)
	}
	start = time.Now()
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	t.Logf("Close: %v", time.Since(start))
	requireSame(t, "routes after Close", nil, ownRoutes(t, n.h))
}

func TestReApplyRepairsOutsideChanges(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	before := n.snapshot(t)
	c := n.configurator(t)
	ctx := context.Background()
	if err := c.Apply(ctx, fullConfig()); err != nil {
		t.Fatal(err)
	}
	applied := n.snapshot(t)

	for _, outside := range [][]string{
		{"route", "del", "10.79.0.0/16"},
		{"-6", "route", "del", "fd79::/48"},
		{"addr", "del", "100.64.0.7/10", "dev", "ovl0"},
		{"addr", "del", "fd12:3456:789a::7/48", "dev", "ovl0"},
		{"link", "set", "ovl0", "mtu", "1500"},
	} {
		n.ip(t, outside...)
		if err := c.Apply(ctx, fullConfig()); err != nil {
			t.Fatalf("Apply after ip %v: %v", outside, err)
		}
		requireSame(t, fmt.Sprintf("namespace after ip %v and Apply", outside), applied, n.snapshot(t))
	}

	// The owner recreates the interface: everything that went with the old
	// one, gateway-only routes included, comes back on the new one.
	l, err := n.h.LinkByName("ovl0")
	if err != nil {
		t.Fatal(err)
	}
	if err := n.h.LinkDel(l); err != nil {
		t.Fatal(err)
	}
	n.dummy(t, "ovl0")
	if err := c.Apply(ctx, fullConfig()); err != nil {
		t.Fatal(err)
	}
	requireSame(t, "routes on the recreated interface", fullConfigRoutes, ownRoutes(t, n.h))
	// A new interface has a new MAC address, so a new link-local address.
	requireSame(t, "namespace on the recreated interface", withoutLinkLocal(applied), withoutLinkLocal(n.snapshot(t)))

	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	requireSame(t, "namespace after Close", before, n.snapshot(t))
}

// cancelAfter is a context that ends after a number of Err checks, to stop
// Apply at a known point halfway through.
type cancelAfter struct {
	context.Context
	left *atomic.Int32
}

func (c cancelAfter) Err() error {
	if c.left.Add(-1) < 0 {
		return context.Canceled
	}
	return nil
}

func TestCancelledApplyLeavesNothing(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	before := n.snapshot(t)
	c := n.configurator(t)
	left := &atomic.Int32{}
	left.Store(5) // the interface, then four routes
	var err error
	if ch := n.changes(t, func() { err = c.Apply(cancelAfter{context.Background(), left}, fullConfig()) }); ch == 0 {
		t.Error("Apply stopped before changing anything; the test wants it stopped halfway")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Apply with a cancelled context: %v, want context.Canceled", err)
	}
	requireSame(t, "namespace after the cancelled Apply", before, n.snapshot(t))
}

func TestMTUChangedSinceIsKept(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	c := n.configurator(t)
	if err := c.Apply(context.Background(), fullConfig()); err != nil {
		t.Fatal(err)
	}
	n.ip(t, "link", "set", "ovl0", "mtu", "1400")
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	l, err := n.h.LinkByName("ovl0")
	if err != nil {
		t.Fatal(err)
	}
	if l.Attrs().MTU != 1400 || l.Attrs().Flags&net.FlagUp != 0 {
		t.Errorf("ovl0 after Close: mtu %d, flags %v; want someone else's 1400 kept, and down", l.Attrs().MTU, l.Attrs().Flags)
	}
}

func TestSameRouteTwiceIsRejectedBeforeAnyChange(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	before := n.snapshot(t)
	c := n.configurator(t)
	cfg := fullConfig()
	// Metric 0 is 1024 for IPv6 in the kernel: the same route as fd78::/48.
	cfg.Routes = append(cfg.Routes, netcfg.Route{Dst: pfx("fd78::/48"), Gateway: addr("fd12:3456:789a::1"), Metric: 1024})
	var err error
	if ch := n.changes(t, func() { err = c.Apply(context.Background(), cfg) }); ch != 0 {
		t.Errorf("rejected Apply made %d changes", ch)
	}
	if err == nil {
		t.Fatal("Apply with the same route twice succeeded")
	}
	requireSame(t, "namespace", before, n.snapshot(t))
}

func TestOneConfiguratorPerOwnerAndNamespace(t *testing.T) {
	n := newTestNS(t)
	first := n.configurator(t)
	if _, err := netcfg.NewInNamespace(n.path, netcfg.OwnerOverlay); !errors.Is(err, netcfg.ErrBusy) {
		t.Fatalf("second overlay configurator: %v, want ErrBusy", err)
	}
	other := newTestNS(t)
	other.configurator(t) // another namespace is another place
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	n.configurator(t) // the place is free again
}

// Scoped routes are macOS's: Linux's sockets bypass the tunnel by their
// mark. Refused before anything changes.
func TestScopedRoutesAreRefused(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	c := n.configuratorFor(t, netcfg.OwnerRouteTable)
	err := c.Apply(context.Background(), netcfg.Config{Routes: []netcfg.Route{{Dst: pfx("10.60.0.53/32"), Interface: "ovl0", Scope: "ovl0"}}})
	if !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("a scoped route: %v, want ErrUnsupported", err)
	}
}

// A clear whose Close fails frees the owner's place all the same: later
// starts aren't refused with ErrBusy until the process restarts.
func TestAFailedClearFreesTheNamespace(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0") // the MTU the failing Close can't restore
	if err := netcfg.ClearFailingClose(n.path, netcfg.OwnerOverlay, "ovl0"); err == nil || !strings.Contains(err.Error(), "restore MTU of ovl0") {
		t.Fatalf("the failed Close: %v, want the MTU restore's error", err)
	}
	n.configurator(t) // the place is free
}

// A Close that fails at its first dump has removed nothing, and frees the
// owner's place all the same: a second Close returns nil, and the owner's
// next configurator takes over what was left (its protocol says whose
// it is) and removes it on its own Close.
func TestAFailedCloseLeavesItsRoutesToTheOwnersNext(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	c, kill, err := netcfg.NewInNamespaceToKill(n.path, netcfg.OwnerOverlay)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Apply(context.Background(), fullConfig()); err != nil {
		t.Fatal(err)
	}
	applied := n.snapshot(t)
	if err := kill(); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err == nil {
		t.Fatal("Close succeeded without netlink")
	}
	if err := c.Close(); err != nil {
		t.Errorf("the second Close: %v", err)
	}
	requireSame(t, "namespace after the failed Close", applied, n.snapshot(t))
	next, err := netcfg.NewInNamespace(n.path, netcfg.OwnerOverlay)
	if err != nil {
		t.Fatalf("the owner's next configurator: %v", err)
	}
	if err := next.Close(); err != nil {
		t.Fatal(err)
	}
	requireSame(t, "routes after the next configurator's Close", nil, ownRoutes(t, n.h))
}

func TestOwnersNeverTouchEachOther(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	before := n.snapshot(t)
	ctx := context.Background()
	// Created first, applies last: it must not take the route-table
	// owner's route, whatever the order.
	overlay := n.configurator(t)
	table := n.configuratorFor(t, netcfg.OwnerRouteTable)
	if err := overlay.Apply(ctx, netcfg.Config{
		Interfaces: []netcfg.Interface{{Name: "ovl0", Addrs: []netip.Prefix{pfx("100.64.0.7/10")}, Up: true}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := table.Apply(ctx, netcfg.Config{Routes: []netcfg.Route{{Dst: pfx("10.78.0.0/16"), Interface: "ovl0"}}}); err != nil {
		t.Fatal(err)
	}
	withRoute := netcfg.Config{
		Interfaces: []netcfg.Interface{{Name: "ovl0", Addrs: []netip.Prefix{pfx("100.64.0.7/10")}, Up: true}},
		Routes:     []netcfg.Route{{Dst: pfx("10.78.0.0/16"), Interface: "ovl0"}, {Dst: pfx("10.85.0.0/16"), Interface: "ovl0"}},
	}
	if err := overlay.Apply(ctx, withRoute); !errors.Is(err, netcfg.ErrConflict) {
		t.Errorf("overlay claiming the route-table owner's route: %v, want ErrConflict", err)
	}
	requireSame(t, "route-table routes", []string{"254 10.78.0.0/16 dev ovl0 metric 0"}, ownerRoutes(t, n.h, netcfg.OwnerRouteTable))
	requireSame(t, "overlay routes", nil, ownerRoutes(t, n.h, netcfg.OwnerOverlay))

	withRoute.Routes = withRoute.Routes[1:]
	if err := overlay.Apply(ctx, withRoute); err != nil {
		t.Fatal(err)
	}
	if err := table.Close(); err != nil {
		t.Fatal(err)
	}
	requireSame(t, "routes after the route-table owner closed", []string{"254 10.85.0.0/16 dev ovl0 metric 0"}, ownRoutes(t, n.h))
	if err := overlay.Close(); err != nil {
		t.Fatal(err)
	}
	requireSame(t, "namespace after both closed", before, n.snapshot(t))
}

func TestOwnersCrashAndRestartIndependently(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	n.crashAs(t, netcfg.OwnerOverlay, "full")
	n.crashAs(t, netcfg.OwnerRouteTable, "table")
	requireSame(t, "route-table routes left by its crash", tableConfigRoutes, ownerRoutes(t, n.h, netcfg.OwnerRouteTable))

	// The overlay restarts with another config: its leftovers converge,
	// the route-table owner's stay as they are.
	ctx := context.Background()
	overlay := n.configurator(t)
	if err := overlay.Apply(ctx, updatedConfig()); err != nil {
		t.Fatal(err)
	}
	requireSame(t, "overlay routes", updatedConfigRoutes, ownerRoutes(t, n.h, netcfg.OwnerOverlay))
	requireSame(t, "route-table routes", tableConfigRoutes, ownerRoutes(t, n.h, netcfg.OwnerRouteTable))
	if err := overlay.Close(); err != nil {
		t.Fatal(err)
	}
	requireSame(t, "routes after the overlay closed", tableConfigRoutes, ownRoutes(t, n.h))

	table := n.configuratorFor(t, netcfg.OwnerRouteTable)
	if err := table.Apply(ctx, tableConfig()); err != nil {
		t.Fatal(err)
	}
	if err := table.Close(); err != nil {
		t.Fatal(err)
	}
	requireSame(t, "routes after both closed", nil, ownRoutes(t, n.h))
}

func TestCloseAfterTheInterfaceIsGone(t *testing.T) {
	n := newTestNS(t)
	l := n.dummy(t, "ovl0")
	c := n.configurator(t)
	if err := c.Apply(context.Background(), fullConfig()); err != nil {
		t.Fatal(err)
	}
	if err := n.h.LinkDel(l); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close after the interface was deleted: %v", err)
	}
}

func TestDefaultRoute(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "eth9")
	n.dummy(t, "ovl0")
	n.ip(t, "link", "set", "eth9", "up")
	n.ip(t, "addr", "add", "192.0.2.10/24", "dev", "eth9")
	n.ip(t, "route", "add", "default", "via", "192.0.2.1", "metric", "100")
	n.ip(t, "route", "add", "default", "via", "192.0.2.2", "metric", "50")
	// A better default route on a link without carrier is not usable.
	n.ip(t, "link", "add", "veth9", "type", "veth", "peer", "name", "veth9p")
	n.ip(t, "link", "set", "veth9", "up")
	n.ip(t, "addr", "add", "198.51.100.10/24", "dev", "veth9")
	n.ip(t, "addr", "add", "2001:db8:1::10/64", "dev", "veth9", "nodad")
	n.ip(t, "link", "set", "veth9p", "up")
	n.ip(t, "route", "add", "default", "via", "198.51.100.1", "metric", "10")
	n.ip(t, "-6", "route", "add", "default", "via", "2001:db8:1::1", "dev", "veth9", "metric", "10")
	n.ip(t, "link", "set", "veth9p", "down")
	n.awaitLinkDown(t, "veth9", 2)

	c := n.configurator(t)
	ctx := context.Background()
	if _, err := c.DefaultRoute(ctx, netcfg.IPv6); !errors.Is(err, netcfg.ErrNoDefaultRoute) {
		t.Errorf("IPv6 default route without carrier: %v, want ErrNoDefaultRoute", err)
	}
	// Our own default route, even a better one, is not the physical gateway.
	cfg := netcfg.Config{
		Interfaces: []netcfg.Interface{{Name: "ovl0", Addrs: []netip.Prefix{pfx("100.64.0.7/10"), pfx("fd12:3456:789a::7/48")}, Up: true}},
		Routes: []netcfg.Route{
			{Dst: pfx("0.0.0.0/0"), Interface: "ovl0", Metric: 1},
			{Dst: pfx("::/0"), Interface: "ovl0", Metric: 1},
		},
	}
	if err := c.Apply(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	got, err := c.DefaultRoute(ctx, netcfg.IPv4)
	if err != nil {
		t.Fatal(err)
	}
	want := netcfg.Route{Dst: pfx("0.0.0.0/0"), Gateway: addr("192.0.2.2"), Interface: "eth9", Metric: 50}
	if got != want {
		t.Errorf("IPv4 default route: %v, want %v", got, want)
	}
	if _, err := c.DefaultRoute(ctx, netcfg.IPv6); !errors.Is(err, netcfg.ErrNoDefaultRoute) {
		t.Errorf("IPv6 default route with only ours: %v, want ErrNoDefaultRoute", err)
	}
	n.ip(t, "addr", "add", "2001:db8::10/64", "dev", "eth9", "nodad")
	n.ip(t, "-6", "route", "add", "default", "via", "2001:db8::1", "dev", "eth9")
	got, err = c.DefaultRoute(ctx, netcfg.IPv6)
	if err != nil {
		t.Fatal(err)
	}
	want = netcfg.Route{Dst: pfx("::/0"), Gateway: addr("2001:db8::1"), Interface: "eth9", Metric: 1024}
	if got != want {
		t.Errorf("IPv6 default route: %v, want %v", got, want)
	}
}

// Another VPN's default route is the way out only where there is no other, and its
// other routes never are.
func TestPhysicalRoute(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "eth9")
	n.ip(t, "link", "set", "eth9", "up")
	n.ip(t, "addr", "add", "192.0.2.10/24", "dev", "eth9")
	n.ip(t, "route", "add", "default", "via", "192.0.2.1", "metric", "100")
	n.ip(t, "link", "add", "vpn9", "type", "wireguard")
	n.ip(t, "link", "set", "vpn9", "up")
	n.ip(t, "route", "add", "default", "dev", "vpn9", "metric", "50")
	n.ip(t, "route", "add", "0.0.0.0/1", "dev", "vpn9")
	n.ip(t, "-6", "route", "add", "default", "dev", "vpn9")
	n.dummy(t, "eth8")
	n.ip(t, "link", "set", "eth8", "up")
	n.ip(t, "addr", "add", "198.51.100.10/24", "dev", "eth8")
	n.ip(t, "route", "add", "203.0.113.0/24", "via", "198.51.100.1")
	runtime.LockOSThread() // for good: the thread stays in the namespace, and ends with the test
	if err := netns.Set(n.ns); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"eth9", "vpn9"} {
		got, index, err := netcfg.PhysicalDefault(netcfg.IPv4)
		if err != nil || got.Interface != want {
			t.Fatalf("%v, %v, want %s", got, err, want)
		}
		if ifc, err := net.InterfaceByIndex(index); err != nil || ifc.Name != want {
			t.Errorf("index %d is %v, %v, want %s", index, ifc, err, want)
		}
		if want == "eth9" {
			if got, _, err := netcfg.PhysicalRoute(addr("9.9.9.9")); err != nil || got.Interface != want {
				t.Errorf("beside split defaults: %v, %v", got, err)
			}
			if got, _, err := netcfg.PhysicalRoute(addr("2001:db8::9")); !errors.Is(err, netcfg.ErrNoDefaultRoute) {
				t.Errorf("no IPv6 but a VPN's: %v, %v", got, err)
			}
			n.ip(t, "route", "del", "default", "via", "192.0.2.1")
		}
		for _, to := range []string{"198.51.100.7", "203.0.113.7"} {
			if got, _, err := netcfg.PhysicalRoute(addr(to)); err != nil || got.Interface != "eth8" {
				t.Errorf("%s by %v, %v, want eth8", to, got, err)
			}
		}
	}
	n.ip(t, "route", "del", "default", "dev", "vpn9")
	if got, _, err := netcfg.PhysicalRoute(addr("9.9.9.9")); !errors.Is(err, netcfg.ErrNoDefaultRoute) {
		t.Errorf("offline, by another VPN's split defaults: %v, %v", got, err)
	}
}

// Below 1280 the kernel turns IPv6 off on an interface and drops its IPv6
// addresses; a config that lowers the MTU and drops the IPv6 address
// applies, and raising it again brings the address back.
func TestIPv6GoesAndComesBackWithTheMTU(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	c := n.configurator(t)
	v4, v6 := netip.MustParsePrefix("100.64.0.7/10"), netip.MustParsePrefix("fd12:3456:789a::7/48")
	both := netcfg.Config{Interfaces: []netcfg.Interface{{Name: "ovl0", Addrs: []netip.Prefix{v4, v6}, MTU: 1328, Up: true}}}
	v4only := netcfg.Config{Interfaces: []netcfg.Interface{{Name: "ovl0", Addrs: []netip.Prefix{v4}, MTU: 876, Up: true}}}
	has := func(p netip.Prefix) bool { return slices.Contains(n.snapshot(t), "addr ovl0 "+p.String()) }
	for i, step := range []struct {
		cfg    netcfg.Config
		withV6 bool
	}{{both, true}, {v4only, false}, {both, true}, {v4only, false}} {
		if err := c.Apply(context.Background(), step.cfg); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if !has(v4) || has(v6) != step.withV6 {
			t.Fatalf("step %d: addresses %v", i, n.snapshot(t))
		}
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
}

// An interface the config names by an altname keeps what Apply set: the
// change is recorded under the config's name, so the same Apply never
// takes it for an interface that left the config. Once it leaves the
// config, and on Close, its MTU and state come back.
func TestAnAltnameKeepsItsChanges(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	n.ip(t, "link", "property", "add", "dev", "ovl0", "altname", "overlay-alt")
	c := n.configurator(t)
	cfg := netcfg.Config{Interfaces: []netcfg.Interface{{Name: "overlay-alt", MTU: 1380, Up: true}}}
	for range 2 {
		if err := c.Apply(context.Background(), cfg); err != nil {
			t.Fatal(err)
		}
		l, err := n.h.LinkByName("ovl0")
		if err != nil {
			t.Fatal(err)
		}
		if l.Attrs().MTU != 1380 || l.Attrs().Flags&net.FlagUp == 0 {
			t.Fatalf("ovl0 after Apply: mtu %d, flags %v; want 1380, up", l.Attrs().MTU, l.Attrs().Flags)
		}
	}
	restored := func(when string) {
		t.Helper()
		l, err := n.h.LinkByName("ovl0")
		if err != nil {
			t.Fatal(err)
		}
		if l.Attrs().MTU != 1500 || l.Attrs().Flags&net.FlagUp != 0 {
			t.Fatalf("ovl0 after %s: mtu %d, flags %v; want 1500, down", when, l.Attrs().MTU, l.Attrs().Flags)
		}
	}
	if err := c.Apply(context.Background(), netcfg.Config{}); err != nil {
		t.Fatal(err)
	}
	restored("leaving the config")
	if err := c.Apply(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	restored("Close")
}

// An interface the config goes on wanting under another of its names
// (kernel name or altname) keeps what the earlier Apply set, and gets its
// MTU and state back on Close.
func TestAnInterfaceKeepsItsChangesUnderAnotherName(t *testing.T) {
	for _, names := range [][2]string{{"overlay-alt", "ovl0"}, {"ovl0", "overlay-alt"}, {"overlay-alt", "overlay-alt2"}} {
		t.Run(names[0]+"_to_"+names[1], func(t *testing.T) {
			n := newTestNS(t)
			n.dummy(t, "ovl0")
			n.ip(t, "link", "property", "add", "dev", "ovl0", "altname", "overlay-alt")
			n.ip(t, "link", "property", "add", "dev", "ovl0", "altname", "overlay-alt2")
			c := n.configurator(t)
			for _, name := range names {
				if err := c.Apply(context.Background(), netcfg.Config{Interfaces: []netcfg.Interface{{Name: name, MTU: 1380, Up: true}}}); err != nil {
					t.Fatal(err)
				}
				n.wantLink(t, "ovl0", 1380, true, "Apply "+name)
			}
			if err := c.Close(); err != nil {
				t.Fatal(err)
			}
			n.wantLink(t, "ovl0", 1500, false, "Close")
		})
	}
}

// An interface renamed between Applies that the next Apply finds again
// through the altname the config names is restored under its new name.
func TestARenamedInterfaceFoundAgainIsRestored(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	n.ip(t, "link", "property", "add", "dev", "ovl0", "altname", "overlay-alt")
	c := n.configurator(t)
	cfg := netcfg.Config{Interfaces: []netcfg.Interface{{Name: "overlay-alt", MTU: 1380, Up: true}}}
	if err := c.Apply(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	n.ip(t, "link", "set", "dev", "ovl0", "down")
	n.ip(t, "link", "set", "dev", "ovl0", "name", "ovl1")
	if err := c.Apply(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	n.wantLink(t, "ovl1", 1380, true, "the second Apply")
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	n.wantLink(t, "ovl1", 1500, false, "Close")
}

// Close leaves an interface renamed since the Apply that changed it (and
// not found again by a later one) with the MTU that Apply set.
func TestARenamedInterfaceIsLeftAlone(t *testing.T) {
	n := newTestNS(t)
	n.dummy(t, "ovl0")
	c := n.configurator(t)
	if err := c.Apply(context.Background(), netcfg.Config{Interfaces: []netcfg.Interface{{Name: "ovl0", MTU: 1380}}}); err != nil {
		t.Fatal(err)
	}
	n.ip(t, "link", "set", "dev", "ovl0", "name", "ovl1")
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	l, err := n.h.LinkByName("ovl1")
	if err != nil {
		t.Fatal(err)
	}
	if l.Attrs().MTU != 1380 {
		t.Fatalf("ovl1 after Close: mtu %d; want 1380, left alone", l.Attrs().MTU)
	}
}

func (n *testNS) wantLink(t *testing.T, name string, mtu int, up bool, when string) {
	t.Helper()
	l, err := n.h.LinkByName(name)
	if err != nil {
		t.Fatal(err)
	}
	if l.Attrs().MTU != mtu || (l.Attrs().Flags&net.FlagUp != 0) != up {
		t.Fatalf("%s after %s: mtu %d, flags %v; want mtu %d, up %v", name, when, l.Attrs().MTU, l.Attrs().Flags, mtu, up)
	}
}

// A new interface that takes the index of a deleted one the configurator
// changed is not taken for it: Close leaves what the new one had before
// any Apply, and restores to that what an Apply changes on it.
func TestANewInterfaceAtAReusedIndexIsNotTheOldOne(t *testing.T) {
	for _, tc := range []struct {
		name string
		mtu  int
		up   bool
	}{{"already_as_wanted", 1380, true}, {"changed_by_the_apply", 9000, false}} {
		t.Run(tc.name, func(t *testing.T) {
			n := newTestNS(t)
			index := n.dummy(t, "ovl0").Attrs().Index
			c := n.configurator(t)
			if err := c.Apply(context.Background(), netcfg.Config{Interfaces: []netcfg.Interface{{Name: "ovl0", MTU: 1380, Up: true}}}); err != nil {
				t.Fatal(err)
			}
			n.ip(t, "link", "del", "dev", "ovl0")
			n.ip(t, "link", "add", "name", "ovl1", "index", strconv.Itoa(index), "mtu", strconv.Itoa(tc.mtu), "type", "dummy")
			if tc.up {
				n.ip(t, "link", "set", "dev", "ovl1", "up")
			}
			if err := c.Apply(context.Background(), netcfg.Config{Interfaces: []netcfg.Interface{{Name: "ovl1", MTU: 1380, Up: true}}}); err != nil {
				t.Fatal(err)
			}
			n.wantLink(t, "ovl1", 1380, true, "Apply")
			if err := c.Close(); err != nil {
				t.Fatal(err)
			}
			n.wantLink(t, "ovl1", tc.mtu, tc.up, "Close")
		})
	}
}

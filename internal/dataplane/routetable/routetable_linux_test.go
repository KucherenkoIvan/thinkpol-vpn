//go:build linux && !android

package routetable_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
)

// device is a network namespace set up like a device: a "physical" eth0
// with default routes for both families and a TUN-like thinkpol0 with the
// overlay's addresses. eth0 is a veth to a gateway namespace (192.0.2.1,
// 2001:db8:1::1), which answers pings to the sites on its lo
// (gatewaySites).
type device struct{ name, gw string }

// gatewaySites are addresses the gateway answers for: foreign, direct by
// the tests' rules (a private range is "local"), and the IPv4 the IPv6
// guard leaves alone.
var gatewaySites = []string{"2001:4860::1/128", "fd99::1/128", "8.8.8.8/32"}

func newDevice(t *testing.T) *device {
	t.Helper()
	if os.Getenv("THINKPOL_LAB") == "" {
		t.Skip("needs the lab")
	}
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	d := &device{name: "rt-" + hex.EncodeToString(b), gw: "rtgw-" + hex.EncodeToString(b)}
	for _, ns := range []string{d.name, d.gw} {
		if out, err := exec.Command("ip", "netns", "add", ns).CombinedOutput(); err != nil {
			t.Fatalf("ip netns add: %v: %s", err, out)
		}
		t.Cleanup(func() { _, _ = exec.Command("ip", "netns", "del", ns).CombinedOutput() })
	}
	gw := [][]string{
		{"link", "set", "lo", "up"},
		{"link", "set", "gw0", "up"},
		{"addr", "add", "192.0.2.1/24", "dev", "gw0"},
		{"addr", "add", "2001:db8:1::1/64", "dev", "gw0", "nodad"},
	}
	for _, a := range gatewaySites {
		gw = append(gw, []string{"addr", "add", a, "dev", "lo"})
	}
	for _, args := range [][]string{
		{"link", "add", "eth0", "type", "veth", "peer", "name", "gw0", "netns", d.gw},
		{"link", "add", "thinkpol0", "type", "dummy"},
		{"link", "set", "lo", "up"},
		{"link", "set", "eth0", "up"},
		{"link", "set", "thinkpol0", "up"},
		{"addr", "add", "192.0.2.2/24", "dev", "eth0"},
		{"addr", "add", "2001:db8:1::2/64", "dev", "eth0", "nodad"},
		{"addr", "add", "100.64.0.2/10", "dev", "thinkpol0"},
		{"addr", "add", "fd12:3456:789a::2/48", "dev", "thinkpol0", "nodad"},
		{"route", "add", "default", "via", "192.0.2.1"},
		{"-6", "route", "add", "default", "via", "2001:db8:1::1"},
	} {
		d.ip(t, args...)
	}
	for _, args := range gw {
		if out, err := exec.Command("ip", append([]string{"-n", d.gw}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("ip -n %s %s: %v: %s", d.gw, strings.Join(args, " "), err, out)
		}
	}
	return d
}

func (d *device) ip(t *testing.T, args ...string) string {
	t.Helper()
	out, err := d.tryIP(args...)
	if err != nil {
		t.Fatalf("ip %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return out
}

func (d *device) tryIP(args ...string) (string, error) {
	out, err := exec.Command("ip", append([]string{"-n", d.name}, args...)...).CombinedOutput()
	return string(out), err
}

// enforcer enforces in the device's namespace with the IPv6 leak guard,
// as on a device.
func (d *device) enforcer(t *testing.T) *routetable.Enforcer {
	t.Helper()
	c, err := netcfg.NewInNamespace("/run/netns/"+d.name, netcfg.OwnerRouteTable)
	if err != nil {
		t.Fatal(err)
	}
	g, err := firewall.NewIPv6GuardInNamespace("/run/netns/" + d.name)
	if err != nil {
		t.Fatal(err)
	}
	e := routetable.OpenWithGuard(c, g, nil)
	t.Cleanup(func() { _ = e.Close() })
	return e
}

// ping says whether one ping from the device, with ping's own arguments
// (-I eth0: a socket bound to it; -m 29808: a link's mark), is answered.
func (d *device) ping(t *testing.T, dst string, args ...string) bool {
	t.Helper()
	cmd := append([]string{"netns", "exec", d.name, "ping", "-c", "1", "-W", "2"}, args...)
	return exec.Command("ip", append(cmd, dst)...).Run() == nil
}

func (d *device) nftTables(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("ip", "netns", "exec", d.name, "nft", "list", "tables").CombinedOutput()
	if err != nil {
		t.Fatalf("nft list tables: %v: %s", err, out)
	}
	return string(out)
}

// route says where the kernel sends a packet: "tunnel", "via <gateway>",
// "unreachable", or what ip printed.
func (d *device) route(t *testing.T, dst string, mark bool) string {
	t.Helper()
	args := []string{"route", "get", dst}
	if strings.Contains(dst, ":") {
		args = append([]string{"-6"}, args...)
	}
	if mark {
		args = append(args, "mark", "0x7470")
	}
	out, err := d.tryIP(args...)
	switch {
	case err != nil && (strings.Contains(out, "unreachable") || strings.Contains(out, "No route to host")):
		return "unreachable"
	case err != nil:
		t.Fatalf("ip %s: %v: %s", strings.Join(args, " "), err, out)
	}
	f := strings.Fields(out)
	for i := range f[:max(len(f)-1, 0)] {
		if f[i] == "via" {
			return "via " + f[i+1]
		}
	}
	switch {
	case strings.Contains(out, "dev thinkpol0"):
		return "tunnel"
	case strings.Contains(out, "dev eth0"):
		return "on-link"
	}
	return out
}

func (d *device) expect(t *testing.T, cases map[string]string) {
	t.Helper()
	for dst, want := range cases {
		mark := strings.HasSuffix(dst, " marked")
		if got := d.route(t, strings.TrimSuffix(dst, " marked"), mark); got != want {
			t.Errorf("%s: %s, want %s\nrules:\n%smain:\n%s", dst, got, want, d.ip(t, "rule"), d.ip(t, "route"))
		}
	}
}

// state is what route-table enforcement can leave: its table, every rule
// and the guard's nftables table.
func (d *device) state(t *testing.T) string {
	t.Helper()
	return d.nftTables(t) + d.ip(t, "rule") + d.ip(t, "-6", "rule") + d.ip(t, "route", "show", "table", "all", "proto", "86") +
		d.ip(t, "-6", "route", "show", "table", "all", "proto", "86")
}

func local() *lists.Set { return lists.Local() }

func TestEnforcesInANamespace(t *testing.T) {
	t.Parallel()
	d := newDevice(t)
	before := d.state(t)
	e := d.enforcer(t)
	ctx := context.Background()
	var b lists.Builder
	b.AddSet(local())
	_ = b.AddPrefix(netip.MustParsePrefix("198.51.100.0/24"))
	_ = b.AddPrefix(netip.MustParsePrefix("2001:db8:5::/48"))
	var ob lists.Builder
	_ = ob.AddPrefix(netip.MustParsePrefix("100.64.0.0/10"))
	_ = ob.AddPrefix(netip.MustParsePrefix("fd12:3456:789a::/48"))
	overlay, _ := ob.Build()
	direct, _ := b.Build()
	direct = direct.Minus(overlay) // the overlay is decided before any rule
	want := routetable.Want{
		TUN:     "thinkpol0",
		Overlay: []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fd12:3456:789a::/48")},
		Direct:  direct,
		Bypass:  []netip.Addr{netip.MustParseAddr("203.0.113.7"), netip.MustParseAddr("2001:db8:7::7")},
		IPv6:    true,
	}
	if err := e.Enforce(ctx, want); err != nil {
		t.Fatal(err)
	}
	d.expect(t, map[string]string{
		"198.51.100.9":        "via 192.0.2.1",     // direct
		"8.8.8.8":             "tunnel",            // everything else
		"8.8.8.8 marked":      "via 192.0.2.1",     // a link's socket
		"203.0.113.7":         "via 192.0.2.1",     // an endpoint, even unmarked
		"100.64.0.9":          "tunnel",            // the overlay, by its own route
		"192.0.2.77":          "tunnel",            // a public network: never trusted on-link
		"2001:4860::8888":     "tunnel",            // IPv6 too
		"2001:db8:5::1":       "via 2001:db8:1::1", // direct IPv6
		"2001:db8:7::7":       "via 2001:db8:1::1", // an IPv6 endpoint
		"fd12:3456:789a::9":   "tunnel",            // the overlay's IPv6
		"2001:4860::1 marked": "via 2001:db8:1::1", // a marked IPv6 socket
	})

	// The gateway moves (DHCP, roaming): direct traffic follows without
	// a change here; the watcher re-applies, finding nothing to do.
	table := d.state(t)
	d.ip(t, "route", "replace", "default", "via", "192.0.2.3", "dev", "eth0") // as DHCP clients add it
	d.ip(t, "-6", "route", "replace", "default", "via", "2001:db8:1::3")
	if out := d.ip(t, "route", "show", "default"); !strings.Contains(out, "dev eth0") {
		t.Errorf("the new default route resolved its gateway into the tunnel: %s", out)
	}
	d.expect(t, map[string]string{
		"198.51.100.9":   "via 192.0.2.3",
		"8.8.8.8":        "tunnel",
		"8.8.8.8 marked": "via 192.0.2.3",
		"2001:db8:5::1":  "via 2001:db8:1::3",
	})
	await(t, e.Changed(), "a re-Apply after the gateway changed", func() bool { return e.Status().Reapplies > 0 })
	if got := d.state(t); got != table {
		t.Errorf("the gateway change changed the table:\n%s\nwant\n%s", got, table)
	}

	// Someone deletes our rule and a route: put back without an Enforce.
	d.ip(t, "rule", "del", "priority", "5301")
	d.ip(t, "route", "del", "throw", "198.51.100.0/24", "table", "29808")
	await(t, e.Changed(), "the rule and route put back", func() bool { return d.state(t) == table })

	// TunnelVision (CVE-2024-3661): a DHCP server's classless routes, or
	// another VPN's split defaults, in the main table don't beat the
	// tunnel; neither does an "on-link" subnet from a huge netmask.
	d.ip(t, "route", "add", "0.0.0.0/1", "via", "192.0.2.1")
	d.ip(t, "route", "add", "128.0.0.0/1", "via", "192.0.2.1")
	reapplies := e.Status().Reapplies
	d.ip(t, "addr", "add", "8.8.4.4/8", "dev", "eth0")
	await(t, e.Changed(), "a re-Apply after the new address", func() bool { return e.Status().Reapplies > reapplies })
	d.expect(t, map[string]string{"8.8.8.8": "tunnel", "100.64.0.9": "tunnel", "192.0.2.77": "tunnel", "198.51.100.9": "via 192.0.2.1"})
	d.ip(t, "addr", "del", "8.8.4.4/8", "dev", "eth0")
	d.ip(t, "route", "del", "0.0.0.0/1")
	d.ip(t, "route", "del", "128.0.0.0/1")

	// The TUN goes down: its routes go with it, silently for IPv4, and
	// the unreachable defaults keep everything in; the route table says
	// it isn't enforced until the TUN is up and its default is back.
	// IPv4's unreachable default comes with the re-apply the link event
	// starts (a debounce later): until then IPv4 finds no route in the
	// table and falls through to main.
	d.ip(t, "link", "set", "thinkpol0", "down")
	await(t, e.Changed(), "the status saying the TUN is down", func() bool { st := e.Status(); return !st.Enforced && st.Error == dataplane.RouteTableTUNDown })
	d.expect(t, map[string]string{"8.8.8.8": "unreachable", "2001:4860::8888": "unreachable", "100.64.0.9": "unreachable", "198.51.100.9": "via 192.0.2.3"})
	d.ip(t, "link", "set", "thinkpol0", "up")
	await(t, e.Changed(), "enforcement back after the TUN came up", func() bool { return e.Status().Enforced })
	d.expect(t, map[string]string{"8.8.8.8": "tunnel", "2001:4860::8888": "tunnel"})

	// The overlay stops carrying IPv6: IPv6 is unreachable, not leaked,
	// but direct IPv6 and endpoints still go out.
	want.IPv6 = false
	if err := e.Enforce(ctx, want); err != nil {
		t.Fatal(err)
	}
	// A specific IPv6 route in main (a router advertisement's route
	// information) doesn't beat it either.
	d.ip(t, "-6", "route", "add", "2000::/3", "via", "2001:db8:1::1")
	d.expect(t, map[string]string{
		"2001:4860::8888":   "unreachable",
		"fd12:3456:789a::9": "unreachable",       // the TUN lost its IPv6 address going down: no route of its own
		"2001:db8:5::1":     "via 2001:db8:1::1", // direct, by main's routes, the injected one included
		"2001:db8:7::7":     "via 2001:db8:1::1",
		"8.8.8.8":           "tunnel",
	})
	d.ip(t, "-6", "route", "del", "2000::/3")
	// IPv6 going off on the TUN itself (an MTU below 1280) takes its
	// route along: still unreachable.
	want.IPv6 = true
	if err := e.Enforce(ctx, want); err != nil {
		t.Fatal(err)
	}
	d.ip(t, "link", "set", "thinkpol0", "mtu", "1200")
	d.expect(t, map[string]string{"2001:4860::8888": "unreachable"})

	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if got := d.state(t); got != before {
		t.Errorf("after Close:\n%s\nwant\n%s", got, before)
	}
	d.expect(t, map[string]string{"8.8.8.8": "via 192.0.2.3"})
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

// taken waits until e has re-applied after every change so far: it makes one
// more, a private subnet on eth0, and waits for that one's rule.
func (d *device) taken(t *testing.T, e *routetable.Enforcer) {
	t.Helper()
	d.ip(t, "addr", "add", "192.168.77.2/24", "dev", "eth0")
	await(t, e.Changed(), "a re-Apply after the changes", func() bool { return strings.Contains(d.ip(t, "rule"), "192.168.77.0/24") })
}

// countrySized is a direct set the size of RU's (TP-016: 12,895 IPv4 and
// 10,088 IPv6 prefixes), none of them mergeable.
func countrySized(t testing.TB) *lists.Set {
	t.Helper()
	var b lists.Builder
	for i := range 12895 {
		n := uint32(0x05000000) + uint32(i)*512 // every other /24 from 5.0.0.0
		_ = b.AddPrefix(netip.PrefixFrom(netip.AddrFrom4([4]byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), 0}), 24))
	}
	for i := range 10088 {
		n := uint32(0x2a000000) + uint32(i)*2 // every other /32 from 2a00::
		_ = b.AddPrefix(netip.PrefixFrom(netip.AddrFrom16([16]byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}), 32))
	}
	b.AddSet(local())
	s, st := b.Build()
	if st.Prefixes4+st.Prefixes6 < 22983 {
		t.Fatalf("the set has %d prefixes", st.Prefixes4+st.Prefixes6)
	}
	return s
}

// Not parallel, like TestTheGuardComesBackOnItsOwn: its time bounds
// hold for this test alone on the CPU.
func TestCountrySizedTable(t *testing.T) {
	d := newDevice(t)
	before := d.state(t)
	e := d.enforcer(t)
	ctx := context.Background()
	ru := routetable.Want{TUN: "thinkpol0", Direct: countrySized(t), IPv6: true,
		Bypass: []netip.Addr{netip.MustParseAddr("203.0.113.7")}}
	timed := func(what string, f func() error) time.Duration {
		t.Helper()
		start := time.Now()
		if err := f(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		took := time.Since(start)
		t.Logf("%s: %v", what, took.Round(time.Millisecond))
		// Generous: a laptop does this in about a second; the bound only
		// catches something quadratic.
		if took > 20*time.Second {
			t.Errorf("%s took %v", what, took)
		}
		return took
	}
	timed("connect, all but domestic (first Apply)", func() error { return e.Enforce(ctx, ru) })
	t.Logf("routes in the table: %d", e.Status().Routes)
	d.expect(t, map[string]string{"5.0.2.9": "via 192.0.2.1", "5.0.1.9": "tunnel", "2a00:2::1": "via 2001:db8:1::1", "2a00:1::1": "tunnel"})

	// A map that moves an endpoint: one route changes, the rest is a dump
	// and a diff.
	moved := ru
	moved.Bypass = []netip.Addr{netip.MustParseAddr("203.0.113.8")}
	timed("re-Apply with one endpoint moved", func() error { return e.Enforce(ctx, moved) })

	// A gateway change: nothing to do but the watcher's no-op re-Apply.
	reapplies := e.Status().Reapplies
	d.ip(t, "route", "replace", "default", "via", "192.0.2.3")
	await(t, e.Changed(), "the re-Apply after the gateway change", func() bool { return e.Status().Reapplies > reapplies })
	d.expect(t, map[string]string{"5.0.2.9": "via 192.0.2.3", "5.0.1.9": "tunnel"})

	everything := moved
	everything.Direct = local()
	timed("switch to everything (removes the country)", func() error { return e.Enforce(ctx, everything) })
	d.expect(t, map[string]string{"5.0.2.9": "tunnel"})
	timed("switch back to all but domestic", func() error { return e.Enforce(ctx, moved) })
	timed("disconnect (Close)", e.Close)
	if got := d.state(t); got != before {
		t.Errorf("after Close:\n%s\nwant\n%s", got, before)
	}
}

// What a hostile local network can plant takes nothing around the tunnel:
// a public subnet made on-link by a DHCP address or a router
// advertisement (TunnelCrack's LocalNet), and routes into the overlay's
// range (a classless route, an address inside it, an advertised prefix
// inside the overlay's /48: TunnelVision on the overlay).
func TestHostileLocalNetworkRoutes(t *testing.T) {
	t.Parallel()
	d := newDevice(t)
	e := d.enforcer(t)
	overlay := []netip.Prefix{netip.MustParsePrefix("100.64.0.0/16"), netip.MustParsePrefix("fd12:3456:789a::/48")}
	var ob lists.Builder
	for _, p := range overlay {
		_ = ob.AddPrefix(p)
	}
	ov, _ := ob.Build()
	want := routetable.Want{TUN: "thinkpol0", Overlay: overlay, Direct: local().Minus(ov), IPv6: true}
	d.ip(t, "addr", "add", "10.9.0.2/24", "dev", "eth0") // a private network: trusted on-link
	if err := e.Enforce(context.Background(), want); err != nil {
		t.Fatal(err)
	}
	d.ip(t, "addr", "add", "198.51.100.50/24", "dev", "eth0")
	d.ip(t, "-6", "route", "add", "2001:db8:ab::/64", "dev", "eth0", "proto", "kernel")
	d.ip(t, "route", "add", "100.64.0.0/24", "via", "192.0.2.1")
	d.ip(t, "addr", "add", "100.64.5.5/16", "dev", "eth0")
	d.ip(t, "-6", "route", "add", "fd12:3456:789a:1::/64", "dev", "eth0", "proto", "kernel")
	d.taken(t, e)
	// A DHCP client on that public subnet adds its default route: the
	// gateway resolves on the physical interface, not into the tunnel,
	// and links follow it.
	d.ip(t, "route", "replace", "default", "via", "198.51.100.1", "dev", "eth0")
	if out := d.ip(t, "route", "show", "default"); !strings.Contains(out, "via 198.51.100.1 dev eth0") {
		t.Errorf("the default route on a public subnet: %s", out)
	}
	d.expect(t, map[string]string{
		"198.51.100.9":        "tunnel",  // on-link by a DHCP address
		"2001:db8:ab::9":      "tunnel",  // on-link by an advertisement
		"100.64.0.9":          "tunnel",  // a classless route into the overlay
		"100.64.7.7":          "tunnel",  // an address inside the overlay
		"fd12:3456:789a:1::9": "tunnel",  // an advertised prefix inside the overlay
		"10.9.0.7":            "on-link", // the private network still works
		"8.8.8.8":             "tunnel",
		"8.8.8.8 marked":      "via 198.51.100.1",
	})
	// Without IPv6 in the TUN, the overlay's IPv6 is unreachable, not
	// sent to the advertised on-link prefix inside it.
	want.IPv6 = false
	if err := e.Enforce(context.Background(), want); err != nil {
		t.Fatal(err)
	}
	d.expect(t, map[string]string{"fd12:3456:789a:1::9": "unreachable", "2001:db8:ab::9": "unreachable"})
}

// What the review of TP-057 asked for: gateways resolve on the physical
// side wherever they are (inside the overlay's range, on an interface
// created after Enforce), on-link doesn't override what the rules tunnel;
// and what routing can't confine, sockets bound to an interface, the
// IPv6 leak guard does (TP-021).
func TestGatewaysOnLinksAndBoundSockets(t *testing.T) {
	t.Parallel()
	d := newDevice(t)
	e := d.enforcer(t)
	overlay := []netip.Prefix{netip.MustParsePrefix("100.64.0.0/16"), netip.MustParsePrefix("fd12:3456:789a::/48")}
	var ob, tb lists.Builder
	for _, p := range overlay {
		_ = ob.AddPrefix(p)
	}
	_ = tb.AddPrefix(netip.MustParsePrefix("10.20.0.0/16")) // cidr:10.20.0.0/16 -> chain:x
	ov, _ := ob.Build()
	tunneled, _ := tb.Build()
	want := routetable.Want{TUN: "thinkpol0", Overlay: overlay, Direct: local().Minus(ov).Minus(tunneled), IPv6: true}
	if err := e.Enforce(context.Background(), want); err != nil {
		t.Fatal(err)
	}
	if st := e.Status(); !st.Enforced {
		t.Fatalf("status %+v", st)
	}

	// An access network inside the overlay's range (a CGNAT ISP):
	// its gateway resolves on eth0, and links leave through it.
	d.ip(t, "addr", "add", "100.64.20.5/24", "dev", "eth0")
	d.ip(t, "route", "replace", "default", "via", "100.64.20.1", "dev", "eth0")
	if out := d.ip(t, "route", "show", "default"); !strings.Contains(out, "via 100.64.20.1 dev eth0") {
		t.Errorf("default route via a gateway inside the overlay: %s", out)
	}
	d.expect(t, map[string]string{"8.8.8.8 marked": "via 100.64.20.1", "8.8.8.8": "tunnel", "100.64.7.7": "tunnel"})

	// An interface that appears after Enforce gets its default route at
	// once, before any rule names it.
	d.ip(t, "link", "add", "eth1", "type", "dummy")
	d.ip(t, "link", "set", "eth1", "up")
	d.ip(t, "addr", "add", "203.0.113.50/24", "dev", "eth1")
	d.ip(t, "route", "replace", "default", "via", "203.0.113.1", "dev", "eth1")
	if out := d.ip(t, "route", "show", "default"); !strings.Contains(out, "via 203.0.113.1 dev eth1") {
		t.Errorf("default route on a new interface: %s", out)
	}
	d.expect(t, map[string]string{"8.8.8.8 marked": "via 203.0.113.1", "8.8.8.8": "tunnel"})
	await(t, e.Changed(), "a rule for the new interface", func() bool { return strings.Contains(d.ip(t, "rule"), "oif eth1") })
	d.ip(t, "route", "replace", "default", "via", "192.0.2.1", "dev", "eth0")

	// The rules tunnel 10.20.0.0/16: a network handing out 10.0.0.50/8
	// doesn't make it on-link around the tunnel; the rest of 10/8 is
	// direct, and on-link.
	d.ip(t, "addr", "add", "10.0.0.50/8", "dev", "eth0")
	d.taken(t, e)
	d.expect(t, map[string]string{"10.20.1.5": "tunnel", "10.21.0.5": "on-link"})

	// Sockets bound to the physical interface (SO_BINDTODEVICE,
	// IP_UNICAST_IF, a PKTINFO ifindex: `ping -I eth0`, connectivity
	// checks, per-link DNS) aren't confined by routing: the kernel routes
	// them out of eth0 by main's default route...
	if out := d.ip(t, "-6", "route", "get", "2001:4860::1", "oif", "eth0"); !strings.Contains(out, "via 2001:db8:1::1 dev eth0") {
		t.Errorf("an IPv6 socket bound to eth0: %s (routing: out of eth0 by main's default)", out)
	}
	// ...and the guard refuses their IPv6 there, but to direct
	// destinations, from the links' marked sockets and on the link itself.
	for _, c := range []struct {
		dst  string
		args []string
		want bool
	}{
		{"2001:4860::1", []string{"-6", "-I", "eth0"}, false}, // foreign, bound: refused
		{"2001:4860::1", []string{"-6"}, false},               // unbound: into the TUN (a dummy, nothing answers)
		{"2001:4860::1", []string{"-6", "-m", "29808"}, true}, // a link's marked socket
		{"fd99::1", []string{"-6", "-I", "eth0"}, true},       // direct (local), bound
		{"fd99::1", []string{"-6"}, true},                     // direct, unbound
		{"ff02::1", []string{"-6", "-I", "eth0"}, true},       // the link itself
	} {
		if got := d.ping(t, c.dst, c.args...); got != c.want {
			t.Errorf("ping %v %s: answered %v, want %v", c.args, c.dst, got, c.want)
		}
	}
	// IPv4 bound sockets still leave by main's default: the kill
	// switch's to confine (TP-048).
	if !d.ping(t, "8.8.8.8", "-4", "-I", "eth0") {
		t.Error("an IPv4 ping bound to eth0 wasn't answered (documented: it leaves until TP-048)")
	}
	if !strings.Contains(d.nftTables(t), firewall.GuardTable) {
		t.Errorf("no guard table:\n%s", d.nftTables(t))
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(d.nftTables(t), firewall.GuardTable) {
		t.Errorf("Close left the guard:\n%s", d.nftTables(t))
	}
	if !d.ping(t, "2001:4860::1", "-6", "-I", "eth0") {
		t.Error("an IPv6 ping bound to eth0 refused after Close")
	}
}

// The guard deleted from outside (`nft flush ruleset`, a firewall
// service's reload, `nft delete table`) is back within about a second,
// without an Enforce and long before the Backstop. Not parallel: the 10 s
// bounds hold for this test alone on the CPU, not beside
// TestCountrySizedTable.
func TestTheGuardComesBackOnItsOwn(t *testing.T) {
	d := newDevice(t)
	e := d.enforcer(t)
	want := routetable.Want{TUN: "thinkpol0", Direct: local(), IPv6: true}
	if err := e.Enforce(context.Background(), want); err != nil {
		t.Fatal(err)
	}
	if st := e.Status(); !st.GuardEnforced {
		t.Fatalf("status %+v", st)
	}
	watcher, err := firewall.NewIPv6GuardInNamespace("/run/netns/" + d.name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = watcher.Close() })
	changes, err := watcher.Watch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"delete", "table", "inet", firewall.GuardTable},
		{"flush", "ruleset"},
		{"delete", "chain", "inet", firewall.GuardTable, "output"},
	} {
		if out, err := exec.Command("ip", append([]string{"netns", "exec", d.name, "nft"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("nft %v: %v: %s", args, err, out)
		}
		start := time.Now()
		await(t, changes, "the guard back after nft "+strings.Join(args, " "), func() bool { return !d.ping(t, "2001:4860::1", "-6", "-W", "1", "-I", "eth0") })
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("nft %v: the guard came back after %v", args, took)
		}
		if st := e.Status(); !st.GuardEnforced || st.GuardError != "" {
			t.Errorf("nft %v: status %+v", args, st)
		}
	}
	// Changed rather than deleted: an element added to the exempt set (a
	// leak) and the reject rule replaced in place (the same rule count)
	// are put right too.
	nft := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("ip", append([]string{"netns", "exec", d.name, "nft"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("nft %v: %v: %s", args, err, out)
		}
		return string(out)
	}
	lastRule := func() string {
		hs := regexp.MustCompile(`# handle (\d+)`).FindAllStringSubmatch(nft("-a", "list", "chain", "inet", firewall.GuardTable, "output"), -1)
		return hs[len(hs)-1][1]
	}
	for _, change := range []func() []string{
		func() []string {
			return []string{"add", "element", "inet", firewall.GuardTable, "exempt6", "{ 2001:4860::1 }"}
		},
		func() []string {
			return []string{"replace", "rule", "inet", firewall.GuardTable, "output", "handle", lastRule(), "accept"}
		},
	} {
		args := change()
		nft(args...)
		start := time.Now()
		await(t, changes, "the guard put right after nft "+strings.Join(args, " "), func() bool { return !d.ping(t, "2001:4860::1", "-6", "-W", "1", "-I", "eth0") })
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("nft %v: the guard put right after %v", args, took)
		}
	}
}

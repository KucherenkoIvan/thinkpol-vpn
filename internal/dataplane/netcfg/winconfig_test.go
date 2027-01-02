//go:build darwin || windows || (linux && !android)

package netcfg

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/netip"
	"reflect"
	"slices"
	"testing"
)

// fakeWindows is a machine with its adapters, addresses and routes. A call
// after failAt more changes fails.
type fakeWindows struct {
	ifcs    []winIfc
	table   map[winKey]winRoute
	ips     map[int][]netip.Prefix
	mtus    []int
	changes int
	failAt  int // 0: never
}

var errWindows = errors.New("access denied (Windows error 5)")

const (
	uplink, ourTUN, otherTUN = 4, 9, 12 // interface indexes
)

// newFakeWindows is a PC on a home network, with another VPN's TUN beside ours:
// its full tunnel, and one host route at the metric Windows gives a program's
// route.
func newFakeWindows() *fakeWindows {
	k := &fakeWindows{table: map[winKey]winRoute{}, ips: map[int][]netip.Prefix{
		uplink: {netip.MustParsePrefix("192.0.2.10/24")}, otherTUN: {netip.MustParsePrefix("198.18.0.1/30")},
	}}
	k.ifcs = []winIfc{
		{name: "Ethernet", index: uplink, mtu: 1500, up: true, connected: true, metric4: 25, metric6: 25},
		{name: "thinkpol", index: ourTUN, mtu: 65535, up: true, connected: true, ours: true},
		{name: "other", index: otherTUN, mtu: 9000, up: true, connected: true, metric4: 5, metric6: 5},
	}
	k.has("0.0.0.0/0", "192.0.2.1", uplink, 0, false)
	k.has("192.0.2.10/32", "0.0.0.0", uplink, 256, true)
	k.has("0.0.0.0/1", "0.0.0.0", otherTUN, 0, false)
	k.has("203.0.113.7/32", "0.0.0.0", otherTUN, 0, false)
	k.has("224.0.0.0/4", "0.0.0.0", ourTUN, 256, true)
	return k
}

func (k *fakeWindows) has(dst, gw string, index int, metric uint32, system bool) {
	r := winRoute{dst: netip.MustParsePrefix(dst), gw: netip.MustParseAddr(gw), index: index, metric: metric, system: system}
	k.table[r.key()] = r
}

func (k *fakeWindows) change() error {
	k.changes++
	if k.failAt != 0 && k.changes == k.failAt {
		return errWindows
	}
	return nil
}

func (k *fakeWindows) interfaces() ([]winIfc, error) { return slices.Clone(k.ifcs), nil }

func (k *fakeWindows) routes() ([]winRoute, error) { return slices.Collect(maps.Values(k.table)), nil }

func (k *fakeWindows) addRoute(r winRoute) error {
	if err := k.change(); err != nil {
		return err
	}
	if !slices.ContainsFunc(k.ifcs, func(i winIfc) bool { return i.index == r.index }) {
		return errNoInterface
	}
	r.system = false
	k.table[r.key()] = r
	return nil
}

func (k *fakeWindows) setMetric(r winRoute, metric uint32) error {
	if err := k.change(); err != nil {
		return err
	}
	cur, ok := k.table[r.key()]
	if !ok {
		return errNoInterface
	}
	cur.metric = metric
	k.table[r.key()] = cur
	return nil
}

func (k *fakeWindows) delRoute(r winRoute) error {
	if err := k.change(); err != nil {
		return err
	}
	if _, ok := k.table[r.key()]; !ok {
		return errNoInterface
	}
	delete(k.table, r.key())
	return nil
}

func (k *fakeWindows) addrs(index int) ([]netip.Prefix, error) {
	return slices.Clone(k.ips[index]), nil
}

func (k *fakeWindows) addAddr(index int, p netip.Prefix) error {
	if err := k.change(); err != nil {
		return err
	}
	k.ips[index] = append(slices.Clone(k.ips[index]), p)
	return nil
}

func (k *fakeWindows) delAddr(index int, p netip.Prefix) error {
	if err := k.change(); err != nil {
		return err
	}
	k.ips[index] = slices.DeleteFunc(slices.Clone(k.ips[index]), func(q netip.Prefix) bool { return p == q })
	return nil
}

func (k *fakeWindows) setMTU(index, mtu int) error {
	if err := k.change(); err != nil {
		return err
	}
	k.mtus = append(k.mtus, mtu)
	for i := range k.ifcs {
		if k.ifcs[i].index == index {
			k.ifcs[i].mtu = mtu
		}
	}
	return nil
}

func (k *fakeWindows) watch(context.Context, *watchTally) (<-chan struct{}, error) {
	return nil, errors.ErrUnsupported
}

type machine struct {
	Ifcs  []winIfc
	Table map[winKey]winRoute
	IPs   map[int][]netip.Prefix
}

// state doesn't tell who put a route for multicast.
func (k *fakeWindows) state() machine {
	table := maps.Clone(k.table)
	for key, r := range table {
		r.system = r.system || r.multicast()
		table[key] = r
	}
	ips := map[int][]netip.Prefix{}
	for i, ps := range k.ips {
		if len(ps) > 0 {
			ps = slices.Clone(ps)
			slices.SortFunc(ps, comparePrefixes)
			ips[i] = ps
		}
	}
	return machine{slices.Clone(k.ifcs), table, ips}
}

func tunConfig(mtu int, addrs ...string) Config {
	ifc := Interface{Name: "thinkpol", MTU: mtu, Up: true}
	for _, a := range addrs {
		ifc.Addrs = append(ifc.Addrs, netip.MustParsePrefix(a))
	}
	return Config{Interfaces: []Interface{ifc}}
}

func nodeConfig(nodes ...string) Config {
	var cfg Config
	for _, n := range nodes {
		cfg.Routes = append(cfg.Routes, Route{Dst: netip.MustParsePrefix(n), Interface: "thinkpol"})
	}
	return cfg
}

func (k *fakeWindows) open(t *testing.T, o Owner) *windowsConfigurator {
	t.Helper()
	return newWindows(o, k, io.NopCloser(nil))
}

func apply(t *testing.T, c Configurator, cfg Config) {
	t.Helper()
	if err := c.Apply(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
}

// Both owners put their own on the adapter, follow a new map, touch nothing when
// nothing changed, and take off what they put on: the rest of the machine,
// another VPN's TUN included, is as it was at every step.
func TestWindowsOwnersChangeOnlyThinkpolsAdapter(t *testing.T) {
	k := newFakeWindows()
	before := k.state()
	overlay, table := k.open(t, OwnerOverlay), k.open(t, OwnerRouteTable)
	apply(t, overlay, tunConfig(1380, "100.64.5.1/32", "fd12:3456:789a::1/128"))
	apply(t, table, nodeConfig("100.64.5.9/32", "100.64.5.10/32", "fd12:3456:789a::9/128"))
	apply(t, overlay, tunConfig(1300, "100.64.5.2/32", "fd12:3456:789a::1/128"))
	apply(t, table, nodeConfig("100.64.5.9/32", "100.64.5.11/32", "fd12:3456:789a::9/128"))

	want := newFakeWindows()
	want.ifcs[1].mtu = 1300
	want.ips[ourTUN] = []netip.Prefix{netip.MustParsePrefix("100.64.5.2/32"), netip.MustParsePrefix("fd12:3456:789a::1/128")}
	want.has("100.64.5.9/32", "0.0.0.0", ourTUN, 0, false)
	want.has("100.64.5.11/32", "0.0.0.0", ourTUN, 0, false)
	want.has("fd12:3456:789a::9/128", "::", ourTUN, 0, false)
	if got := k.state(); !reflect.DeepEqual(got, want.state()) {
		t.Fatalf("got  %+v\nwant %+v", got, want.state())
	}

	n := k.changes
	apply(t, overlay, tunConfig(1300, "100.64.5.2/32", "fd12:3456:789a::1/128"))
	apply(t, table, nodeConfig("100.64.5.9/32", "100.64.5.11/32", "fd12:3456:789a::9/128"))
	if k.changes != n {
		t.Errorf("the same config again made %d changes", k.changes-n)
	}
	if err := errors.Join(table.Close(), overlay.Close()); err != nil {
		t.Fatal(err)
	}
	if got := k.state(); !reflect.DeepEqual(got, before) {
		t.Errorf("after both closed: %+v\nwant %+v", got, before)
	}
}

// What a killed agent left on the adapter, if that outlives it, goes at the next
// Apply or at a Clear; a foreign TUN's never does.
func TestWindowsTakesOverWhatADeadAgentLeft(t *testing.T) {
	left := func() *fakeWindows {
		k := newFakeWindows()
		k.ips[ourTUN] = []netip.Prefix{netip.MustParsePrefix("100.64.5.7/32")}
		k.has("100.64.5.9/32", "0.0.0.0", ourTUN, 0, false)
		k.has("100.64.5.8/32", "0.0.0.0", ourTUN, 0, false)
		return k
	}
	k := left()
	apply(t, k.open(t, OwnerOverlay), tunConfig(0, "100.64.5.2/32"))
	apply(t, k.open(t, OwnerRouteTable), nodeConfig("100.64.5.9/32"))
	want := newFakeWindows()
	want.ips[ourTUN] = []netip.Prefix{netip.MustParsePrefix("100.64.5.2/32")}
	want.has("100.64.5.9/32", "0.0.0.0", ourTUN, 0, false)
	if got := k.state(); !reflect.DeepEqual(got, want.state()) {
		t.Errorf("after a start: %+v\nwant %+v", got, want.state())
	}

	k = left()
	for _, o := range []Owner{OwnerRouteTable, OwnerOverlay} {
		if err := ClearWith(func() (Configurator, error) { return k.open(t, o), nil }, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := k.state(), newFakeWindows().state(); !reflect.DeepEqual(got, want) {
		t.Errorf("after a clear: %+v\nwant %+v", got, want)
	}
}

// Windows' routes for multicast go off both of our adapters and come back as they were,
// also where Windows itself put one again or an adapter is gone; the others' stay.
func TestWindowsMulticastLeavesOurAdapters(t *testing.T) {
	const sites = 10
	k := newFakeWindows()
	k.ifcs = append(k.ifcs, winIfc{name: "thinkpol-sites", index: sites, up: true, connected: true, ours: true})
	for _, index := range []int{uplink, ourTUN, sites} {
		k.has("224.0.0.0/4", "0.0.0.0", index, 256, true)
		k.has("255.255.255.255/32", "0.0.0.0", index, 256, true)
		k.has("ff00::/8", "::", index, 256, true)
	}
	before := k.state().Table
	table := k.open(t, OwnerRouteTable)
	routed := func(when string, by ...int) {
		t.Helper()
		got := map[int]int{}
		for _, r := range k.table {
			if r.multicast() && r.metric == 256 {
				got[r.index]++
			}
			if r.dst.String() == "255.255.255.255/32" && !r.system {
				t.Errorf("%s: the route for 255.255.255.255 on interface %d isn't Windows' own", when, r.index)
			}
		}
		want := map[int]int{}
		for _, index := range by {
			want[index] = 3
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: routes by adapter %v, want %v", when, got, want)
		}
	}
	off := nodeConfig("100.64.5.9/32")
	off.NoMulticast = true
	apply(t, table, off)
	routed("off", uplink)
	k.has("224.0.0.0/4", "0.0.0.0", ourTUN, 256, true)
	apply(t, table, off)
	routed("off, after Windows put one again", uplink)
	k.has("224.0.0.0/4", "0.0.0.0", ourTUN, 256, true)
	for range 2 {
		apply(t, table, nodeConfig("100.64.5.9/32"))
		routed("on", uplink, ourTUN, sites)
		for key, r := range before {
			if got := k.state().Table[key]; got != r {
				t.Errorf("on: %v, was %v", got, r)
			}
		}
	}
	apply(t, table, off)
	routed("off again", uplink)
	apply(t, k.open(t, OwnerOverlay), tunConfig(1380, "100.64.5.1/32"))
	routed("the overlay's owner", uplink)
	gone := k.ifcs[len(k.ifcs)-1].index
	k.ifcs = k.ifcs[:len(k.ifcs)-1]
	maps.DeleteFunc(k.table, func(_ winKey, r winRoute) bool { return r.index == gone })
	apply(t, table, nodeConfig("100.64.5.9/32"))
	routed("on, one adapter gone", uplink, ourTUN)
}

// An address of ours takes another prefix length, and an Apply that fails then leaves the one
// it had.
func TestAnAddressTakesAnotherPrefixLength(t *testing.T) {
	k := newFakeWindows()
	tun := k.open(t, OwnerOverlay)
	for _, p := range []string{"100.64.5.1/32", "100.64.5.1/24", "100.64.5.1/32"} {
		apply(t, tun, tunConfig(1380, p))
		if got := k.ips[ourTUN]; len(got) != 1 || got[0].String() != p {
			t.Errorf("the TUN has %v, want %s", got, p)
		}
	}
	k.failAt = k.changes + 2 // the address after the one taken away
	if err := tun.Apply(t.Context(), tunConfig(1380, "100.64.5.1/24")); err == nil {
		t.Fatal("an address that Windows refused is no error")
	}
	if got := k.ips[ourTUN]; len(got) != 1 || got[0].String() != "100.64.5.1/32" {
		t.Errorf("after an Apply that failed the TUN has %v", got)
	}
	apply(t, tun, tunConfig(1380, "100.64.5.1/24"))
}

// Whichever call Windows refuses, the error says so and the machine is as it was.
func TestWindowsUndoesAnApplyThatFails(t *testing.T) {
	quiet := nodeConfig("100.64.5.8/32", "100.64.5.9/32")
	quiet.NoMulticast = true
	for _, tc := range []struct {
		owner         Owner
		first, second Config
	}{
		{OwnerOverlay, tunConfig(1380, "100.64.5.1/32"), tunConfig(1300, "100.64.5.2/32", "fd12:3456:789a::1/128")},
		{OwnerRouteTable, nodeConfig("100.64.5.8/32", "100.64.5.9/32", "100.64.5.10/32"), nodeConfig("100.64.5.10/32", "100.64.5.11/32")},
		{OwnerRouteTable, nodeConfig("100.64.5.10/32"), quiet},
		{OwnerRouteTable, quiet, nodeConfig("100.64.5.10/32")},
	} {
		for fail := 1; ; fail++ {
			k := newFakeWindows()
			c := k.open(t, tc.owner)
			apply(t, c, tc.first)
			before := k.state()
			k.changes, k.failAt = 0, fail
			err := c.Apply(context.Background(), tc.second)
			if k.changes < fail {
				if fail < 3 {
					t.Fatalf("%v: only %d changes to fail", tc.owner, k.changes)
				}
				break
			}
			if !errors.Is(err, errWindows) {
				t.Errorf("%v, change %d refused: %v", tc.owner, fail, err)
			}
			if got := k.state(); !reflect.DeepEqual(got, before) {
				t.Errorf("%v, change %d refused: left %+v\nwant %+v", tc.owner, fail, got, before)
			}
		}
	}
}

// An adapter with the TUN's name that thinkpol didn't make is another program's:
// nothing goes on it, and nothing comes off.
func TestWindowsRefusesAnAdapterItDidntMake(t *testing.T) {
	k := newFakeWindows()
	k.ifcs[1].ours = false
	k.has("100.64.5.9/32", "0.0.0.0", ourTUN, 0, false)
	overlay, table := k.open(t, OwnerOverlay), k.open(t, OwnerRouteTable)
	for _, err := range []error{
		overlay.Apply(context.Background(), tunConfig(1380, "100.64.5.1/32")),
		table.Apply(context.Background(), nodeConfig("100.64.5.10/32")),
	} {
		if !errors.Is(err, ErrConflict) {
			t.Errorf("got %v, want ErrConflict", err)
		}
	}
	if err := errors.Join(table.Close(), overlay.Close()); err != nil || k.changes != 0 {
		t.Errorf("closing: %v, %d changes in all, want none", err, k.changes)
	}
}

// A foreign route is ahead of ours only at a metric no higher, its interface's
// included.
func TestWindowsSurveyReportsRoutesAheadOfOurs(t *testing.T) {
	k := newFakeWindows()
	k.ifcs[1].metric4, k.ifcs[1].metric6 = 5, 5
	k.has("100.64.5.9/32", "0.0.0.0", otherTUN, 0, false)  // as low as ours: 5
	k.has("100.64.5.10/32", "0.0.0.0", otherTUN, 1, false) // 6
	k.has("fd12:3456:789a::9/128", "::", uplink, 0, false) // 25
	k.has("100.64.5.0/24", "0.0.0.0", otherTUN, 0, false)
	k.has("100.64.5.11/32", "0.0.0.0", ourTUN, 0, false)       // ours
	k.has("100.64.5.12/32", "0.0.0.0", uplink, 1<<32-1, false) // no wrapping round
	want := []netip.Prefix{netip.MustParsePrefix("0.0.0.0/1"), netip.MustParsePrefix("100.64.5.0/24"), netip.MustParsePrefix("100.64.5.9/32"), netip.MustParsePrefix("203.0.113.7/32")}
	s, err := k.open(t, OwnerRouteTable).Survey(context.Background())
	if err != nil || !slices.Equal(s.Held, want) {
		t.Errorf("held %v, %v; want %v", s.Held, err, want)
	}
	if !slices.Contains(s.Links, Link{Name: "thinkpol", Up: true}) {
		t.Errorf("links %v lack the TUN", s.Links)
	}
}

// The links leave by the default route with the lowest metric on a connected
// adapter, never by ours or by another VPN's while a gateway is there.
func TestWindowsPicksTheWayOutOfTheMachine(t *testing.T) {
	const wifi = 5
	k := newFakeWindows()
	k.ifcs = append(k.ifcs, winIfc{name: "Wi-Fi", index: wifi, up: true, connected: true, metric4: 35, metric6: 35})
	k.has("0.0.0.0/0", "198.51.100.1", wifi, 0, false)
	k.has("0.0.0.0/0", "0.0.0.0", ourTUN, 0, false)
	k.has("0.0.0.0/0", "0.0.0.0", otherTUN, 0, false)
	c := k.open(t, OwnerRouteTable)
	expect := func(when, gw, ifc string) {
		t.Helper()
		want := Route{Dst: netip.MustParsePrefix("0.0.0.0/0"), Interface: ifc}
		if gw != "" {
			want.Gateway = netip.MustParseAddr(gw)
		}
		if s, err := c.Survey(context.Background()); err != nil || !slices.Equal(s.Defaults, []Route{want}) {
			t.Errorf("%s: %v, %v; want %v", when, s.Defaults, err, want)
		}
	}
	expect("cable and Wi-Fi", "192.0.2.1", "Ethernet")
	k.ifcs[0].connected = false
	expect("cable out", "198.51.100.1", "Wi-Fi")
	fullTunnels := func(when string, want ...string) {
		t.Helper()
		if s, err := c.Survey(context.Background()); err != nil || !slices.Equal(s.FullTunnels, want) {
			t.Errorf("%s: full tunnels %v, %v; want %v", when, s.FullTunnels, err, want)
		}
	}
	delete(k.table, winRoute{dst: netip.MustParsePrefix("0.0.0.0/1"), gw: netip.IPv4Unspecified(), index: otherTUN}.key())
	fullTunnels("another VPN's default route", "other")
	k.ifcs[3].connected = false
	expect("a dialled connection alone", "", "other")
	fullTunnels("a dialled connection alone")
	k.ifcs[2].connected = false
	if s, err := c.Survey(context.Background()); err != nil || len(s.Defaults) > 0 {
		t.Errorf("offline: %v, %v", s.Defaults, err)
	}
}

// A link is bound to the adapter that reaches its server beside another VPN, whether
// that one's routes have a gateway or not, and never by a route of ours.
func TestWindowsPicksTheAdapterForAnAddress(t *testing.T) {
	const vm, tap = 6, 7
	k := newFakeWindows()
	k.ifcs = append(k.ifcs, winIfc{name: "vEthernet", index: vm, up: true, connected: true, metric4: 5000}, winIfc{name: "tap", index: tap, up: true, connected: true})
	k.has("172.20.0.0/20", "0.0.0.0", vm, 256, true)
	k.has("10.8.0.0/24", "0.0.0.0", tap, 256, true)
	k.has("128.0.0.0/1", "10.8.0.1", tap, 0, false)
	k.has("::/0", "::", tap, 0, false)
	k.has("203.0.113.9/32", "172.20.0.1", vm, uplinkMetric, false)
	v, err := k.open(t, OwnerRouteTable).view()
	if err != nil {
		t.Fatal(err)
	}
	for to, want := range map[string]string{"203.0.113.7": "Ethernet", "203.0.113.9": "Ethernet", "9.9.9.9": "Ethernet", "172.20.3.4": "vEthernet"} {
		if r, _, err := wayTo(netip.MustParseAddr(to), physicalWays(v.ways())); err != nil || r.Interface != want {
			t.Errorf("%s by %v, %v; want %s", to, r, err, want)
		}
	}
	if r, _, err := wayTo(netip.MustParseAddr("2001:db8::9"), physicalWays(v.ways())); !errors.Is(err, ErrNoDefaultRoute) {
		t.Errorf("no IPv6 but a VPN's: %v, %v", r, err)
	}
}

func viaGateway(dst, gw, ifc string) Route {
	return Route{Dst: netip.MustParsePrefix(dst), Gateway: netip.MustParseAddr(gw), Interface: ifc}
}

// Routes outside the adapter are told from others' by their metric: they follow
// the uplink, a second agent takes over a dead one's, and nobody else's go, not
// even one a program added at the same gateway.
func TestWindowsDirectRoutesFollowTheUplink(t *testing.T) {
	k := newFakeWindows()
	k.has("203.0.113.0/24", "192.0.2.1", uplink, 1, false)
	k.has("fe80::/64", "::", uplink, 256, true)
	before := k.state()
	dead := k.open(t, OwnerRouteTable)
	apply(t, dead, Config{Routes: append(nodeConfig("0.0.0.0/2").Routes,
		viaGateway("198.51.100.0/24", "192.0.2.1", "Ethernet"), viaGateway("2001:db8::/32", "fe80::1", "Ethernet"))})

	c := k.open(t, OwnerRouteTable)
	cfg := Config{Routes: append(nodeConfig("0.0.0.0/2").Routes, viaGateway("198.51.100.0/24", "192.0.2.2", "Ethernet"))}
	apply(t, c, cfg)
	want := newFakeWindows()
	want.table = before.Table
	want.has("0.0.0.0/2", "0.0.0.0", ourTUN, 0, false)
	want.has("198.51.100.0/24", "192.0.2.2", uplink, uplinkMetric, false)
	if got := k.state(); !reflect.DeepEqual(got, want.state()) {
		t.Fatalf("got  %+v\nwant %+v", got, want.state())
	}
	n := k.changes
	apply(t, c, cfg)
	if k.changes != n {
		t.Errorf("the same config again made %d changes", k.changes-n)
	}
	s, err := c.Survey(context.Background())
	if err != nil || slices.ContainsFunc(s.Routes, func(r Route) bool { return r.Dst == netip.MustParsePrefix("198.51.100.0/24") }) {
		t.Errorf("our own route surveyed as foreign: %v, %v", s.Routes, err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	delete(want.table, winRoute{dst: netip.MustParsePrefix("0.0.0.0/2"), gw: netip.IPv4Unspecified(), index: ourTUN}.key())
	delete(want.table, winRoute{dst: netip.MustParsePrefix("198.51.100.0/24"), gw: netip.MustParseAddr("192.0.2.2"), index: uplink}.key())
	if got := k.state(); !reflect.DeepEqual(got, want.state()) {
		t.Errorf("after a close: %+v\nwant %+v", got, want.state())
	}
}

// The layout needs every foreign route a connected adapter has, told apart into
// the networks it is on and what programs routed there.
func TestWindowsSurveySortsForeignRoutes(t *testing.T) {
	k := newFakeWindows()
	k.ifcs = append(k.ifcs,
		winIfc{name: "Loopback", index: 1, up: true, connected: true, loopback: true},
		winIfc{name: "Wi-Fi", index: 5, up: true})
	k.has("192.0.2.0/24", "0.0.0.0", uplink, 256, true)
	k.has("224.0.0.0/4", "0.0.0.0", uplink, 256, true)
	k.has("fe80::/64", "::", uplink, 256, true)
	k.has("127.0.0.0/8", "0.0.0.0", 1, 256, true)
	k.has("198.51.100.0/24", "0.0.0.0", 5, 256, true)
	k.has("::/0", "::", otherTUN, 0, false)
	k.has("0.0.0.0/1", "0.0.0.0", ourTUN, 0, false)
	s, err := k.open(t, OwnerRouteTable).Survey(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("192.0.2.10/32")}; !slices.Equal(s.OnLink, want) {
		t.Errorf("on-link %v, want %v", s.OnLink, want)
	}
	if want := []Route{{Dst: netip.MustParsePrefix("0.0.0.0/1"), Interface: "other"}, {Dst: netip.MustParsePrefix("203.0.113.7/32"), Interface: "other"}}; !slices.Equal(s.Routes, want) {
		t.Errorf("routes %v, want %v", s.Routes, want)
	}
	if !slices.Equal(s.FullTunnels, []string{"other"}) {
		t.Errorf("full tunnels %v, want the other VPN's", s.FullTunnels)
	}
	if want := []Route{viaGateway("0.0.0.0/0", "192.0.2.1", "Ethernet"), {Dst: netip.MustParsePrefix("::/0"), Interface: "other"}}; !slices.Equal(s.Defaults, want) {
		t.Errorf("defaults %v, want %v", s.Defaults, want)
	}
}

// Only IPv6's own MTU below what IPv6 allows, where setMTU leaves it, doesn't
// count as a difference to put right.
func TestIPMTUIsOneNumberForBothFamilies(t *testing.T) {
	for _, tc := range []struct {
		v4, v6 uint32
		want   int
	}{{1380, 1380, 1380}, {1200, 65535, 1200}, {1380, 0, 1380}, {1380, 65535, 0}} {
		if got := ipMTU(tc.v4, tc.v6); got != tc.want {
			t.Errorf("ipMTU(%d, %d) = %d, want %d", tc.v4, tc.v6, got, tc.want)
		}
	}
}

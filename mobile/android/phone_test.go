package android

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"slices"
	"testing"
	"time"

	mdns "github.com/miekg/dns"
	"golang.org/x/sys/unix"
	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/adapters/host"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/domain"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/blobs"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/netcfg"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packet"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packettest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/sites"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

var (
	own4 = netip.MustParseAddr("100.64.0.7")
	peer = netip.MustParseAddr("100.64.0.1")
)

// fakeTUN is Android's: whole packets through a descriptor, one at a time.
type fakeTUN struct {
	wgtun.Device
	f     *os.File
	phone net.Conn // what the phone's apps send and get
}

func newFakeTUN(t *testing.T) *fakeTUN {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(unix.SetNonblock(fds[0], true), unix.SetNonblock(fds[1], true)); err != nil {
		t.Fatal(err)
	}
	other := os.NewFile(uintptr(fds[1]), "phone")
	conn, err := net.FileConn(other)
	_ = other.Close()
	if err != nil {
		t.Fatal(err)
	}
	d := &fakeTUN{f: os.NewFile(uintptr(fds[0]), "tun"), phone: conn}
	t.Cleanup(func() { _ = d.f.Close(); _ = conn.Close() })
	return d
}

func (d *fakeTUN) File() *os.File { return d.f }
func (d *fakeTUN) Close() error   { return d.f.Close() }
func (d *fakeTUN) Read(bufs [][]byte, sizes []int, offset int) (int, error) {
	n, err := d.f.Read(bufs[0][offset:])
	sizes[0] = n
	return 1, err
}

func (d *fakeTUN) Write(bufs [][]byte, offset int) (int, error) {
	for _, b := range bufs {
		if _, err := d.f.Write(b[offset:]); err != nil {
			return 0, err
		}
	}
	return len(bufs), nil
}

func (d *fakeTUN) gets(t *testing.T) []byte {
	t.Helper()
	_ = d.phone.SetReadDeadline(time.Now().Add(10 * time.Second))
	b := make([]byte, MTU)
	n, err := d.phone.Read(b)
	if err != nil {
		t.Fatalf("the phone got nothing: %v", err)
	}
	return b[:n]
}

type fakeHolder struct {
	t    *testing.T
	vpns []VPN
	tuns []*fakeTUN
	down int
	err  error
	// sitesChanged is how often it was told.
	sitesChanged int
	// asked is told the flows it is asked about; covered are the VPN's, by the phone's port.
	asked   func(from, to netip.AddrPort)
	covered map[uint16]bool
}

func (h *fakeHolder) Covers(_ byte, from, to netip.AddrPort) bool {
	h.asked(from, to)
	return h.covered[from.Port()]
}

func (h *fakeHolder) SetUp(v VPN) (wgtun.Device, error) {
	if h.err != nil {
		return nil, h.err
	}
	h.vpns, h.tuns = append(h.vpns, v), append(h.tuns, newFakeTUN(h.t))
	return h.tuns[len(h.tuns)-1], nil
}

func (h *fakeHolder) TakeDown() error { h.down++; return nil }
func (h *fakeHolder) SitesChanged()   { h.sitesChanged++ }

func newPhone(t *testing.T) (*Phone, *fakeHolder) {
	t.Helper()
	h := &fakeHolder{t: t}
	p, err := New(h)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := p.Namespace().NewConfigurator(netcfg.OwnerOverlay)
	if err := c.Apply(t.Context(), netcfg.Config{Interfaces: []netcfg.Interface{{Addrs: []netip.Prefix{netip.PrefixFrom(own4, 10)}}}}); err != nil {
		t.Fatal(err)
	}
	return p, h
}

func openTUN(t *testing.T, p *Phone) *tun {
	t.Helper()
	if _, err := p.Namespace().NewTUN("", 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.tun.Close() })
	return p.tun
}

func madeOf(t *testing.T, d *fakeTUN, direct ...string) *vpnTUN {
	t.Helper()
	o, err := newDirect(sites.Ways{Direct: set(t, direct...)}, &dns.Sites{}, func(p []byte) { _, _ = d.f.Write(p) })
	if err != nil {
		t.Fatal(err)
	}
	return &vpnTUN{device: d, direct: o}
}

// reads has what the engine reads of the TUN.
func reads(t *testing.T, d *tun) <-chan []byte {
	t.Helper()
	got := make(chan []byte)
	go func() {
		defer close(got)
		for {
			bufs, sizes := [][]byte{make([]byte, MTU+16)}, make([]int, 1)
			if _, err := d.Read(bufs, sizes, 16); err != nil {
				return
			}
			got <- bufs[0][16 : 16+sizes[0]]
		}
	}()
	return got
}

func next(t *testing.T, got <-chan []byte) []byte {
	t.Helper()
	select {
	case p := <-got:
		return p
	case <-time.After(10 * time.Second):
		t.Fatal("the engine read nothing")
		return nil
	}
}

func datagram(from, to string) []byte {
	return packettest.UDPDatagram(netip.MustParseAddrPort(from), netip.MustParseAddrPort(to), []byte("payload"))
}

// What the node asks a peer reaches the engine without a VPN, with one whose phone is
// silent, and with the next one, and the phone's own packets do as well.
func TestTheEngineReadsThePhoneAndTheNode(t *testing.T) {
	p, _ := newPhone(t)
	d := openTUN(t, p)
	got := reads(t, d)
	ask := func(when string) {
		t.Helper()
		c, err := p.dial(t.Context(), "udp", netip.AddrPortFrom(peer, 53).String())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		if _, err := c.Write([]byte("who")); err != nil {
			t.Fatal(err)
		}
		if src, dst, _ := packet.Addresses(next(t, got)); src != own4 || dst != peer {
			t.Errorf("%s: %v to %v", when, src, dst)
		}
	}
	ask("without a VPN")
	first := newFakeTUN(t)
	d.swap(madeOf(t, first))
	ask("with one")
	ask("again")
	second := newFakeTUN(t)
	d.swap(madeOf(t, second))
	ask("with the next")
	if _, err := second.phone.Write(datagram("100.64.0.7:40000", "192.0.2.1:80")); err != nil {
		t.Fatal(err)
	}
	if _, dst, _ := packet.Addresses(next(t, got)); dst != netip.MustParseAddr("192.0.2.1") {
		t.Errorf("the phone's packet: to %v", dst)
	}
	if _, err := first.f.Write(nil); err == nil {
		t.Error("the first TUN is still open")
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if _, open := <-got; open {
		t.Error("a closed TUN was read")
	}
}

func TestWhatIsTheNodes(t *testing.T) {
	p, _ := newPhone(t)
	d := openTUN(t, p)
	tcp := func(from, to string) []byte {
		b := datagram(from, to)
		b[9] = 6
		return b
	}
	fragment := datagram("100.64.0.1:53", "100.64.0.7:16001")
	fragment[7] = 1
	for name, tc := range map[string]struct {
		packet []byte
		want   bool
	}{
		"a resolver's answer to it":  {datagram("100.64.0.1:53", "100.64.0.7:16001"), true},
		"a resolver's answer to app": {datagram("100.64.0.1:53", "100.64.0.7:40001"), false},
		"a list that it asked for":   {tcp("100.64.0.1:4717", "100.64.0.7:16001"), true},
		"a peer that asks for one":   {tcp("100.64.0.1:40000", "100.64.0.7:4717"), true},
		"the same by UDP":            {datagram("100.64.0.1:40000", "100.64.0.7:4717"), false},
		"an app that listens there":  {tcp("100.64.0.1:40000", "100.64.0.7:16001"), false},
		"another machine's":          {tcp("100.64.0.1:4717", "100.64.0.8:16001"), false},
		"a fragment":                 {fragment, false},
		"nothing":                    {nil, false},
	} {
		if got := d.forStack(tc.packet); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// Peers fetch lists from the phone, and the phone from them, by TCP over the overlay.
func TestListsPassThroughTheStack(t *testing.T) {
	a, _ := newPhone(t)
	b, _ := newPhone(t)
	c, _ := b.Namespace().NewConfigurator(netcfg.OwnerOverlay)
	_ = c.Apply(t.Context(), netcfg.Config{Interfaces: []netcfg.Interface{{Addrs: []netip.Prefix{netip.PrefixFrom(peer, 10)}}}})
	da, db := openTUN(t, a), openTUN(t, b)
	carry := func(from, to *tun) {
		for p := range reads(t, from) {
			_, _ = to.Write([][]byte{p}, 0)
		}
	}
	go carry(da, db)
	go carry(db, da)
	l, err := b.BlobNet().Listen(netip.AddrPortFrom(peer, blobs.Port))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	sent := make([]byte, 100_000)
	go func() {
		c, err := l.Accept()
		if err == nil {
			_, _ = c.Write(sent)
			_ = c.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	conn, err := a.BlobNet().Dial(ctx, own4, netip.AddrPortFrom(peer, blobs.Port))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if got, err := io.ReadAll(conn); err != nil || len(got) != len(sent) {
		t.Errorf("got %d bytes: %v", len(got), err)
	}
}

// The phone asks [Resolver] through the VPN: the space's names are answered, and the others
// by the phone's own network.
func TestThePhonesNames(t *testing.T) {
	upstream, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p, h := newPhone(t)
	dev := p.Device()
	n := host.NewNetwork(host.NetworkOptions{Namespace: p.Namespace(), Device: &dev, Log: slog.New(slog.DiscardHandler)})
	n.Begin(domain.ModeTunnel)
	if _, err := n.OpenTUN("", 0); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.tun.Close() }()
	r := n.OpenResolver(netmap.Section{SpaceName: "home", Node: netmap.NodeSettings{IPv4: own4}},
		[]netip.AddrPort{upstream.LocalAddr().(*net.UDPAddr).AddrPort()})
	defer n.CloseResolver()
	rt, err := n.OpenRoutes()
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Enforce(t.Context(), dataplane.RouteTableWant{}); err != nil {
		t.Fatal(err)
	}
	if got := h.vpns[0]; !slices.Equal(got.Search, netmap.Zones("home")[:1]) || got.Resolver != Resolver {
		t.Errorf("the VPN is made with %+v", got)
	}
	r.Update(dataplane.ResolverConfig{Listen: []netip.Addr{own4}, Clients: []netip.Prefix{netip.PrefixFrom(own4, 32)},
		Zones: netmap.Zones("home"), Names: map[string][]netip.Addr{"box": {peer}}})
	go func() { // answers what the resolver asks outside
		b := make([]byte, 2000)
		n, from, err := upstream.ReadFrom(b)
		q := new(mdns.Msg)
		if err != nil || q.Unpack(b[:n]) != nil {
			return
		}
		a := new(mdns.Msg).SetReply(q)
		a.Answer = []mdns.RR{&mdns.A{Hdr: mdns.RR_Header{Name: q.Question[0].Name, Rrtype: mdns.TypeA, Class: mdns.ClassINET}, A: net.IPv4(192, 0, 2, 80)}}
		out, _ := a.Pack()
		_, _ = upstream.WriteTo(out, from)
	}()
	defer func() { _ = upstream.Close() }()
	engine := reads(t, p.tun)
	go func() {
		for range engine { // nothing of it is for the overlay
			t.Error("a query left for the overlay")
		}
	}()
	for _, c := range []struct {
		name, want string
		port       uint16
	}{
		{"box." + netmap.Zones("home")[0] + ".", peer.String(), 40000},
		{"example.net.", "192.0.2.80", 20000}, // Android's own resolver asks from any port, the stack's too
	} {
		name, want := c.name, c.want
		q, _ := new(mdns.Msg).SetQuestion(name, mdns.TypeA).Pack()
		if _, err := h.tuns[0].phone.Write(packettest.UDPDatagram(netip.AddrPortFrom(own4, c.port), netip.AddrPortFrom(Resolver, 53), q)); err != nil {
			t.Fatal(err)
		}
		got := h.tuns[0].gets(t)
		a := new(mdns.Msg)
		if err := a.Unpack(got[28:]); err != nil || len(a.Answer) != 1 || a.Answer[0].(*mdns.A).A.String() != want {
			t.Errorf("%s: %v (%v), want %s", name, a.Answer, err, want)
		}
	}
}

// A node that starts before the phone's network is known learns it later, whatever it has
// got to by then.
func TestTheNetworkComesLate(t *testing.T) {
	p, _ := newPhone(t)
	dev := p.Device()
	if _, err := dev.SystemUpstreams(nil); err == nil {
		t.Error("no network, and its resolvers are known")
	}
	var told [][]netip.Addr
	config := dns.SystemConfig{Upstreams: func(a []netip.Addr) { told = append(told, a) }}
	resolver := netip.MustParseAddr("192.0.2.53")
	p.SetNetwork(Network{Resolvers: []netip.Addr{resolver}})
	sys, err := dev.SetSystemDNS(config)
	if err != nil || len(told) != 1 || !slices.Equal(told[0], []netip.Addr{resolver}) {
		t.Fatalf("told %v, %v", told, err)
	}
	p.SetNetwork(Network{})
	if len(told) != 2 || len(told[1]) != 0 {
		t.Errorf("without a network: told %v", told)
	}
	_ = sys.Restore()
	p.SetNetwork(Network{Resolvers: []netip.Addr{resolver}})
	if len(told) != 2 {
		t.Error("told after its end")
	}
}

// Every new VPN lets new connections of other apps out for a moment, so one is made only for
// what the member chose or the map says.
func TestWhenTheVPNIsMadeAnew(t *testing.T) {
	p, h := newPhone(t)
	openTUN(t, p)
	dev := p.Device()
	rt, _ := dev.NewRouteTable(slog.New(slog.DiscardHandler), nil)
	want := routetable.Want{Overlay: []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10")}, Direct: lists.Local()}
	enforce := func(what string, made int) {
		t.Helper()
		if err := rt.Enforce(t.Context(), want); err != nil {
			t.Fatal(err)
		}
		if len(h.vpns) != made {
			t.Errorf("%s: %d VPNs made so far, want %d", what, len(h.vpns), made)
		}
	}
	enforce("the start", 1)
	want.Bypass, want.IPv6 = []netip.Addr{netip.MustParseAddr("192.0.2.9")}, true
	enforce("another entry node", 1)
	var local []string
	for _, p := range lists.Local().Prefixes() {
		local = append(local, p.String())
	}
	many := slices.Clone(local)
	for i := range worthANewVPN + 20 {
		many = append(many, fmt.Sprintf("198.18.%d.0/24", 2*i))
	}
	want.Direct = set(t, append(local, "198.51.100.7/32")...)
	enforce("an address of the member's", 1)
	want.Direct, want.ListArrived = set(t, many...), true
	enforce("the first list", 2)
	want.Direct = set(t, append(many[:len(many)-10:len(many)-10], "203.0.113.0/24")...)
	enforce("a newer list without some of the last", 2)
	want.ListArrived = false
	enforce("the same with a new map", 2)
	full := slices.Clone(local)
	for i := range maxExcluded - len(local) {
		full = append(full, fmt.Sprintf("198.18.%d.%d/32", i/100, 2*(i%100)))
	}
	want.Direct = set(t, full...)
	enforce("as many ranges as Android takes", 3)
	want.Direct = set(t, append(full, "203.0.113.0/24")...)
	enforce("a larger one, in the place of the last", 3)
	want.Direct = set(t, append(full[:len(full)-1:len(full)-1], "203.0.113.0/24")...)
	enforce("the last goes direct no more", 4)
	want.Direct = lists.Local()
	want.Interim = true
	enforce("the first half of a change", 4)
	if p.tun.now.Load().direct.Take(datagram("100.64.0.7:40000", "203.0.113.1:9")) {
		t.Error("the first half has changed nothing")
	}
	want.Interim = false
	enforce("no list any more", 5)
	want.Apps = []string{"org.example.a"}
	enforce("a list of apps", 6)
	enforce("the same", 6)
	if got := h.vpns[5]; !slices.Equal(got.Apps, want.Apps) || p.tun.now.Load().flows == nil {
		t.Errorf("made for %v", got.Apps)
	}
	want.Apps = nil
	enforce("every app", 7)
	if p.tun.now.Load().flows != nil {
		t.Error("every app's flows are asked for")
	}
	h.err = errors.New("no consent")
	want.Direct = set(t, "10.0.0.0/8") // another split tunnel
	if err := rt.Enforce(t.Context(), want); err == nil || rt.Status().Enforced {
		t.Errorf("Android refused: %v, %+v", err, rt.Status())
	}
	h.err, want.ListArrived = nil, true
	enforce("again, as a list arrives", 8)
	if err := rt.Close(); err != nil || h.down != 1 {
		t.Errorf("closed: %v, taken down %d times", err, h.down)
	}
}

func TestWhatTheVPNTakes(t *testing.T) {
	p, _ := newPhone(t)
	all := []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0"), netip.MustParsePrefix("::/0")}
	overlay := netip.MustParsePrefix("100.64.0.0/10")
	resolver := netip.PrefixFrom(Resolver, 32)
	v := p.vpn(routetable.Want{Overlay: []netip.Prefix{overlay}, Direct: set(t, "10.0.0.0/8")})
	if !slices.Equal(v.Routes, append([]netip.Prefix{resolver, overlay}, all...)) || !slices.Equal(v.Excluded, []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}) {
		t.Errorf("mode tunnel: %+v", v)
	}
	v = p.vpn(routetable.Want{Mode: routetable.ModeLAN, Nodes: []netip.Addr{peer}, Direct: set(t, "10.0.0.0/8"), Apps: []string{"org.example.a"}})
	if !slices.Equal(v.Routes, []netip.Prefix{resolver, netip.PrefixFrom(peer, 32)}) || len(v.Excluded) != 0 || len(v.Apps) != 1 {
		t.Errorf("mode lan: %+v", v)
	}
	got := largest(set(t, "2400::/12", "198.51.100.0/24", "20.0.0.0/8", "192.168.0.0/16"), 3)
	if want := []string{"192.168.0.0/16", "20.0.0.0/8", "198.51.100.0/24"}; !slices.EqualFunc(got, want, func(p netip.Prefix, s string) bool { return p.String() == s }) {
		t.Errorf("the ranges outside: %v, want %v", got, want)
	}
}

func set(t *testing.T, prefixes ...string) *lists.Set {
	t.Helper()
	var b lists.Builder
	for _, p := range prefixes {
		if err := b.AddPrefix(netip.MustParsePrefix(p)); err != nil {
			t.Fatal(err)
		}
	}
	s, _ := b.Build()
	return s
}

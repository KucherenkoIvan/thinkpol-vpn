//go:build !windows

package sites

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack/ipstacktest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packet"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packettest"
	"github.com/KucherenkoIvan/thinkpol-vpn/lists"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

const testMTU = 1280

var own4, own6 = ipstacktest.Own4, ipstacktest.Own6

func newDirect(w Ways, sites *dns.Sites, out func([]byte)) (*Direct, error) {
	return NewDirect(w, sites, ipstack.Options{MTU: testMTU, Out: out, Buffer: 128 << 10,
		Connections: ipstack.Bound{All: 100, One: 100}, Sockets: ipstack.Bound{All: 100, One: 100}})
}

func datagram(from, to string) []byte {
	return packettest.UDPDatagram(netip.MustParseAddrPort(from), netip.MustParseAddrPort(to), []byte("payload"))
}

func segment(from, to string, flags byte) []byte {
	return packettest.TCPSegment(netip.MustParseAddrPort(from), netip.MustParseAddrPort(to), flags)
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

// app is the phone's side: a TCP/IP stack whose packets d gets, as the TUN's reader does it.
type app struct {
	ipstacktest.Host
	t      *testing.T
	d      *Direct
	sites  Flows
	engine chan []byte    // what d leaves to the engine
	tunnel func(p []byte) // instead of engine, for a site
}

func newApp(t *testing.T, direct ...string) *app {
	t.Helper()
	a := &app{t: t, engine: make(chan []byte, 1000)}
	a.Host = ipstacktest.NewHost(t, testMTU, func(p []byte) {
		_, dst, _ := packet.Addresses(p)
		if !dns.IsSite(dst) && a.d.Take(p) { // here, for the tests' far ends are at the loopback address
			return
		}
		switch _, site, ok := a.sites.Route(a.d, p); {
		case ok && site && a.tunnel != nil:
			a.tunnel(p)
		case ok:
			a.engine <- bytes.Clone(p)
		}
	})
	var err error
	if a.d, err = newDirect(Ways{Direct: set(t, direct...)}, &dns.Sites{}, a.Take); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.d.Close)
	return a
}

// What goes direct no more ends at once, and what an app sends on is the engine's.
func TestTheRulesChange(t *testing.T) {
	a := newApp(t, "127.0.0.0/8", "::1/128")
	near, far := a.Ends(t, "127.0.0.1:0")
	stays, staysFar := a.Ends(t, "[::1]:0")
	to, _ := ipstacktest.Echo(t, "127.0.0.1:0", nil)
	c := a.Port(t, netip.AddrPortFrom(own4, 40000))
	ipstacktest.Ask(t, c, to)

	a.d.Change(Ways{Direct: set(t, "::1/128")})
	if _, err := far.Read(make([]byte, 1)); !errors.Is(err, unix.ECONNRESET) {
		t.Errorf("the far end hears %v", err)
	}
	if _, err := near.Read(make([]byte, 1)); err == nil || errors.Is(err, io.EOF) {
		t.Errorf("the app hears %v", err)
	}
	if _, err := stays.Write([]byte("x")); err != nil {
		t.Error(err)
	}
	if _, err := staysFar.Read(make([]byte, 1)); err != nil {
		t.Errorf("a connection that still goes direct: %v", err)
	}
	for len(a.engine) > 0 {
		<-a.engine
	}
	if _, err := c.WriteTo([]byte("who"), net.UDPAddrFromAddrPort(to)); err != nil {
		t.Fatal(err)
	}
	if _, dst, _ := packet.Addresses(<-a.engine); dst != to.Addr() {
		t.Errorf("the engine got a packet to %v", dst)
	}

	a.d.Change(Ways{Direct: set(t, "127.0.0.0/8")})
	a.Ends(t, "127.0.0.1:0")
	ipstacktest.Ask(t, c, to)
}

// rules by name: a site that isn't in it is blocked.
type rules map[string]netmap.Action

func (r rules) way(name string, _ netip.Addr) netmap.Action {
	if a, ok := r[name]; ok {
		return a
	}
	return netmap.Block
}

func (a *app) rules(r rules, prefixes ...string) {
	w := Ways{Direct: set(a.t, prefixes...)}
	if r != nil {
		w.Site = r.way
	}
	a.d.Change(w)
	a.sites.Change(w)
}

// send is false for what has gone direct, or nowhere.
func (a *app) send(p []byte) bool {
	_, _, ok := a.sites.Route(a.d, p)
	return ok
}

// exit opens what goes into the tunnel, and has the answers come back by it.
func (a *app) exit() *Direct {
	a.t.Helper()
	e, err := newDirect(Ways{Direct: set(a.t, "127.0.0.0/8", "::1/128")}, &dns.Sites{}, func(p []byte) { a.sites.Answer(p); a.Take(p) })
	if err != nil {
		a.t.Fatal(err)
	}
	a.t.Cleanup(e.Close)
	a.tunnel = func(p []byte) { e.Take(p) }
	return e
}

// count is of connections, or of sockets.
func (d *Direct) count(connections bool) int {
	open, sockets := d.Len()
	if connections {
		return open
	}
	return sockets
}

// site is the address that an app gets for a name.
func (a *app) site(name, real string) netip.Addr {
	return a.d.sites.Address(name, netip.MustParseAddr(real))
}

func TestTwoSitesAtOneAddress(t *testing.T) {
	a := newApp(t)
	a.rules(rules{"direct.example": netmap.Direct})
	for _, at := range []string{"127.0.0.1", "::1"} {
		to, got := ipstacktest.FarEnd(t, netip.AddrPortFrom(netip.MustParseAddr(at), 0).String())
		udp, _ := ipstacktest.Echo(t, to.String(), nil)
		one := netip.AddrPortFrom(a.site("direct.example", at), to.Port())
		two := netip.AddrPortFrom(a.site("other.example", at), to.Port())

		near, err := a.Connect(t, one)
		if err != nil {
			t.Fatal(err)
		}
		far := <-got
		if _, err := far.Write([]byte("hello")); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(near, make([]byte, 5)); err != nil {
			t.Errorf("%s: %v", at, err)
		}
		if _, err := a.Connect(t, two); err == nil || !strings.Contains(err.Error(), "refused") {
			t.Errorf("%s: the other site: %v", at, err)
		}
		if len(got) != 0 {
			t.Errorf("%s: the other site has got a connection", at)
		}

		own := own4
		if to.Addr().Is6() {
			own = own6
		}
		c := a.Port(t, netip.AddrPortFrom(own, 40000))
		if got := ipstacktest.Ask(t, c, one); string(got) != "who" { // from the address that it asked
			t.Errorf("%s: %q", at, got)
		}
		sockets := a.d.count(false)
		if a.send(datagram(netip.AddrPortFrom(own, 40000).String(), two.String())) || a.d.count(false) != sockets || udp != to {
			t.Errorf("%s: a datagram for the other site has left", at)
		}
	}
	if len(a.engine) != 0 {
		t.Error("the engine got a packet for a site's address")
	}
}

// Two sites that one port of an app asks at one address have a socket each, so each answer is
// from the site that was asked.
func TestOnePortAsksTwoSites(t *testing.T) {
	a := newApp(t)
	a.rules(rules{"a.example": netmap.Direct, "b.example": netmap.Direct})
	to, seen := ipstacktest.Echo(t, "127.0.0.1:0", nil)
	c := a.Port(t, netip.AddrPortFrom(own4, 40000))
	for _, name := range []string{"a.example", "b.example", "a.example"} {
		ipstacktest.Ask(t, c, netip.AddrPortFrom(a.site(name, "127.0.0.1"), to.Port()))
	}
	if x, y, z := <-seen, <-seen, <-seen; x == y || x != z {
		t.Errorf("sent from %v, %v and %v", x, y, z)
	}
}

// An app may keep a site's address for longer than it should.
func TestAKeptAddressAfterTheRulesChange(t *testing.T) {
	a := newApp(t)
	a.rules(rules{"a.example": netmap.Direct})
	to, got := ipstacktest.FarEnd(t, "127.0.0.1:0")
	udp, _ := ipstacktest.Echo(t, "127.0.0.1:0", nil)
	kept := a.site("a.example", "127.0.0.1")
	near, err := a.Connect(t, netip.AddrPortFrom(kept, to.Port()))
	if err != nil {
		t.Fatal(err)
	}
	far := <-got
	ipstacktest.Ask(t, a.Port(t, netip.AddrPortFrom(own4, 40000)), netip.AddrPortFrom(kept, udp.Port()))
	refused := func(when string) {
		t.Helper()
		if _, err := a.Connect(t, netip.AddrPortFrom(kept, to.Port())); err == nil || !strings.Contains(err.Error(), "refused") {
			t.Errorf("%s: %v", when, err)
		}
		if a.send(datagram("100.64.0.7:40000", netip.AddrPortFrom(kept, udp.Port()).String())) || a.d.count(false) != 0 {
			t.Errorf("%s: a datagram has left", when)
		}
	}
	// Its address on the list of direct ones changes nothing.
	a.exit()
	a.rules(rules{"a.example": netmap.Block}, "0.0.0.0/0")
	if _, err := far.Read(make([]byte, 1)); !errors.Is(err, unix.ECONNRESET) {
		t.Errorf("the far end hears %v", err)
	}
	if _, err := near.Read(make([]byte, 1)); err == nil || errors.Is(err, io.EOF) {
		t.Errorf("the app hears %v", err)
	}
	refused("blocked")
	a.rules(nil, "0.0.0.0/0")
	refused("not in this mode")
}

var exit2 = netmap.ToChain("exit2")

// The rest goes direct, and one site into the tunnel: its real address goes direct as well.
func TestASiteIntoTheTunnel(t *testing.T) {
	a := newApp(t)
	exit := a.exit()
	a.rules(rules{"direct.example": netmap.Direct, "tunnel.example": exit2}, "0.0.0.0/0", "::1/128")
	for _, at := range []string{"127.0.0.1", "::1"} {
		to, got := ipstacktest.FarEnd(t, netip.AddrPortFrom(netip.MustParseAddr(at), 0).String())
		udp, _ := ipstacktest.Echo(t, netip.AddrPortFrom(to.Addr(), 0).String(), nil)
		in := a.site("tunnel.example", at)
		sent := bytes.Repeat([]byte("0123456789abcdef"), 1<<14)
		near, err := a.Connect(t, netip.AddrPortFrom(in, to.Port()))
		if err != nil {
			t.Fatal(err)
		}
		far := <-got
		for _, pair := range [][2]net.Conn{{near, far}, {far, near}} {
			go func() { _, _ = pair[0].Write(sent) }()
			b := make([]byte, len(sent))
			if _, err := io.ReadFull(pair[1], b); err != nil || !bytes.Equal(b, sent) {
				t.Errorf("%s: %v", at, err)
			}
		}
		own := own4
		if to.Addr().Is6() {
			own = own6
		}
		c := a.Port(t, netip.AddrPortFrom(own, 40000))
		ipstacktest.Ask(t, c, netip.AddrPortFrom(in, udp.Port())) // from the address that it asked
		if a.d.count(true) != 0 || a.d.count(false) != 0 || exit.count(false) != 1 {
			t.Errorf("%s: %d connections and %d sockets are the phone's own", at, a.d.count(true), a.d.count(false))
		}
		if _, err := a.Connect(t, netip.AddrPortFrom(a.site("direct.example", at), to.Port())); err != nil {
			t.Fatal(err)
		}
		<-got
		if a.d.count(true) != 1 {
			t.Errorf("%s: the other site at that address: %d connections", at, a.d.count(true))
		}
		a.d.EndAll()
		exit.EndAll()
	}

	for own, real := range map[netip.Addr]string{own4: "192.0.2.1", own6: "2001:db8::1"} {
		site := a.site("tunnel.example", real)
		ping, sent := packettest.Echo(own, site, 7, 1, nil), packettest.Echo(own, netip.MustParseAddr(real), 7, 1, nil)
		want, _ := packettest.Reply(ping)
		got, _ := packettest.Reply(sent)
		if !a.send(ping) || !bytes.Equal(ping, sent) {
			t.Errorf("a ping to %s leaves as %x, want %x", real, ping, sent)
		}
		if a.sites.Answer(got); !bytes.Equal(got, want) {
			t.Errorf("its answer comes as %x, want %x", got, want)
		}
	}
}

// One port of the phone can't have two sites at one address and port: the answers wouldn't
// say whose they are. The first keeps it.
func TestTwoSitesByOnePort(t *testing.T) {
	a := newApp(t)
	a.rules(rules{"a.example": exit2, "b.example": exit2})
	one := netip.AddrPortFrom(a.site("a.example", "192.0.2.1"), 443).String()
	two := netip.AddrPortFrom(a.site("b.example", "192.0.2.1"), 443).String()
	const from, real = "100.64.0.7:40000", "192.0.2.1:443"
	answersTo := func(p []byte, want string) {
		t.Helper()
		a.sites.Answer(p)
		if src, _, _ := packet.Addresses(p); src != netip.MustParseAddrPort(want).Addr() {
			t.Errorf("an answer from %v, want %s", src, want)
		}
	}
	for _, made := range []func(from, to string) []byte{datagram, func(from, to string) []byte { return segment(from, to, packet.SYN) }} {
		if !a.send(made(from, one)) || a.send(made(from, two)) || a.send(made(from, real)) || !a.send(made(from, one)) {
			t.Error("the first has the way, and nobody else")
		}
		answersTo(made(real, from), one)
		if !a.send(made("100.64.0.7:40001", two)) {
			t.Error("another port is refused as well")
		}
		for _, e := range a.sites.known {
			e.used = e.used.Add(-ipstack.UnusedFor)
		}
		if !a.send(made(from, two)) {
			t.Error("refused long after the first")
		}
		answersTo(made(real, from), two)
	}
	a.rules(nil)
	if len(a.sites.known) != 0 {
		t.Errorf("%d left without a rule by name", len(a.sites.known))
	}
}

func TestASitesConnectionAndAChange(t *testing.T) {
	a := newApp(t)
	exit := a.exit()
	a.rules(rules{"a.example": exit2})
	to, got := ipstacktest.FarEnd(t, "127.0.0.1:0")
	site := netip.AddrPortFrom(a.site("a.example", "127.0.0.1"), to.Port())
	says := func(near net.Conn, far *net.TCPConn) error {
		if _, err := near.Write([]byte("x")); err != nil {
			return err
		}
		_, err := far.Read(make([]byte, 1))
		return err
	}
	open := func() (net.Conn, *net.TCPConn) {
		t.Helper()
		near, err := a.Connect(t, site)
		if err != nil {
			t.Fatal(err)
		}
		return near, <-got
	}
	near, far := open()
	a.rules(rules{"a.example": exit2}) // as with any new map
	a.d.Close()
	var err error
	if a.d, err = newDirect(Ways{Direct: set(t), Site: rules{"a.example": exit2}.way}, a.d.sites, a.Take); err != nil {
		t.Fatal(err)
	}
	if err := says(near, far); err != nil {
		t.Errorf("a new VPN ended a connection in the tunnel: %v", err)
	}
	for what, r := range map[string]rules{"direct": {"a.example": netmap.Direct}, "another chain": {"a.example": netmap.ToChain("exit1")}, "blocked": {}, "no rules by name": nil} {
		a.rules(rules{"a.example": exit2})
		site = netip.AddrPortFrom(a.site("a.example", "127.0.0.1"), to.Port())
		near, _ := open()
		before := exit.count(true)
		a.rules(r, "0.0.0.0/0")
		if _, err := near.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
		if _, err := near.Read(make([]byte, 1)); err == nil || !strings.Contains(err.Error(), "reset") {
			t.Errorf("%s: the app hears %v", what, err)
		}
		if a.d.count(true) != 0 || exit.count(true) != before || len(got) != 0 {
			t.Errorf("%s: it goes on another way", what)
		}
	}
}

// An address that is another site's by now takes no open connection there: what is known goes on
// to the site that it began with, and what isn't is refused.
func TestAnAddressThatIsGivenAgain(t *testing.T) {
	const from = "100.64.0.7:40000"
	r := rules{"tunnel.example": exit2, "direct.example": netmap.Direct, "other.example": exit2}
	again := func(a *app, later *dns.Sites, at netip.Addr) {
		t.Helper()
		for i := 0; later.Address("other.example", netip.MustParseAddr("127.0.0.2")) != at; i++ {
			later.Forget()
			if i > 1000 {
				t.Fatal("never given again")
			}
		}
		a.d.sites = later
	}

	start := func() (*app, *dns.Sites) { // the second gives an address of the first's in a moment
		later := &dns.Sites{}
		later.Address("earlier", netip.MustParseAddr("192.0.2.9"))
		a := newApp(t)
		a.rules(r)
		a.site("earlier", "192.0.2.9")
		return a, later
	}
	a, later := start()
	at := a.site("tunnel.example", "192.0.2.1")
	site := netip.AddrPortFrom(at, 443).String()
	if !a.send(segment(from, site, packet.SYN)) {
		t.Fatal("no connection")
	}
	again(a, later, at)
	p := segment(from, site, packet.ACK)
	if !a.send(p) {
		t.Error("the open connection is refused")
	}
	if _, dst, _ := packet.Addresses(p); dst != netip.MustParseAddr("192.0.2.1") {
		t.Errorf("it goes to %v", dst)
	}
	a.sites.known = nil
	if a.send(segment(from, site, packet.ACK)) || a.d.count(true) != 0 {
		t.Error("one that is forgotten goes on")
	}

	a, later = start()
	to, got := ipstacktest.FarEnd(t, "127.0.0.1:0")
	at = a.site("direct.example", "127.0.0.1")
	near, err := a.Connect(t, netip.AddrPortFrom(at, to.Port()))
	if err != nil {
		t.Fatal(err)
	}
	far := <-got
	again(a, later, at)
	if _, err := near.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if n, err := far.Read(make([]byte, 1)); n != 1 {
		t.Errorf("the open direct connection: %v", err)
	}
	if name, real := a.d.sites.At(at); name != "other.example" || real != netip.MustParseAddr("127.0.0.2") {
		t.Errorf("the address is %q's at %v", name, real)
	}
}

// The site's real address may change to one that goes direct, and a port is used again.
func TestAPortThatWentIntoTheTunnelGoesDirect(t *testing.T) {
	a := newApp(t)
	direct := netip.MustParseAddr("127.0.0.1")
	a.d.Change(Ways{Site: func(_ string, at netip.Addr) netmap.Action {
		if at == direct {
			return netmap.Direct
		}
		return exit2
	}})
	site := netip.AddrPortFrom(a.site("a.example", "192.0.2.1"), 443).String()
	const from = "100.64.0.7:40000"
	if !a.send(segment(from, site, packet.SYN)) || !a.send(segment(from, site, packet.ACK)) {
		t.Fatal("the first connection doesn't go into the tunnel")
	}
	a.site("a.example", direct.String())
	if a.send(segment(from, site, packet.SYN)) || a.send(segment(from, site, packet.ACK)) {
		t.Error("the second one goes into the tunnel")
	}
}

// IPv6 drops a datagram whose checksum says that there is none.
func TestAChecksumIsNeverNone(t *testing.T) {
	real := netip.MustParseAddr("2001:db8::1")
	for port := range uint16(1<<16 - 1) {
		p := datagram(netip.AddrPortFrom(own6, port+1).String(), "[2001:2::1]:443")
		readdress(p, packet.UDP, real, false)
		if p[packet.HeadOf(p)+6] == 0 && p[packet.HeadOf(p)+7] == 0 {
			t.Fatalf("from port %d", port+1)
		}
	}
}

func TestWhatOfASiteIsDropped(t *testing.T) {
	a := newApp(t)
	a.rules(rules{"a.example": exit2}, "0.0.0.0/0")
	site := a.site("a.example", "192.0.2.1")
	to := netip.AddrPortFrom(site, 443).String()
	fragment := datagram("100.64.0.7:40000", to)
	fragment[6] = 0x20
	unknown := datagram("100.64.0.7:40000", to)
	unknown[9] = 47
	for what, p := range map[string][]byte{"a fragment": fragment, "GRE": unknown, "of no connection": segment("100.64.0.7:40000", to, packet.ACK), "forgotten": datagram("100.64.0.7:40000", "240.0.0.1:443")} {
		if a.send(p) {
			t.Errorf("%s has left", what)
		}
	}
	if a.d.count(false) != 0 {
		t.Error("one has left the phone")
	}
	for i := range uint16(maxFlows + 100) {
		a.send(datagram(netip.AddrPortFrom(own4, 1000+i).String(), to))
	}
	if len(a.sites.known) != 2*maxFlows {
		t.Errorf("%d flows are remembered", len(a.sites.known))
	}
}

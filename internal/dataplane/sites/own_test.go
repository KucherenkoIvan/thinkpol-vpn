//go:build !windows

package sites

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	wgtun "golang.zx2c4.com/wireguard/tun"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack/ipstacktest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packet"
	"github.com/KucherenkoIvan/thinkpol-vpn/netmap"
)

// lineTUN gives what the programs of its computer send by it, and them what it is given.
type lineTUN struct {
	wgtun.Device
	sent   chan []byte
	to     func([]byte)
	events chan wgtun.Event // closed with it
	once   sync.Once
}

func newLineTUN(to func([]byte)) *lineTUN {
	return &lineTUN{sent: make(chan []byte, 1000), to: to, events: make(chan wgtun.Event)}
}

func (d *lineTUN) Read(bufs [][]byte, sizes []int, offset int) (int, error) {
	select {
	case p := <-d.sent:
		sizes[0] = copy(bufs[0][offset:], p)
		return 1, nil
	case <-d.events:
		return 0, os.ErrClosed
	}
}

func (d *lineTUN) Write(bufs [][]byte, offset int) (int, error) {
	d.to(bufs[0][offset:])
	return 1, nil
}

func (d *lineTUN) Events() <-chan wgtun.Event { return d.events }
func (d *lineTUN) BatchSize() int             { return 1 }
func (d *lineTUN) Close() error               { d.once.Do(func() { close(d.events) }); return nil }

type fakePassage struct {
	mu   sync.Mutex
	real []netip.Addr
	err  error
}

func (p *fakePassage) Open(real []netip.Addr) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err == nil {
		p.real = slices.Clone(real)
	}
	return p.err
}

func (p *fakePassage) set(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.err = err
}

func (p *fakePassage) has(a netip.Addr) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Contains(p.real, a)
}

func (p *fakePassage) Close() error { return p.Open(nil) }

// computer is one whose direct sites have a TUN of their own.
type computer struct {
	ipstacktest.Host
	*TUN
	passage *fakePassage
	network atomic.Pointer[string]
}

func newComputer(t *testing.T, r rules, direct ...string) *computer {
	t.Helper()
	c := &computer{passage: &fakePassage{}}
	c.network.Store(new(string))
	from := func(own bool) func([]byte) {
		return func(p []byte) {
			if src, _, _ := packet.Addresses(p); dns.DirectSites().Contains(src) != own {
				t.Errorf("a packet from %v comes by the other TUN", src)
			}
			c.Take(p)
		}
	}
	own, tunnel := newLineTUN(from(true)), newLineTUN(from(false))
	c.Host = ipstacktest.NewHost(t, OwnMTU, func(p []byte) {
		d := tunnel
		if _, dst, _ := packet.Addresses(p); dns.DirectSites().Contains(dst) {
			d = own
		}
		select {
		case d.sent <- bytes.Clone(p):
		case <-d.events:
		}
	})
	control := func(_, address string, _ syscall.RawConn) error {
		if to := netip.MustParseAddrPort(address).Addr(); !c.passage.has(to) {
			t.Errorf("a socket to %v, which nothing lets out", to)
		}
		return nil
	}
	var err error
	c.TUN, err = NewTUN(tunnel, Options{Renew: time.Hour, Log: slog.New(slog.DiscardHandler), Reaches: netip.Addr.IsLoopback,
		Own: &Own{TUN: own, Name: "utun9", Control: control, Network: func() string { return *c.network.Load() }, Passage: c.passage}})
	if err != nil {
		t.Fatal(err)
	}
	go func() { // the router's reader
		bufs, sizes := [][]byte{make([]byte, headroom+OwnMTU)}, make([]int, 1)
		for {
			if _, err := c.Read(bufs, sizes, headroom); err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() { _ = c.TUN.Close() })
	c.change(t, r, direct...)
	return c
}

func (c *computer) Close() {}

func (c *computer) tick(t *testing.T) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.set(); err != nil {
		t.Error(err)
	}
}

func (c *computer) change(t *testing.T, r rules, direct ...string) {
	t.Helper()
	if err := c.Change(Ways{Direct: set(t, direct...), Site: r.way}); err != nil {
		t.Fatal(err)
	}
}

// A direct site has its own TUN's address, its connections are opened from here once they may
// leave, and with a rule that turns none goes on, or opens, until the app asks again.
func TestADirectSiteByItsOwnTUN(t *testing.T) {
	c := newComputer(t, rules{"direct.example": netmap.Direct, "tunnel.example": exit2})
	real := netip.MustParseAddr("127.0.0.1")
	to, got := ipstacktest.FarEnd(t, "127.0.0.1:0")
	udp, _ := ipstacktest.Echo(t, to.String(), nil)
	site := c.Address("direct.example", real)
	if !dns.DirectSites().Contains(site) || c.passage.has(real) {
		t.Fatalf("%v for a direct site; let out before a connection: %v", site, c.passage.has(real))
	}
	if a := c.Address("tunnel.example", real); !dns.IsSite(a) || dns.DirectSites().Contains(a) {
		t.Errorf("%v for one in the tunnel", a)
	}
	at := netip.AddrPortFrom(site, to.Port())
	near, err := c.Connect(t, at)
	if err != nil {
		t.Fatal(err)
	}
	far := <-got
	defer func() { _ = far.Close() }() // without it the garbage collector does, at any time
	payload := bytes.Repeat([]byte("thinkpol"), 1<<14)
	go func() { _, _ = far.Write(payload) }()
	answer := make([]byte, len(payload))
	if _, err := io.ReadFull(near, answer); err != nil || !bytes.Equal(answer, payload) {
		t.Errorf("the answer: %v", err)
	}
	p := c.Port(t, netip.AddrPortFrom(own4, 40000))
	if got := ipstacktest.Ask(t, p, at); string(got) != "who" || udp != to {
		t.Errorf("a datagram: %q", got)
	}

	c.change(t, rules{"direct.example": exit2})
	if _, err := near.Read(make([]byte, 1)); err == nil || errors.Is(err, io.EOF) {
		t.Errorf("an open connection hears %v", err)
	}
	if _, err := c.Connect(t, at); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("by the address of before: %v", err)
	}
	before := c.Address("direct.example", real)
	if dns.DirectSites().Contains(before) {
		t.Errorf("%v for one that goes into the tunnel now", before)
	}

	c.change(t, rules{"direct.example": netmap.Direct})
	if _, err := c.Connect(t, netip.AddrPortFrom(before, to.Port())); err != nil {
		t.Errorf("direct again, by an address of the tunnel's: %v", err)
	}
	<-got
}

// By IPv6 a direct site comes by the tunnel's TUN, and its connections are opened from here too.
func TestADirectSiteByIPv6(t *testing.T) {
	c := newComputer(t, rules{"direct.example": netmap.Direct})
	to, got := ipstacktest.FarEnd(t, "[::1]:0")
	near, err := c.Connect(t, netip.AddrPortFrom(c.Address("direct.example", to.Addr()), to.Port()))
	if err != nil {
		t.Fatal(err)
	}
	far := <-got
	go func() { _, _ = far.Write([]byte("hello")) }()
	answer := make([]byte, 5)
	if _, err := io.ReadFull(near, answer); err != nil || string(answer) != "hello" {
		t.Errorf("the answer: %q, %v", answer, err)
	}
}

// Where the system doesn't let a connection out there is none, and the status says so.
func TestADirectSiteThatNothingLetsOut(t *testing.T) {
	c := newComputer(t, rules{"direct.example": netmap.Direct})
	c.passage.set(errors.New("no"))
	to, got := ipstacktest.FarEnd(t, "127.0.0.1:0")
	site := c.Address("direct.example", to.Addr())
	if _, err := c.Connect(t, netip.AddrPortFrom(site, to.Port())); err == nil || len(got) != 0 {
		t.Errorf("connected: %v", err)
	}
	if err := c.Change(Ways{Site: rules{"direct.example": netmap.Direct}.way}); err == nil || c.Problem() != "refused" {
		t.Errorf("%v, and the status says %q", err, c.Problem())
	}
}

// A direct site has its real address where that goes direct as well, and none of a family that
// this computer has no way out by.
func TestADirectSitesRealAddress(t *testing.T) {
	c := newComputer(t, rules{"direct.example": netmap.Direct, "tunnel.example": exit2}, "192.0.2.0/24")
	real, other, six := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("198.51.100.1"), netip.MustParseAddr("2001:db8::1")
	if a := c.Address("direct.example", real); a != real {
		t.Errorf("direct by name and by address: %v", a)
	}
	if a := c.Address("tunnel.example", real); !dns.IsSite(a) {
		t.Errorf("into the tunnel by name, direct by address: %v", a)
	}
	if a := c.Address("direct.example", other); !dns.DirectSites().Contains(a) {
		t.Errorf("direct by name alone: %v", a)
	}
	if a := c.Address("direct.example", six); a.IsValid() {
		t.Errorf("IPv6: %v", a)
	}
	if a := c.Address("tunnel.example", six); !dns.IsSite(a) {
		t.Errorf("IPv6 into the tunnel: %v", a)
	}
}

// What nobody uses any more is closed, and what is in use isn't.
func TestAPassageLastsAsLongAsItsConnections(t *testing.T) {
	c := newComputer(t, rules{"a.example": netmap.Direct, "b.example": netmap.Direct})
	to, _ := ipstacktest.FarEnd(t, "127.0.0.1:0")
	if _, err := c.Connect(t, netip.AddrPortFrom(c.Address("a.example", to.Addr()), to.Port())); err != nil {
		t.Fatal(err)
	}
	unused := netip.MustParseAddr("192.0.2.9")
	o := c.Own()
	o.mu.Lock()
	o.used[unused], o.used[to.Addr()] = time.Now().Add(-ipstack.UnusedFor/2), time.Now().Add(-2*ipstack.UnusedFor)
	o.mu.Unlock()
	c.tick(t)
	if !c.passage.has(unused) || !c.passage.has(to.Addr()) {
		t.Errorf("closed too early: %v", c.passage.real)
	}
	o.mu.Lock()
	o.used[unused] = time.Now().Add(-2 * ipstack.UnusedFor)
	o.mu.Unlock()
	c.tick(t)
	if c.passage.has(unused) || !c.passage.has(to.Addr()) {
		t.Errorf("still open: %v", c.passage.real)
	}
	if err := c.TUN.Close(); err != nil || c.passage.has(to.Addr()) {
		t.Errorf("after the end %v: %v", c.passage.real, err)
	}
	if err := o.open(to.Addr()); err == nil || c.passage.has(to.Addr()) {
		t.Errorf("one that was opening as it ended: %v, %v", err, c.passage.real)
	}
}

// The sockets of a network that is gone are ended with it, and none while there is no other.
func TestAnotherNetwork(t *testing.T) {
	c := newComputer(t, rules{"direct.example": netmap.Direct})
	home, office, none := "home", "office", ""
	c.network.Store(&home)
	c.tick(t)
	to, _ := ipstacktest.FarEnd(t, "127.0.0.1:0")
	at := netip.AddrPortFrom(c.Address("direct.example", to.Addr()), to.Port())
	near, err := c.Connect(t, at)
	if err != nil {
		t.Fatal(err)
	}
	_, from := ipstacktest.Echo(t, to.String(), nil)
	p := c.Port(t, netip.AddrPortFrom(own4, 40000))
	asks := func() netip.AddrPort { ipstacktest.Ask(t, p, at); return <-from }
	before := asks()
	for _, n := range []*string{&none, &home} {
		c.network.Store(n)
		c.tick(t)
		if connections, _ := c.direct.Len(); connections != 1 || asks() != before {
			t.Errorf("%d connections by the network %q", connections, *n)
		}
	}
	c.network.Store(&office)
	c.tick(t)
	if _, err := near.Read(make([]byte, 1)); err == nil || errors.Is(err, io.EOF) {
		t.Errorf("a connection by the network of before hears %v", err)
	}
	if asks() == before {
		t.Error("datagrams go by the socket of before")
	}
}

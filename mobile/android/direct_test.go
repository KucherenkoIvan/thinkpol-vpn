package android

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/dns"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack/ipstacktest"
)

var own6 = ipstacktest.Own6

// app is the phone's side: a TCP/IP stack whose packets d gets, as the TUN's reader does it.
type app struct {
	ipstacktest.Host
	t      *testing.T
	d      *direct
	sites  siteFlows
	engine chan []byte    // what d leaves to the engine
	tunnel func(p []byte) // instead of engine, for a site
}

func newApp(t *testing.T, direct ...string) *app {
	t.Helper()
	a := &app{t: t, engine: make(chan []byte, 1000)}
	a.Host = ipstacktest.NewHost(t, MTU, func(p []byte) {
		_, dst, _ := ipstack.Addresses(p)
		if !dns.IsSite(dst) && a.d.Take(p) { // here, for the tests' far ends are at the loopback address
			return
		}
		switch _, site, ok := a.sites.route(a.d, p); {
		case ok && site && a.tunnel != nil:
			a.tunnel(p)
		case ok:
			a.engine <- bytes.Clone(p)
		}
	})
	var err error
	if a.d, err = newDirect(ways{set: set(t, direct...)}, &dns.Sites{}, a.Take); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.d.close)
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

	a.d.change(ways{set: set(t, "::1/128")})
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
	if _, dst, _ := ipstack.Addresses(<-a.engine); dst != to.Addr() {
		t.Errorf("the engine got a packet to %v", dst)
	}

	a.d.change(ways{set: set(t, "127.0.0.0/8")})
	a.Ends(t, "127.0.0.1:0")
	ipstacktest.Ask(t, c, to)
}

// Whoever sends to the phone itself through the TUN doesn't get at what only the phone's own
// apps may reach, and a VPN's connections end with it.
func TestDirectAtTheTUN(t *testing.T) {
	p, _ := newPhone(t)
	d := openTUN(t, p)
	got := reads(t, d)
	phone := newFakeTUN(t)
	made := madeOf(t, phone, "0.0.0.0/0")
	d.swap(made)
	for _, to := range []string{"127.0.0.1:9", "0.0.0.0:9", "224.0.0.1:9", "169.254.0.1:9"} {
		if _, err := phone.phone.Write(datagram("100.64.0.7:40000", to)); err != nil {
			t.Fatal(err)
		}
		next(t, got)
	}
	d.swap(madeOf(t, newFakeTUN(t), "0.0.0.0/0"))
	if made.direct.Take(datagram("100.64.0.7:40000", "192.0.2.1:9")) {
		t.Error("a packet of the VPN before goes direct")
	}
}

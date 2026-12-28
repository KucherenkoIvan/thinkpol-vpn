//go:build linux && !android

package firewall_test

import (
	"net/netip"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/firewall"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/routetable"
)

const confinedUser = 2_000_299_999

// asConfined runs f in the device's namespace with the confined user as its sockets' owner.
func (p *pair) asConfined(t *testing.T, f func()) {
	t.Helper()
	p.inNamespace(t, func() { // whose thread ends with it
		_, _ = unix.SetfsuidRetUid(confinedUser)
		if uid, _ := unix.SetfsuidRetUid(-1); uid != confinedUser {
			t.Errorf("runs as %d", uid)
			return
		}
		f()
	})
}

// confinedDials connects the confined user by TCP, by dev if set.
func (p *pair) confinedDials(t *testing.T, to, dev string) (err error) {
	t.Helper()
	at := netip.MustParseAddrPort(to)
	p.asConfined(t, func() {
		sa, family := sockaddr(t, at.Addr().String(), int(at.Port()))
		var fd int
		if fd, err = unix.Socket(family, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0); err != nil {
			return
		}
		defer func() { _ = unix.Close(fd) }()
		if dev != "" {
			if err = unix.BindToDevice(fd, dev); err != nil {
				return
			}
		}
		tv := unix.NsecToTimeval((2 * time.Second).Nanoseconds())
		_ = unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_SNDTIMEO, &tv)
		err = unix.Connect(fd, sa)
	})
	return err
}

// confinedSends says whether a datagram of the confined user's from port arrives at the gateway.
func (p *pair) confinedSends(t *testing.T, port int, to string) bool {
	t.Helper()
	at := netip.MustParseAddrPort(to)
	sa, family := sockaddr(t, at.Addr().String(), int(at.Port()))
	socket := func(from unix.Sockaddr) (fd int) {
		fd, err := unix.Socket(family, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
		if err == nil {
			err = unix.Bind(fd, from)
		}
		if err != nil {
			t.Error(err)
		}
		return fd
	}
	var in int
	inNS(t, p.gw, func() { in = socket(sa) })
	defer func() { _ = unix.Close(in) }()
	tv := unix.NsecToTimeval((2 * time.Second).Nanoseconds())
	_ = unix.SetsockoptTimeval(in, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv)
	p.asConfined(t, func() {
		out := socket(&unix.SockaddrInet4{Port: port})
		defer func() { _ = unix.Close(out) }()
		_ = unix.SetsockoptInt(out, unix.SOL_SOCKET, unix.SO_MARK, routetable.Mark) // the kill switch isn't what refuses it
		_ = unix.Sendto(out, []byte("probe"), 0, sa)
	})
	n, _, err := unix.Recvfrom(in, make([]byte, 64), 0)
	return err == nil && n == len("probe")
}

// confinedListens has the confined user listen until the test ends, with mark on the listener
// alone, and answer whoever connects.
func (p *pair) confinedListens(t *testing.T, port, mark int) {
	t.Helper()
	p.asConfined(t, func() {
		fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
		if err == nil {
			err = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_MARK, mark)
		}
		if err == nil {
			err = unix.Bind(fd, &unix.SockaddrInet4{Port: port})
		}
		if err == nil {
			err = unix.Listen(fd, 16)
		}
		if err != nil {
			t.Error(err)
			return
		}
		t.Cleanup(func() { _ = unix.Shutdown(fd, unix.SHUT_RDWR); _ = unix.Close(fd) })
		go func() {
			for {
				c, _, err := unix.Accept(fd)
				if err != nil {
					return
				}
				_, _ = unix.Write(c, []byte("answer"))
				_ = unix.Close(c)
			}
		}()
	})
}

// answered is whether the gateway gets the answer of who listens at to.
func (p *pair) answered(t *testing.T, to string) bool {
	t.Helper()
	at := netip.MustParseAddrPort(to)
	var n int
	inNS(t, p.gw, func() {
		sa, family := sockaddr(t, at.Addr().String(), int(at.Port()))
		fd, err := unix.Socket(family, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = unix.Close(fd) }()
		tv := unix.NsecToTimeval((2 * time.Second).Nanoseconds())
		_ = unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_SNDTIMEO, &tv)
		_ = unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv)
		if unix.Connect(fd, sa) == nil {
			n, _ = unix.Read(fd, make([]byte, 64))
		}
	})
	return n == len("answer")
}

// With the kill switch on, the user that listens for strangers gets out with answers to
// them and to its listeners' sites, and nowhere else, the tunnel included.
func TestAConfinedUserReachesOnlyItsSites(t *testing.T) {
	p := ksPair(t)
	tunnel(t, p)
	const site, tun = entry4 + ":443", "thinkpol0"
	for _, l := range []struct {
		addr string
		port int
	}{{entry4, 443}, {entry4, 444}, {lan4, 443}, {entry6, 443}, {"10.88.0.2", 443}} {
		listenTCP(t, p.gw, l.addr, l.port)
	}
	const marked, unmarked = 8443, 8444
	p.confinedListens(t, marked, routetable.Mark)
	p.confinedListens(t, unmarked, 0)
	listenTCP(t, p.dev, "10.88.0.1", 8445)
	elsewhere := []struct{ to, dev string }{{entry4 + ":444", ""}, {lan4 + ":443", ""}, {lan4 + ":443", "eth0"}, {"[" + entry6 + "]:443", ""}, {"10.88.0.2:443", ""}, {"10.88.0.2:443", tun}}
	for _, c := range elsewhere {
		if err := p.confinedDials(t, c.to, c.dev); err != nil {
			t.Fatalf("%s by %q isn't reached with no rules either: %v", c.to, c.dev, err)
		}
	}
	for _, to := range []string{lan4 + ":53", "10.88.0.2:4500"} {
		if !p.confinedSends(t, 4500, to) {
			t.Fatalf("no datagram arrives at %s with no rules either", to)
		}
	}
	if !p.answered(t, "192.0.2.2:8443") || !p.answered(t, "192.0.2.2:8444") || !p.answered(t, "10.88.0.1:8443") {
		t.Fatal("the listeners don't answer with no rules either")
	}

	if err := p.killSwitch(t).Apply(t.Context(), firewall.KillSwitchRules{TUN: tun, Mark: routetable.Mark, Allow: set(t, "198.51.100.1/32")}); err != nil {
		t.Fatal(err)
	}
	confine := func(h *firewall.Confined) {
		t.Helper()
		var err error
		p.inNamespace(t, func() { err = firewall.PassUsers(nil, h) })
		if err != nil {
			t.Fatal(err)
		}
	}
	confine(&firewall.Confined{User: confinedUser, TUN: tun, Reach: firewall.Reach{Sites: []netip.AddrPort{netip.MustParseAddrPort(site)}, UDP: []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:4500")}, TCP: []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:8443"), netip.MustParseAddrPort("192.0.2.2:8445")}}})
	if err := p.confinedDials(t, site, ""); err != nil {
		t.Errorf("the site: %v", err)
	}
	for _, c := range elsewhere {
		if err := p.confinedDials(t, c.to, c.dev); err == nil {
			t.Errorf("it connected to %s by %q", c.to, c.dev)
		}
	}
	for _, c := range []struct {
		from int
		to   string
		want bool
	}{{4500, lan4 + ":4500", true}, {4501, lan4 + ":4500", false}, {4501, lan4 + ":53", false}, {4500, "10.88.0.2:4500", false}} {
		if got := p.confinedSends(t, c.from, c.to); got != c.want {
			t.Errorf("a datagram from port %d to %s arrives: %v", c.from, c.to, got)
		}
	}
	// The accepted connection has the listener's mark, which the kill switch lets out.
	if !p.answered(t, "192.0.2.2:8443") {
		t.Error("who comes by the physical network gets no answer")
	}
	if p.answered(t, "192.0.2.2:8444") {
		t.Error("the kill switch lets a listener without the mark answer: the one before proves nothing")
	}
	if p.answered(t, "10.88.0.1:8443") {
		t.Error("the listener answers who comes by the tunnel")
	}
	if err := dialTCP(t, p.gw, "10.88.0.1", 8445); err != nil {
		t.Errorf("another program, on the port of a listener at another address, by the tunnel: %v", err)
	}
	confine(nil)
	if err := p.confinedDials(t, site, ""); err == nil {
		t.Error("the site is still reached once the rules are gone")
	}
}

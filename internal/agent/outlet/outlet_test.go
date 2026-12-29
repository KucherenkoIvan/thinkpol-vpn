//go:build !windows

package outlet

import (
	"io"
	"log/slog"
	"net"
	"net/netip"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/agent/supervisor"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack/ipstacktest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packettest"
)

func prefixes(of ...string) (ps []netip.Prefix) {
	for _, p := range of {
		ps = append(ps, netip.MustParsePrefix(p))
	}
	return ps
}

func addrs(of ...string) (as []netip.Addr) {
	for _, a := range of {
		as = append(as, netip.MustParseAddr(a))
	}
	return as
}

// The machine is at home, behind a router, with a public IPv6 subnet and an address of its own
// that is public.
func TestWhatMembersReach(t *testing.T) {
	home := state{
		OutletConfig: supervisor.OutletConfig{OutletConfig: dataplane.OutletConfig{Networks: prefixes("100.64.0.0/24", "fd00:1::/64")}},
		Network: Network{
			IPv4: true, IPv6: true,
			Own: addrs("192.168.1.10", "203.0.113.5", "2001:db8:1::10", "100.64.0.1"),
			On:  prefixes("192.168.1.0/24", "2001:db8:1::/64"),
		},
	}
	allowed := home
	allowed.Allowed = prefixes("192.168.1.0/24", "10.1.0.0/16", "100.64.0.0/10")
	only4 := home
	only4.IPv6 = false
	for _, c := range []struct {
		to            string
		home, allowed bool
	}{
		{"198.51.100.1", true, true},
		{"2606:4700::1111", true, true},
		{"203.0.113.5", false, false}, // the machine
		{"192.168.1.10", false, false},
		{"2001:db8:1::10", false, false},
		{"127.0.0.1", false, false},
		{"::1", false, false},
		{"0.0.0.0", false, false},
		{"192.168.1.20", false, true}, // the home
		{"2001:db8:1::20", false, false},
		{"10.1.2.3", false, true},
		{"10.2.2.3", false, false},
		{"100.64.0.2", false, false}, // the overlay
		{"fd00:1::2", false, false},
		{"100.65.0.1", false, true}, // a provider's own
		{"169.254.169.254", false, false},
		{"fe80::1", false, false},
		{"224.0.0.251", false, false},
		{"ff02::fb", false, false},
		{"255.255.255.255", false, false},
	} {
		a := netip.MustParseAddr(c.to)
		if home.goes(a) != c.home || allowed.goes(a) != c.allowed {
			t.Errorf("%s: %v, and with networks allowed %v", c.to, home.goes(a), allowed.goes(a))
		}
		if only4.goes(a) != (c.home && a.Is4()) {
			t.Errorf("%s without IPv6: %v", c.to, only4.goes(a))
		}
	}
}

// Members leave by the uplink while there is one, and hear at once when there is none.
func TestAnUplinkThatGoes(t *testing.T) {
	var loopback string
	all, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range all {
		if i.Flags&net.FlagLoopback != 0 {
			loopback = i.Name
		}
	}
	var member ipstacktest.Host
	back := make(chan []byte, 10)
	o, err := newOutlet(func(p []byte) {
		if _, _, _, datagram := packettest.UDPData(parsed(p)); datagram || p[9] == 1 {
			back <- append([]byte(nil), p...)
			return
		}
		member.Take(p)
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(o.Close)
	member = ipstacktest.NewHost(t, 1200, o.take)
	c := supervisor.OutletConfig{
		OutletConfig:   dataplane.OutletConfig{MTU: 1200, Peers: [][]netip.Addr{{ipstacktest.Own4}}},
		OutletSettings: supervisor.OutletSettings{Allowed: prefixes("127.0.0.0/8")},
	}
	o.set(c, Network{Uplink: loopback, IPv4: true})
	near, far := member.Ends(t, "127.0.0.1:0")
	if _, err := near.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(far, make([]byte, 5)); err != nil {
		t.Fatal(err)
	}
	echo, _ := ipstacktest.Echo(t, "127.0.0.1:0", make([]byte, 1000))
	from := netip.AddrPortFrom(ipstacktest.Own4, 4000)
	o.take(packettest.UDPDatagram(from, echo, make([]byte, 500))) // its answer is too large
	o.take(packettest.UDPDatagram(from, echo, []byte("fits")))
	if _, _, data, ok := packettest.UDPData(parsed(<-back)); !ok || len(data) != 1004 {
		t.Errorf("the first answer has %d bytes", len(data))
	}

	o.set(c, Network{})
	if _, err := near.Read(make([]byte, 1)); err == nil {
		t.Error("a connection outlives its uplink")
	}
	at := far.LocalAddr().(*net.TCPAddr).AddrPort()
	if _, err := member.Connect(t, at); err == nil {
		t.Error("a connection opens without an uplink")
	}
	o.take(packettest.UDPDatagram(from, echo, []byte("fits")))
	if p := <-back; p[9] != 1 {
		t.Errorf("a datagram that goes nowhere is answered by protocol %d", p[9])
	}
}

func parsed(p []byte) packettest.Packet {
	of, _ := packettest.Parse(p)
	return of
}

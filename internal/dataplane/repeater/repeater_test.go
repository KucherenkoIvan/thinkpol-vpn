package repeater

import (
	"bytes"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"testing"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/checksum"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packettest"
)

// The router calls Repeat for each packet of the machine's: with the local network slow to be
// found, or gone, packets are lost and nothing waits.
func TestRepeatNeverWaits(t *testing.T) {
	asked, answer := make(chan struct{}, 1), make(chan struct{})
	r := New(Options{Log: slog.New(slog.DiscardHandler), Way: func() (Way, error) {
		asked <- struct{}{}
		<-answer
		return Way{}, errors.New("no network")
	}})
	r.Repeat([]byte{0x45}, nil)
	<-asked
	for range 10 * queued {
		r.Repeat([]byte{0x45}, nil)
	}
	close(answer)
	for range 10 * queued {
		r.Repeat([]byte{0x45}, nil)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	r.Repeat([]byte{0x45}, nil)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
}

// network has what was sent there.
type network struct {
	net.PacketConn
	got []byte
}

func (n *network) WriteTo(p []byte, _ net.Addr) (int, error) {
	n.got = bytes.Clone(p)
	return len(p), nil
}

// What goes out is the program's packet from the machine's address there, and no router passes
// it on, which is the link's own groups' anyway. Nothing goes to a network that isn't allowed,
// though another is.
func TestWhatIsSentWhere(t *testing.T) {
	way := Way{IPv4: netip.MustParseAddr("192.0.2.10"), LinkLocal: netip.MustParseAddr("fe80::10")}
	home, other := netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("198.51.100.0/24")
	from := func(a netip.Addr, to string, ttl byte) []byte {
		p := packettest.UDPDatagram(netip.AddrPortFrom(a, 4000), netip.AddrPortFrom(netip.MustParseAddr(to), 27015), []byte("anyone?"))
		p[ttlAt(p)] = ttl
		checksum.Fix(p)
		return p
	}
	space4, space6 := netip.MustParseAddr("100.64.0.1"), netip.MustParseAddr("fd00:1::1")
	for _, tc := range []struct {
		src, at  netip.Addr
		to       string
		ttl      byte
		networks []netip.Prefix
		sent     bool
	}{
		{space4, way.IPv4, "255.255.255.255", 64, []netip.Prefix{other, home}, true},
		{space4, way.IPv4, "239.1.2.3", 1, []netip.Prefix{home}, true},
		{space4, way.IPv4, "224.0.0.251", 64, []netip.Prefix{home}, true},
		{space6, way.LinkLocal, "ff05::1", 1, []netip.Prefix{home}, true},
		{space6, way.LinkLocal, "ff02::fb", 64, []netip.Prefix{home}, true},
		{space4, way.IPv4, "255.255.255.255", 64, []netip.Prefix{other}, false},
		{space6, way.LinkLocal, "ff02::fb", 64, []netip.Prefix{other}, false},
	} {
		var there network
		s := sockets{way: way, ip4: &there, ip6: &there}
		if err := s.send(broadcast{from(tc.src, tc.to, 64), tc.networks}); err != nil {
			t.Fatal(err)
		}
		var want []byte
		if tc.sent {
			want = from(tc.at, tc.to, tc.ttl)
		}
		if !bytes.Equal(there.got, want) {
			t.Errorf("to %s, allowed %v: sent %x, want %x", tc.to, tc.networks, there.got, want)
		}
	}
}

package android

import (
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/bubble"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packettest"
)

func segment(from, to string, flags byte) []byte {
	b := packettest.UDPDatagram(netip.MustParseAddrPort(from), netip.MustParseAddrPort(to), make([]byte, 12))
	proto, head := 9, 20
	if b[0]>>4 == 6 {
		proto, head = 6, 40
	}
	b[proto], b[head+13] = 6, flags
	return b
}

// With a list, the engine and the node's resolver read only what an app of the VPN sends.
func TestAnAppOutsideTheVPNSendsNothingIntoIt(t *testing.T) {
	p, h := newPhone(t)
	d := openTUN(t, p)
	h.asked, h.covered = func(_, _ netip.AddrPort) {}, map[uint16]bool{40000: true}
	phone := newFakeTUN(t)
	made := madeOf(t, phone, "198.51.100.0/24")
	made.flows = &flows{covers: h.Covers}
	d.swap(made)
	got := reads(t, d)
	ping, fragment := datagram("100.64.0.7:40000", "192.0.2.1:9"), datagram("100.64.0.7:40000", "192.0.2.1:9")
	ping[9], fragment[7] = 1, 1
	for _, dropped := range [][]byte{
		datagram("100.64.0.7:40001", "192.0.2.1:9"), segment("100.64.0.7:40001", "192.0.2.1:9", ipstack.SYN), segment("[fd00::7]:40001", "[2001:db8::1]:9", ipstack.SYN),
		datagram("100.64.0.7:40001", "198.51.100.1:9"), segment("100.64.0.7:40001", "198.51.100.1:9", ipstack.SYN),
		datagram("100.64.0.7:40001", "192.0.0.8:53"), ping, fragment, {0x45},
	} {
		if _, err := phone.phone.Write(dropped); err != nil {
			t.Fatal(err)
		}
	}
	for _, passed := range [][]byte{
		datagram("100.64.0.7:40000", "192.0.2.1:9"), segment("100.64.0.7:40000", "192.0.2.1:9", ipstack.SYN), segment("[fd00::7]:40000", "[2001:db8::1]:9", ipstack.SYN),
	} {
		if _, err := phone.phone.Write(passed); err != nil {
			t.Fatal(err)
		}
		if read := next(t, got); string(read) != string(passed) {
			t.Fatalf("read % x, want % x", read, passed)
		}
	}
	if n := made.direct.Stack.Stats().IP.PacketsReceived.Value(); n != 0 || made.direct.count(false) != 0 {
		t.Errorf("%d packets and %d sockets went direct", n, made.direct.count(false))
	}
	if n := p.stack.Stats().IP.PacketsReceived.Value(); n != 0 {
		t.Errorf("%d packets came to the node's own stack", n)
	}
}

func TestAFlowIsAskedForOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		asked, covered := 0, true
		f := &flows{covers: func(byte, netip.AddrPort, netip.AddrPort) bool { asked++; return covered }}
		step := func(what string, packet []byte, pass bool, asks int) {
			t.Helper()
			asked = 0
			if got := f.pass(packet); got != pass || asked != asks {
				t.Errorf("%s: passes %v, asked %d times; want %v, %d", what, got, asked, pass, asks)
			}
		}
		const from, to = "100.64.0.7:40000", "192.0.2.1:443"
		step("a connection opens", segment(from, to, ipstack.SYN), true, 1)
		covered = false // the app has closed its socket, and the rest is still to go
		bubble.Pass(time.Hour)
		step("goes on", segment(from, to, ipstack.ACK), true, 0)
		step("another app's on the same ports", segment(from, to, ipstack.SYN), false, 1)
		step("goes on", segment(from, to, ipstack.ACK), false, 0)
		covered = true // Android didn't know of the VPN yet
		bubble.Pass(askAgain)
		step("asked again", segment(from, to, ipstack.ACK), true, 1)

		covered = false
		step("the phone's answer to a connection", segment("100.64.0.7:80", to, ipstack.SYN|ipstack.ACK), true, 0)
		step("goes on without an owner", segment("100.64.0.7:80", to, ipstack.ACK), false, 1)
		covered = true

		step("a datagram", datagram(from, to), true, 1)
		step("the next", datagram(from, to), true, 0)
		step("to another", datagram(from, "192.0.2.2:443"), true, 0)
		covered = false
		bubble.Pass(askAgain)
		step("another app's from the same port", datagram(from, to), false, 1)
		step("its next", datagram(from, to), false, 0)
	})
}

func TestTheMemoryOfFlowsIsBounded(t *testing.T) {
	f := &flows{covers: func(byte, netip.AddrPort, netip.AddrPort) bool { return false }}
	to := netip.MustParseAddrPort("192.0.2.1:9")
	for port := range uint16(2*maxFlows + 1) {
		f.pass(packettest.UDPDatagram(netip.AddrPortFrom(own4, port), to, nil))
		if len(f.known) > maxFlows {
			t.Fatalf("%d flows are kept", len(f.known))
		}
	}
}

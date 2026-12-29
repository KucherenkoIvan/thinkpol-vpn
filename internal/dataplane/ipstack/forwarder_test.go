//go:build !windows

package ipstack_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/ipstack/ipstacktest"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packet"
	"github.com/KucherenkoIvan/thinkpol-vpn/internal/dataplane/packettest"
)

const mtu = 1280

var own4, own6 = ipstacktest.Own4, ipstacktest.Own6

// sender is a TCP/IP stack whose packets f gets. The far ends are at the loopback address, for
// which it goes by rule.
type sender struct {
	ipstacktest.Host
	f       *ipstack.Forwarder
	goes    atomic.Pointer[func(netip.Addr) bool]
	refused chan []byte
	lost    atomic.Bool // what comes back to it
}

func newSender(t *testing.T, o ipstack.Options) *sender {
	t.Helper()
	s := &sender{refused: make(chan []byte, 1000)}
	s.Host = ipstacktest.NewHost(t, mtu, func(p []byte) {
		if !s.f.Take(p) {
			s.refused <- bytes.Clone(p)
			s.f.Refuse(p)
		}
	})
	s.rule(netip.Addr.IsLoopback)
	o.MTU, o.Out = mtu, func(p []byte) {
		if !s.lost.Load() {
			s.Take(p)
		}
	}
	if o.Buffer == 0 {
		o.Buffer = 128 << 10
	}
	o.Goes = func(t ipstack.Target) bool { return (*s.goes.Load())(t.At) }
	if o.Connections.All == 0 {
		o.Connections, o.Sockets = ipstack.Bound{All: 100, One: 100}, ipstack.Bound{All: 100, One: 100}
	}
	var err error
	if s.f, err = ipstack.NewForwarder(o); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.f.Close)
	return s
}

func (s *sender) rule(goes func(netip.Addr) bool) { s.goes.Store(&goes) }

func datagram(from netip.Addr, to netip.AddrPort, protocol byte) []byte {
	p := packettest.UDPDatagram(netip.AddrPortFrom(from, 40000), to, []byte("payload"))
	at := 9
	if from.Is6() {
		at = 6
	}
	p[at] = protocol
	return p
}

func TestAConnection(t *testing.T) {
	for _, at := range []string{"127.0.0.1:0", "[::1]:0"} {
		near, far := newSender(t, ipstack.Options{}).Ends(t, at)
		sent := bytes.Repeat([]byte("0123456789abcdef"), 1<<16)
		for what, pair := range map[string][2]net.Conn{"up": {near, far}, "down": {far, near}} {
			go func() {
				_, _ = pair[0].Write(sent)
				_ = pair[0].(interface{ CloseWrite() error }).CloseWrite() // the other half goes on
			}()
			if got, err := io.ReadAll(pair[1]); err != nil || !bytes.Equal(got, sent) {
				t.Errorf("%s %s: %d bytes of %d, %v", at, what, len(got), len(sent), err)
			}
		}
	}
}

// Browsers choose between IPv6 and IPv4 by which answers first, or fails.
func TestASenderHearsWhatTheFarEndSays(t *testing.T) {
	a := newSender(t, ipstack.Options{})
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	to := l.Addr().(*net.TCPAddr).AddrPort()
	_ = l.Close()
	if _, err := a.Connect(t, to); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("nobody listens: %v", err)
	}
	near, far := a.Ends(t, "127.0.0.1:0")
	_ = far.SetLinger(0)
	_ = far.Close()
	if _, err := near.Read(make([]byte, 1)); err == nil || errors.Is(err, io.EOF) {
		t.Errorf("the far end reset: %v", err)
	}
	_, far = a.Ends(t, "127.0.0.1:0")
	for _, e := range a.RegisteredEndpoints() {
		e.Abort()
	}
	if _, err := far.Read(make([]byte, 1)); !errors.Is(err, unix.ECONNRESET) {
		t.Errorf("the sender reset: %v", err)
	}
}

func TestDatagrams(t *testing.T) {
	a := newSender(t, ipstack.Options{})
	more := bytes.Repeat([]byte{7}, 2*mtu) // an answer comes whole, larger than the MTU too
	for at, own := range map[string]netip.Addr{"127.0.0.1:0": own4, "[::1]:0": own6} {
		one, seenByOne := ipstacktest.Echo(t, at, more)
		two, seenByTwo := ipstacktest.Echo(t, at, nil)
		c := a.Port(t, netip.AddrPortFrom(own, 40000))
		if got := ipstacktest.Ask(t, c, one); !bytes.Equal(got, append([]byte("who"), more...)) {
			t.Errorf("%s: an answer of %d bytes", at, len(got))
		}
		if got := ipstacktest.Ask(t, c, two); string(got) != "who" {
			t.Errorf("%s: %q", at, got)
		}
		if x, y := <-seenByOne, <-seenByTwo; x != y {
			t.Errorf("one port is %v to one and %v to another", x, y)
		}
	}
}

// With as many as there may be, a connection is refused at once, and a socket takes the place of
// the longest unused one: of the same owner's, or of whoever's has most.
func TestTheBounds(t *testing.T) {
	owners := []netip.Addr{netip.MustParseAddr("100.64.0.1"), netip.MustParseAddr("100.64.0.2"), netip.MustParseAddr("100.64.0.3")}
	a := newSender(t, ipstack.Options{
		Owner:       func(a netip.Addr) (netip.Addr, bool) { return a, true },
		Connections: ipstack.Bound{All: 3, One: 2}, Sockets: ipstack.Bound{All: 5, One: 3},
	})
	to, _ := ipstacktest.FarEnd(t, "127.0.0.1:0")
	for i, c := range []struct {
		owner int
		opens bool
	}{{0, true}, {0, true}, {0, false}, {1, true}, {2, false}} {
		if _, err := a.ConnectFrom(t, owners[c.owner], to); (err == nil) != c.opens || err != nil && !strings.Contains(err.Error(), "refused") {
			t.Errorf("connection %d: %v", i, err)
		}
	}

	at, seen := ipstacktest.Echo(t, "127.0.0.1:0", nil)
	from := func(owner int, port uint16) netip.AddrPort { return netip.AddrPortFrom(owners[owner], port) }
	ports := map[netip.AddrPort]netip.AddrPort{}
	// again is whether the sender has the socket it had.
	again := func(c net.PacketConn, of netip.AddrPort) bool {
		ipstacktest.Ask(t, c, at)
		was, is := ports[of], <-seen
		ports[of] = is
		return was == is
	}
	open := map[netip.AddrPort]net.PacketConn{}
	for _, of := range []netip.AddrPort{from(0, 1), from(0, 2), from(0, 3), from(0, 4), from(1, 1), from(1, 2), from(2, 1)} {
		open[of] = a.Port(t, of)
		again(open[of], of)
		if _, n := a.f.Len(); of == from(0, 4) && n != 3 {
			t.Errorf("%d sockets of one owner", n)
		}
	}
	// 0's first went for its fourth, and its second for 2's first.
	for of, stays := range map[netip.AddrPort]bool{from(0, 3): true, from(0, 4): true, from(1, 1): true, from(1, 2): true, from(2, 1): true} {
		if again(open[of], of) != stays {
			t.Errorf("%v has another socket", of)
		}
	}
	if _, n := a.f.Len(); n != 5 {
		t.Errorf("%d sockets", n)
	}
}

// What an owner may not have any more ends at once, and so does all of an owner's that has gone.
func TestRecheck(t *testing.T) {
	var gone atomic.Bool
	a := newSender(t, ipstack.Options{Owner: func(a netip.Addr) (netip.Addr, bool) { return a, a == own4 || !gone.Load() }})
	near, far := a.Ends(t, "127.0.0.1:0")
	_, other := a.Ends(t, "[::1]:0")
	to, _ := ipstacktest.Echo(t, "[::1]:0", nil)
	ipstacktest.Ask(t, a.Port(t, netip.AddrPortFrom(own6, 40000)), to)

	gone.Store(true)
	a.f.Recheck()
	if _, err := other.Read(make([]byte, 1)); !errors.Is(err, unix.ECONNRESET) {
		t.Errorf("the far end of one that has gone hears %v", err)
	}
	if _, n := a.f.Len(); n != 0 {
		t.Errorf("%d of their sockets are open", n)
	}
	if a.f.Take(datagram(own6, to, packet.UDP)) {
		t.Error("a packet of theirs goes")
	}
	if _, err := near.Write([]byte("x")); err != nil {
		t.Error(err)
	}
	if _, err := far.Read(make([]byte, 1)); err != nil {
		t.Errorf("the other's connection: %v", err)
	}
	a.rule(netip.Addr.Is6)
	a.f.Recheck()
	if _, err := far.Read(make([]byte, 1)); !errors.Is(err, unix.ECONNRESET) {
		t.Errorf("the far end of what may not go hears %v", err)
	}
}

func TestAnotherNetwork(t *testing.T) {
	a := newSender(t, ipstack.Options{})
	near, _ := a.Ends(t, "127.0.0.1:0")
	to, seen := ipstacktest.Echo(t, "127.0.0.1:0", nil)
	c := a.Port(t, netip.AddrPortFrom(own4, 40000))
	ipstacktest.Ask(t, c, to)
	a.f.EndAll()
	if _, err := near.Read(make([]byte, 1)); err == nil || errors.Is(err, io.EOF) {
		t.Errorf("the sender hears %v", err)
	}
	a.Ends(t, "127.0.0.1:0")
	ipstacktest.Ask(t, c, to)
	if x, y := <-seen, <-seen; x == y {
		t.Error("the socket of the network before is still used")
	}
}

func TestUnreachable(t *testing.T) {
	var h ipstacktest.Host
	h = ipstacktest.NewHost(t, mtu, func(p []byte) {
		if u := ipstack.Unreachable(p); u != nil {
			go h.Take(u) // the connection is locked while it sends
		}
	})
	for _, to := range []string{"192.0.2.1:80", "[2001:db8::1]:80"} {
		if _, err := h.Connect(t, netip.MustParseAddrPort(to)); err == nil || !strings.Contains(err.Error(), "no route") && !strings.Contains(err.Error(), "unreachable") {
			t.Errorf("%s: %v", to, err)
		}
	}
	far := netip.MustParseAddrPort("192.0.2.1:9")
	if ipstack.Unreachable(datagram(own4, far, 47)) == nil {
		t.Error("nobody says that another protocol doesn't go")
	}
	about := ipstack.Unreachable(datagram(own4, far, packet.UDP))
	for what, p := range map[string][]byte{
		"an ICMP error": about,
		"multicast":     datagram(own4, netip.MustParseAddrPort("224.0.0.251:5353"), packet.UDP),
		"multicast 6":   datagram(own6, netip.MustParseAddrPort("[ff02::fb]:5353"), packet.UDP),
		"broadcast":     datagram(own4, netip.MustParseAddrPort("255.255.255.255:9"), packet.UDP),
		"not a packet":  {0x45},
	} {
		if ipstack.Unreachable(p) != nil {
			t.Errorf("%s has an answer", what)
		}
	}
}

// What waits at a listener holds memory that is nobody's.
func TestFewWaitToBeAccepted(t *testing.T) {
	var a, b ipstacktest.Host
	a = ipstacktest.NewHost(t, mtu, func(p []byte) { b.Take(p) })
	b = ipstacktest.NewHost(t, mtu, func(p []byte) { a.Take(p) })
	at := netip.MustParseAddrPort("100.64.0.1:53")
	l, err := b.Listen(at)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	var all sync.WaitGroup
	for range 100 {
		all.Go(func() {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if c, err := a.Dial(ctx, "tcp", own4, at); err == nil {
				t.Cleanup(func() { _ = c.Close() })
			}
		})
	}
	all.Wait()
	if n := len(b.RegisteredEndpoints()); n < 10 || n > 50 { // and those that are half open
		t.Errorf("%d connections of 100 wait", n)
	}
}

func TestWhatIsNotOpened(t *testing.T) {
	a := newSender(t, ipstack.Options{})
	loop, loop6 := netip.MustParseAddrPort("127.0.0.1:9"), netip.MustParseAddrPort("[::ffff:127.0.0.1]:9")
	fragment := datagram(own4, loop, packet.UDP)
	fragment[7] = 1
	for what, p := range map[string][]byte{
		"what may not go":             datagram(own4, netip.MustParseAddrPort("192.0.2.1:9"), packet.UDP),
		"IPv4 in an IPv6 address":     datagram(own6, loop6, packet.UDP),
		"a fragment":                  fragment,
		"another protocol":            datagram(own4, loop, 47),
		"not a packet":                {0x45},
		"a header that says too much": append([]byte{0x4f}, datagram(own4, loop, packet.UDP)[1:]...),
	} {
		if a.f.Take(p) {
			t.Errorf("%s: taken", what)
		}
	}
	if _, n := a.f.Len(); n != 0 {
		t.Errorf("%d sockets", n)
	}
	a.f.Close()
	if a.f.Take(datagram(own4, loop, packet.UDP)) || a.f.Take(packettest.TCPSegment(netip.AddrPortFrom(own4, 40000), loop, packet.SYN)) {
		t.Error("taken after its end")
	}
}

func TestAPing(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("another system's ping sockets")
	}
	answers := make(chan []byte, 1)
	one := ipstack.Bound{All: 2, One: 2}
	f, err := ipstack.NewForwarder(ipstack.Options{
		MTU: mtu, Out: func(p []byte) { answers <- bytes.Clone(p) }, Buffer: 128 << 10,
		Goes: func(ipstack.Target) bool { return true }, Connections: one, Sockets: one,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, c := range []struct {
		from, to                 string
		protocol, request, reply byte
	}{{"100.64.0.7", "127.0.0.1", packet.ICMP4, 8, 0}, {"fd00::7", "::1", packet.ICMP6, 128, 129}} {
		p := datagram(netip.MustParseAddr(c.from), netip.AddrPortFrom(netip.MustParseAddr(c.to), 0), c.protocol)
		copy(p[packet.HeadOf(p):], []byte{c.request, 0, 0, 0, 0x12, 0x34, 0, 1})
		if !f.Take(p) {
			t.Fatalf("%s isn't taken", c.to)
		}
		got := <-answers
		src, dst, _ := packet.Addresses(got)
		if m := got[packet.HeadOf(got):]; src.String() != c.to || dst.String() != c.from || !slices.Equal(append(m[:2:2], m[4:]...), append([]byte{c.reply, 0, 0x12, 0x34, 0, 1}, "payload"...)) {
			t.Errorf("%s: % x", c.to, got)
		}
	}
}
